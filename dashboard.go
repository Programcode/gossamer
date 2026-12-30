package main

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed dashboard.html
var dashboardHTML []byte

type dashboard struct {
	cfg   *configStore
	stats *stats
	ca    *authority
	wg    atomic.Pointer[[]string] // one configuration per device
}

func (d *dashboard) cert(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="gossamer.crt"`)
	w.Write(d.ca.pem)
}

func (d *dashboard) state(w http.ResponseWriter, admin bool) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	s := map[string]any{"stats": d.stats.snapshot(), "admin": admin, "trusted": d.stats.tlsOK.Load()}
	if admin {
		s["config"], s["devices"] = d.cfg.get(), 0
		if c := d.wg.Load(); c != nil {
			s["devices"] = len(*c)
		}
	}
	json.NewEncoder(w).Encode(s)
}

func page(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(dashboardHTML)
}

// tunnel is what connected devices see on gossamer.internal: the certificate
// and the numbers, but no settings and no keys.
func (d *dashboard) tunnel() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", page)
	m.HandleFunc("GET /gossamer.crt", d.cert)
	m.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) { d.state(w, false) })
	return m
}

func (d *dashboard) admin() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", page)
	m.HandleFunc("GET /gossamer.crt", d.cert)
	m.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) { d.state(w, true) })
	m.HandleFunc("GET /wireguard.png", func(w http.ResponseWriter, r *http.Request) {
		c := d.wg.Load()
		n, _ := strconv.Atoi(r.URL.Query().Get("device"))
		if c == nil || n < 1 || n > len(*c) {
			http.NotFound(w, r)
			return
		}
		b, err := qrcode.Encode((*c)[n-1], qrcode.Low, 640)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	m.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
		if err == nil {
			err = d.cfg.change(b)
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		d.state(w, true)
	})
	m.HandleFunc("POST /reset", func(w http.ResponseWriter, r *http.Request) { d.stats.reset(); d.state(w, true) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Other websites must not read or change this page: refuse rebound host
		// names and cross-origin writes.
		h := hostOnly(r.Host)
		listen := hostOnly(d.cfg.get().Dashboard)
		if h != "localhost" && h != "127.0.0.1" && h != "::1" && h != listen && !strings.HasSuffix(h, ".ts.net") {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		if r.Method == "POST" && (r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		m.ServeHTTP(w, r)
	})
}
