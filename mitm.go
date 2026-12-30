package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const localHost = "gossamer.internal"

// interceptor decides, per connection, between optimizing and staying out of the way.
type interceptor struct {
	p       *proxy
	ca      *authority
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	conns   chan net.Conn // decrypted connections for the HTTP server
	pinned  sync.Map      // "device host" -> time until which it is passed through
	trusted sync.Map      // devices that accept our certificate
	tls     *tls.Config
}

func newInterceptor(p *proxy, ca *authority, dial func(context.Context, string, string) (net.Conn, error)) *interceptor {
	i := &interceptor{p: p, ca: ca, dial: dial, conns: make(chan net.Conn, 64)}
	i.tls = &tls.Config{
		NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if h.ServerName == "" {
				return nil, errors.New("no server name")
			}
			return ca.certFor(strings.ToLower(h.ServerName))
		},
	}
	return i
}

// serve runs the HTTP side for every intercepted connection.
func (i *interceptor) serve() error {
	s := &http.Server{Handler: i.p, TLSConfig: i.tls, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 5 * time.Minute, ErrorLog: log.New(io.Discard, "", 0)}
	s.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: 250}
	s.Protocols = new(http.Protocols)
	s.Protocols.SetHTTP1(true)
	s.Protocols.SetHTTP2(true)
	return s.Serve(chanListener{i.conns})
}

type chanListener struct{ c chan net.Conn }

func (l chanListener) Accept() (net.Conn, error) { return <-l.c, nil }
func (l chanListener) Close() error              { return nil }
func (l chanListener) Addr() net.Addr            { return &net.TCPAddr{} }

// connect handles CONNECT from clients using Gossamer as a plain HTTP proxy.
func (i *interceptor) connect(w http.ResponseWriter, r *http.Request) {
	c, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
	if n := rw.Reader.Buffered(); n > 0 {
		b, _ := rw.Reader.Peek(n)
		c = &prefixConn{Conn: c, r: io.MultiReader(bytes.NewReader(bytes.Clone(b)), c)}
	}
	i.handle(c, r.Host)
}

var errPeeked = errors.New("peeked")

// peekHello reads the ClientHello without consuming it.
func peekHello(c net.Conn) (*tls.ClientHelloInfo, net.Conn) {
	var seen bytes.Buffer
	var hello *tls.ClientHelloInfo
	c.SetReadDeadline(time.Now().Add(15 * time.Second))
	tls.Server(readOnly{io.TeeReader(c, &seen)}, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		hello = h
		return nil, errPeeked
	}}).Handshake()
	c.SetReadDeadline(time.Time{})
	return hello, &prefixConn{Conn: c, r: io.MultiReader(&seen, c)}
}

// handle takes any client TCP connection headed for addr.
func (i *interceptor) handle(c net.Conn, addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		c.Close()
		return
	}
	if port == "80" {
		i.conns <- c
		return
	}
	if port != "443" && port != "8443" {
		i.relay(c, addr)
		return
	}
	hello, c := peekHello(c)
	if hello == nil || hello.ServerName == "" {
		i.relay(c, addr)
		return
	}
	host = strings.ToLower(hello.ServerName)
	who := deviceOf(c)
	cfg := i.p.cfg.get()
	if cfg.BlockAds && i.p.ads.has(host) {
		i.p.stats.blocked.Add(1)
		c.Close()
		return
	}
	if port != "443" || newDomainSet(cfg.Bypass).has(host) || i.isPinned(who, host) {
		i.relay(c, addr)
		return
	}
	if p := hello.SupportedProtos; len(p) > 0 && !slices.Contains(p, "h2") && !slices.Contains(p, "http/1.1") {
		i.relay(c, addr) // TLS around something other than the web, such as MQTT
		return
	}
	t := tls.Server(c, i.tls)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	err = t.HandshakeContext(ctx)
	cancel()
	if err != nil {
		// The app refused our certificate. If this device has accepted it for
		// anything else, the app pins its own: let it through from now on.
		if _, trusts := i.trusted.Load(who); trusts && rejected(err) {
			log.Printf("%s pins its certificate, passing it through", host)
			i.pinned.Store(who+" "+host, time.Now().Add(7*24*time.Hour))
		}
		c.Close()
		return
	}
	i.trusted.Store(who, true)
	i.p.stats.tlsOK.Store(true)
	i.conns <- t
}

// deviceOf names the client. In the tunnel a device has an IPv4 and an IPv6
// address, which end in the same number.
func deviceOf(c net.Conn) string {
	a := c.RemoteAddr()
	if a == nil { // the tunnel's connections lose theirs when the phone hangs up
		return ""
	}
	h, _, _ := net.SplitHostPort(a.String())
	if n, ok := strings.CutPrefix(h, "fd77::"); ok {
		v, _ := strconv.ParseUint(n, 16, 8)
		return "10.77.0." + strconv.Itoa(int(v))
	}
	return h
}

func (i *interceptor) isPinned(who, host string) bool {
	v, ok := i.pinned.Load(who + " " + host)
	return ok && time.Now().Before(v.(time.Time))
}

func rejected(err error) bool {
	s := err.Error()
	return strings.Contains(s, "remote error: tls:") && (strings.Contains(s, "certificate") || strings.Contains(s, "unknown"))
}

func (i *interceptor) relay(c net.Conn, addr string) {
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	u, err := i.dial(ctx, "tcp", addr)
	cancel()
	if err != nil {
		return
	}
	defer u.Close()
	n1, n2 := pipe(c, u)
	i.p.stats.add("passthrough", n1+n2, n1+n2)
}

func pipe(a, b net.Conn) (up, down int64) {
	done := make(chan struct{})
	go func() {
		up, _ = io.Copy(b, a)
		closeWrite(b)
		close(done)
	}()
	down, _ = io.Copy(a, b)
	closeWrite(a)
	<-done
	return
}

func closeWrite(c net.Conn) {
	if w, ok := c.(interface{ CloseWrite() error }); ok {
		w.CloseWrite()
		return
	}
	c.Close()
}

type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *prefixConn) CloseWrite() error          { closeWrite(p.Conn); return nil }

type readOnly struct{ r io.Reader }

func (c readOnly) Read(b []byte) (int, error)       { return c.r.Read(b) }
func (c readOnly) Write(b []byte) (int, error)      { return 0, io.ErrClosedPipe }
func (c readOnly) Close() error                     { return nil }
func (c readOnly) LocalAddr() net.Addr              { return nil }
func (c readOnly) RemoteAddr() net.Addr             { return nil }
func (c readOnly) SetDeadline(time.Time) error      { return nil }
func (c readOnly) SetReadDeadline(time.Time) error  { return nil }
func (c readOnly) SetWriteDeadline(time.Time) error { return nil }
