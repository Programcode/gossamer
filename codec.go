package main

/*
#cgo CFLAGS: -O3 -ffast-math -I${SRCDIR}/native/out/include
#cgo CXXFLAGS: -O3 -std=c++17 -w -I${SRCDIR}/native/out/include
#cgo LDFLAGS: -L${SRCDIR}/native/out/lib -lgsmfont -lavif -laom -lSvtAv1Enc -lyuv -lsharpyuv -lturbojpeg -ljpeg -lwebpdemux -lwebp -lsharpyuv -lbrotlienc -lbrotlidec -lbrotlicommon -lstdc++ -lm -lpthread
#include <stdlib.h>
#include "codec.h"
*/
import "C"

import (
	"errors"
	"io"
	"unsafe"
)

var (
	errCodec       = errors.New("codec error")
	errUnsupported = errors.New("unsupported image")
)

const maxPixels = 40 << 20

type pixels struct{ c C.gsm_image }

func ptr(b []byte) *C.uint8_t { return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(b))) }

func codecErr(rc C.int) error {
	switch rc {
	case C.GSM_OK:
		return nil
	case C.GSM_ERR_UNSUPPORTED:
		return errUnsupported
	}
	return errCodec
}

func decodeImage(f imageFormat, b []byte, wantW int) (*pixels, error) {
	p := &pixels{}
	if err := codecErr(C.gsm_decode(C.int(f), ptr(b), C.size_t(len(b)), C.int(wantW), maxPixels, &p.c)); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *pixels) free() { C.gsm_free(unsafe.Pointer(p.c.px)); p.c.px = nil }

func takeBuf(b C.gsm_buf) []byte {
	out := C.GoBytes(unsafe.Pointer(b.data), C.int(b.len))
	C.gsm_free(unsafe.Pointer(b.data))
	return out
}

type avifOpts struct {
	quality, alphaQuality, speed int
	yuv444                       bool
	color                        colorProfile
}

func (p *pixels) avif(o avifOpts) ([]byte, error) {
	var out C.gsm_buf
	co := C.gsm_avif_opts{quality: C.int(o.quality), alpha_quality: C.int(o.alphaQuality), speed: C.int(o.speed),
		primaries: C.int(o.color.primaries), transfer: C.int(o.color.transfer)}
	if o.yuv444 {
		co.yuv444 = 1
	}
	if n := len(o.color.icc); n > 0 {
		c := C.CBytes(o.color.icc)
		defer C.free(c)
		co.icc, co.icc_len = (*C.uint8_t)(c), C.size_t(n)
	}
	if err := codecErr(C.gsm_avif(&p.c, &co, &out)); err != nil {
		return nil, err
	}
	return takeBuf(out), nil
}

func (p *pixels) webp(quality int, lossless bool, method int) ([]byte, error) {
	var out C.gsm_buf
	l := C.int(0)
	if lossless {
		l = 1
	}
	if err := codecErr(C.gsm_webp(&p.c, C.int(quality), l, C.int(method), &out)); err != nil {
		return nil, err
	}
	return takeBuf(out), nil
}

// slimFont returns nil when the original is already the better file.
func slimFont(b []byte, latinOnly bool) []byte {
	if s := woffToSFNT(b); s != nil {
		b = s
	}
	var out C.gsm_buf
	l := C.int(0)
	if latinOnly {
		l = 1
	}
	if len(b) == 0 || C.gsm_font(ptr(b), C.size_t(len(b)), l, &out) != 0 {
		return nil
	}
	return takeBuf(out)
}

// brotliWriter is a streaming brotli encoder.
type brotliWriter struct {
	w io.Writer
	b *C.gsm_br
	n int64 // bytes written downstream
}

func newBrotli(w io.Writer, quality, lgwin int, text bool, hint int) *brotliWriter {
	t := C.int(0)
	if text {
		t = 1
	}
	return &brotliWriter{w: w, b: C.gsm_br_new(C.int(quality), C.int(lgwin), t, C.size_t(max(hint, 0)))}
}

func (b *brotliWriter) op(p []byte, op C.int) error {
	var out *C.uint8_t
	var n C.size_t
	if C.gsm_br_write(b.b, ptr(p), C.size_t(len(p)), op, &out, &n) != 0 {
		return errCodec
	}
	if n == 0 {
		return nil
	}
	b.n += int64(n)
	_, err := b.w.Write(unsafe.Slice((*byte)(unsafe.Pointer(out)), int(n)))
	return err
}

func (b *brotliWriter) Write(p []byte) (int, error) { return len(p), b.op(p, 0) }
func (b *brotliWriter) Flush() error                { return b.op(nil, 1) }
func (b *brotliWriter) Close() error {
	if b.b == nil {
		return nil
	}
	err := b.op(nil, 2)
	C.gsm_br_free(b.b)
	b.b = nil
	return err
}
