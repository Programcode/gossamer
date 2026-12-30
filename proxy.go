package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log"
	"math"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxImage = 40 << 20
	maxText  = 16 << 20
)

type proxy struct {
	cfg         *configStore
	ads         *blocklist
	cache       *cache
	stats       *stats
	tr          http.RoundTripper
	prefetch    *prefetcher
	clips       *clips
	upgrade     *httputil.ReverseProxy
	local       http.Handler  // answers on gossamer.internal
	encoders    chan struct{} // image workers
	recompile   chan struct{} // background max-level compression, one at a time
	recompiling sync.Map
	langs       memory[string] // host -> language its pages declare
	sri         memory[bool]   // URLs whose bytes are pinned by an integrity attribute
	sized       memory[bool]   // pictures whose own size decides the layout
	cut         memory[bool]   // pages that broke off, so the browser's copy is no good
	big         chan struct{}  // responses that may take up a lot of memory
}

func newProxy(cfg *configStore, ads *blocklist, c *cache, st *stats, tr http.RoundTripper) *proxy {
	n := cfg.get().Workers
	if n <= 0 {
		n = runtime.NumCPU()
	}
	p := &proxy{cfg: cfg, ads: ads, cache: c, stats: st, tr: tr, encoders: make(chan struct{}, n), recompile: make(chan struct{}, 1), big: make(chan struct{}, 3)}
	p.prefetch = newPrefetcher(p)
	p.clips = newClips(p)
	p.upgrade = &httputil.ReverseProxy{Transport: tr, FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) { r.Out.Host = r.In.Host }}
	return p
}

// memory is a map that forgets everything rather than grow without limit.
type memory[V any] struct {
	mu sync.Mutex
	m  map[string]V
}

// short keeps a page from filling the map with endless addresses.
func short(k string) string {
	if len(k) <= 256 {
		return k
	}
	h := sha256.Sum256([]byte(k))
	return string(h[:])
}

func (m *memory[V]) Store(k string, v V) {
	k = short(k)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.m == nil || len(m.m) >= 20000 {
		m.m = map[string]V{}
	}
	m.m[k] = v
}

func (m *memory[V]) Load(k string) (v V, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok = m.m[short(k)]
	return
}

var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

// Headers no browser feature or page script depends on. They are sent with
// every response, so on small resources they can outweigh the content.
var uselessHeaders = []string{
	"Server", "Via", "Alt-Svc", "Nel", "Report-To", "Reporting-Endpoints", "Server-Timing", "P3p", "Expect-Ct", "X-Powered-By", "X-Served-By",
	"X-Cache", "X-Cache-Hits", "X-Timer", "X-Amz-Cf-Id", "X-Amz-Cf-Pop", "X-Amz-Request-Id", "X-Amz-Id-2", "Cf-Ray", "Cf-Cache-Status",
	"Content-Security-Policy-Report-Only", "Cross-Origin-Opener-Policy-Report-Only", "Cross-Origin-Embedder-Policy-Report-Only",
	"X-Xss-Protection", "X-Ua-Compatible", "Content-Md5", "Digest", "Sourcemap", "X-Sourcemap", "Speculation-Rules",
}

// Safe to drop on images, styles, scripts and fonts, where scripts can't read headers.
var uselessOnAssets = []string{
	"Strict-Transport-Security", "Permissions-Policy", "Feature-Policy", "Referrer-Policy", "Accept-Ch",
	"Accept-Ranges", "Last-Modified-Original", "Link", "Pragma", "Content-Language", "Origin-Trial", "Timing-Allow-Origin", "Accept-Ch-Lifetime", "Critical-Ch",
}

// requestLog prints every response with its size before and after. The log
// holds full URLs, so it is off unless asked for.
var requestLog = os.Getenv("GOSSAMER_LOG") != ""

