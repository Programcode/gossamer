package main

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAllowScript(t *testing.T) {
	for in, want := range map[string]string{
		"img-src *":                              "img-src *",
		"script-src 'self' 'unsafe-inline'":      "script-src 'self' 'unsafe-inline'",
		"script-src 'self'; img-src *":           "script-src 'self' HASH; img-src *",
		"script-src 'nonce-a' 'unsafe-inline'":   "script-src 'nonce-a' 'unsafe-inline' HASH",
		"default-src 'self'":                     "default-src 'self'; script-src 'self' HASH",
		"script-src 'none'":                      "script-src 'none'",
		"script-src-elem 'self'; script-src 'x'": "script-src-elem 'self' HASH; script-src 'x'",
	} {
		h := http.Header{"Content-Security-Policy": {in}}
		allowScript(h, "HASH")
		if got := h.Get("Content-Security-Policy"); got != want {
			t.Errorf("%q\n got  %q\n want %q", in, got, want)
		}
	}
}

func TestInjection(t *testing.T) {
	u, _ := url.Parse("https://example.com/")
	for in, want := range map[string]string{
		"<!doctype html><html><head><title>x</title>":     "<!doctype html><html><head>[X]<title>x</title>",
		"<html lang=en><script>a()</script>":              "<html lang=en>[X]<script>a()</script>",
		`<video autoplay muted src="a.mp4"></video>`:      `[X]<video muted="" src="a.mp4" preload="none" data-gossamer="auto"></video>`,
		"<head></head><video autoplay src=a.mp4></video>": "<head>[X]</head><video autoplay src=a.mp4></video>",
	} {
		h := &htmlRewriter{base: u, tap: true, inject: []byte("[X]"), onLink: func(string, string) {}, onSRI: func(string) {}}
		var w bytes.Buffer
		h.run(strings.NewReader(in), &w)
		if w.String() != want {
			t.Errorf("\n in   %s\n got  %s\n want %s", in, w.String(), want)
		}
	}
	if len(tapToPlay) > 5000 {
		t.Errorf("the injected script grew to %d bytes", len(tapToPlay))
	}
}
