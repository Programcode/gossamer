package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/icmp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	tunMTU   = 1420
	tunnelIP = "10.77.0.1"
	devices  = 10
)

// address of a device in the tunnel, counting from 1.
func address(n int) (v4, v6 string) {
	return fmt.Sprintf("10.77.0.%d/32", n+1), fmt.Sprintf("fd77::%x/128", n+1)
}

type wgKeys struct {
	Server  string   `json:"server_key"`
	Clients []string `json:"client_keys"`
}

func newKey() string {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(k.Bytes())
}

func pubKey(priv string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(priv)
	if err != nil {
		return "", err
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func openKeys(dir string) (k wgKeys, err error) {
	path := filepath.Join(dir, "wireguard.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		k.Server = newKey()
		for range devices {
			k.Clients = append(k.Clients, newKey())
		}
		b, _ = json.MarshalIndent(k, "", "  ")
		return k, writeFile(path, b)
	}
	if err == nil {
		err = json.Unmarshal(b, &k)
	}
	return
}

func (k wgKeys) clientConfig(n int, endpoint string) string {
	v4, v6 := address(n)
	pub, _ := pubKey(k.Server)
	return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s, %s\nDNS = %s\nMTU = %d\n\n[Peer]\nPublicKey = %s\nAllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = %s\n",
		k.Clients[n-1], v4, v6, tunnelIP, tunMTU, pub, endpoint)
}

// netTun is a WireGuard interface that lives in this process instead of the
// kernel, so no root, no routes and no firewall rules are needed.
type netTun struct {
	ep     *channel.Endpoint
	stack  *stack.Stack
	events chan tun.Event
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
}

func (t *netTun) File() *os.File           { return nil }
func (t *netTun) MTU() (int, error)        { return tunMTU, nil }
func (t *netTun) Name() (string, error)    { return "gossamer", nil }
func (t *netTun) Events() <-chan tun.Event { return t.events }
func (t *netTun) BatchSize() int           { return 32 }
func (t *netTun) Close() error {
	t.once.Do(func() { t.cancel(); t.stack.Close(); close(t.events) })
	return nil
}

func (t *netTun) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	pkt := t.ep.ReadContext(t.ctx)
	if pkt == nil {
		return 0, os.ErrClosed
	}
	n := 0
	for pkt != nil {
		v := pkt.ToView()
		sizes[n], _ = v.Read(bufs[n][offset:])
		v.Release()
		pkt.DecRef()
		if n++; n == len(bufs) {
			break
		}
		pkt = t.ep.Read()
	}
	return n, nil
}

func (t *netTun) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		if len(b) <= offset {
			continue
		}
		proto := header.IPv4ProtocolNumber
		if b[offset]>>4 == 6 {
			proto = header.IPv6ProtocolNumber
		}
		pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(b[offset:])})
		t.ep.InjectInbound(proto, pkt)
		pkt.DecRef()
	}
	return len(bufs), nil
}

type wgServer struct {
	i   *interceptor
	dns string
}

func (s *wgServer) start(listen string, keys wgKeys) (func(), error) {
	addr, err := net.ResolveUDPAddr("udp", listen)
	if err != nil {
		return nil, err
	}
	st := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol, icmp.NewProtocol4, icmp.NewProtocol6},
	})
	sack := tcpip.TCPSACKEnabled(true)
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	cc := tcpip.CongestionControlOption("cubic")
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &cc)
	sb := tcpip.TCPSendBufferSizeRangeOption{Min: 4 << 10, Default: 1 << 20, Max: 6 << 20}
	st.SetTransportProtocolOption(tcp.ProtocolNumber, &sb)

	ep := channel.New(1024, tunMTU, "")
	if e := st.CreateNIC(1, ep); e != nil {
		return nil, errors.New(e.String())
	}
	st.SetPromiscuousMode(1, true) // accept packets for any address
	st.SetSpoofing(1, true)        // and answer from it
	st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}, {Destination: header.IPv6EmptySubnet, NIC: 1}})

	tf := tcp.NewForwarder(st, 0, 2048, func(r *tcp.ForwarderRequest) {
		id := r.ID()
		var wq waiter.Queue
		e, err := r.CreateEndpoint(&wq)
		r.Complete(err != nil)
		if err != nil {
			return
		}
		e.SocketOptions().SetDelayOption(false)
		go s.i.handle(gonet.NewTCPConn(&wq, e), netip.AddrPortFrom(addrOf(id.LocalAddress), id.LocalPort).String())
	})
	st.SetTransportProtocolHandler(tcp.ProtocolNumber, tf.HandlePacket)
	uf := udp.NewForwarder(st, func(r *udp.ForwarderRequest) {
		id := r.ID()
		var wq waiter.Queue
		e, err := r.CreateEndpoint(&wq)
		if err != nil {
			return
		}
		c := gonet.NewUDPConn(&wq, e)
		if id.LocalPort == 53 {
			go s.serveDNS(c)
		} else {
			go relayUDP(c, netip.AddrPortFrom(addrOf(id.LocalAddress), id.LocalPort).String())
		}
	})
	st.SetTransportProtocolHandler(udp.ProtocolNumber, func(id stack.TransportEndpointID, pkt *stack.PacketBuffer) bool {
		// No QUIC: the ICMP reply to an unhandled port makes browsers use TCP at once.
		return id.LocalPort != 443 && uf.HandlePacket(id, pkt)
	})

	ctx, cancel := context.WithCancel(context.Background())
	t := &netTun{ep: ep, stack: st, events: make(chan tun.Event, 1), ctx: ctx, cancel: cancel}
	t.events <- tun.EventUp
	dev := device.NewDevice(t, conn.NewDefaultBind(), device.NewLogger(device.LogLevelSilent, ""))
	hexKey := func(k string) string { b, _ := base64.StdEncoding.DecodeString(k); return hex.EncodeToString(b) }
	uapi := fmt.Sprintf("private_key=%s\nlisten_port=%d\nreplace_peers=true\n", hexKey(keys.Server), addr.Port)
	for i, k := range keys.Clients {
		pub, err := pubKey(k)
		if err != nil {
			return nil, err
		}
		v4, v6 := address(i + 1)
		uapi += fmt.Sprintf("public_key=%s\nallowed_ip=%s\nallowed_ip=%s\n", hexKey(pub), v4, v6)
	}
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return nil, err
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, err
	}
	return dev.Close, nil
}