func hostOnly(h string) string {
	if n, _, err := net.SplitHostPort(h); err == nil {
		return n
	}
	return h
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Host == "" {
		r.URL.Host = r.Host
	}
	if r.URL.Scheme == "" {
		r.URL.Scheme = "http"
		if r.TLS != nil {
			r.URL.Scheme = "https"
		}
	}
	host := hostOnly(r.URL.Host)
	if host == localHost && p.local != nil {
		p.local.ServeHTTP(w, r)
		return
	}
	cfg := p.cfg.get()
	if !cfg.Offline && r.Header.Get("Service-Worker") == "script" && !newDomainSet(cfg.OfflineHosts).has(host) {
		// Registering one usually means downloading the whole site again for
		// offline use. Pages have to cope without, as in private browsing.
		refuse(w, r)
		return
	}
	if captchaFacade(w, r) {
		return
	}
	if cfg.BlockAds && standIn(w, r) {
		p.stats.blocked.Add(1)
		return
	}
	if cfg.BlockAds && p.ads.blocks(r.URL, pageOf(r), destTypes[r.Header.Get("Sec-Fetch-Dest")]) {
		p.stats.blocked.Add(1)
		refuse(w, r)
		return
	}
	if r.Header.Get("Upgrade") != "" {
		p.upgrade.ServeHTTP(w, r)
		return
	}

	if r.URL.Path == posterPath && p.clips.poster(w, r, cfg) {
		return
	}
	if p.clips.segment(w, r, cfg) || p.clips.wants(r, cfg) && p.clips.serve(w, r, cfg) {
		return
	}
	if isManifest(r.URL.Path) && cfg.VideoHeight > 0 {
		r.Header.Del("Range") // playlists are rewritten as a whole
	}

	if cut, _ := p.cut.Load(r.URL.String()); cut {
		p.cut.Store(r.URL.String(), false)
		r.Header.Del("If-None-Match")
		r.Header.Del("If-Modified-Since")
	}

	var res *http.Response
	var err error
	if hit := p.prefetch.take(r); hit != nil {
		res = hit
	} else {
		res, err = p.tr.RoundTrip(p.outgoing(r, cfg))
	}
	if err != nil {
		if r.Context().Err() == nil {
			http.Error(w, "Gossamer could not reach "+host+": "+err.Error(), http.StatusBadGateway)
		}
		return
	}
	defer res.Body.Close()
	p.respond(w, r, res, cfg)
}

// refuse answers a blocked request. It allows cross-origin reads, so a script
// sees a plain 403 where a missing header would throw at it.
func refuse(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h["Date"] = nil
	h.Set("Cache-Control", "max-age=86400")
	code := http.StatusForbidden
	if o := r.Header.Get("Origin"); o != "" {
		h.Set("Access-Control-Allow-Origin", o)
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Set("Vary", "Origin")
		if r.Method == "OPTIONS" {
			code = http.StatusNoContent
			h.Set("Access-Control-Allow-Headers", r.Header.Get("Access-Control-Request-Headers"))
			h.Set("Access-Control-Allow-Methods", r.Header.Get("Access-Control-Request-Method"))
			h.Set("Access-Control-Max-Age", "86400")
		}
	}
	w.WriteHeader(code)
}

func (p *proxy) outgoing(r *http.Request, cfg *Config) *http.Request {
	o := r.Clone(r.Context())
	o.RequestURI = ""
	if r.ContentLength == 0 {
		o.Body = nil
	}
	for _, f := range strings.Split(r.Header.Get("Connection"), ",") {
		if f = strings.TrimSpace(f); f != "" {
			o.Header.Del(f)
		}
	}
	for _, h := range hopHeaders {
		o.Header.Del(h)
	}
	if r.Header.Get("Te") == "trailers" { // gRPC insists
		o.Header.Set("Te", "trailers")
	}
	// We asked for these, the site didn't.
	for _, h := range []string{"Sec-Ch-Width", "Sec-Ch-Viewport-Width", "Sec-Ch-Dpr", "Width", "Viewport-Width", "Dpr"} {
		o.Header.Del(h)
	}
	if cfg.SaveData {
		o.Header.Set("Save-Data", "on")
	}
	if o.Header.Get("User-Agent") == "" {
		o.Header["User-Agent"] = []string{""}
	}
	// AVIF sources are slow to decode and already squeezed, and JPEG XL we can't
	// read at all. Ask for a cleaner original to encode from.
	if r.Header.Get("Sec-Fetch-Dest") == "image" && strings.Contains(o.Header.Get("Accept"), "image/webp") {
		o.Header.Set("Accept", prefetchAccept["image"])
	}
	return o
}

func accepts(r *http.Request, enc string) bool {
	for _, e := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if n, _, _ := strings.Cut(strings.TrimSpace(e), ";"); n == enc {
			return true
		}
	}
	return false
}

