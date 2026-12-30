package main

/*
#include "codec.h"
*/
import "C"

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"io"
	"unsafe"
)

type imageFormat int

const (
	formatUnknown imageFormat = iota
	formatJPEG
	formatPNG
	formatGIF
	formatWebP
	formatAVIF
)

// sniffImage trusts the bytes, not the Content-Type.
func sniffImage(b []byte) (f imageFormat, animated bool) {
	switch {
	case len(b) < 32:
	case b[0] == 0xff && b[1] == 0xd8:
		return formatJPEG, false
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		idat := bytes.Index(b, []byte("IDAT"))
		return formatPNG, idat > 0 && bytes.Contains(b[:idat], []byte("acTL"))
	case bytes.HasPrefix(b, []byte("GIF8")):
		return formatGIF, gifFrames(b) > 1
	case string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return formatWebP, string(b[12:16]) == "VP8X" && b[20]&2 != 0
	case string(b[4:8]) == "ftyp":
		if brand := string(b[8:12]); brand == "avif" || brand == "avis" || (brand == "mif1" && bytes.Contains(b[:32], []byte("avif"))) {
			return formatAVIF, brand == "avis"
		}
	}
	return formatUnknown, false
}

// pixelCount reads the size from the file's header. Unknown counts as big.
func pixelCount(b []byte, f imageFormat) int {
	unknown := bigPixels + 1
	switch f {
	case formatPNG:
		return int(binary.BigEndian.Uint32(b[16:])) * int(binary.BigEndian.Uint32(b[20:]))
	case formatGIF:
		return int(binary.LittleEndian.Uint16(b[6:])) * int(binary.LittleEndian.Uint16(b[8:]))
	case formatJPEG:
		for i := 2; i+9 < len(b) && b[i] == 0xff; {
			m := b[i+1]
			if m >= 0xc0 && m <= 0xcf && m != 0xc4 && m != 0xc8 && m != 0xcc {
				return int(binary.BigEndian.Uint16(b[i+5:])) * int(binary.BigEndian.Uint16(b[i+7:]))
			}
			if m == 0xff {
				i++
				continue
			}
			if m == 1 || m >= 0xd0 && m <= 0xd9 { // markers without a length don't belong here
				return unknown
			}
			i += 2 + int(binary.BigEndian.Uint16(b[i+2:]))
		}
	case formatWebP:
		u24 := func(i int) int { return int(b[i]) | int(b[i+1])<<8 | int(b[i+2])<<16 }
		switch string(b[12:16]) {
		case "VP8X":
			return (u24(24) + 1) * (u24(27) + 1)
		case "VP8 ":
			return int(binary.LittleEndian.Uint16(b[26:])&0x3fff) * int(binary.LittleEndian.Uint16(b[28:])&0x3fff)
		case "VP8L":
			v := int(binary.LittleEndian.Uint32(b[21:]))
			return (v&0x3fff + 1) * (v>>14&0x3fff + 1)
		}
	}
	return unknown
}

type colorProfile struct {
	primaries, transfer int
	icc                 []byte
}

// jpegMeta finds the EXIF orientation and ICC profile.
func jpegMeta(b []byte) (orientation int, icc []byte) {
	for i := 2; i+4 <= len(b) && b[i] == 0xff; {
		m, n := b[i+1], int(binary.BigEndian.Uint16(b[i+2:]))
		if m == 0xda || n < 2 || i+2+n > len(b) {
			break
		}
		seg := b[i+4 : i+2+n]
		if m == 0xe1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) && orientation == 0 {
			orientation = exifOrientation(seg[6:])
		}
		if m == 0xe2 && len(seg) > 14 && bytes.HasPrefix(seg, []byte("ICC_PROFILE\x00")) {
			icc = append(icc, seg[14:]...)
		}
		i += 2 + n
	}
	return
}

func exifOrientation(t []byte) int {
	if len(t) < 8 {
		return 0
	}
	var o binary.ByteOrder = binary.LittleEndian
	if t[0] == 'M' {
		o = binary.BigEndian
	}
	off := int(o.Uint32(t[4:]))
	if off < 8 || off+2 > len(t) {
		return 0
	}
	n := int(o.Uint16(t[off:]))
	for i := range n {
		e := off + 2 + i*12
		if e+12 > len(t) {
			break
		}
		if o.Uint16(t[e:]) == 0x112 {
			return int(o.Uint16(t[e+8:]))
		}
	}
	return 0
}

