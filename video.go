package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxClip      = 30 << 20
	maxClipSecs  = 45
	clipTTL      = 10 * time.Minute
	clipPatience = 20 * time.Second // after this the client gets the original
	clipTimeout  = 40 * time.Second
	clipPath     = "/.gossamer-clip/"
)

// clips re-encodes short videos that play inside a page: the silent loops on
// news front pages, not films. Needs ffmpeg; without it video passes untouched.
type clips struct {
	p      *proxy
	ffmpeg string
	mu     sync.Mutex
	m      map[string]*clip
	segs   map[string]segment
	plain  memory[time.Time] // clips sent as they are, so later ranges must match
	loads  chan struct{}     // clips in memory
	pieces chan struct{}     // the same for streams, which can't wait
	slots  chan struct{}
	late   atomic.Int32 // deadlines missed in a row
	resume atomic.Int64
}

type clip struct {
	done    chan struct{}
	at      time.Time
	header  http.Header
	body    []byte
	typ     string
	init    []byte // fMP4 segments only
	before  int64
	ok      bool
	counted sync.Once
	expiry  *time.Timer
}

// Finished clips stay in memory for a while, up to this much.
const maxClips = 128 << 20

// who keeps one visitor's private video from reaching another.
func who(r *http.Request) string {
	k := sha256.New()
	for _, h := range []string{"Cookie", "Authorization", "Origin"} {
		io.WriteString(k, r.Header.Get(h)+"\x00")
	}
	return string(k.Sum(nil)[:12])
}

// isVideo looks at the bytes. Playlists can name any address, so what comes
// back may be somebody's account page.
func isVideo(b []byte) bool {
	if len(b) < 16 {
		return false
	}
	switch string(b[4:8]) {
	case "ftyp", "styp", "sidx", "moof", "moov", "mdat", "free", "wide", "skip":
		return true
	}
	return b[0] == 0x47 && (len(b) < 189 || b[188] == 0x47) || bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3})
}

func newClips(p *proxy) *clips {
	f, _ := exec.LookPath("ffmpeg")
	return &clips{p: p, ffmpeg: f, m: map[string]*clip{}, segs: map[string]segment{}, slots: make(chan struct{}, 2), loads: make(chan struct{}, 6), pieces: make(chan struct{}, 8)}
}

// start returns the clip for key, running load once however many ask. On a
// machine that can't keep up it returns nil, unless the clip is needed.
func (c *clips) start(key string, needed bool, load func(*clip)) *clip {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.m[key]
	if e == nil {
		if c.resting() && !needed {
			return nil
		}
		e = &clip{done: make(chan struct{}), at: time.Now()}
		c.m[key] = e
		e.expiry = time.AfterFunc(clipTTL, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			delete(c.m, key) // tidy stops the timer, so this is still the same clip
		})
		go func() {
			line := c.loads
			if strings.HasPrefix(key, "ts|") || strings.HasPrefix(key, "m4s|") {
				line = c.pieces
			}
			line <- struct{}{}
			load(e)
			<-line
			close(e.done)
			c.tidy()
		}()
	}
	return e
}

func (c *clips) resting() bool { return c.late.Load() >= 3 && time.Now().Unix() < c.resume.Load() }

// tidy forgets the oldest finished clips once they take too much memory.
func (c *clips) tidy() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		total, oldest := 0, ""
		for k, e := range c.m {
			select {
			case <-e.done:
				total += len(e.body) + len(e.init)
				if oldest == "" || e.at.Before(c.m[oldest].at) {
					oldest = k
				}
			default:
			}
		}
		if total <= maxClips {
			return
		}
		c.m[oldest].expiry.Stop()
		delete(c.m, oldest)
	}
}

// wait returns false when the original should go out instead. A machine that
// keeps missing the deadline stops trying for a while: waiting and then sending
// the full file anyway is the worst of both.
func (c *clips) wait(ctx context.Context, e *clip) bool {
	if e == nil {
		return false
	}
	select {
	case <-e.done:
		c.late.Store(0)
		return e.ok
	case <-ctx.Done():
	case <-time.After(clipPatience):
		if c.late.Add(1) >= 3 {
			c.resume.Store(time.Now().Add(10 * time.Minute).Unix())
		}
	}
	return false
}