func (p *proxy) respond(w http.ResponseWriter, r *http.Request, res *http.Response, cfg *Config) {
	h := w.Header()
	for k, v := range res.Header {
		h[k] = v
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
	for _, k := range uselessHeaders {
		h.Del(k)
	}
	dest := r.Header.Get("Sec-Fetch-Dest")
	ct, params, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	asset := dest == "image" || dest == "style" || dest == "script" || dest == "font"
	if asset {
		for _, k := range uselessOnAssets {
			h.Del(k)
		}
		// The browser may later show its cached copy as a page of its own, where
		// an SVG or HTML file needs these.
		if kindOf(ct) == kindJS || kindOf(ct) == kindCSS || kindOf(ct) == kindFont || strings.HasPrefix(ct, "image/") && ct != "image/svg+xml" {
			h.Del("Content-Security-Policy")
			h.Del("Content-Disposition")
			h.Del("X-Frame-Options")
		}
		for k := range h {
			if strings.HasPrefix(k, "X-") && k != "X-Content-Type-Options" && k != "X-Frame-Options" {
				delete(h, k)
			}
		}
		if h.Get("Etag") != "" {
			h.Del("Last-Modified") // one validator is enough
		}
		stayFresh(h, r.URL.Path)
		if strings.Contains(strings.ToLower(h.Get("Vary")), "origin") {
			h.Set("Vary", "Origin")
		} else {
			h.Del("Vary")
		}
	}
	if r.Method != "OPTIONS" { // only a preflight answer is read for these
		h.Del("Access-Control-Allow-Headers")
		h.Del("Access-Control-Allow-Methods")
		h.Del("Access-Control-Max-Age")
	}
	if h["Date"] == nil {
		h["Date"] = nil // stop net/http from adding one
	}

	// Held until the answer is ready, not until a slow phone has received it.
	slot := lease{c: p.big, ctx: r.Context()}
	defer slot.release()
	rc := &countingWriter{ResponseWriter: w, slot: &slot}
	in := &countingReader{r: res.Body}
	kind := kindNone
	defer func() {
		p.stats.add(categoryOf(ct, kind), in.total(), rc.n)
		if requestLog {
			hb := 0
			for k, vs := range h {
				for _, v := range vs {
					hb += len(k) + len(v) + 4
				}
			}
			log.Printf("REQ %d %s %s in=%d out=%d headers=%d %s", res.StatusCode, dest, ct, in.total(), rc.n, hb, r.URL)
		}
	}()
	// A transfer that broke off must not look finished.
	settle := func() {
		if in.failed() {
			panic(http.ErrAbortHandler)
		}
	}
	pass := func(body io.Reader) {
		w.WriteHeader(res.StatusCode)
		if res.ContentLength < 0 {
			rc.flush() // an event stream may stay silent for long
		}
		copyFlush(rc, body, res.ContentLength < 0)
		settle()
		for k, v := range res.Trailer {
			h[http.TrailerPrefix+k] = v
		}
	}
	// Scripts fetch fragments and mislabelled data too; only pages are rewritten.
	page := dest == "document" || dest == "iframe" || dest == "frame" || dest == "embed" || dest == "object" || dest == "" && strings.HasPrefix(r.Header.Get("Accept"), "text/html") && strings.Contains(r.Header.Get("Accept"), "application/xhtml+xml")

	noBody := r.Method == "HEAD" || res.StatusCode == 204 || res.StatusCode == 304
	switch {
	case noBody:
		if page && res.StatusCode == 304 { // these replace the headers of the stored page
			p.pageHeaders(h, r, cfg)
		}
		w.WriteHeader(res.StatusCode)
		return
	case res.StatusCode >= 300 && res.StatusCode < 400,
		cfg.ClearErrors && res.StatusCode >= 400 && asset: // nobody sees the page that comes with a missing picture
		h.Del("Content-Encoding")
		h.Set("Content-Length", "0")
		w.WriteHeader(res.StatusCode)
		io.Copy(io.Discard, io.LimitReader(in, 1<<20)) // keep the origin connection reusable
		return
	case res.StatusCode != 200 && res.StatusCode < 400, r.Header.Get("Range") != "",
		strings.HasPrefix(strings.ToLower(res.Header.Get("Content-Disposition")), "attachment"): // downloads stay exact
		pass(in)
		return
	}

	if ct == "" || ct == "application/octet-stream" || ct == "binary/octet-stream" {
		switch dest {
		case "image":
			ct = "image/unknown"
		case "font":
			ct = "font/unknown"
		}
	}
	kind = kindOf(ct)
	if dest == "font" {
		kind = kindFont // whatever the server calls it
	} else if kind == kindFont || kind == kindHTML && !page {
		kind = kindOther
	}
	if cfg.VideoHeight > 0 && (strings.HasSuffix(ct, "mpegurl") || ct == "application/dash+xml" || isManifest(r.URL.Path)) {
		b, rest, ok := readBody(in, res, maxText, &slot)
		if !ok {
			pass(rest)
			return
		}
		p.clips.observe(r.URL, b)
		p.sendText(w, rc, r, res, h, kindOther, nil, limitManifest(b, cfg.VideoHeight))
		return
	}

	if strings.HasPrefix(ct, "image/") && kind == kindNone {
		if res.ContentLength > maxImage {
			pass(in)
			return
		}
		raw, rest, ok := readBody(in, res, maxImage, &slot)
		if !ok {
			pass(rest)
			return
		}
		p.sendImage(w, rc, r, res, h, raw, cfg)
		return
	}

	if kind == kindNone || res.ContentLength > maxText {
		pass(in)
		return
	}
	br := accepts(r, "br")
	if cs := strings.ToLower(params["charset"]); strings.HasPrefix(cs, "utf-16") || strings.HasPrefix(cs, "utf-32") {
		kind = kindOther
	}
	enc := res.Header.Get("Content-Encoding")
	if kind == kindFont && sharpScreen(r) {
		if b, rest, ok := readBody(in, res, maxText, &slot); !ok {
			pass(rest)
		} else {
			p.sendFont(w, rc, r, res, h, b)
		}
		return
	}
	streaming := kind == kindHTML || (res.ContentLength < 0 && !asset)
	if streaming {
		p.streamText(w, rc, r, res, h, in, enc, kind, br, cfg)
		if !page {
			settle()
		} else if in.failed() { // browsers show as much of a page as arrived, but they keep it too
			p.cut.Store(r.URL.String(), true)
		}
		return
	}
	wire, rest, ok := readBody(in, &http.Response{}, maxText, nil)
	if !ok && len(wire) > 0 && enc != "" && enc != "identity" && in.failed() {
		// Some servers state the length before compression. Complete is complete.
		if _, err := inflate(wire, enc, 4*maxText, &slot); err == nil {
			in.forgive()
			ok = true
		}
	}
	if !ok {
		pass(rest)
		return
	}
	if plain, err := inflate(wire, enc, 4*maxText, &slot); err == nil {
		if kind == kindJS && cfg.BlockAds && isTagManager(plain) {
			p.stats.blocked.Add(1)
			h.Del("Content-Encoding")
			send(w, rc, res, h, tagScript(r.URL))
			return
		}
		_, pinned := p.sri.Load(r.URL.String())
		// A cross-origin CORS script may be pinned by code we never saw.
		if r.Header.Get("Sec-Fetch-Mode") == "cors" && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			pinned = true
		}
		if pinned && kind != kindFont {
			kind = kindOther
		}
		p.sendText(w, rc, r, res, h, kind, wire, plain)
		return
	}
	pass(bytes.NewReader(wire))
}