func addrOf(a tcpip.Address) netip.Addr { x, _ := netip.AddrFromSlice(a.AsSlice()); return x.Unmap() }

func relayUDP(c net.Conn, addr string) {
	defer c.Close()
	ip, err := netip.ParseAddrPort(addr)
	if err != nil || forbidden(ip.Addr()) {
		return
	}
	u, err := net.Dial("udp", addr)
	if err != nil {
		return
	}
	defer u.Close()
	cp := func(dst, src net.Conn) {
		b := make([]byte, 65535)
		for {
			src.SetReadDeadline(time.Now().Add(2 * time.Minute))
			n, err := src.Read(b)
			if err != nil {
				break
			}
			if _, err := dst.Write(b[:n]); err != nil {
				break
			}
		}
		dst.SetReadDeadline(time.Now())
	}
	go cp(u, c)
	cp(c, u)
}

func (s *wgServer) serveDNS(c net.Conn) {
	defer c.Close()
	b := make([]byte, 4096)
	for {
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, err := c.Read(b)
		if err != nil {
			return
		}
		q := append([]byte(nil), b[:n]...)
		go func() {
			if a := s.answer(q); a != nil {
				c.Write(a)
			}
		}()
	}
}

func (s *wgServer) answer(q []byte) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(q)
	if err != nil {
		return nil
	}
	qn, err := p.Question()
	if err != nil {
		return nil
	}
	name := strings.TrimSuffix(qn.Name.String(), ".")
	reply := func(code dnsmessage.RCode, res ...dnsmessage.Resource) []byte {
		m := dnsmessage.Message{Header: dnsmessage.Header{ID: h.ID, Response: true, RecursionDesired: h.RecursionDesired, RecursionAvailable: true, RCode: code},
			Questions: []dnsmessage.Question{qn}, Answers: res}
		b, _ := m.Pack()
		return b
	}
	switch {
	case strings.EqualFold(name, localHost):
		if qn.Type == dnsmessage.TypeA {
			return reply(dnsmessage.RCodeSuccess, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: qn.Name, Type: qn.Type, Class: qn.Class, TTL: 60},
				Body:   &dnsmessage.AResource{A: netip.MustParseAddr(tunnelIP).As4()}})
		}
		return reply(dnsmessage.RCodeSuccess)
	case s.i.p.cfg.get().BlockAds && s.i.p.ads.has(name):
		s.i.p.stats.blocked.Add(1)
		return reply(dnsmessage.RCodeNameError)
	case qn.Type == 65: // HTTPS records advertise HTTP/3 and hide the host name
		return reply(dnsmessage.RCodeSuccess)
	}
	a, err := exchangeDNS(s.dns, q)
	if err != nil {
		return reply(dnsmessage.RCodeServerFailure)
	}
	return a
}

// exchangeDNS asks one resolver, retrying over TCP when the answer is cut off.
func exchangeDNS(server string, q []byte) ([]byte, error) {
	u, err := net.DialTimeout("udp", server, 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer u.Close()
	b := make([]byte, 4096)
	for range 2 {
		u.SetDeadline(time.Now().Add(2 * time.Second))
		u.Write(q)
		n, err := u.Read(b)
		if err != nil || n < 12 || b[0] != q[0] || b[1] != q[1] {
			continue
		}
		if b[2]&2 == 0 {
			return b[:n], nil
		}
		break
	}
	t, err := net.DialTimeout("tcp", server, 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	t.SetDeadline(time.Now().Add(4 * time.Second))
	t.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...))
	var l [2]byte
	if _, err := io.ReadFull(t, l[:]); err != nil {
		return nil, err
	}
	out := make([]byte, binary.BigEndian.Uint16(l[:]))
	_, err = io.ReadFull(t, out)
	return out, err
}

func systemDNS() string {
	b, _ := os.ReadFile("/etc/resolv.conf")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "nameserver" {
			if ip, err := netip.ParseAddr(f[1]); err == nil {
				return netip.AddrPortFrom(ip, 53).String()
			}
		}
	}
	return "9.9.9.9:53"
}

func publicEndpoint(c *http.Client, listen string) string {
	_, port, _ := net.SplitHostPort(listen)
	for _, u := range []string{"https://api4.ipify.org", "https://api.ipify.org"} {
		res, err := c.Get(u)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(res.Body, 64))
		res.Body.Close()
		if ip, err := netip.ParseAddr(strings.TrimSpace(string(b))); err == nil && res.StatusCode == 200 {
			return net.JoinHostPort(ip.String(), port)
		}
	}
	return ""
}
