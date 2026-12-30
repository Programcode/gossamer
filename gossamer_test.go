package main

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/andybalholm/brotli"
)

func rewrite(t *testing.T, in string) string {
	t.Helper()
	u, _ := url.Parse("https://example.com/a/b")
	h := &htmlRewriter{base: u, lazy: true, inline: true, styles: true, tap: true, onLink: func(string, string) {}, onSRI: func(string) {}}
	var w bytes.Buffer
	if err := h.run(strings.NewReader(in), &w); err != nil {
		t.Fatal(err)
	}
	return w.String()
}

func TestHTMLKeepsWhatMatters(t *testing.T) {
	for _, s := range []string{
		"<!doctype html><p>two  spaces\n  kept</p>",
		"<pre>\n  a\n    b\n</pre>",
		"<code>\n   <b>x</b>\n   </code>",
		"<textarea>\n   \n</textarea>",
		"<!--$--><div>hydrate me</div><!--/$--><!---->",
		"<!-- ko if: some condition here -->x<!-- /ko -->",
		`<script integrity="sha384-abc" src=/x.js></script>`,
		`<script type="text/template"><!-- a long comment in a template --></script>`,
		"<p title='&quot;a&quot; &amp; b'>&lt;</p>",
		`<img src=a.png><p>unclosed`,
		`<iframe src="/sso"></iframe><iframe src="/sso" height="300" style="display: none"></iframe>`,
		`<audio src=a.mp3></audio><video src=a.mp4 poster=p.jpg></video>`,
		`<div><template shadowrootmode="open"><video autoplay muted src="a.mp4"></video></template></div>`,
		"<!--qv q:id=5 q:sref=3 q:key=abc-->x<!--/qv-->",
		`<img loading="lazy" width="4" height="3" src="a" alt="&laquo;">`, // the encoding isn't known here
	} {
		if got := rewrite(t, s); got != s {
			t.Errorf("changed\n in  %q\n out %q", s, got)
		}
	}
}

func TestHTMLChanges(t *testing.T) {
	for in, want := range map[string]string{
		"<a>x</a>\n      \n  <b>y</b>":                             "<a>x</a>\n<b>y</b>",
		"a<!-- build 1234 on host web-17 -->b":                     "ab",
		`<link rel="prefetch" href="/next.js">x`:                   "x",
		`<video src="a.mp4" preload="auto"></video>`:               `<video src="a.mp4" preload="metadata"></video>`,
		`<iframe src="/e" height="315"></iframe>`:                  `<iframe src="/e" height="315" loading="lazy"></iframe>`,
		`<img loading="lazy" width="4" height="3" src="a">`:        `<img loading="lazy" width="4" height="3" src="a" sizes="auto" style="contain-intrinsic-size:4px 3px">`,
		`<img loading=lazy width=4 height=3 sizes="50vw" src="a">`: `<img loading="lazy" width="4" height="3" sizes="auto, 50vw" src="a" style="contain-intrinsic-size:4px 3px">`,
	} {
		if got := rewrite(t, in); got != want {
			t.Errorf("\n in   %q\n got  %q\n want %q", in, got, want)
		}
	}
}

func TestDomains(t *testing.T) {
	s := parseBlocklist([]byte("# c\nads.example\n*.track.net\n"))
	for h, want := range map[string]bool{"ads.example": true, "a.b.ads.example.": true, "example": false, "notads.example": false, "X.TRACK.net": true, "": false} {
		if s.has(h) != want {
			t.Errorf("%q: want %v", h, want)
		}
	}
}

func TestBrotliStream(t *testing.T) {
	var w bytes.Buffer
	b := newBrotli(&w, 9, 22, true, 0)
	b.Write([]byte("first"))
	b.Flush()
	r := brotli.NewReader(bytes.NewReader(w.Bytes()))
	got := make([]byte, 5)
	if _, err := io.ReadFull(r, got); err != nil || string(got) != "first" {
		t.Fatalf("flush did not make data available: %q %v", got, err)
	}
	b.Write(bytes.Repeat([]byte(" more"), 100000))
	b.Close()
	all, err := io.ReadAll(brotli.NewReader(bytes.NewReader(w.Bytes())))
	if err != nil || len(all) != 500005 {
		t.Fatal(len(all), err)
	}
}

func TestLimitHLS(t *testing.T) {
	m := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=9,RESOLUTION=1920x1080\nhi.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=2,RESOLUTION=640x360\nlo.m3u8\n"
	if got := string(limitManifest([]byte(m), 480)); strings.Contains(got, "hi.m3u8") || !strings.Contains(got, "lo.m3u8") {
		t.Error(got)
	}
	only := "#EXTM3U\n#EXT-X-STREAM-INF:RESOLUTION=1920x1080\nhi.m3u8\n#EXT-X-STREAM-INF:RESOLUTION=3840x2160\nuhd.m3u8\n"
	if got := string(limitManifest([]byte(only), 480)); !strings.Contains(got, "hi.m3u8") || strings.Contains(got, "uhd") {
		t.Error("must keep the smallest rendition: ", got)
	}
	media := "#EXTM3U\n#EXTINF:6,\nseg1.ts\n"
	if got := string(limitManifest([]byte(media), 480)); got != media {
		t.Error(got)
	}
}