var maybeVersion = regexp.MustCompile(`[-._/]([0-9a-fA-F]{8,})(?:[-._/]|$)|[-._]([0-9A-Za-z_-]{8})\.(?:js|css|woff2)$`)

// Addresses of pictures contain IDs too, and an avatar keeps its ID when it changes.
var immutable = regexp.MustCompile(`\.(?:js|css|woff2)$`)

// versioned reports a hash in the name. A hash has digits and letters, where a
// word or a date has only one of them.
func versioned(path string) bool {
	for _, m := range maybeVersion.FindAllStringSubmatch(path, -1) {
		if s := m[1] + m[2]; strings.ContainsAny(s, "0123456789") && strings.ContainsFunc(s, unicode.IsLetter) {
			return true
		}
	}
	return false
}

// stayFresh keeps a phone from asking again for pictures, fonts, styles and
// scripts it already has. CDNs hand files out near the end of their lifetime,
// so many expire within seconds of arriving.
func stayFresh(h http.Header, path string) {
	cc := strings.ToLower(h.Get("Cache-Control"))
	if strings.Contains(cc, "no-store") || strings.Contains(cc, "no-cache") || strings.Contains(cc, "max-age=0") || strings.Contains(cc, "must-revalidate") ||
		cc == "" && h.Get("Expires") == "" {
		return
	}
	left := 0
	if _, v, ok := strings.Cut(cc, "max-age="); ok {
		v, _, _ = strings.Cut(v, ",")
		left, _ = strconv.Atoi(strings.TrimSpace(v))
	} else if t, err := http.ParseTime(h.Get("Expires")); err == nil {
		left = int(time.Until(t).Seconds())
	}
	age, _ := strconv.Atoi(h.Get("Age"))
	left = max(left-age, min(left, 3600))               // the CDN's age counts against us for an hour at most
	if immutable.MatchString(path) && versioned(path) { // a new version would have a new name
		left = max(left, 7*24*3600)
	}
	h.Del("Age")
	h.Del("Expires")
	h.Set("Cache-Control", "max-age="+strconv.Itoa(left))
}

func isManifest(path string) bool {
	return strings.HasSuffix(path, ".m3u8") || strings.HasSuffix(path, ".mpd")
}

// lease is one request's place among the few that may hold a large body.
type lease struct {
	c    chan struct{}
	ctx  context.Context
	held bool
}

func (l *lease) acquire() error {
	if !l.held {
		select {
		case l.c <- struct{}{}:
			l.held = true
		case <-l.ctx.Done():
			return l.ctx.Err()
		}
	}
	return nil
}

func (l *lease) release() {
	if l.held {
		<-l.c
		l.held = false
	}
}

var errTooLarge = errors.New("too large")

