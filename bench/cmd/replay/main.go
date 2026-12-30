// replay records real websites once, then plays them back forever, so every
// proxy under test sees byte-identical origins.
//
//	replay record -dir corpus/site -listen 127.0.0.1:9100   (use as HTTP proxy)
//	replay serve  -dir corpus/site -ip 10.0.0.2 -rtt 20ms   (answers DNS, :80 and :443)
package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"flag"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type entry struct {
	Method string      `json:"method"`
	URL    string      `json:"url"`
	Status int         `json:"status"`
	Header http.Header `json:"header"`
	Body   string      `json:"body"`
	Size   int         `json:"size"`
}

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

type signer struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	mu   sync.Mutex
	m    map[string]*tls.Certificate
}

func newSigner(path string) *signer {
	s := &signer{m: map[string]*tls.Certificate{}}
	if b, err := os.ReadFile(path); err == nil {
		p := must(tls.X509KeyPair(b, b))
		s.key, s.cert = p.PrivateKey.(*ecdsa.PrivateKey), must(x509.ParseCertificate(p.Certificate[0]))
		return s
	}
	s.key = must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Gossamer benchmark origin"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der := must(x509.CreateCertificate(rand.Reader, t, t, &s.key.PublicKey, s.key))
	s.cert = must(x509.ParseCertificate(der))
	out := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: must(x509.MarshalPKCS8PrivateKey(s.key))})...)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		log.Fatal(err)
	}
	return s
}

func (s *signer) get(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.m[h.ServerName]; c != nil {
		return c, nil
	}
	t := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{h.ServerName}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(0, 3, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, s.cert, &s.key.PublicKey, s.key)
	if err != nil {
		return nil, err
	}
	// Real sites send a chain of 2-3 certificates; include the CA so the direct
	// baseline pays at least part of that.
	c := &tls.Certificate{Certificate: [][]byte{der, s.cert.Raw}, PrivateKey: s.key}
	s.m[h.ServerName] = c
	return c, nil
}

type chanListener chan net.Conn

func (l chanListener) Accept() (net.Conn, error) { return <-l, nil }
func (l chanListener) Close() error              { return nil }
func (l chanListener) Addr() net.Addr            { return &net.TCPAddr{} }

func record(dir, listen string) {
	os.MkdirAll(filepath.Join(dir, "body"), 0o755)
	s := newSigner(filepath.Join(filepath.Dir(dir), "ca.pem"))
	f := must(os.Create(filepath.Join(dir, "index.jsonl")))
	var mu sync.Mutex
	tr := &http.Transport{ForceAttemptHTTP2: true, DisableCompression: true, MaxIdleConnsPerHost: 8}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "" {
			r.URL.Host, r.URL.Scheme = r.Host, "https"
			if r.TLS == nil {
				r.URL.Scheme = "http"
			}
		}
		o := r.Clone(r.Context())
		o.RequestURI = ""
		for _, k := range []string{"Connection", "Proxy-Connection", "Upgrade", "Te"} {
			o.Header.Del(k)
		}
		if r.ContentLength == 0 {
			o.Body = nil
		}
		res, err := tr.RoundTrip(o)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer res.Body.Close()
		for k, v := range res.Header {
			if k != "Alt-Svc" && k != "Connection" && k != "Transfer-Encoding" {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(res.StatusCode)
		var buf bytes.Buffer
		_, err = io.Copy(io.MultiWriter(w, &buf), io.LimitReader(res.Body, 60<<20))
		if err != nil {
			return // incomplete, don't pretend otherwise
		}
		sum := sha256.Sum256(buf.Bytes())
		name := hex.EncodeToString(sum[:12])
		os.WriteFile(filepath.Join(dir, "body", name), buf.Bytes(), 0o644)
		hd := res.Header.Clone()
		hd.Del("Set-Cookie")
		b, _ := json.Marshal(entry{r.Method, r.URL.String(), res.StatusCode, hd, name, buf.Len()})
		mu.Lock()
		f.Write(append(b, '\n'))
		mu.Unlock()
	})
	conns := make(chanListener, 16)
	go (&http.Server{Handler: h, TLSConfig: &tls.Config{GetCertificate: s.get, NextProtos: []string{"h2", "http/1.1"}}, ErrorLog: log.New(io.Discard, "", 0)}).ServeTLS(conns, "", "")
	log.Fatal(http.ListenAndServe(listen, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			h(w, r)
			return
		}
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		conns <- c
	})))
}

type server struct {
	exact map[string]*entry
	path  map[string][]*entry // same URL without the query
	dir   string
	extra string
	rtt   time.Duration
	miss  sync.Map
}

func load(dir string) *server {
	s := &server{exact: map[string]*entry{}, path: map[string][]*entry{}, dir: dir}
	sc := bufio.NewScanner(must(os.Open(filepath.Join(dir, "index.jsonl"))))
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		e := &entry{}
		if json.Unmarshal(sc.Bytes(), e) != nil {
			continue
		}
		k := e.Method + " " + e.URL
		if old := s.exact[k]; old == nil || (old.Status != 200 && e.Status == 200) {
			s.exact[k] = e
		}
		p, _, _ := strings.Cut(k, "?")
		s.path[p] = append(s.path[p], e)
	}
	return s
}

