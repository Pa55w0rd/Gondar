package server

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Trusted proxies are a deployment setting, never a request-controlled setting.
// A malformed list fails closed as a whole rather than widening part of the list.
func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if len(raw) > 4096 {
		return nil, fmt.Errorf("可信代理配置过长")
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 64 {
		return nil, fmt.Errorf("可信代理最多 64 项")
	}
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			addr, addrErr := netip.ParseAddr(part)
			if addrErr != nil || addr.Zone() != "" {
				return nil, fmt.Errorf("可信代理须为 IP 或 CIDR")
			}
			addr = addr.Unmap()
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		} else if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return nil, fmt.Errorf("IPv4 映射代理网段无效")
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

func forwardedClientIP(r *http.Request, proxies []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.WithZone("").Unmap()
	trusted := func(addr netip.Addr) bool {
		for _, prefix := range proxies {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	if !trusted(peer) {
		return peer.String()
	}
	// Multiple header lines form one chain. Walk from the actual peer towards
	// the client and stop at the first untrusted hop; a forged left prefix loses.
	xff := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
	if xff != "" {
		if len(xff) > 4096 {
			return peer.String()
		}
		parts := strings.Split(xff, ",")
		if len(parts) > 64 {
			return peer.String()
		}
		current := peer
		for i := len(parts) - 1; i >= 0 && trusted(current); i-- {
			addr, parseErr := netip.ParseAddr(strings.TrimSpace(parts[i]))
			if parseErr != nil || addr.Zone() != "" {
				return peer.String()
			}
			current = addr.Unmap()
		}
		return current.String()
	}
	if values := r.Header.Values("X-Real-IP"); len(values) == 1 {
		addr, parseErr := netip.ParseAddr(strings.TrimSpace(values[0]))
		if parseErr == nil && addr.Zone() == "" {
			return addr.Unmap().String()
		}
	}
	return peer.String()
}