func (c *clips) wants(r *http.Request, cfg *Config) bool {
	if c.ffmpeg == "" || cfg.VideoHeight == 0 || r.Method != "GET" || r.Header.Get("Sec-Fetch-Dest") != "video" {
		return false
	}
	switch strings.ToLower(path.Ext(r.URL.Path)) {
	case ".mp4", ".m4v", ".mov", ".webm":
		return true
	}
	return false
}

// serve answers a <video src>. False means: proxy it as it is.
func (c *clips) serve(w http.ResponseWriter, r *http.Request, cfg *Config) bool {
	av1 := strings.Contains(r.UserAgent(), "Chrome/") || strings.Contains(r.UserAgent(), "Firefox/")
	id := who(r) + r.URL.String()
	if at, ok := c.plain.Load(id); ok && time.Since(at) < clipTTL {
		return false
	}
	o := r.Clone(r.Context()) // the request may be over before the clip is
	e := c.start("clip|"+who(r)+r.URL.String()+"|"+strconv.Itoa(cfg.VideoHeight)+strconv.FormatBool(av1), false, func(e *clip) {
		b, h := c.fetch(o, o.URL.String(), cfg)
		if !isVideo(b) || bytes.Contains(b[:min(len(b), 64<<10)], []byte{0x53, 0xc0, 0x81, 1}) { // WebM with transparency
			return
		}
		enc := x264
		if av1 {
			enc = svtav1
		}
		out := c.convert(b, cfg.VideoHeight, enc, mp4)
		e.header, e.before, e.body, e.typ, e.ok = h, int64(len(b)), b, h.Get("Content-Type"), true
		if len(out.body) > 0 {
			e.body, e.typ = out.body, "video/mp4"
		}
	})
	if !c.wait(r.Context(), e) {
		if r.Context().Err() != nil {
			return true
		}
		c.plain.Store(id, time.Now())
		return false
	}
	c.send(w, r, e)
	return true
}

func (c *clips) send(w http.ResponseWriter, r *http.Request, e *clip) {
	h := w.Header()
	for _, k := range []string{"Cache-Control", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Cross-Origin-Resource-Policy", "Expires", "Age"} {
		if v := e.header[k]; v != nil {
			h[k] = v
		}
	}
	h.Set("Content-Type", e.typ)
	// Browsers only cache ranges of a file they can identify.
	k := sha256.Sum256(e.body)
	h.Set("ETag", `"`+hex.EncodeToString(k[:8])+`"`)
	if h.Get("Cache-Control") == "" && h.Get("Expires") == "" {
		h.Set("Cache-Control", "max-age=3600")
	}
	h["Date"] = nil
	rc := &countingWriter{ResponseWriter: w}
	http.ServeContent(rc, r, "", time.Time{}, bytes.NewReader(e.body))
	before := int64(0)
	e.counted.Do(func() { before = e.before })
	c.p.stats.add("media", before, rc.n)
	if requestLog {
		log.Printf("REQ 200 video clip/%s in=%d out=%d headers=0 %s", e.typ, before, rc.n, r.URL)
	}
}

func (c *clips) fetch(r *http.Request, u string, cfg *Config) ([]byte, http.Header) {
	o := c.p.outgoing(r, cfg)
	target, err := url.Parse(u)
	if err != nil {
		return nil, nil
	}
	o.URL, o.Host = target, target.Host
	o.Header.Del("Range")
	o.Header.Del("If-Range")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancel()
	res, err := c.p.tr.RoundTrip(o.WithContext(ctx))
	if err != nil {
		return nil, nil
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength > maxClip || res.Header.Get("Content-Encoding") != "" {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxClip+1))
	if err != nil || len(b) > maxClip {
		return nil, nil
	}
	return b, res.Header
}

// segment is one piece of an HLS stream, known from its playlist.
type segment struct {
	init, first string // fMP4 only: the header, and the segment that decides for all
	isInit      bool
	secs        float64
}

