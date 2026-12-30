package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/tdewolff/minify/v2"
	mjson "github.com/tdewolff/minify/v2/json"
	msvg "github.com/tdewolff/minify/v2/svg"
)

type textKind int

const (
	kindNone textKind = iota
	kindHTML
	kindJS
	kindCSS
	kindJSON
	kindSVG
	kindFont
	kindOther // compressible, never modified
)

func kindOf(ct string) textKind {
	switch {
	case ct == "text/html":
		return kindHTML
	case strings.HasSuffix(ct, "javascript"), strings.HasSuffix(ct, "ecmascript"):
		return kindJS
	case ct == "text/css":
		return kindCSS
	case ct == "image/svg+xml":
		return kindSVG
	case strings.HasSuffix(ct, "json"):
		return kindJSON
	case ct == "text/event-stream":
		return kindNone
	case strings.HasPrefix(ct, "font/") || strings.Contains(ct, "font"):
		return kindFont
	case strings.HasPrefix(ct, "text/"), strings.HasSuffix(ct, "xml"), ct == "application/wasm",
		strings.HasSuffix(ct, "icon"), ct == "image/bmp", strings.HasSuffix(ct, "x-protobuf"), ct == "model/gltf-binary":
		return kindOther
	}
	return kindNone
}

// decoded undoes the origin's Content-Encoding.
func decoded(r io.Reader, enc string) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "", "identity":
		return r, nil
	case "gzip", "x-gzip":
		return gzip.NewReader(r)
	case "br":
		return brotli.NewReader(r), nil
	case "zstd":
		d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8<<20))
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	case "deflate":
		return zlib.NewReader(r)
	}
	return nil, errors.New("unknown encoding " + enc)
}

var svgMin = minify.New()

func init() {
	svgMin.Add("image/svg+xml", &msvg.Minifier{Precision: 4})
	svgMin.Add("application/json", &mjson.Minifier{KeepNumbers: true})
}

// unminified is a cheap test for source that nobody has minified yet. Running a
// real minifier over already minified code costs a lot and saves about 1%.
func unminified(b []byte) bool {
	s := b[:min(len(b), 64<<10)]
	space := 0
	for _, c := range s {
		if c == ' ' || c == '\n' || c == '\t' {
			space++
		}
	}
	return space*100 > len(s)*12
}

func minifyText(k textKind, b []byte) []byte {
	if !utf8.Valid(b) {
		return b // an older encoding, which the minifiers would garble
	}
	var out []byte
	switch k {
	case kindJS, kindCSS:
		if len(b) > 4<<20 || !unminified(b) { // parsing takes fifty times the size in memory
			return b
		}
		out = minifyCode(k, b)
	case kindSVG:
		var w bytes.Buffer
		if svgMin.Minify("image/svg+xml", &w, bytes.NewReader(b)) != nil {
			return b
		}
		out = w.Bytes()
	case kindJSON:
		if !unminified(b) {
			return b
		}
		var w bytes.Buffer
		if svgMin.Minify("application/json", &w, bytes.NewReader(b)) != nil {
			return b
		}
		out = w.Bytes()
	default:
		return b
	}
	if len(out) == 0 || len(out) >= len(b) {
		return b
	}
	return out
}

