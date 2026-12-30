package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

type fakeSite func(r *http.Request) *http.Response

func (s fakeSite) RoundTrip(r *http.Request) (*http.Response, error) { return s(r), nil }

func reply(body any, h ...string) *http.Response {
	res := &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: -1}
	switch b := body.(type) {
	case string:
		res.Body, res.ContentLength = io.NopCloser(strings.NewReader(b)), int64(len(b))
	case []byte:
		res.Body, res.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	case io.Reader:
		res.Body = io.NopCloser(b)
	}
	for i := 0; i < len(h); i += 2 {
		res.Header.Add(h[i], h[i+1])
	}
	return res
}

// testProxy answers as a browser sees it, without a network.
func testProxy(t *testing.T, s fakeSite) (*proxy, func(url string, h ...string) *httptest.ResponseRecorder) {
	t.Helper()
	dir := t.TempDir()
	store, err := openConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := newProxy(store, openBlocklist(dir, store.get().Rules), newCache(dir+"/cache", 16, 0), openStats(dir), s)
	return p, func(url string, h ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", url, nil)
		r.Header.Set("Accept-Encoding", "gzip, br")
		for i := 0; i < len(h); i += 2 {
			r.Header.Set(h[i], h[i+1])
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
}

func text(w *httptest.ResponseRecorder) string {
	if w.Header().Get("Content-Encoding") == "br" {
		b, _ := io.ReadAll(brotli.NewReader(w.Body))
		return string(b)
	}
	return w.Body.String()
}

func gz(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	io.WriteString(w, s)
	w.Close()
	return b.String()
}

const doc = "Sec-Fetch-Dest"

func TestOnlyPagesAreRewritten(t *testing.T) {
	const frag = "<tr><td>a</td></tr>"
	_, get := testProxy(t, func(r *http.Request) *http.Response { return reply(frag, "Content-Type", "text/html; charset=utf-8") })
	if s := text(get("https://a.test/", doc, "document")); !strings.HasPrefix(s, "<script>") {
		t.Errorf("page without the script: %.80s", s)
	}
	for _, d := range []string{"empty", "script"} {
		if s := text(get("https://a.test/", doc, d)); s != frag {
			t.Errorf("%s: %.80s", d, s)
		}
	}
	if s := text(get("https://a.test/", "Accept", "*/*")); s != frag {
		t.Errorf("API client: %.80s", s)
	}
	_, get = testProxy(t, func(r *http.Request) *http.Response { return reply("<html/>", "Content-Type", "application/xhtml+xml") })
	if s := text(get("https://a.test/", doc, "document")); s != "<html/>" {
		t.Errorf("XHTML: %q", s)
	}
}

func TestGzipWithoutBrotli(t *testing.T) {
	page := gz("<p>hello</p>")
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		return reply(page, "Content-Type", "text/html", "Content-Encoding", "gzip")
	})
	if w := get("http://a.test/", "Accept", "text/html,application/xhtml+xml", "Accept-Encoding", "gzip, deflate"); w.Body.String() != page {
		t.Errorf("%d of %d bytes", w.Body.Len(), len(page))
	}
}

func TestErrorPagesKeepTheirBody(t *testing.T) {
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		res := reply("<form>name is required</form>", "Content-Type", "text/html")
		res.StatusCode = 422
		return res
	})
	if s := text(get("https://a.test/", doc, "empty")); !strings.Contains(s, "required") {
		t.Errorf("%q", s)
	}
	if w := get("https://a.test/x.png", doc, "image"); w.Body.Len() != 0 {
		t.Error("an error page came with a missing picture")
	}
}

func TestRevisitKeepsPolicy(t *testing.T) {
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		res := reply("", "Content-Security-Policy", "script-src 'self'")
		res.StatusCode = 304
		return res
	})
	if c := get("https://a.test/", doc, "document").Header().Get("Content-Security-Policy"); !strings.Contains(c, tapToPlayHash) {
		t.Error(c)
	}
}

func TestSVGKeepsItsSandbox(t *testing.T) {
	typ := "image/svg+xml"
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		return reply("<svg/>", "Content-Type", typ, "Content-Security-Policy", "sandbox", "Content-Disposition", "inline")
	})
	if h := get("https://a.test/u.svg", doc, "image").Header(); h.Get("Content-Security-Policy") == "" || h.Get("Content-Disposition") == "" {
		t.Error("removed from an SVG", h)
	}
	typ = "image/png"
	if h := get("https://a.test/u.png", doc, "image").Header(); h.Get("Content-Security-Policy") != "" {
		t.Error("needless on a PNG")
	}
}

type broken struct{ r io.Reader }

func (b broken) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF {
		err = errors.New("connection reset")
	}
	return n, err
}