func pngICC(b []byte) []byte {
	for i := 8; i+12 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		typ := string(b[i+4 : i+8])
		if typ == "IDAT" || n < 0 || i+12+n > len(b) {
			break
		}
		if typ == "iCCP" {
			d := b[i+8 : i+8+n]
			if z := bytes.IndexByte(d, 0); z >= 0 && z+2 < len(d) {
				if r, err := zlib.NewReader(bytes.NewReader(d[z+2:])); err == nil {
					icc, _ := io.ReadAll(io.LimitReader(r, 1<<20))
					return icc
				}
			}
		}
		i += 12 + n
	}
	return nil
}

func webpICC(b []byte) []byte {
	for i := 12; i+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[i+4:]))
		if n < 0 || i+8+n > len(b) || string(b[i:i+4]) == "VP8 " || string(b[i:i+4]) == "VP8L" {
			break
		}
		if string(b[i:i+4]) == "ICCP" {
			return b[i+8 : i+8+n]
		}
		i += 8 + n + n&1
	}
	return nil
}

// profileOf turns an ICC profile into something cheaper. sRGB needs nothing and
// Display P3 is two numbers in the AVIF header; only the rest is embedded.
func profileOf(icc []byte) (colorProfile, bool) {
	if len(icc) < 128 || string(icc[16:20]) == "GRAY" {
		return colorProfile{}, true
	}
	if string(icc[16:20]) != "RGB " {
		return colorProfile{}, false
	}
	// Descriptions are ASCII in v2 profiles and UTF-16 in v4.
	text := bytes.ToLower(bytes.ReplaceAll(icc, []byte{0}, nil))
	switch {
	case bytes.Contains(text, []byte("srgb")), bytes.Contains(text, []byte("iec61966")), bytes.Contains(text, []byte("c2ci")):
		return colorProfile{}, true
	case bytes.Contains(text, []byte("display p3")), bytes.Contains(text, []byte("p3 d65")):
		return colorProfile{primaries: 12}, true
	}
	return colorProfile{icc: icc}, true
}

type imageJob struct {
	maxW    int  // widest useful pixel width, 0 = keep
	exact   bool // maxW came from the page's real layout, not from the screen size
	avif    bool
	quality int
}

// A picture beyond this waits its turn, so that a page full of huge ones can't
// use up the memory.
const bigPixels = 8 << 20

var bigPicture = make(chan struct{}, 1)

func bigImage(b []byte) bool {
	f, animated := sniffImage(b)
	if f == formatUnknown {
		return false
	}
	n := pixelCount(b, f)
	if animated && f == formatGIF {
		n *= gifFrames(b)
	} else if animated {
		n *= bytes.Count(b, []byte("ANMF")) + 1
	}
	return n > bigPixels
}

// optimizeImage returns nil when the original is already the better file.
func optimizeImage(b []byte, j imageJob) ([]byte, string) {
	f, animated := sniffImage(b)
	if f == formatUnknown {
		return nil, ""
	}
	if animated {
		return optimizeAnimation(b, f, j)
	}
	var icc []byte
	orientation := 0
	switch f {
	case formatJPEG:
		orientation, icc = jpegMeta(b)
	case formatPNG:
		icc = pngICC(b)
	case formatWebP:
		icc = webpICC(b)
	}
	prof, ok := profileOf(icc)
	if !ok {
		return nil, ""
	}
	rotated := orientation >= 5 && orientation <= 8
	want := j.maxW
	if rotated {
		want = 0
	}
	p, err := decodeImage(f, b, want)
	if err != nil {
		return nil, ""
	}
	defer p.free()
	C.gsm_orient(&p.c, C.int(orientation))

	ow, oh := int(p.c.ow), int(p.c.oh)
	// A big transparent image whose layout is unknown may be a sprite sheet,
	// where the page depends on the exact pixel size.
	if !j.exact && p.c.alpha != 0 {
		j.maxW = 0
	}
	w, h := ow, oh
	if j.maxW > 0 && ow > j.maxW {
		w, h = j.maxW, max(1, (oh*j.maxW+ow/2)/ow)
	}
	if C.gsm_resize(&p.c, C.int(w), C.int(h)) != 0 {
		return nil, ""
	}

	limit := len(b)
	if w == ow {
		limit = limit * 95 / 100 // re-encoding for a sliver isn't worth a generation loss
	}
	var out []byte
	typ := ""
	keep := func(c []byte, err error, t string) {
		if err == nil && len(c) < limit {
			out, typ, limit = c, t, len(c)
		}
	}
	// Logos, icons and screenshots: lossless is often both smaller and perfect.
	graphic := (f == formatPNG || f == formatGIF || f == formatWebP) && w*h <= 1<<20 && C.gsm_colors(&p.c, 1024) <= 1024
	if len(prof.icc) == 0 && prof.primaries == 0 {
		if graphic {
			c, err := p.webp(0, true, 3)
			keep(c, err, "image/webp")
		}
		if !j.avif || w*h < 96*96 {
			c, err := p.webp(webpQuality(j.quality), false, 5)
			keep(c, err, "image/webp")
		}
	}
	if j.avif {
		c, err := p.avif(avifOpts{quality: j.quality, alphaQuality: j.quality, speed: avifSpeed(w * h), yuv444: graphic, color: prof})
		keep(c, err, "image/avif")
	}
	return out, typ
}