// woffToSFNT unwraps WOFF 1.0. Its per-table zlib is weaker than brotli over
// the whole font, and browsers detect the container from the bytes.
func woffToSFNT(b []byte) []byte {
	be := binary.BigEndian
	if len(b) < 44 || string(b[:4]) != "wOFF" {
		return nil
	}
	n, total := int(be.Uint16(b[12:])), int(be.Uint32(b[16:]))
	if n == 0 || total > 32<<20 || len(b) < 44+n*20 {
		return nil
	}
	out := make([]byte, 12+n*16, max(total, 12+n*16))
	copy(out, b[4:8])
	be.PutUint16(out[4:], uint16(n))
	sr, es := 1, 0
	for sr*2 <= n {
		sr, es = sr*2, es+1
	}
	be.PutUint16(out[6:], uint16(sr*16))
	be.PutUint16(out[8:], uint16(es))
	be.PutUint16(out[10:], uint16(n*16-sr*16))
	for i := range n {
		e := b[44+i*20:]
		off, clen, olen := int(be.Uint32(e[4:])), int(be.Uint32(e[8:])), int(be.Uint32(e[12:]))
		if off < 0 || clen < 0 || olen < clen || olen > 32<<20 || off+clen > len(b) {
			return nil
		}
		if len(out)+olen > 32<<20 {
			return nil // tables may share data, so a small file can claim any size
		}
		data := b[off : off+clen]
		if clen < olen {
			r, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil
			}
			d := make([]byte, olen)
			if _, err := io.ReadFull(r, d); err != nil {
				return nil
			}
			data = d
		}
		d := out[12+i*16:]
		copy(d, e[:4])
		copy(d[4:], e[16:20])
		be.PutUint32(d[8:], uint32(len(out)))
		be.PutUint32(d[12:], uint32(olen))
		out = append(out, data...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

func brotliBytes(b []byte, quality int, text bool) []byte {
	var w bytes.Buffer
	w.Grow(len(b)/4 + 64)
	lgwin := 16
	for 1<<lgwin < len(b) && lgwin < 24 {
		lgwin++
	}
	bw := newBrotli(&w, quality, lgwin, text, len(b))
	bw.Write(b)
	bw.Close()
	return bytes.Clone(w.Bytes()) // without the spare room
}

// quickQuality is what a waiting client gets. Level 10 is 5% smaller than 9 but
// 7 times slower, and 11 adds 1% for double that. Large files earn level 11 by
// being requested a second time.
func quickQuality(n int) int {
	switch {
	case n < 64<<10:
		return 10
	case n < 4<<20:
		return 9
	}
	return 6
}

var (
	streamInf  = regexp.MustCompile(`(?m)^#EXT-X-STREAM-INF:[^\n]*\n[^\n]*\n?`)
	resolution = regexp.MustCompile(`RESOLUTION=(\d+)x(\d+)`)
	adaptation = regexp.MustCompile(`(?s)<AdaptationSet\b.*?</AdaptationSet>`)
	represent  = regexp.MustCompile(`(?s)<Representation\b[^>]*?/>|<Representation\b.*?</Representation>`)
	heightAttr = regexp.MustCompile(`\bheight="(\d+)"`)
)

// limitHeight removes renditions above maxH, always leaving at least one.
// No transcoding: the player simply never learns about the bigger streams.
func limitHeight(b []byte, item, height *regexp.Regexp, group, maxH int) []byte {
	lowest, fits := 1<<30, false
	size := func(m []byte) int {
		if s := height.FindSubmatch(m); s != nil {
			// Portrait videos are measured by their short side.
			h, _ := strconv.Atoi(string(s[group]))
			if group == 2 {
				w, _ := strconv.Atoi(string(s[1]))
				h = min(h, w)
			}
			return h
		}
		return 0
	}
	for _, m := range item.FindAll(b, -1) {
		if h := size(m); h > 0 {
			lowest = min(lowest, h)
			fits = fits || h <= maxH
		}
	}
	if !fits {
		maxH = lowest
	}
	return item.ReplaceAllFunc(b, func(m []byte) []byte {
		if size(m) > maxH {
			return nil
		}
		return m
	})
}

func limitManifest(b []byte, maxH int) []byte {
	if bytes.HasPrefix(b, []byte("#EXTM3U")) {
		return limitHeight(b, streamInf, resolution, 2, maxH)
	}
	return adaptation.ReplaceAllFunc(b, func(set []byte) []byte {
		return limitHeight(set, represent, heightAttr, 1, maxH)
	})
}
