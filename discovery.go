package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

// Workers find the server by asking the whole local network on UDP 47801.
// Only the server listens; workers only send, so a worker never needs a
// firewall exception.
const discoverMsg = "RENDER-RANCH-DISCOVER 1"

// Hello is what the server tells workers about itself.
type Hello struct {
	App            string `json:"app"`
	Proto          int    `json:"proto"`
	Version        string `json:"version"`
	Name           string `json:"name"`
	ServerID       string `json:"server_id"`
	Port           int    `json:"port"`
	BlenderVersion string `json:"blender_version"`
	Ready          bool   `json:"ready"`
	Flamenco       string `json:"flamenco"`
	Busy           bool   `json:"busy"`        // a render is running (workers wait before updating)
	Fingerprint    string `json:"fingerprint"` // SHA-256 of the farm certificate
	// The server's own LAN addresses: the reply's source address can be a
	// router's (VPN subnet routers rewrite it), so workers try these too.
	Addresses []string `json:"addresses,omitempty"`
}

func serveDiscovery(stop <-chan struct{}, hello func() Hello) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: farmPort})
	if err != nil {
		return err
	}
	go func() {
		<-stop
		conn.Close()
	}()
	go func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				select {
				case <-stop:
					return
				default:
				}
				time.Sleep(100 * time.Millisecond)
				continue
			}
			if strings.TrimSpace(string(buf[:n])) != discoverMsg || !isPrivateIP(addr.IP) {
				continue
			}
			b, _ := json.Marshal(hello())
			conn.WriteToUDP(b, addr)
		}
	}()
	return nil
}

// Found is a server that answered discovery, at an address where its
// certificate matches the fingerprint it announced.
type Found struct {
	Addr  string
	Hello Hello
}

// discoverServers asks the LAN and returns every server that answered within
// the timeout. Nothing is trusted yet: the caller compares the fingerprint
// with the farm this computer joined (or asks the user to join).
func discoverServers(timeout time.Duration) []Found {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil
	}
	defer conn.Close()
	targets := []net.IP{net.IPv4bcast}
	targets = append(targets, broadcastAddrs()...)
	for _, t := range targets {
		conn.WriteToUDP([]byte(discoverMsg), &net.UDPAddr{IP: t, Port: farmPort})
	}
	conn.SetReadDeadline(time.Now().Add(timeout))
	buf := make([]byte, 4096)
	seen := map[string]bool{}
	var res []Found
	for {
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			return res
		}
		var h Hello
		if json.Unmarshal(buf[:n], &h) != nil || h.App != "renderranch" {
			continue
		}
		if h.Proto != protoVersion {
			noteMismatch(h)
			continue
		}
		if len(h.Fingerprint) != 64 || seen[h.Fingerprint] {
			continue
		}
		port := h.Port
		if port <= 0 || port > 65535 {
			port = farmPort
		}
		cands := append([]string{addr.IP.String()}, h.Addresses...)
		for _, ip := range cands {
			if parsed := net.ParseIP(ip); parsed == nil || !isPrivateIP(parsed) {
				continue
			}
			hp := net.JoinHostPort(ip, fmt.Sprint(port))
			if check, err := fetchHello(hp, h.Fingerprint); err == nil && check.ServerID == h.ServerID {
				seen[h.Fingerprint] = true
				res = append(res, Found{Addr: hp, Hello: check})
				break
			}
		}
	}
}

var (
	mismatchMu sync.Mutex
	mismatch   string
	mismatchAt time.Time
)

// noteMismatch remembers a server running another version of the app, to say so.
func noteMismatch(h Hello) {
	mismatchMu.Lock()
	mismatch = fmt.Sprintf("A server on the network (%q) says it runs RenderRanch %s; this computer runs %s. Server and workers need the same version: each copy updates itself, or update it from the RenderRanch page on GitHub.", cleanName(h.Name), cleanName(h.Version), Version)
	mismatchAt = time.Now()
	mismatchMu.Unlock()
}

func versionMismatch() string {
	mismatchMu.Lock()
	defer mismatchMu.Unlock()
	if time.Since(mismatchAt) < time.Minute {
		return mismatch
	}
	return ""
}

// fetchHello asks a server who it is, over TLS pinned to fingerprint.
func fetchHello(addr, fingerprint string) (Hello, error) {
	var h Hello
	c := pinnedClient(fingerprint, 5*time.Second)
	resp, err := c.Get("https://" + addr + "/rr/api/hello")
	if err != nil {
		return h, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return h, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&h)
	if err == nil && h.Fingerprint != fingerprint {
		err = fmt.Errorf("fingerprint mismatch")
	}
	return h, err
}

// probeServer reads the certificate a server at addr presents (used for an
// address typed by hand, before joining).
func probeServer(addr string) (Hello, error) {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13})
	if err != nil {
		return Hello{}, err
	}
	certs := conn.ConnectionState().PeerCertificates
	conn.Close()
	if len(certs) == 0 {
		return Hello{}, fmt.Errorf("no certificate")
	}
	return fetchHello(addr, certFingerprint(certs[0].Raw))
}

func broadcastAddrs() []net.IP {
	var res []net.IP
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip := ipn.IP.To4()
			mask := ipn.Mask
			if len(mask) == 16 {
				mask = mask[12:]
			}
			b := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				b[i] = ip[i] | ^mask[i]
			}
			res = append(res, b)
		}
	}
	return res
}

var privateNets = func() []*net.IPNet {
	var res []*net.IPNet
	for _, c := range []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "::1/128", "fc00::/7", "fe80::/10"} {
		_, n, err := net.ParseCIDR(c)
		if err == nil {
			res = append(res, n)
		}
	}
	return res
}()

// isPrivateIP: the farm only talks to the local network (and Tailscale-style CGNAT).
func isPrivateIP(ip net.IP) bool {
	for _, n := range privateNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// lanAddresses lists this computer's IPv4 addresses, for the "connect by hand" hint.
func lanAddresses() []string {
	var res []string
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && isPrivateIP(ipn.IP) && !ipn.IP.IsLinkLocalUnicast() {
				res = append(res, ipn.IP.String())
			}
		}
	}
	// Home networks first (192.168.x, 10.x), VPN-style addresses last.
	rank := func(ip string) int {
		switch {
		case strings.HasPrefix(ip, "192.168."):
			return 0
		case strings.HasPrefix(ip, "10."):
			return 1
		case strings.HasPrefix(ip, "172."):
			return 2
		}
		return 3
	}
	sort.SliceStable(res, func(i, j int) bool { return rank(res[i]) < rank(res[j]) })
	if len(res) == 0 {
		log.Printf("no LAN address found")
	}
	return res
}
