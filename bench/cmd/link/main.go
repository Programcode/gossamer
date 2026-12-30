// link is the phone's mobile connection: a TCP relay with limited bandwidth and
// added latency that counts every byte, TLS and headers included.
//
//	link -listen 127.0.0.1:9300 -to 172.18.0.2:8080 -mbit 10 -rtt 60ms -control 127.0.0.1:9301
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

var up, down, conns atomic.Int64

// pipe shares one bucket across all connections, like a radio link does.
type bucket struct {
	mu   sync.Mutex
	next time.Time
	rate float64 // bytes per second
}

func (b *bucket) take(n int) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if b.next.Before(now) {
		b.next = now
	}
	b.next = b.next.Add(time.Duration(float64(n) / b.rate * 1e9))
	return b.next
}

type chunk struct {
	b  []byte
	at time.Time
}

func relay(dst, src net.Conn, b *bucket, delay time.Duration, n *atomic.Int64) {
	q := make(chan chunk, 256)
	go func() {
		defer close(q)
		for {
			buf := make([]byte, 8<<10)
			k, err := src.Read(buf)
			if k > 0 {
				n.Add(int64(k))
				t := b.take(k)
				q <- chunk{buf[:k], t.Add(delay)}
				time.Sleep(time.Until(t) - 20*time.Millisecond) // small modem buffer
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range q {
		time.Sleep(time.Until(c.at))
		if _, err := dst.Write(c.b); err != nil {
			src.Close()
			for range q {
			}
			break
		}
	}
	dst.(*net.TCPConn).CloseWrite()
}

func main() {
	listen := flag.String("listen", "127.0.0.1:9300", "")
	to := flag.String("to", "", "")
	control := flag.String("control", "127.0.0.1:9301", "")
	mbit := flag.Float64("mbit", 10, "")
	rtt := flag.Duration("rtt", 60*time.Millisecond, "")
	flag.Parse()
	d := &bucket{rate: *mbit * 1e6 / 8}
	u := &bucket{rate: *mbit * 1e6 / 8 / 2}
	go http.ListenAndServe(*control, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/reset" {
			up.Store(0)
			down.Store(0)
			conns.Store(0)
		}
		fmt.Fprintf(w, `{"up":%d,"down":%d,"conns":%d}`, up.Load(), down.Load(), conns.Load())
	}))
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	for {
		c, err := l.Accept()
		if err != nil {
			log.Fatal(err)
		}
		conns.Add(1)
		go func() {
			defer c.Close()
			s, err := net.Dial("tcp", *to)
			if err != nil {
				return
			}
			defer s.Close()
			go relay(s, c, u, *rtt/2, &up)
			relay(c, s, d, *rtt/2, &down)
			io.Copy(io.Discard, s)
		}()
	}
}