func TestBrokenTransferLooksBroken(t *testing.T) {
	for _, typ := range []string{"text/javascript", "application/zip", "text/plain"} {
		func() {
			defer func() {
				if recover() != http.ErrAbortHandler {
					t.Errorf("%s ended as if complete", typ)
				}
			}()
			_, get := testProxy(t, func(r *http.Request) *http.Response {
				return reply(broken{strings.NewReader(strings.Repeat("x ", 5000))}, "Content-Type", typ)
			})
			get("https://a.test/", doc, "script")
		}()
	}
}

// What browsers forgive, the proxy forgives.
func TestSloppyServers(t *testing.T) {
	const page = "<p>cut off here"
	asked := ""
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/a.js" { // the length was wrong, the content is whole
			return reply(broken{strings.NewReader(gz("let whole = 1; let content = 2; let a = 3; let b = 4; let c = 5; let d = 6"))}, "Content-Type", "text/javascript", "Content-Encoding", "gzip")
		}
		if r.URL.Path == "/b.js" { // no compression to check it with
			return reply(broken{strings.NewReader("let half =")}, "Content-Type", "text/javascript", "Content-Encoding", "identity")
		}
		asked = r.Header.Get("If-None-Match")
		return reply(broken{strings.NewReader(page)}, "Content-Type", "text/html")
	})
	if s := text(get("https://a.test/", doc, "document")); !strings.HasSuffix(s, page) {
		t.Errorf("%.80s", s)
	}
	if get("https://a.test/", doc, "document", "If-None-Match", "half"); asked != "" {
		t.Error("half a page was confirmed as current")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("half a script passed as whole")
			}
		}()
		get("https://a.test/b.js", doc, "script")
	}()
	if s := text(get("https://a.test/a.js", doc, "script")); !strings.Contains(s, "whole") {
		t.Errorf("%.80s", s)
	}
}

func TestSilentStreamsOpen(t *testing.T) {
	for _, typ := range []string{"text/event-stream", "application/x-ndjson", "text/plain"} {
		pr, pw := io.Pipe()
		p, _ := testProxy(t, func(r *http.Request) *http.Response { return reply(pr, "Content-Type", typ) })
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Host = "a.test"
			p.ServeHTTP(w, r)
		}))
		req, _ := http.NewRequest("GET", srv.URL, nil)
		req.Header.Set("Accept-Encoding", "br")
		time.AfterFunc(3*time.Second, func() { pw.Close() })
		t0 := time.Now()
		res, err := http.DefaultClient.Do(req)
		if err != nil || time.Since(t0) > time.Second {
			t.Errorf("%s: headers after %v, %v", typ, time.Since(t0), err)
		}
		if err == nil {
			pw.Close()
			res.Body.Close()
		}
		srv.Close()
	}
}

// Phones that stop reading must not hold up the others.
func TestSlowReadersDontBlock(t *testing.T) {
	big := gz(strings.Repeat("0123456789", 400<<10))
	p, get := testProxy(t, func(r *http.Request) *http.Response {
		return reply(big, "Content-Type", "text/plain", "Content-Encoding", "gzip")
	})
	for range cap(p.big) {
		stuck := make(chan struct{})
		go func() {
			r := httptest.NewRequest("GET", "https://a.test/", nil)
			r.Header.Set("Accept-Encoding", "br")
			p.ServeHTTP(&stalled{httptest.NewRecorder(), stuck}, r)
		}()
		<-stuck
	}
	done := make(chan bool)
	go func() { get("https://a.test/other"); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked")
	}
}

type stalled struct {
	*httptest.ResponseRecorder
	reached chan struct{}
}

func (s *stalled) Write(b []byte) (int, error) { close(s.reached); select {} }

func TestDeviceThatHungUp(t *testing.T) {
	if deviceOf(gone{}) != "" {
		t.Error("named")
	}
}

type gone struct{ net.Conn }

func (gone) RemoteAddr() net.Addr { return nil }

func TestEvictedClipsAreFreed(t *testing.T) {
	p, _ := testProxy(t, nil)
	freed := make(chan bool, 20)
	for i := range 20 {
		e := p.clips.start(strconv.Itoa(i), true, func(e *clip) { e.body = make([]byte, 20<<20) })
		runtime.SetFinalizer(e, func(*clip) { freed <- true })
		<-e.done
	}
	n := 0
	for range 50 {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
		for len(freed) > 0 {
			<-freed
			n++
		}
	}
	if n < 13 {
		t.Errorf("%d of 20 freed", n)
	}
}

func TestLargePlaylistArrivesWhole(t *testing.T) {
	list := strings.Repeat("#EXTINF:5,\nhttps://tv.test/a\n", 700000)
	_, get := testProxy(t, func(r *http.Request) *http.Response { return reply(list, "Content-Type", "application/x-mpegurl") })
	if w := get("https://a.test/tv.m3u8"); w.Body.String() != list {
		t.Errorf("%d of %d bytes", w.Body.Len(), len(list))
	}
}

