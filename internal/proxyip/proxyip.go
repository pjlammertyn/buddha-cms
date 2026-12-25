package proxyip

import (
	"net"
	"net/http"
	"strings"
)

var defaultTrustedProxies = parseCIDRs([]string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
})

func parseCIDRs(cidrs []string) []*net.IPNet {
	var out []*net.IPNet
	for _, entry := range cidrs {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			out = append(out, network)
		}
	}
	return out
}

// DefaultTrustedProxies returns a copy of the default private and loopback CIDR ranges
// trusted for forwarding headers when TRUSTED_PROXIES is unset.
func DefaultTrustedProxies() []*net.IPNet {
	out := make([]*net.IPNet, len(defaultTrustedProxies))
	copy(out, defaultTrustedProxies)
	return out
}

// ParseTrustedProxies parses a comma-separated list of proxy CIDRs or IP addresses.
// When raw is empty, DefaultTrustedProxies() is returned; "none" trusts no proxies;
// if raw is non-empty but contains zero valid entries, DefaultTrustedProxies() is returned.
func ParseTrustedProxies(raw string) []*net.IPNet {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultTrustedProxies()
	}
	if strings.EqualFold(trimmed, "none") {
		return []*net.IPNet{}
	}
	parsed := parseCIDRs(strings.Split(trimmed, ","))
	if len(parsed) == 0 {
		return DefaultTrustedProxies()
	}
	return parsed
}

// ParseAllowedIPs parses a comma-separated list of allowed IP addresses or CIDRs.
// Fail-closed: returns nil when raw is empty or yields zero valid IP/CIDR entries.
func ParseAllowedIPs(raw string) []*net.IPNet {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parsed := parseCIDRs(strings.Split(trimmed, ","))
	if len(parsed) == 0 {
		return nil
	}
	return parsed
}

// IsTrusted reports whether ip falls within any network in trusted.
func IsTrusted(ip net.IP, trusted []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network != nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

func remoteHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return strings.TrimSpace(h)
	}
	return host
}

// IsTrustedPeer reports whether the immediate TCP peer (r.RemoteAddr) is in trusted.
func IsTrustedPeer(r *http.Request, trusted []*net.IPNet) bool {
	host := remoteHost(r)
	if host == "" {
		return false
	}
	return IsTrusted(net.ParseIP(host), trusted)
}

// ClientIP extracts the client IP from r, honoring forwarding headers only when the
// immediate TCP peer is in trusted. CF-Connecting-IP is honored only when trustCF is true.
func ClientIP(r *http.Request, trusted []*net.IPNet, trustCF bool) string {
	if r == nil {
		return ""
	}
	host := remoteHost(r)
	remoteIP := net.ParseIP(host)
	if remoteIP == nil || !IsTrusted(remoteIP, trusted) {
		return host
	}

	// 1. Cloudflare (opt-in only: must restrict origin ingress to Cloudflare IPs)
	if trustCF {
		if raw := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); raw != "" {
			if ip := net.ParseIP(raw); ip != nil {
				return ip.String()
			}
		}
	}
	// 2. Nginx / Caddy / Traefik single-IP header
	if raw := strings.TrimSpace(r.Header.Get("X-Real-IP")); raw != "" {
		if ip := net.ParseIP(raw); ip != nil {
			return ip.String()
		}
	}
	// 3. X-Forwarded-For: walk right-to-left and pick the rightmost valid non-trusted IP.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		var leftmostValid net.IP
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			ip := net.ParseIP(candidate)
			if ip == nil {
				continue
			}
			leftmostValid = ip
			if !IsTrusted(ip, trusted) {
				return ip.String()
			}
		}
		if leftmostValid != nil {
			return leftmostValid.String()
		}
	}
	return host
}

// IsHTTPS reports whether r arrived directly over TLS or via a trusted proxy that set
// X-Forwarded-Proto: https. Untrusted peers cannot spoof HTTPS via X-Forwarded-Proto.
func IsHTTPS(r *http.Request, trusted []*net.IPNet) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if !IsTrustedPeer(r, trusted) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}