// inflate undoes a Content-Encoding. A few bytes can unpack to a great many, so
// only a few requests at a time go beyond two megabytes.
func inflate(wire []byte, enc string, limit int64, slot *lease) ([]byte, error) {
	d, err := decoded(bytes.NewReader(wire), enc)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	n, err := io.Copy(&b, io.LimitReader(d, 2<<20))
	if err == nil && n == 2<<20 {
		if err = slot.acquire(); err == nil {
			_, err = io.Copy(&b, io.LimitReader(d, limit-n+1))
		}
	}
	if int64(b.Len()) > limit {
		err = errTooLarge
	}
	return b.Bytes(), err
}

// readBody reads and decodes a whole body. When it is too large, rest replays it.
func readBody(in io.Reader, res *http.Response, limit int64, slot *lease) (b []byte, rest io.Reader, ok bool) {
	b, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil || int64(len(b)) > limit {
		return b, io.MultiReader(bytes.NewReader(b), in), false
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" {
		out, err := inflate(b, enc, 4*maxText, slot)
		if err != nil {
			return nil, bytes.NewReader(b), false
		}
		return out, nil, true
	}
	return b, nil, true
}

func send(w http.ResponseWriter, rc io.Writer, res *http.Response, h http.Header, body []byte) {
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(res.StatusCode)
	rc.Write(body)
}

// targetWidth decides how many pixels this client can actually see.
func targetWidth(r *http.Request, cfg *Config) (w int, exact bool) {
	num := func(k string) float64 { f, _ := strconv.ParseFloat(strings.TrimSpace(r.Header.Get(k)), 64); return f }
	dpr := num("Sec-CH-DPR")
	if cw := num("Sec-CH-Width"); cw > 0 {
		if dpr > cfg.MaxDPR {
			cw = cw * cfg.MaxDPR / dpr
		}
		return int(math.Ceil(cw)), true // to the pixel, so the browser won't blur it again
	}
	ua := r.Header.Get("User-Agent")
	mobile := r.Header.Get("Sec-CH-UA-Mobile") == "?1" || strings.Contains(ua, "Mobile") || strings.Contains(ua, "Android")
	vw := num("Sec-CH-Viewport-Width")
	if mobile && (vw == 0 || vw > 480) {
		vw = 430 // before the viewport meta tag is parsed Chrome reports 980
	}
	if vw == 0 {
		vw = 1440
	}
	if dpr == 0 {
		dpr = 1
		if mobile {
			dpr = 3
		}
	}
	return int(vw*min(dpr, cfg.MaxDPR)+31) / 32 * 32, false
}

func (p *proxy) sendImage(w http.ResponseWriter, rc io.Writer, r *http.Request, res *http.Response, h http.Header, raw []byte, cfg *Config) {
	h.Del("Content-Encoding")
	if len(raw) < 400 {
		send(w, rc, res, h, raw)
		return
	}
	j := imageJob{avif: strings.Contains(r.Header.Get("Accept"), "image/avif"), quality: cfg.ImageQuality}
	j.maxW, j.exact = targetWidth(r, cfg)
	if d := r.Header.Get("Sec-Fetch-Dest"); d == "document" { // opened on its own: people zoom
		j.maxW = 0
	} else if !strings.Contains(r.Header.Get("Accept"), "image/webp") {
		send(w, rc, res, h, raw)
		return
	}
	if _, ok := p.sized.Load(r.URL.String()); ok {
		j.maxW = 0
	}
	if out := p.image(raw, j); len(out.body) > 0 {
		h.Set("Content-Type", out.typ)
		raw = out.body
	}
	if r.Header.Get("Sec-CH-Width") != "" {
		h.Add("Vary", "Sec-CH-Width")
	}
	send(w, rc, res, h, raw)
}

// sharpScreen reports a phone or tablet, where font hinting has no effect.
func sharpScreen(r *http.Request) bool {
	ua := r.UserAgent()
	return r.Header.Get("Sec-CH-UA-Mobile") == "?1" || strings.Contains(ua, "Mobile") || strings.Contains(ua, "Android") || strings.Contains(ua, "iPad")
}

func (p *proxy) sendFont(w http.ResponseWriter, rc io.Writer, r *http.Request, res *http.Response, h http.Header, raw []byte) {
	// Other alphabets go only when both the page and its reader use Latin ones.
	latin := false
	if u, err := url.Parse(mergeFirst(r.Header.Get("Origin"), r.Header.Get("Referer"))); err == nil {
		lang, _ := p.langs.Load(u.Host)
		latin = latinScript(lang) && latinScript(r.Header.Get("Accept-Language"))
	}
	flag := 0
	if latin {
		flag = 1
	}
	out := p.cache.do(keyOf(raw, pipelineVersion, flag, -3), func() result {
		p.encoders <- struct{}{}
		defer func() { <-p.encoders }()
		if b := slimFont(raw, latin); b != nil && len(b) < len(raw) {
			return result{body: b, typ: "font/woff2"}
		}
		return result{}
	})
	if len(out.body) == 0 {
		p.sendText(w, rc, r, res, h, kindFont, nil, raw)
		return
	}
	h.Del("Content-Encoding")
	h.Set("Content-Type", out.typ)
	send(w, rc, res, h, out.body)
}