func webpQuality(q int) int { return min(100, 30+q*6/10) }

func avifSpeed(px int) int {
	if px > 1500*1500 {
		return 9
	}
	return 8
}

const maxAnimPixels = 150 << 20

func fit(w, h, maxW int) (int, int) {
	if maxW > 0 && w > maxW {
		h, w = max(2, h*maxW/w), maxW
	}
	return w, h
}

// optimizeAnimation turns GIF and animated WebP into AVIF sequences, which are
// real video underneath.
func optimizeAnimation(b []byte, f imageFormat, j imageJob) ([]byte, string) {
	if !j.avif || (f != formatGIF && f != formatWebP) {
		return nil, ""
	}
	a := C.gsm_anim_new(1000, C.int(j.quality), 10)
	if a == nil {
		return nil, ""
	}
	defer C.gsm_anim_free(a)
	ok := false
	if f == formatGIF {
		ok = addGIF(a, b, j.maxW)
	} else {
		ok = addWebP(a, b, j.maxW)
	}
	var out C.gsm_buf
	if !ok || C.gsm_anim_finish(a, &out) != 0 {
		return nil, ""
	}
	if o := takeBuf(out); len(o) < len(b)*9/10 {
		return o, "image/avif"
	}
	return nil, ""
}

func addWebP(a *C.gsm_anim, b []byte, maxW int) bool {
	in := C.CBytes(b)
	defer C.gsm_free(in)
	var w, h, n C.int
	d := C.gsm_webpanim_open((*C.uint8_t)(in), C.size_t(len(b)), &w, &h, &n)
	if d == nil {
		return false
	}
	defer C.gsm_webpanim_close(d)
	if int(w)*int(h)*int(n) > maxAnimPixels {
		return false
	}
	ow, oh := fit(int(w), int(h), maxW)
	last := C.int(0)
	for {
		var px *C.uint8_t
		var ts C.int
		if C.gsm_webpanim_next(d, &px, &ts) == 0 {
			return last > 0
		}
		if C.gsm_anim_add(a, px, w, h, C.int(ow), C.int(oh), ts-last, 1) != 0 {
			return false
		}
		last = ts
	}
}

// gifFrames counts pictures without decoding them.
func gifFrames(b []byte) (n int) {
	table := func(flags byte) int {
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	i := 13 + table(b[10])
	for i+1 < len(b) {
		switch b[i] {
		case 0x21: // extension
			i += 2
		case 0x2c: // picture
			n++
			if i+10 >= len(b) {
				return n
			}
			i += 11 + table(b[i+9])
		default:
			return n
		}
		for i < len(b) && b[i] != 0 {
			i += int(b[i]) + 1
		}
		i++
	}
	return n
}

func addGIF(a *C.gsm_anim, b []byte, maxW int) bool {
	cfg, err := gif.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width*cfg.Height*gifFrames(b) > maxAnimPixels {
		return false
	}
	g, err := gif.DecodeAll(bytes.NewReader(b))
	if err != nil || g.LoopCount != 0 { // AVIF always loops forever
		return false
	}
	r := image.Rect(0, 0, g.Config.Width, g.Config.Height)
	canvas := image.NewNRGBA(r)
	ow, oh := fit(r.Dx(), r.Dy(), maxW)
	var saved *image.NRGBA
	for i, fr := range g.Image {
		if g.Disposal[i] == gif.DisposalPrevious {
			saved = image.NewNRGBA(r)
			copy(saved.Pix, canvas.Pix)
		}
		draw.Draw(canvas, fr.Bounds(), fr, fr.Bounds().Min, draw.Over)
		d := g.Delay[i] * 10
		if d <= 10 {
			d = 100 // what browsers do
		}
		if C.gsm_anim_add(a, (*C.uint8_t)(unsafe.Pointer(&canvas.Pix[0])), C.int(r.Dx()), C.int(r.Dy()), C.int(ow), C.int(oh), C.int(d), 1) != 0 {
			return false
		}
		switch g.Disposal[i] {
		case gif.DisposalBackground:
			draw.Draw(canvas, fr.Bounds(), image.NewUniform(color.Transparent), image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			canvas = saved
		}
	}
	return true
}