func TestTrailers(t *testing.T) {
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		if r.Header.Get("Te") != "trailers" {
			t.Error("gRPC servers want TE: trailers")
		}
		res := reply(strings.NewReader("x"), "Content-Type", "application/grpc")
		res.Trailer = http.Header{"Grpc-Status": {"0"}}
		return res
	})
	if v := get("https://a.test/", "Te", "trailers").Result().Trailer.Get("Grpc-Status"); v != "0" {
		t.Errorf("lost: %q", v)
	}
}

// A playlist can name any address. Its pages must not be kept or shared.
func TestPlaylistCannotExposePages(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		if r.URL.Host == "evil.test" {
			return reply("#EXTM3U\n#EXTINF:9999\nhttps://bank.test/account\n", "Content-Type", "application/x-mpegurl")
		}
		return reply("account of "+r.Header.Get("Cookie"), "Content-Type", "text/html", "X-Frame-Options", "DENY", "Cache-Control", "no-store")
	})
	get("https://evil.test/a.m3u8")
	for _, who := range []string{"alice", "bob"} {
		for _, d := range []string{"document", "empty", "iframe"} {
			w := get("https://bank.test/account", "Cookie", who, doc, d)
			if s := text(w); !strings.HasSuffix(s, "account of "+who) || w.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("%s as %s: %.100s %v", who, d, s, w.Header())
			}
		}
	}
}

func TestPrivateClipsStayPrivate(t *testing.T) {
	video := append([]byte("\x00\x00\x00\x18ftypisom"), make([]byte, 500)...)
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		if r.Header.Get("Cookie") != "alice" {
			res := reply("no", "Content-Type", "text/plain")
			res.StatusCode = 403
			return res
		}
		return reply(video, "Content-Type", "video/mp4")
	})
	if w := get("https://a.test/v.mp4", "Cookie", "alice", doc, "video"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := get("https://a.test/v.mp4", doc, "video"); w.Code != 403 {
		t.Error("shared with a stranger", w.Code)
	}
}

func TestRestingClipsCostNothing(t *testing.T) {
	n := 0
	p, get := testProxy(t, func(r *http.Request) *http.Response { n++; return reply("x", "Content-Type", "video/mp4") })
	p.clips.ffmpeg = "ffmpeg"
	p.clips.late.Store(3)
	p.clips.resume.Store(time.Now().Add(time.Minute).Unix())
	if get("https://a.test/v.mp4", doc, "video"); n != 1 {
		t.Errorf("%d downloads", n)
	}
}

func TestStreamsDontQueueBehindClips(t *testing.T) {
	p, _ := testProxy(t, nil)
	stop := make(chan struct{})
	defer close(stop)
	for i := range 2 * cap(p.clips.loads) {
		p.clips.start("clip|"+strconv.Itoa(i), false, func(*clip) { <-stop })
	}
	select {
	case <-p.clips.start("ts|x", false, func(*clip) {}).done:
	case <-time.After(2 * time.Second):
		t.Error("stalled")
	}
}

func TestPrefetchRespectsVary(t *testing.T) {
	p, get := testProxy(t, func(r *http.Request) *http.Response {
		return reply("for "+r.Header.Get("Cookie"), "Content-Type", "text/plain", "Cache-Control", "max-age=60", "Vary", "Cookie")
	})
	r := httptest.NewRequest("GET", "https://a.test/", nil)
	r.Header.Set("Cookie", "alice")
	p.prefetch.page(r)("https://a.test/me.js", "script")
	if s := text(get("https://a.test/me.js", "Cookie", "bob")); s != "for bob" {
		t.Error(s)
	}
}

func TestSrcsetPicturesKeepTheirSize(t *testing.T) {
	var j bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 1200, 800))
	for i := range im.Pix {
		im.Pix[i] = byte(i * i >> 9)
	}
	jpeg.Encode(&j, im, nil)
	_, get := testProxy(t, func(r *http.Request) *http.Response {
		if r.URL.Path == "/" {
			return reply(`<picture><source srcset="/c.jpg 1200w"></picture><img src=/a.jpg srcset="/a.jpg?w=1,2 1200w, /x.jpg 2400w"><img width=5 srcset="/b.jpg 1200w">`, "Content-Type", "text/html")
		}
		return reply(j.Bytes(), "Content-Type", "image/jpeg")
	})
	text(get("https://a.test/", doc, "document"))
	for u, want := range map[string]int{"/a.jpg?w=1,2": 1200, "/b.jpg": 600} {
		w := get("https://a.test"+u, doc, "image", "Accept", "image/avif,image/webp", "Sec-CH-Width", "600")
		px, err := decodeImage(formatAVIF, w.Body.Bytes(), 0)
		if err != nil || int(px.c.ow) != want {
			t.Errorf("%s: %v, want %d wide", u, err, want)
			continue
		}
		px.free()
	}
	if l := candidates(" a.jpg?x=1,2 1x , b.jpg 2x,c.jpg, d.jpg"); strings.Join(l, " ") != "a.jpg?x=1,2 b.jpg c.jpg d.jpg" {
		t.Error(l)
	}
}