var (
	extinf = regexp.MustCompile(`#EXTINF:([\d.]+)`)
	mapURI = regexp.MustCompile(`#EXT-X-MAP:URI="([^"]+)"`)
)

// observe remembers the segments of a playlist on its way to the player. The
// playlist itself stays as it is; pieces shrink when, and only if, they are watched.
func (c *clips) observe(base *url.URL, playlist []byte) {
	s := string(playlist)
	if c.ffmpeg == "" || len(base.Path)+len(base.RawQuery) > 2048 || !strings.Contains(s, "#EXTINF") || strings.Contains(s, "#EXT-X-KEY") || strings.Contains(s, "BYTERANGE") {
		return
	}
	abs := func(p string) string {
		if u, err := base.Parse(p); err == nil {
			return u.String()
		}
		return ""
	}
	maps := mapURI.FindAllStringSubmatch(s, -1)
	if len(maps) > 1 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.segs) > 20000 {
		clear(c.segs)
	}
	left := 5000 // about eight hours
	var seg segment
	if len(maps) == 1 {
		seg.init = abs(maps[0][1])
	}
	for l := range strings.Lines(s) {
		l = strings.TrimSpace(l)
		if m := extinf.FindStringSubmatch(l); m != nil {
			seg.secs, _ = strconv.ParseFloat(m[1], 64)
		} else if l != "" && l[0] != '#' && seg.secs > 0 && len(l) < 2048 && len(seg.init) < 4096 {
			if left--; left < 0 {
				return
			}
			u := abs(l)
			if seg.init != "" && seg.first == "" {
				seg.first = u
				c.segs[seg.init] = segment{init: seg.init, first: u, isInit: true, secs: seg.secs}
			}
			c.segs[u] = seg
		}
	}
}

// Below this a segment is already small and re-encoding would only hurt it.
func heavy(size int, secs float64) bool { return float64(size)*8/secs > 700e3 }

// segment answers for a piece of an HLS stream. False means: proxy it as it is.
func (c *clips) segment(w http.ResponseWriter, r *http.Request, cfg *Config) bool {
	if cfg.VideoHeight == 0 || r.Method != "GET" {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "empty", "video", "audio":
	default:
		return false // players don't open segments as pages or scripts
	}
	u := r.URL.String()
	c.mu.Lock()
	s, known := c.segs[u]
	c.mu.Unlock()
	if !known {
		return false
	}
	h := strconv.Itoa(cfg.VideoHeight) + "|" + who(r)
	o := r.Clone(r.Context()) // the request may be over before the clip is
	if s.init == "" {         // MPEG-TS: every segment stands alone
		e := c.start("ts|"+h+u, false, func(e *clip) {
			b, hd := c.fetch(o, u, cfg)
			if !isVideo(b) {
				return
			}
			e.header, e.before, e.body, e.typ, e.ok = hd, int64(len(b)), b, hd.Get("Content-Type"), true
			if heavy(len(b), s.secs) {
				if out := c.convert(b, cfg.VideoHeight, x264, mpegts); len(out.body) > 0 {
					e.body = out.body
				}
			}
		})
		if !c.wait(r.Context(), e) {
			return r.Context().Err() != nil
		}
		c.send(w, r, e)
		return true
	}
	// fMP4: one header describes all segments, so the first one decides for the stream.
	piece := func(u string, force bool) *clip {
		return c.start("m4s|"+h+u, force, func(e *clip) {
			init, _ := c.fetch(o, s.init, cfg)
			if !bytes.Contains(init, []byte("vide")) {
				return
			}
			b, hd := c.fetch(o, u, cfg)
			if !isVideo(b) || !force && !heavy(len(b), s.secs) {
				return
			}
			codec := x264
			if bytes.Contains(init, []byte("av01")) {
				codec = svtav1
			}
			out := c.convert(append(init, b...), cfg.VideoHeight, codec, fragment)
			head, media := splitFragment(out.body)
			if head == nil || !force && len(media) > len(b)*85/100 {
				return
			}
			e.header, e.before, e.body, e.init, e.typ, e.ok = hd, int64(len(b)), media, head, "video/mp4", true
		})
	}
	first := piece(s.first, false)
	if !c.wait(r.Context(), first) {
		return false
	}
	switch {
	case s.isInit:
		c.send(w, r, &clip{header: first.header, body: first.init, typ: first.typ, before: int64(len(first.init))})
	case u == s.first:
		c.send(w, r, first)
	default:
		e := piece(u, true)
		if !c.wait(r.Context(), e) {
			w.WriteHeader(http.StatusBadGateway) // the original would not fit our header; players retry
			return true
		}
		c.send(w, r, e)
	}
	return true
}

