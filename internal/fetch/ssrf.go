package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	// ErrBlockedScheme is returned when a URL uses a scheme other than http or https.
	ErrBlockedScheme = errors.New("blocked URL scheme: only http and https are allowed")
	// ErrBlockedHost is returned when a URL resolves to a disallowed/private IP address.
	ErrBlockedHost = errors.New("blocked host: private, loopback, link-local, or metadata IP addresses are disallowed")
)

var extraBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),   // Carrier-grade NAT / shared address space
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // Reserved
	netip.MustParsePrefix("169.254.0.0/16"),  // IPv4 link-local & cloud metadata
	netip.MustParsePrefix("fe80::/10"),       // IPv6 link-local
	netip.MustParsePrefix("fc00::/7"),        // IPv6 unique local
	netip.MustParsePrefix("2001:db8::/32"),   // IPv6 documentation
}

// ValidateURL checks that the raw URL is a valid http(s) URL with a non-empty host.
func ValidateURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: %q", ErrBlockedScheme, u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("invalid URL: missing host")
	}
	return u, nil
}

// IsDisallowedIP reports whether ip is loopback, private, link-local, multicast,
// unspecified, or inside reserved/metadata address ranges.
func IsDisallowedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	for _, p := range extraBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// NewSafeTransport returns an *http.Transport that validates resolved IPs at
// dial time to mitigate SSRF and DNS rebinding attacks. When allowPrivate is
// true, private/loopback IPs are permitted (for local development/testing).
func NewSafeTransport(allowPrivate bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(
			ctx context.Context,
			network string,
			addr string,
		) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid dial address %q: %w", addr, err)
			}

			// If host is an IP literal, validate directly.
			if ip := net.ParseIP(host); ip != nil {
				if !allowPrivate && IsDisallowedIP(ip) {
					return nil, fmt.Errorf("%w: %s", ErrBlockedHost, ip.String())
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			}

			// Resolve host via DNS and dial the first allowed IP directly
			// (preventing DNS rebinding between check and connect).
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve host %q: %w", host, err)
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses found for host %q", host)
			}

			var lastErr error
			for _, ipAddr := range ips {
				if !allowPrivate && IsDisallowedIP(ipAddr.IP) {
					return nil, fmt.Errorf("%w: %s resolved to %s", ErrBlockedHost, host, ipAddr.IP.String())
				}
			}
			for _, ipAddr := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}