func mergeFirst(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (p *proxy) image(raw []byte, j imageJob) result {
	flags := 0
	if j.avif {
		flags |= 1
	}
	if j.exact {
		flags |= 2
	}
	return p.cache.do(keyOf(raw, pipelineVersion, j.maxW, j.quality, flags), func() result {
		if bigImage(raw) {
			select {
			case bigPicture <- struct{}{}:
				defer func() { <-bigPicture }()
			case <-time.After(5 * time.Second):
				return result{enc: busy} // the original will do
			}
		}
		p.encoders <- struct{}{}
		defer func() { <-p.encoders }()
		b, t := optimizeImage(raw, j)
		return result{body: b, typ: t}
	})
}

// pipelineVersion invalidates cached results when encoders change.
const pipelineVersion = 7

func (p *proxy) sendText(w http.ResponseWriter, rc io.Writer, r *http.Request, res *http.Response, h http.Header, kind textKind, wire, plain []byte) {
	if !accepts(r, "br") || len(plain) < 64 {
		if wire == nil { // modified, so the origin's encoding no longer applies
			h.Del("Content-Encoding")
			wire = plain
		}
		send(w, rc, res, h, wire)
		return
	}
	out := p.text(kind, plain, knowsAVIF(r))
	if wire != nil && len(out.body) >= len(wire) && (h.Get("Content-Encoding") == "" || accepts(r, h.Get("Content-Encoding"))) {
		send(w, rc, res, h, wire)
		return
	}
	h.Set("Content-Encoding", "br")
	send(w, rc, res, h, out.body)
}

func (p *proxy) text(kind textKind, plain []byte, avif bool) result {
	flag := 0
	if avif {
		flag = 1
	}
	k := keyOf(plain, pipelineVersion, int(kind), p.cfg.get().ImageQuality, flag, -1)
	prepare := func() []byte {
		if kind == kindFont {
			if s := woffToSFNT(plain); s != nil {
				return s
			}
			return plain
		}
		if kind == kindOther {
			return plain
		}
		return minifyText(kind, p.shrinkEmbedded(plain, avif))
	}
	first := false
	r := p.cache.do(k, func() result {
		first = true
		b := prepare()
		q := quickQuality(len(b))
		if p.cfg.get().MaxCompression {
			q = 11
		}
		enc := "br"
		if q < 10 {
			enc = "br*" // provisional
		}
		return result{body: brotliBytes(b, q, kind != kindFont), enc: enc}
	})
	if r.enc == "br*" && !first {
		if _, busy := p.recompiling.LoadOrStore(k, true); !busy {
			select {
			case p.recompile <- struct{}{}:
				go func() {
					defer func() { <-p.recompile; p.recompiling.Delete(k) }()
					p.cache.put(k, result{body: brotliBytes(prepare(), 11, kind != kindFont), enc: "br"})
				}()
			default: // some other time
				p.recompiling.Delete(k)
			}
		}
	}
	return r
}

// streamText compresses on the fly. Whenever the origin pauses, everything
// received so far is flushed, so nothing waits for the end of the page.
func (p *proxy) streamText(w http.ResponseWriter, rc *countingWriter, r *http.Request, res *http.Response, h http.Header, in io.Reader, enc string, kind textKind, br bool, cfg *Config) {
	var src io.Reader
	var err error
	if br { // only now: a decoder starts reading at once
		src, err = decoded(in, enc)
	}
	if err != nil || !br {
		w.WriteHeader(res.StatusCode)
		copyFlush(rc, in, true)
		return
	}
	h.Del("Content-Length")
	h.Set("Content-Encoding", "br")
	var inject []byte
	tap := false
	if kind == kindHTML {
		if tap = p.pageHeaders(h, r, cfg); tap {
			inject = tapToPlay
		}
		h.Del("Link") // preload scanner finds the same things without the header cost
	}
	w.WriteHeader(res.StatusCode)
	if kind != kindHTML {
		rc.flush()
	}
	// Level 10 is 8% smaller and takes about 0.3 s per MB, which streaming hides
	// on an ordinary page but not on a 7 MB one.
	q := 9
	if n := res.ContentLength; n > 0 && n < 80<<10 {
		q = 10
	}
	if cfg.MaxCompression {
		q = 11
	}
	bw := newBrotli(rc, q, 24, true, 0)
	defer bw.Close()
	flush := func() {
		if bw.Flush() == nil {
			rc.flush()
		}
	}
	pr := newPausingReader(r.Context(), src, flush)
	if kind != kindHTML {
		io.Copy(bw, pr)
		return
	}
	csp := strings.Join(append(res.Header["Content-Security-Policy"], res.Header["Content-Security-Policy-Report-Only"]...), " ")
	hr := &htmlRewriter{
		base: r.URL, lazy: cfg.LazyLoad, inject: inject, tap: tap, styles: inlineStyles(res.Header["Content-Security-Policy"]),
		utf8:    strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "utf-8"),
		onSized: func(u string) { p.sized.Store(u, true) },
		inline:  !strings.Contains(csp, "'sha256-") && !strings.Contains(csp, "'sha384-") && !strings.Contains(csp, "'sha512-"),
		onSRI:   func(u string) { p.sri.Store(u, true) },
		onLang:  func(l string) { p.langs.Store(r.URL.Host, strings.Clone(l[:min(len(l), 32)])) },
		onLink:  func(string, string) {},
		onData:  func(s string) string { return string(p.shrinkEmbedded([]byte(s), knowsAVIF(r))) },
		onHead:  flush, // the browser can start on styles and scripts now
	}
	if cfg.Prefetch {
		hr.onLink = p.prefetch.page(r)
	}
	hr.run(pr, bw)
}