func TestLimitDASH(t *testing.T) {
	m := `<MPD><AdaptationSet mimeType="video/mp4"><Representation id="1" height="1080"/><Representation id="2" height="360"><BaseURL>x</BaseURL></Representation></AdaptationSet><AdaptationSet><Representation id="a"/></AdaptationSet></MPD>`
	want := `<MPD><AdaptationSet mimeType="video/mp4"><Representation id="2" height="360"><BaseURL>x</BaseURL></Representation></AdaptationSet><AdaptationSet><Representation id="a"/></AdaptationSet></MPD>`
	if got := string(limitManifest([]byte(m), 480)); got != want {
		t.Error(got)
	}
}

func TestWOFF(t *testing.T) {
	table := bytes.Repeat([]byte("glyph"), 40)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(table)
	zw.Close()
	be := binary.BigEndian
	f := make([]byte, 64)
	copy(f, "wOFF\x00\x01\x00\x00")
	be.PutUint16(f[12:], 1)
	be.PutUint32(f[16:], uint32(28+len(table)))
	copy(f[44:], "glyf")
	be.PutUint32(f[48:], 64)
	be.PutUint32(f[52:], uint32(z.Len()))
	be.PutUint32(f[56:], uint32(len(table)))
	f = append(f, z.Bytes()...)
	s := woffToSFNT(f)
	if len(s) != 28+len(table) || !bytes.Equal(s[28:], table) || string(s[12:16]) != "glyf" {
		t.Fatalf("%d bytes %x", len(s), s)
	}
	for i := range f { // must survive any truncation
		woffToSFNT(f[:i])
	}
}

func TestMinify(t *testing.T) {
	js := "function  add ( first , second ) {\n    // sum\n    return first + second ;\n}\n\n    window . add = add ;\n"
	if out := minifyText(kindJS, []byte(js)); len(out) >= len(js) || !bytes.Contains(out, []byte("window.add=add")) {
		t.Errorf("%s", out)
	}
	angular := []byte("app . controller ( 'c' ,   function ( $scope , $http ) {   $scope . x = '\u00e9' ;   } ) ;")
	if out := minifyText(kindJS, angular); !bytes.Contains(out, []byte("$scope,$http")) || !bytes.Contains(out, []byte(`\xE9`)) || len(out) >= len(angular) {
		t.Errorf("parameter names or escapes changed: %s", out)
	}
	if old := []byte("var   a   =   '\xcf\xf0\xe8'  ;     f ( a )  ;  "); !bytes.Equal(minifyText(kindJS, old), old) {
		t.Error("windows-1251 text was garbled")
	}
	// Deep nesting overflows the parser's stack. That may cost the helper, never the proxy.
	for _, s := range []string{"( ", "! ", "a => ", "[ "} {
		deep := []byte(strings.Repeat(s, 500000))
		if out := minifyText(kindJS, deep); !bytes.Equal(out, deep) {
			t.Errorf("%q nested: %d bytes", s, len(out))
		}
	}
	if out := minifyText(kindJS, []byte(js)); len(out) >= len(js) {
		t.Error("the minifier didn't come back")
	}
	bad := []byte("this is   not   {  javascript   (((  ")
	if out := minifyText(kindJS, bad); !bytes.Equal(out, bad) {
		t.Errorf("broken input must pass through, got %s", out)
	}
	j := []byte("{ \"n\" :  1.0e400 ,   \"id\" : 12345678901234567890 }")
	if out := string(minifyText(kindJSON, j)); out != `{"n":1.0e400,"id":12345678901234567890}` {
		t.Error(out)
	}
}

func TestStayFresh(t *testing.T) {
	for _, c := range []struct{ cc, age, path, want string }{
		{"max-age=600", "590", "/a.png", "max-age=600"},
		{"max-age=60", "", "/avatar/d41d8cd98f00b204e9800998ecf8427e/me.png", "max-age=60"},
		{"max-age=60", "", "/css/theme-homepage.css", "max-age=60"},
		{"max-age=5", "", "/cameras/12345678/latest.jpg", "max-age=5"},
		{"public, max-age=86400", "100", "/a.png", "max-age=86300"},
		{"max-age=600", "", "/app.4f9c21ab.js", "max-age=604800"},
		{"no-cache", "5", "/a.js", "no-cache"},
		{"private, max-age=0, must-revalidate", "", "/a.js", "private, max-age=0, must-revalidate"},
		{"", "", "/a.js", ""},
	} {
		h := http.Header{}
		if c.cc != "" {
			h.Set("Cache-Control", c.cc)
		}
		if c.age != "" {
			h.Set("Age", c.age)
		}
		if stayFresh(h, c.path); h.Get("Cache-Control") != c.want {
			t.Errorf("%+v: got %q", c, h.Get("Cache-Control"))
		}
	}
}