func TestLongAddressesAreQuick(t *testing.T) {
	f := &filterSet{}
	f.add("/prebid*.js$script")
	u, _ := url.Parse("https://a.test/" + strings.Repeat("prebid/", 60000))
	t0 := time.Now()
	f.blocks(u, "b.test", ruleTypes["script"])
	if d := time.Since(t0); d > time.Second {
		t.Error(d)
	}
}

func TestBombs(t *testing.T) {
	// A small WOFF whose tables all point at the same compressed zeros.
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(make([]byte, 16<<20))
	zw.Close()
	be := binary.BigEndian
	const tables = 200
	b := make([]byte, 44+tables*20)
	copy(b, "wOFF")
	be.PutUint16(b[12:], tables)
	for i := range tables {
		e := b[44+i*20:]
		be.PutUint32(e[4:], uint32(len(b)))
		be.PutUint32(e[8:], uint32(z.Len()))
		be.PutUint32(e[12:], 16<<20)
	}
	if woffToSFNT(append(b, z.Bytes()...)) != nil {
		t.Error("WOFF bomb unpacked")
	}

	pal := color.Palette{color.Black, color.White}
	g := &gif.GIF{}
	for range 5 {
		g.Image, g.Delay = append(g.Image, image.NewPaletted(image.Rect(0, 0, 100, 60), pal)), append(g.Delay, 5)
	}
	var w bytes.Buffer
	gif.EncodeAll(&w, g)
	if n := gifFrames(w.Bytes()); n != 5 {
		t.Errorf("%d frames", n)
	}
	// Without control blocks the frames are still counted.
	if n := gifFrames(bytes.ReplaceAll(w.Bytes(), []byte{0x21, 0xf9, 4, 0, 5, 0, 0, 0}, nil)); n != 5 {
		t.Errorf("%d bare frames", n)
	}

	var br bytes.Buffer
	bw := brotli.NewWriter(&br)
	bw.Write(make([]byte, 80<<20))
	bw.Close()
	l := lease{c: make(chan struct{}, 1), ctx: t.Context()}
	if _, err := inflate(br.Bytes(), "br", 4*maxText, &l); err != errTooLarge || !l.held {
		t.Error("inflated", err)
	}
}

func TestPixelCount(t *testing.T) {
	im := image.NewNRGBA(image.Rect(0, 0, 321, 123))
	var j bytes.Buffer
	jpeg.Encode(&j, im, nil)
	p, err := decodeImage(formatJPEG, j.Bytes(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer p.free()
	lossy, _ := p.webp(50, false, 0)
	lossless, _ := p.webp(0, true, 0)
	for n, b := range map[string][]byte{"jpeg": j.Bytes(), "webp": lossy, "lossless webp": lossless} {
		f, _ := sniffImage(b)
		if c := pixelCount(b, f); c != 321*123 {
			t.Errorf("%s: %d", n, c)
		}
	}
}

func TestOwnAddresses(t *testing.T) {
	own(netip.Addr{})
	for a := range ownAddrs.m {
		if !forbidden(a) {
			t.Error("reachable:", a)
		}
	}
	if len(ownAddrs.m) == 0 || forbidden(netip.MustParseAddr("192.0.2.1")) {
		t.Error("addresses", ownAddrs.m)
	}
}

// A "video" can be a manifest that points at files on this machine.
func TestVideoIsNotAManifest(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	home := t.TempDir() + "/home.mp4"
	if out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc=s=320x180:d=1", "-c:v", "libx264", "-movflags", "+frag_keyframe+empty_moov+default_base_moof", home).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	mpd := `<?xml version="1.0"?><MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT1S" profiles="urn:mpeg:dash:profile:isoff-on-demand:2011"><Period><AdaptationSet mimeType="video/mp4"><Representation id="1" bandwidth="1000" width="320" height="180"><BaseURL>file://` + home + `</BaseURL></Representation></AdaptationSet></Period></MPD>`
	p, _ := testProxy(t, nil)
	if p.clips.firstFrame([]byte(mpd)) != nil || p.clips.transcode([]byte(mpd), 480, x264, mp4) != nil {
		t.Error("ffmpeg followed a manifest")
	}
}