// pageHeaders prepares a page's headers, and reports whether tap to play works on it.
func (p *proxy) pageHeaders(h http.Header, r *http.Request, cfg *Config) bool {
	// Ask Chrome to say how large each image is laid out, for third parties too.
	h.Set("Accept-CH", mergeList(h.Get("Accept-CH"), "Sec-CH-Width, Sec-CH-Viewport-Width, Sec-CH-DPR"))
	h["Permissions-Policy"] = append(slices.Clone(h["Permissions-Policy"]), "ch-width=*, ch-viewport-width=*, ch-dpr=*")
	return cfg.TapToPlay && !newDomainSet(cfg.AutoplayHosts).has(hostOnly(r.URL.Host)) && allowScript(h, tapToPlayHash)
}

func mergeList(a, b string) string {
	if a == "" {
		return b
	}
	return a + ", " + b
}

// pausingReader calls idle once when the source has nothing ready.
type pausingReader struct {
	ch    chan []byte
	cur   []byte
	err   error
	idle  func()
	dirty bool
	timer *time.Timer
}

func newPausingReader(ctx context.Context, r io.Reader, idle func()) *pausingReader {
	p := &pausingReader{ch: make(chan []byte, 16), idle: idle, timer: time.NewTimer(time.Hour)}
	go func() {
		defer close(p.ch)
		for {
			b := make([]byte, 32<<10)
			n, err := r.Read(b)
			if n > 0 {
				select {
				case p.ch <- b[:n]:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *pausingReader) Read(b []byte) (int, error) {
	if len(p.cur) == 0 {
		var ok bool
		p.timer.Reset(15 * time.Millisecond)
		select {
		case p.cur, ok = <-p.ch:
		case <-p.timer.C:
			if p.dirty {
				p.idle()
				p.dirty = false
			}
			p.cur, ok = <-p.ch
		}
		if !ok {
			return 0, io.EOF
		}
	}
	n := copy(b, p.cur)
	p.cur = p.cur[n:]
	p.dirty = true
	return n, nil
}

func copyFlush(w *countingWriter, r io.Reader, flush bool) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil {
				return
			}
			if flush {
				w.flush()
			}
		}
		if err != nil {
			return
		}
	}
}

type countingReader struct {
	r   io.Reader
	mu  sync.Mutex // a reader in the background may outlive the response
	n   int64
	err error // the connection failed before the end
}

func (c *countingReader) total() int64 { c.mu.Lock(); defer c.mu.Unlock(); return c.n }
func (c *countingReader) forgive()     { c.mu.Lock(); defer c.mu.Unlock(); c.err = nil }
func (c *countingReader) failed() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.err != nil }

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n += int64(n)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}

