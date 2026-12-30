package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"golang.org/x/net/dns/dnsmessage"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func photo(w, h int) []byte {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	for y := range h {
		for x := range w {
			n := uint8(r.Intn(24))
			m.Set(x, y, color.RGBA{uint8(x*200/w) + n, uint8(y*200/h) + n, uint8((x + y) % 200), 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, &jpeg.Options{Quality: 95})
	return b.Bytes()
}

// phone starts Gossamer and connects to it the way a phone does: WireGuard with
// the generated keys, DNS through the tunnel, and our CA installed.
func phone(t *testing.T, origin http.Handler) (*http.Client, *proxy, *authority) {
	t.Helper()
	dir := t.TempDir()
	up := httptest.NewUnstartedServer(origin)
	up.EnableHTTP2 = true
	up.StartTLS()
	t.Cleanup(up.Close)
	toOrigin := func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", up.Listener.Addr().String())
	}
	// An upstream resolver that knows every name.
	dns, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dns.Close() })
	go func() {
		b := make([]byte, 1500)
		for {
			n, from, err := dns.ReadFrom(b)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(b[:n]) != nil {
				continue
			}
			m.Response, m.Additionals = true, nil
			if q := m.Questions[0]; q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 60}, Body: &dnsmessage.AResource{A: [4]byte{203, 0, 113, 7}}}}
			}
			p, _ := m.Pack()
			dns.WriteTo(p, from)
		}
	}()

	store, err := openConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := openAuthority(dir)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := openKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{DialContext: toOrigin, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, ForceAttemptHTTP2: true, DisableCompression: true}
	ads := &blocklist{}
	set := newDomainSet([]string{"ads.test"})
	ads.set.Store(&set)
	st := openStats(dir)
	p := newProxy(store, ads, newCache(dir+"/cache", 16, 16), st, tr)
	p.local = (&dashboard{cfg: store, stats: st, ca: ca}).tunnel()
	in := newInterceptor(p, ca, toOrigin)
	go in.serve()

	c, _ := net.ListenPacket("udp", "127.0.0.1:0")
	port := c.LocalAddr().(*net.UDPAddr).Port
	c.Close()
	stop, err := (&wgServer{i: in, dns: dns.LocalAddr().String()}).start(fmt.Sprintf(":%d", port), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)

	conf := keys.clientConfig(3, fmt.Sprintf("127.0.0.1:%d", port))
	field := func(k string) string {
		_, v, _ := strings.Cut(conf, k+" = ")
		v, _, _ = strings.Cut(v, "\n")
		return v
	}
	toHex := func(s string) string { b, _ := base64.StdEncoding.DecodeString(s); return hex.EncodeToString(b) }
	dev, tnet, err := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.77.0.4"), netip.MustParseAddr("fd77::4")}, []netip.Addr{netip.MustParseAddr(field("DNS"))}, tunMTU)
	if err != nil {
		t.Fatal(err)
	}
	wg := device.NewDevice(dev, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	if err := wg.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=0.0.0.0/0\nallowed_ip=::/0\n", toHex(field("PrivateKey")), toHex(field("PublicKey")), field("Endpoint"))); err != nil {
		t.Fatal(err)
	}
	if err := wg.Up(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(wg.Close)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	return &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: tnet.DialContext, TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true, DisableCompression: true}}, p, ca
}

