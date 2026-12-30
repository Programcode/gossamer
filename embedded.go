package main

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
)

// Pictures pasted into scripts, styles and SVGs as base64 escape every image
// optimizer, and some are megabytes. The alphabet cannot contain a quote, so
// swapping one for another is safe in any of these languages.
var embedded = regexp.MustCompile(`data:image/(?:png|jpe?g|gif|webp);base64,[A-Za-z0-9+/]+={0,2}`)

func (p *proxy) shrinkEmbedded(b []byte, avif bool) []byte {
	if !bytes.Contains(b, []byte(";base64,")) {
		return b
	}
	return embedded.ReplaceAllFunc(b, func(m []byte) []byte {
		if len(m) < 1600 {
			return m
		}
		_, data, _ := bytes.Cut(m, []byte(","))
		raw := make([]byte, base64.StdEncoding.DecodedLen(len(data)))
		n, err := base64.StdEncoding.Decode(raw, data)
		if err != nil {
			return m
		}
		// The layout is unknown, so the pixel size stays.
		out := p.image(raw[:n], imageJob{avif: avif, quality: p.cfg.get().ImageQuality})
		if len(out.body) == 0 {
			return m
		}
		s := append([]byte("data:"+out.typ+";base64,"), make([]byte, base64.StdEncoding.EncodedLen(len(out.body)))...)
		base64.StdEncoding.Encode(s[len(s)-base64.StdEncoding.EncodedLen(len(out.body)):], out.body)
		return s
	})
}

// knowsAVIF judges by browser, because only image requests carry an Accept list.
func knowsAVIF(r *http.Request) bool {
	return strings.Contains(r.UserAgent(), "Chrome/") || strings.Contains(r.UserAgent(), "Firefox/")
}
