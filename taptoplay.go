package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

//go:embed taptoplay.js
var tapToPlaySource string

// tapToPlay is the one thing Gossamer adds to a page.
var tapToPlay, tapToPlayHash = func() ([]byte, string) {
	r := api.Transform(tapToPlaySource, api.TransformOptions{MinifyWhitespace: true, MinifyIdentifiers: true, MinifySyntax: true, Target: api.ES2020, LogLevel: api.LogLevelSilent})
	if len(r.Errors) > 0 {
		panic(r.Errors[0].Text)
	}
	js := strings.TrimSpace(string(r.Code))
	sum := sha256.Sum256([]byte(js))
	return []byte("<script>" + js + "</script>"), "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

// allowScript lets exactly one inline script through a page's own security
// policy, by its hash. Everything the policy forbade stays forbidden. False
// means the policy allows no scripts at all.
func allowScript(h http.Header, hash string) bool {
	const key = "Content-Security-Policy"
	var out []string
	for _, line := range h[key] {
		var policies []string
		for _, p := range strings.Split(line, ",") {
			q, ok := allowIn(p, hash)
			if !ok {
				return false
			}
			policies = append(policies, q)
		}
		out = append(out, strings.Join(policies, ","))
	}
	if out != nil {
		h[key] = out // a new slice: the old one may belong to a stored response
	}
	return true
}

// inlineStyles reports whether a page's policy accepts style attributes.
func inlineStyles(policies []string) bool {
	for _, p := range strings.Split(strings.ToLower(strings.Join(policies, ",")), ",") {
		rules := map[string]string{}
		for _, d := range strings.Split(p, ";") {
			name, v, _ := strings.Cut(strings.TrimSpace(d), " ")
			rules[name] = v
		}
		for _, name := range []string{"style-src-attr", "style-src", "default-src"} {
			if v, ok := rules[name]; ok {
				if !strings.Contains(v, "'unsafe-inline'") || strings.Contains(v, "'nonce-") || strings.Contains(v, "'sha") {
					return false
				}
				break
			}
		}
	}
	return true
}

func allowIn(policy, hash string) (string, bool) {
	ds := strings.Split(policy, ";")
	find := func(name string) int {
		for i, d := range ds {
			if f := strings.Fields(d); len(f) > 0 && strings.EqualFold(f[0], name) {
				return i
			}
		}
		return -1
	}
	i := find("script-src-elem")
	if i < 0 {
		i = find("script-src")
	}
	fallback := i < 0
	if fallback {
		i = find("default-src")
	}
	if i < 0 {
		return policy, !sandboxed(ds) // scripts aren't restricted
	}
	d := strings.TrimSpace(ds[i])
	low := strings.ToLower(d)
	strict := strings.Contains(low, "'nonce-") || strings.Contains(low, "'sha") || strings.Contains(low, "'strict-dynamic'")
	if strings.Contains(low, "'none'") || sandboxed(ds) {
		return policy, false
	}
	if strings.Contains(low, "'unsafe-inline'") && !strict {
		return policy, true // adding a hash would switch unsafe-inline off
	}
	if fallback { // give scripts a copy of the default rule rather than widen it for everything
		_, sources, _ := strings.Cut(d, " ")
		return policy + "; script-src " + sources + " " + hash, true
	}
	ds[i] = " " + d + " " + hash
	return strings.TrimSpace(strings.Join(ds, ";")), true
}

func sandboxed(ds []string) bool {
	return slices.ContainsFunc(ds, func(d string) bool {
		f := strings.Fields(strings.ToLower(d))
		return len(f) > 0 && f[0] == "sandbox" && !slices.Contains(f, "allow-scripts")
	})
}

const posterPath = "/.gossamer-poster"

// poster answers with a clip's first frame, for clips that have no picture.
func (c *clips) poster(w http.ResponseWriter, r *http.Request, cfg *Config) bool {
	u, err := url.Parse(r.URL.Query().Get("u"))
	if err != nil || u.Scheme != "https" || c.ffmpeg == "" || r.Header.Get("Sec-Fetch-Site") == "cross-site" || cfg.BlockAds && c.p.ads.has(u.Hostname()) {
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	// The clip may live on another site, which has no business with this one's logins.
	anon := r.Clone(r.Context())
	for _, k := range []string{"Cookie", "Authorization", "Sec-Fetch-Dest", "Sec-Fetch-Site", "If-None-Match", "If-Modified-Since"} {
		anon.Header.Del(k)
	}
	anon.Header.Set("Accept", "*/*")
	e := c.start("poster|"+u.String(), false, func(e *clip) {
		b, _ := c.fetch(anon, u.String(), cfg)
		if !isVideo(b) {
			return
		}
		out := c.p.cache.do(keyOf(b, pipelineVersion, -4), func() result {
			c.slots <- struct{}{}
			defer func() { <-c.slots }()
			return result{body: c.firstFrame(b), typ: "image/png"}
		})
		e.header, e.body, e.typ, e.ok = http.Header{"Cache-Control": {"max-age=86400"}}, out.body, out.typ, len(out.body) > 0
	})
	if !c.wait(r.Context(), e) {
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	j := imageJob{avif: strings.Contains(r.Header.Get("Accept"), "image/avif"), quality: cfg.ImageQuality}
	j.maxW, j.exact = targetWidth(r, cfg)
	if n, _ := strconv.Atoi(r.URL.Query().Get("w")); n >= 64 && (j.maxW == 0 || n < j.maxW) {
		j.maxW = (n + 31) / 32 * 32
	}
	img := &clip{header: e.header, body: e.body, typ: e.typ}
	if o := c.p.image(e.body, j); len(o.body) > 0 {
		img.body, img.typ = o.body, o.typ
	}
	c.send(w, r, img)
	return true
}

func (c *clips) firstFrame(b []byte) []byte {
	dir, err := os.MkdirTemp("", "gossamer-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	if os.WriteFile(filepath.Join(dir, "in"), b, 0o600) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.ffmpeg, "-v", "error", "-nostdin", "-protocol_whitelist", "file", "-format_whitelist", videoFormats, "-threads", "1", "-i", "in", "-map", "0:v:0", "-frames:v", "1", "-compression_level", "1", "-f", "image2", "-c:v", "png", "out")
	cmd.Dir = dir
	if cmd.Run() != nil {
		return nil
	}
	o, _ := os.ReadFile(filepath.Join(dir, "out"))
	return o
}