func TestPhoneEndToEnd(t *testing.T) {
	jpg := photo(1600, 1200)
	js := strings.Repeat("function  hello ( name ) {\n    return 'hi ' + name ;\n}\n", 200)
	client, p, _ := phone(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Seen", r.Header.Get("Save-Data")+r.Header.Get("Sec-CH-Width"))
			io.WriteString(w, "<html><head></head><body><p>hello</p>")
			w.(http.Flusher).Flush()
			time.Sleep(300 * time.Millisecond) // the first part must not wait for the rest
			io.WriteString(w, "<img src=/a.jpg></body></html>")
		case "/a.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Server", "noise")
			w.Write(jpg)
		case "/s.js", "/sri.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			io.WriteString(z, js)
			z.Close()
		case "/embed.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, `let a='data:image/jpeg;base64,`+base64.StdEncoding.EncodeToString(jpg)+`',b="data:image/png;base64,`+strings.Repeat("AAAA", 500)+`"`)
		case "/pinned":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<script src="/sri.js" integrity="sha256-x"></script>`)
		case "/echo":
			w.Header().Set("Content-Type", "application/octet-stream")
			io.Copy(w, r.Body)
		case "/range":
			w.Header().Set("Content-Type", "application/zip")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(jpg))
		case "/file.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Header().Set("Content-Disposition", "attachment; filename=a.jpg")
			w.Write(jpg)
		case "/ws":
			c, rw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				w.WriteHeader(500)
				return
			}
			defer c.Close()
			io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			io.CopyN(c, rw, 4)
		case "/401":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"login"}`)
		}
	}))
	get := func(path string, h ...string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("GET", "https://site.test"+path, nil)
		req.Header.Set("Accept-Encoding", "gzip, br")
		for i := 0; i < len(h); i += 2 {
			req.Header.Set(h[i], h[i+1])
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(path, err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(path, err)
		}
		if res.Header.Get("Content-Encoding") == "br" {
			b, err = io.ReadAll(brotli.NewReader(bytes.NewReader(b)))
			if err != nil {
				t.Fatal(path, err)
			}
		}
		return res, b
	}

	req, _ := http.NewRequest("GET", "https://site.test/", nil)
	req.Header.Set("Accept-Encoding", "br")
	req.Header.Set("Sec-CH-Width", "400")
	req.Header.Set("Sec-Fetch-Dest", "document")
	t0 := time.Now()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.ProtoMajor != 2 || res.Header.Get("X-Seen") != "on" || !strings.Contains(res.Header.Get("Accept-CH"), "Sec-CH-Width") {
		t.Errorf("proto %d, headers %v", res.ProtoMajor, res.Header)
	}
	br := brotli.NewReader(res.Body)
	head := make([]byte, 20)
	if _, err := io.ReadFull(br, head); err != nil || time.Since(t0) > 280*time.Millisecond {
		t.Errorf("first bytes %q took %v: %v", head, time.Since(t0), err)
	}
	if rest, err := io.ReadAll(br); err != nil || !strings.HasSuffix(string(rest), "</html>") {
		t.Errorf("rest %q %v", rest, err)
	}
	res.Body.Close()

	res, b := get("/a.jpg", "Accept", "image/avif,image/webp,*/*", "Sec-Fetch-Dest", "image", "Sec-CH-Width", "620", "Sec-CH-DPR", "2.625")
	if res.Header.Get("Content-Type") != "image/avif" || len(b) > len(jpg)/10 || res.Header.Get("Server") != "" {
		t.Errorf("%d of %d bytes, %v", len(b), len(jpg), res.Header)
	}
	if px, err := decodeImage(formatAVIF, b, 0); err != nil || px.c.ow != 620 || px.c.oh != 465 {
		t.Errorf("wrong size: %v", err)
	}
	if res, b := get("/a.jpg", "Accept", "*/*", "Sec-Fetch-Dest", "image"); res.Header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(b, jpg) {
		t.Error("a client without WebP must get the original")
	}
	if _, b := get("/s.js", "Sec-Fetch-Dest", "script"); len(b) >= len(js) || !bytes.Contains(b, []byte("function hello(")) {
		t.Errorf("script not minified: %.80s", b)
	}
	if _, b := get("/embed.js", "Sec-Fetch-Dest", "script", "User-Agent", "Chrome/150"); len(b) > len(jpg)/5 || !bytes.HasPrefix(b, []byte("let a='data:image/avif;base64,")) || !bytes.HasSuffix(b, []byte(`AAAA"`)) {
		t.Errorf("embedded picture: %d bytes, %.60s", len(b), b)
	}
	get("/pinned", "Sec-Fetch-Dest", "document")
	if _, b := get("/sri.js", "Sec-Fetch-Dest", "script"); string(b) != js {
		t.Error("a script with an integrity hash was modified")
	}
	if res, _ := get("/s.js", "Sec-Fetch-Dest", "serviceworker", "Service-Worker", "script"); res.StatusCode != 403 {
		t.Error("service worker allowed", res.StatusCode)
	}
	if res, b := get("/range", "Range", "bytes=10-19"); res.StatusCode != 206 || !bytes.Equal(b, jpg[10:20]) {
		t.Error("range", res.StatusCode, len(b))
	}
	if res, b := get("/401", "Sec-Fetch-Dest", "empty"); res.StatusCode != 401 || string(b) != `{"error":"login"}` {
		t.Errorf("API errors must keep their body: %d %q", res.StatusCode, b)
	}
	if _, b := get("/file.jpg", "Accept", "image/avif,image/webp", "Sec-Fetch-Dest", "document"); !bytes.Equal(b, jpg) {
		t.Error("a download was modified")
	}
	h1 := &http.Transport{DialContext: client.Transport.(*http.Transport).DialContext, TLSClientConfig: client.Transport.(*http.Transport).TLSClientConfig.Clone(), TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	h1.TLSClientConfig.NextProtos = nil
	req, _ = http.NewRequest("GET", "https://site.test/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	res, err = h1.RoundTrip(req)
	if err != nil || res.StatusCode != 101 {
		t.Fatal("websocket:", err, res)
	}
	ws := res.Body.(io.ReadWriteCloser)
	io.WriteString(ws, "ping")
	if b, _ := io.ReadAll(io.LimitReader(ws, 4)); string(b) != "ping" {
		t.Errorf("websocket echoed %q", b)
	}
	ws.Close()
	up := bytes.Repeat([]byte("upload"), 200000)
	res, err = client.Post("https://site.test/echo", "application/octet-stream", bytes.NewReader(up))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(res.Body); !bytes.Equal(b, up) {
		t.Error("upload came back different", len(b))
	}
	if _, err := client.Get("https://x.ads.test/"); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Error("ad domain resolved:", err)
	}
	if res, err := client.Get("http://" + localHost + "/gossamer.crt"); err != nil || res.StatusCode != 200 {
		t.Error("certificate page:", err)
	}
	if res, err := client.Get("http://" + localHost + "/wireguard.png"); err != nil || res.StatusCode != 404 {
		t.Error("keys must not be reachable through the tunnel")
	}
	if s := p.stats.snapshot(); s.Blocked != 1 && s.Blocked != 2 || s.Categories["images"].Before < int64(len(jpg)) {
		t.Errorf("%+v", s)
	}
}

func TestPinnedAppsPassThrough(t *testing.T) {
	client, _, _ := phone(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secret app") }))
	if _, err := client.Get("https://normal.test/"); err != nil {
		t.Fatal(err)
	}
	// An app that trusts only the origin's own certificate, as pinning does.
	app := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: client.Transport.(*http.Transport).DialContext, TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if c, _ := x509.ParseCertificate(raw[0]); c.Issuer.CommonName == "Gossamer" {
				return fmt.Errorf("pin mismatch")
			}
			return nil
		}}}}
	if _, err := app.Get("https://bank.test/"); err == nil {
		t.Fatal("the first connection should be refused by the app")
	}
	res, err := app.Get("https://bank.test/")
	if err != nil {
		t.Fatal("the second connection should pass through untouched:", err)
	}
	if b, _ := io.ReadAll(res.Body); string(b) != "secret app" {
		t.Errorf("%q", b)
	}
}