// splitFragment separates the MP4 header boxes from the media that follows.
func splitFragment(b []byte) (head, media []byte) {
	for i := 0; i+8 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		if t := string(b[i+4 : i+8]); t == "moof" || t == "styp" || t == "sidx" {
			return b[:i:i], b[i:]
		}
		if n < 8 {
			break
		}
		i += n
	}
	return nil, nil
}

type videoCodec int

const (
	x264 videoCodec = iota
	svtav1
)

type container int

const (
	mp4 container = iota
	mpegts
	fragment
)

func (c *clips) convert(b []byte, height int, codec videoCodec, box container) result {
	return c.p.cache.do(keyOf(b, pipelineVersion, height, int(codec), int(box), -2), func() result {
		c.slots <- struct{}{}
		defer func() { <-c.slots }()
		return result{body: c.transcode(b, height, codec, box), typ: "video/mp4"}
	})
}

// What ffmpeg may take a file for. Others, such as playlists, can point it at
// more files on this machine.
const videoFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mpegts"

func (c *clips) transcode(b []byte, height int, codec videoCodec, box container) []byte {
	dir, err := os.MkdirTemp("", "gossamer-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	if os.WriteFile(filepath.Join(dir, "in"), b, 0o600) != nil {
		return nil
	}
	// Encoded for this screen, a little below the rendition a site would offer.
	h := strconv.Itoa(height * 7 / 8)
	args := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-threads", "2", "-filter_threads", "1"}
	if box != mp4 {
		args = append(args, "-copyts") // segments must land exactly where the player expects them
	}
	// Frames nothing else refers to can skip deblocking: they are about to shrink anyway.
	args = append(args, "-skip_loop_filter", "noref", "-i", "in", "-map", "0:v:0", "-map", "0:a:0?", "-sn", "-dn", "-fpsmax", "30",
		"-vf", "scale='if(gt(iw,ih),-2,trunc(min("+h+",iw)/2)*2)':'if(gt(iw,ih),trunc(min("+h+",ih)/2)*2,-2)':flags=bicubic", "-pix_fmt", "yuv420p")
	if codec == svtav1 {
		args = append(args, "-c:v", "libsvtav1", "-preset", "12", "-crf", "47", "-g", "240", "-svtav1-params", "lp=2")
	} else {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "30", "-g", "240", "-threads", "2")
	}
	switch {
	case box != mp4:
		args = append(args, "-c:a", "copy") // re-encoding per segment would click at the joins
	case codec == svtav1:
		args = append(args, "-c:a", "libopus", "-b:a", "48k", "-ac", "2")
	default:
		args = append(args, "-c:a", "aac", "-b:a", "72k", "-ac", "2")
	}
	switch box {
	case mp4:
		args = append(args, "-movflags", "+faststart", "-f", "mp4", "out")
	case mpegts:
		args = append(args, "-muxdelay", "0", "-muxpreload", "0", "-avoid_negative_ts", "disabled", "-f", "mpegts", "out")
	case fragment:
		args = append(args, "-avoid_negative_ts", "disabled", "-use_editlist", "0", "-video_track_timescale", "90000",
			"-movflags", "+frag_keyframe+empty_moov+default_base_moof+frag_discont", "-f", "mp4", "out")
	}
	ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.ffmpeg, args...)
	cmd.Dir = dir
	if cmd.Run() != nil {
		return nil
	}
	o, err := os.ReadFile(filepath.Join(dir, "out"))
	if err != nil || len(o) == 0 || box != fragment && len(o) >= len(b)*85/100 {
		return nil
	}
	return o
}
