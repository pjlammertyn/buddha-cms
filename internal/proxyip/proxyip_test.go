package proxyip

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseTrustedProxiesAndAllowedIPs(t *testing.T) {
	defs := DefaultTrustedProxies()
	if len(defs) == 0 {
		t.Fatal("expected non-empty default trusted proxies")
	}
	if !IsTrusted(net.ParseIP("127.0.0.1"), defs) {
		t.Fatal("expected 127.0.0.1 trusted by default")
	}
	if IsTrusted(net.ParseIP("10.0.0.2"), defs) || IsTrusted(net.ParseIP("192.168.1.10"), defs) {
		t.Fatal("expected private RFC 1918 IPs untrusted by default")
	}
	if IsTrusted(net.ParseIP("198.51.100.10"), defs) {
		t.Fatal("expected public IP 198.51.100.10 untrusted by default")
	}

	if got := ParseTrustedProxies("none"); len(got) != 0 {
		t.Fatalf("expected empty slice for 'none', got %d entries", len(got))
	}
	single := ParseTrustedProxies("10.20.30.40")
	if len(single) != 1 || !IsTrusted(net.ParseIP("10.20.30.40"), single) || IsTrusted(net.ParseIP("127.0.0.1"), single) {
		t.Fatalf("unexpected single-IP parsed trusted proxies: %+v", single)
	}
	if got := ParseTrustedProxies("not-an-ip"); len(got) != 0 {
		t.Fatalf("expected fail-closed empty slice on invalid-only input, got %d", len(got))
	}

	// ParseAllowedIPs fails closed.
	if got := ParseAllowedIPs(""); got != nil {
		t.Fatalf("expected nil for empty allowed IPs, got %+v", got)
	}
	if got := ParseAllowedIPs("garbage"); got != nil {
		t.Fatalf("expected nil for invalid allowed IPs, got %+v", got)
	}
	if got := ParseAllowedIPs("203.0.113.5/32"); len(got) != 1 || !IsTrusted(net.ParseIP("203.0.113.5"), got) {
		t.Fatalf("unexpected allowed IPs: %+v", got)
	}
}

func TestClientIPAndIsHTTPS(t *testing.T) {
	trusted := DefaultTrustedProxies()

	// Untrusted peer cannot spoof forwarding headers or X-Forwarded-Proto.
	untrusted := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	untrusted.RemoteAddr = "198.51.100.10:4444"
	untrusted.Header.Set("X-Real-IP", "203.0.113.99")
	untrusted.Header.Set("X-Forwarded-For", "203.0.113.88")
	untrusted.Header.Set("CF-Connecting-IP", "203.0.113.77")
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := ClientIP(untrusted, trusted, true); got != "198.51.100.10" {
		t.Fatalf("expected untrusted peer IP 198.51.100.10, got %q", got)
	}
	if IsHTTPS(untrusted, trusted) {
		t.Fatal("expected IsHTTPS=false for untrusted peer spoofing X-Forwarded-Proto")
	}

	// Direct RFC 1918 peer cannot spoof forwarding headers or X-Forwarded-Proto under default loopback-only policy.
	privatePeer := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	privatePeer.RemoteAddr = "10.0.0.2:4444"
	privatePeer.Header.Set("X-Real-IP", "203.0.113.99")
	privatePeer.Header.Set("X-Forwarded-For", "203.0.113.88")
	privatePeer.Header.Set("X-Forwarded-Proto", "https")
	if got := ClientIP(privatePeer, trusted, true); got != "10.0.0.2" {
		t.Fatalf("expected RFC 1918 peer headers ignored by default, got %q", got)
	}
	if IsHTTPS(privatePeer, trusted) {
		t.Fatal("expected IsHTTPS=false for RFC 1918 peer spoofing X-Forwarded-Proto under default policy")
	}

	// Trusted peer honors X-Real-IP, X-Forwarded-For (right-to-left), CF only when opted in, and X-Forwarded-Proto.
	explicitTrusted := ParseTrustedProxies("127.0.0.0/8,10.0.0.0/8")
	tr := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	tr.RemoteAddr = "127.0.0.1:12345"
	tr.Header.Set("CF-Connecting-IP", "203.0.113.77")
	tr.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.5, 10.0.0.2")
	tr.Header.Set("X-Forwarded-Proto", "https")
	if got := ClientIP(tr, explicitTrusted, false); got != "203.0.113.5" {
		t.Fatalf("expected rightmost untrusted XFF 203.0.113.5, got %q", got)
	}
	if got := ClientIP(tr, explicitTrusted, true); got != "203.0.113.77" {
		t.Fatalf("expected CF-Connecting-IP 203.0.113.77 when trustCF=true, got %q", got)
	}
	if !IsHTTPS(tr, explicitTrusted) {
		t.Fatal("expected IsHTTPS=true for trusted peer with X-Forwarded-Proto: https")
	}

	// Direct TLS is always HTTPS even from untrusted peer.
	directTLS := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
	directTLS.RemoteAddr = "198.51.100.10:4444"
	directTLS.TLS = &tls.ConnectionState{}
	if !IsHTTPS(directTLS, trusted) {
		t.Fatal("expected IsHTTPS=true when r.TLS is non-nil")
	}
}
