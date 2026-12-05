// Package discovery lets agents find the console on the LAN (PRD §21).
//
// The console broadcasts a small JSON beacon over UDP every few seconds; an
// agent with no configured server listens for one. Discovery only finds the
// address: enrolling still needs an enrollment token, and agents should be
// given the console's certificate fingerprint for a trusted first contact.
package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"
)

// DefaultPort is the UDP port beacons are sent to.
const DefaultPort = 8081

const service = "proctornode-console"

// Beacon is the broadcast payload.
type Beacon struct {
	Service     string `json:"service"`
	Version     int    `json:"version"`
	Scheme      string `json:"scheme"` // https | http
	Port        int    `json:"port"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Found is a console located by Listen.
type Found struct {
	URL         string // e.g. https://192.168.10.10:8443
	Fingerprint string
}

// Broadcast sends b every interval to the limited broadcast address and to
// each interface's directed broadcast address, until ctx ends.
func Broadcast(ctx context.Context, udpPort int, b Beacon, interval time.Duration, log *slog.Logger) error {
	b.Service, b.Version = service, 1
	payload, err := json.Marshal(b)
	if err != nil {
		return err
	}
	lc := net.ListenConfig{Control: enableBroadcast}
	pc, err := lc.ListenPacket(ctx, "udp4", ":0")
	if err != nil {
		return fmt.Errorf("discovery socket: %w", err)
	}
	defer pc.Close()

	t := time.NewTicker(interval)
	defer t.Stop()
	warned := false
	for {
		var lastErr error
		sent := 0
		for _, addr := range broadcastAddrs() {
			if _, err := pc.WriteTo(payload, &net.UDPAddr{IP: addr, Port: udpPort}); err != nil {
				lastErr = err
			} else {
				sent++
			}
		}
		if sent == 0 && lastErr != nil && !warned {
			log.Warn("discovery broadcast failing", "err", lastErr)
			warned = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// broadcastAddrs returns 255.255.255.255 plus every up, non-loopback IPv4
// interface's directed broadcast address (macOS sends the limited broadcast on
// one interface only).
func broadcastAddrs() []net.IP {
	out := []net.IP{net.IPv4bcast}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip, mask := ipn.IP.To4(), net.IP(ipn.Mask).To4()
			if mask == nil {
				continue
			}
			bc := make(net.IP, 4)
			for i := range bc {
				bc[i] = ip[i] | ^mask[i]
			}
			out = append(out, bc)
		}
	}
	return out
}

// Listen waits for the first valid beacon on udpPort.
func Listen(ctx context.Context, udpPort int) (Found, error) {
	return ListenFor(ctx, udpPort, nil)
}

// ListenFor waits for the first valid beacon that accept approves (nil
// accepts any), so another console on the LAN does not end the wait.
func ListenFor(ctx context.Context, udpPort int, accept func(Found) bool) (Found, error) {
	lc := net.ListenConfig{Control: enableBroadcast}
	pc, err := lc.ListenPacket(ctx, "udp4", ":"+strconv.Itoa(udpPort))
	if err != nil {
		return Found{}, fmt.Errorf("discovery listen: %w", err)
	}
	defer pc.Close()
	go func() { <-ctx.Done(); pc.Close() }()

	buf := make([]byte, 2048)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return Found{}, ctx.Err()
			}
			return Found{}, err
		}
		if f, err := parse(buf[:n], from); err == nil && (accept == nil || accept(f)) {
			return f, nil
		}
	}
}

func parse(b []byte, from net.Addr) (Found, error) {
	var bc Beacon
	if err := json.Unmarshal(b, &bc); err != nil {
		return Found{}, err
	}
	if bc.Service != service || bc.Port <= 0 || bc.Port > 65535 || (bc.Scheme != "https" && bc.Scheme != "http") {
		return Found{}, errors.New("not a proctornode beacon")
	}
	udp, ok := from.(*net.UDPAddr)
	if !ok {
		return Found{}, errors.New("unexpected address type")
	}
	host := net.JoinHostPort(udp.IP.String(), strconv.Itoa(bc.Port))
	return Found{URL: bc.Scheme + "://" + host, Fingerprint: bc.Fingerprint}, nil
}