// find falls back to the most similar query string, because pages put
// timestamps and random numbers in theirs.
func (s *server) find(method, u string) *entry {
	k := method + " " + u
	if e := s.exact[k]; e != nil {
		return e
	}
	p, q, _ := strings.Cut(k, "?")
	want, _ := url.ParseQuery(q)
	var best *entry
	score := -1
	for _, e := range s.path[p] {
		eu, _ := url.Parse(e.URL)
		n := 0
		for a, v := range eu.Query() {
			if want.Get(a) == v[0] {
				n++
			}
		}
		if n > score {
			best, score = e, n
		}
	}
	return best
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	time.Sleep(s.rtt)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if f := filepath.Join(s.extra, host+strings.ReplaceAll(r.URL.Path, "/", "_")); s.extra != "" {
		if b, err := os.ReadFile(f); err == nil {
			w.Write(b)
			return
		}
	}
	e := s.find(r.Method, scheme+"://"+host+r.URL.RequestURI())
	if r.Method == "OPTIONS" || strings.Contains(r.Header.Get("Accept"), "never") {
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Headers", r.Header.Get("Access-Control-Request-Headers"))
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.WriteHeader(204)
		return
	}
	if e == nil {
		s.miss.Store(scheme+"://"+host+r.URL.Path, true)
		w.WriteHeader(404)
		return
	}
	h := w.Header()
	for k, v := range e.Header {
		h[k] = v
	}
	h.Del("Transfer-Encoding")
	h.Del("Connection")
	b, err := os.ReadFile(filepath.Join(s.dir, "body", e.Body))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && h.Get("Access-Control-Allow-Origin") != "" && h.Get("Access-Control-Allow-Origin") != "*" {
		h.Set("Access-Control-Allow-Origin", o)
	}
	if t := h.Get("Etag"); e.Status == 200 && (t != "" && r.Header.Get("If-None-Match") == t || h.Get("Last-Modified") != "" && r.Header.Get("If-Modified-Since") == h.Get("Last-Modified")) {
		h.Del("Content-Length")
		h.Del("Content-Encoding")
		w.WriteHeader(304)
		return
	}
	if e.Status == 200 && r.Header.Get("Range") != "" && h.Get("Content-Encoding") == "" {
		h.Del("Content-Length")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(b)))
	if e.Status == 304 {
		h.Del("Content-Length")
	}
	w.WriteHeader(e.Status)
	w.Write(b)
}

func (s *server) dns(ip string) {
	c := must(net.ListenPacket("udp", ip+":53"))
	a := netip.MustParseAddr(ip).As4()
	b := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(b)
		if err != nil {
			return
		}
		var m dnsmessage.Message
		if m.Unpack(b[:n]) != nil || len(m.Questions) == 0 {
			continue
		}
		q := m.Questions[0]
		out := dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true, RecursionAvailable: true, RecursionDesired: true}, Questions: m.Questions[:1]}
		if q.Type == dnsmessage.TypeA {
			out.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 300}, Body: &dnsmessage.AResource{A: a}}}
		}
		if p, err := out.Pack(); err == nil {
			c.WriteTo(p, from)
		}
	}
}

func main() {
	mode := os.Args[1]
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	dir := fs.String("dir", "", "")
	listen := fs.String("listen", "127.0.0.1:9100", "")
	ip := fs.String("ip", "127.0.0.1", "")
	extra := fs.String("extra", "", "folder of fixed answers named host_path")
	rtt := fs.Duration("rtt", 20*time.Millisecond, "origin latency per request")
	fs.Parse(os.Args[2:])
	if mode == "tunnel" { // the no-proxy baseline: a blind CONNECT relay
		log.Fatal(http.ListenAndServe(*listen, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" {
				r.URL.Scheme, r.URL.Host = "http", r.Host
				r.RequestURI = ""
				res, err := http.DefaultTransport.RoundTrip(r)
				if err != nil {
					w.WriteHeader(502)
					return
				}
				defer res.Body.Close()
				for k, v := range res.Header {
					w.Header()[k] = v
				}
				w.WriteHeader(res.StatusCode)
				io.Copy(w, res.Body)
				return
			}
			c, _, _ := http.NewResponseController(w).Hijack()
			defer c.Close()
			u, err := net.Dial("tcp", r.Host)
			if err != nil {
				return
			}
			defer u.Close()
			io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
			go func() { io.Copy(u, c); u.(*net.TCPConn).CloseWrite() }()
			io.Copy(c, u)
		})))
	}
	if mode == "record" {
		record(*dir, *listen)
	}
	s := load(*dir)
	s.rtt, s.extra = *rtt, *extra
	sg := newSigner(filepath.Join(filepath.Dir(*dir), "ca.pem"))
	go s.dns(*ip)
	go func() { log.Fatal(http.ListenAndServe(*ip+":80", s)) }()
	srv := &http.Server{Addr: *ip + ":443", Handler: s, TLSConfig: &tls.Config{GetCertificate: sg.get, NextProtos: []string{"h2", "http/1.1"}}, ErrorLog: log.New(io.Discard, "", 0)}
	log.Fatal(srv.ListenAndServeTLS("", ""))
}