type countingWriter struct {
	http.ResponseWriter
	n    int64
	slot *lease
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if c.slot != nil {
		c.slot.release()
	}
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

func (c *countingWriter) flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// prefetcher downloads what a page is about to ask for, with the same headers
// the browser would send, so the origin round trip is already over.
type prefetcher struct {
	p  *proxy
	mu sync.Mutex
	m  map[string]*fetched
}

type fetched struct {
	done chan struct{}
	at   time.Time
	res  *http.Response
	body []byte

	cookie string
}

func public(cc string) bool {
	cc = strings.ToLower(cc)
	return (strings.Contains(cc, "max-age=") || strings.Contains(cc, "public")) && !strings.Contains(cc, "max-age=0") &&
		!strings.Contains(cc, "private") && !strings.Contains(cc, "no-store") && !strings.Contains(cc, "no-cache")
}

func newPrefetcher(p *proxy) *prefetcher { return &prefetcher{p: p, m: map[string]*fetched{}} }

const (
	prefetchPerPage = 40
	prefetchTTL     = 30 * time.Second
	prefetchMax     = 4 << 20
)

var prefetchAccept = map[string]string{
	"image": "image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8", "style": "text/css,*/*;q=0.1", "script": "*/*", "font": "*/*",
}

func (f *prefetcher) page(r *http.Request) func(string, string) {
	n := 0
	slots := make(chan struct{}, 8)
	site := siteOf(hostOnly(r.URL.Host))
	return func(u, dest string) {
		target, err := url.Parse(u)
		if err != nil || n >= prefetchPerPage || f.p.cfg.get().BlockAds && (f.p.ads.blocks(target, hostOnly(r.URL.Host), destTypes[dest]) || tagManagerURL(target)) {
			return
		}
		n++
		f.mu.Lock()
		for k, v := range f.m { // expire what the page never asked for
			if time.Since(v.at) > prefetchTTL {
				delete(f.m, k)
			}
		}
		if f.m[u] != nil {
			f.mu.Unlock()
			return
		}
		e := &fetched{done: make(chan struct{}), at: time.Now()}
		f.m[u] = e
		f.mu.Unlock()

		// Detached from the page request: the browser asks for this after the page is done.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
		for _, k := range []string{"User-Agent", "Accept-Language", "Accept-Encoding", "Sec-Ch-Ua", "Sec-Ch-Ua-Mobile", "Sec-Ch-Ua-Platform"} {
			if v := r.Header.Get(k); v != "" {
				req.Header.Set(k, v)
			}
		}
		req.Header.Set("Accept", prefetchAccept[dest])
		req.Header.Set("Sec-Fetch-Dest", dest)
		req.Header.Set("Sec-Fetch-Mode", "no-cors")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Referer", r.URL.Scheme+"://"+r.URL.Host+"/")
		if target.Host == r.URL.Host {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			if c := r.Header.Get("Cookie"); c != "" {
				req.Header.Set("Cookie", c)
				e.cookie = c
			}
		} else if siteOf(target.Hostname()) == site {
			req.Header.Set("Sec-Fetch-Site", "same-site")
		}
		if f.p.cfg.get().SaveData {
			req.Header.Set("Save-Data", "on")
		}
		go func() {
			defer cancel()
			defer close(e.done)
			slots <- struct{}{}
			defer func() { <-slots }()
			res, err := f.p.tr.RoundTrip(req)
			if err != nil {
				return
			}
			defer res.Body.Close()
			if res.StatusCode != 200 || res.Header.Get("Set-Cookie") != "" || res.ContentLength > prefetchMax {
				return
			}
			b, err := io.ReadAll(io.LimitReader(res.Body, prefetchMax+1))
			if err == nil && len(b) <= prefetchMax {
				e.res, e.body = res, b
			}
		}()
	}
}

// siteOf approximates the registrable domain.
func siteOf(h string) string {
	p := strings.Split(h, ".")
	return strings.Join(p[max(0, len(p)-2):], ".")
}

// take hands over a prefetched response exactly once.
func (f *prefetcher) take(r *http.Request) *http.Response {
	if r.Method != "GET" || r.Header.Get("Range") != "" || r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" ||
		r.Header.Get("Cache-Control") == "no-cache" || r.Header.Get("Authorization") != "" {
		return nil
	}
	u := r.URL.String()
	f.mu.Lock()
	e := f.m[u]
	delete(f.m, u)
	f.mu.Unlock()
	if e == nil || time.Since(e.at) > prefetchTTL {
		return nil
	}
	select {
	case <-e.done:
	case <-r.Context().Done():
		return nil
	}
	if e.res == nil {
		return nil
	}
	// A CORS request needs headers the prefetch didn't ask for.
	if r.Header.Get("Origin") != "" && e.res.Header.Get("Access-Control-Allow-Origin") != "*" {
		return nil
	}
	// Fetched without this request's cookies: fine for public files only.
	vary := strings.ToLower(strings.Join(e.res.Header["Vary"], ","))
	if r.Header.Get("Cookie") != e.cookie && (!public(e.res.Header.Get("Cache-Control")) || strings.Contains(vary, "cookie") || strings.Contains(vary, "*")) {
		return nil
	}
	f.p.stats.prefetched.Add(1)
	e.res.Body = io.NopCloser(bytes.NewReader(e.body))
	return e.res
}
