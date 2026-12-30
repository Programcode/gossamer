// Gossamer is a self-hosted proxy that makes the web smaller and faster.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var version = "dev" // set by the release build

var errForbidden = errors.New(`this address belongs to the Gossamer server itself (set "allow_server" in config.json to reach it)`)

var (
	allowServer atomic.Bool // set once at the start
	ownAddrs    struct {
		sync.Mutex
		at time.Time
		m  map[netip.Addr]bool
	}
)

// own reports whether a is one of this machine's addresses.
func own(a netip.Addr) bool {
	ownAddrs.Lock()
	defer ownAddrs.Unlock()
	if time.Since(ownAddrs.at) > 30*time.Second {
		ownAddrs.at, ownAddrs.m = time.Now(), map[netip.Addr]bool{}
		l, _ := net.InterfaceAddrs()
		for _, x := range l {
			if p, err := netip.ParsePrefix(x.String()); err == nil {
				ownAddrs.m[p.Addr().Unmap()] = true
			}
		}
		if _, err := os.Stat("/.dockerenv"); err == nil {
			ownAddrs.m[gateway()] = true // the machine around the container
		}
	}
	return ownAddrs.m[a]
}

// forbidden keeps websites from reaching services on the server through us.
func forbidden(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsMulticast() || !allowServer.Load() && own(a)
}

// gateway reads the default route.
func gateway() netip.Addr {
	b, _ := os.ReadFile("/proc/net/route")
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) > 2 && f[1] == "00000000" {
			if v, err := strconv.ParseUint(f[2], 16, 32); err == nil {
				return netip.AddrFrom4([4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
			}
		}
	}
	return netip.Addr{}
}

func newDialer() *net.Dialer {
	return &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 60 * time.Second, Control: func(_, addr string, _ syscall.RawConn) error {
		if ap, err := netip.ParseAddrPort(addr); err != nil || forbidden(ap.Addr()) {
			return errForbidden
		}
		return nil
	}}
}

func newTransport(d *net.Dialer, caFile string) (*http.Transport, error) {
	tc := &tls.Config{ClientSessionCache: tls.NewLRUClientSessionCache(512)}
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		tc.RootCAs = x509.NewCertPool()
		tc.RootCAs.AppendCertsFromPEM(b)
	}
	return &http.Transport{
		DialContext: d.DialContext, TLSClientConfig: tc, ForceAttemptHTTP2: true, DisableCompression: true,
		MaxIdleConns: 512, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second, WriteBufferSize: 16 << 10, ReadBufferSize: 32 << 10,
	}, nil
}

func run() error {
	home, _ := os.UserConfigDir()
	dir := flag.String("data", filepath.Join(home, "gossamer"), "folder for settings, keys and cache")
	dashAddr := flag.String("dashboard", "", "dashboard address, overriding the settings (it shows private keys: keep it off public networks)")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println("gossamer", version)
		return nil
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	store, err := openConfig(*dir)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	cfg := store.get()
	ca, err := openAuthority(*dir)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	allowServer.Store(cfg.AllowServer)
	d := newDialer()
	tr, err := newTransport(d, cfg.UpstreamCA)
	if err != nil {
		return err
	}
	client := &http.Client{Transport: tr, Timeout: 60 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fail := make(chan error, 4)
	if f := os.Getenv("GOSSAMER_CPUPROFILE"); f != "" {
		if w, err := os.Create(f); err == nil && pprof.StartCPUProfile(w) == nil {
			defer pprof.StopCPUProfile()
		}
	}

	ads := openBlocklist(*dir, cfg.Rules)
	if cfg.Blocklist != "" {
		go ads.refresh(ctx, client, cfg.Blocklist, cfg.Filters)
	}
	st := openStats(*dir)
	go st.loop()
	defer st.save()
	c := newCache(filepath.Join(*dir, "cache"), cfg.CacheMB, cfg.DiskMB)
	go c.prune()
	p := newProxy(store, ads, c, st, tr)
	in := newInterceptor(p, ca, d.DialContext)
	go func() { fail <- in.serve() }()

	dash := &dashboard{cfg: store, stats: st, ca: ca}
	p.local = dash.tunnel()
	if cfg.WireGuard != "" {
		keys, err := openKeys(*dir)
		if err != nil {
			return fmt.Errorf("wireguard keys: %w", err)
		}
		dns := cfg.DNS
		if dns == "" {
			dns = systemDNS()
		}
		closeWG, err := (&wgServer{i: in, dns: dns}).start(cfg.WireGuard, keys)
		if err != nil {
			return fmt.Errorf("wireguard: %w", err)
		}
		defer closeWG()
		go func() {
			ep := cfg.Endpoint
			if ep == "" {
				ep = publicEndpoint(client, cfg.WireGuard)
			}
			var confs []string
			for n := range keys.Clients {
				confs = append(confs, keys.clientConfig(n+1, ep))
				writeFile(filepath.Join(*dir, fmt.Sprintf("device-%d.conf", n+1)), []byte(confs[n]))
			}
			dash.wg.Store(&confs)
		}()
		log.Printf("WireGuard on %s", cfg.WireGuard)
	}
	serve := func(name, addr string, h http.Handler) error {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		go func() { fail <- (&http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}).Serve(l) }()
		log.Printf("%s on %s", name, addr)
		return nil
	}
	if cfg.Listen != "" {
		err := serve("HTTP proxy", cfg.Listen, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodConnect {
				in.connect(w, r)
				return
			}
			p.ServeHTTP(w, r)
		}))
		if err != nil {
			return err
		}
	}
	if *dashAddr == "" {
		*dashAddr = cfg.Dashboard
	}
	if *dashAddr != "" {
		if err := serve("Dashboard", *dashAddr, dash.admin()); err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-fail:
		return err
	}
}

func main() {
	log.SetFlags(log.Ltime)
	os.Setenv("SVT_LOG", "0")
	debug.SetGCPercent(50) // bodies are short-lived; a small heap matters more than GC time
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
