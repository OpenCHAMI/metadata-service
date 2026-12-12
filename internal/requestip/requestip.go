// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

// Package requestip separates the HTTP transport peer from proxy-reported identity.
package requestip

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
)

type proxyKey struct{}

// Peer returns the address of the direct transport peer.
func Peer(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, _ := netip.ParseAddr(host)
	return ip.Unmap()
}

// ViaProxy reports whether the transport peer is a configured reverse proxy.
func ViaProxy(r *http.Request) bool {
	proxied, _ := r.Context().Value(proxyKey{}).(bool)
	return proxied
}

// Client returns the resolved client IP, or an empty string if the transport
// address or the trusted proxy's forwarding chain does not identify a client.
func Client(r *http.Request) string {
	if ViaProxy(r) {
		return middleware.GetClientIP(r.Context())
	}
	if ip := Peer(r); ip.IsValid() {
		return ip.WithZone("").String()
	}
	return ""
}

// TrustProxies accepts X-Forwarded-For only from configured transport peers.
// It leaves RemoteAddr available for access checks that require a direct peer.
func TrustProxies(cidrs []string) (func(http.Handler) http.Handler, error) {
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	xffCIDRs := make([]string, 0, len(cidrs))
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(cidr))
		if err != nil || prefix.Bits() == 0 || prefix.Addr().Is4In6() {
			return nil, fmt.Errorf("invalid trusted_proxy_cidrs entry %q: use a specific IPv4 or IPv6 CIDR", cidr)
		}
		prefix = prefix.Masked()
		prefixes = append(prefixes, prefix)
		xffCIDRs = append(xffCIDRs, prefix.String())
	}
	if len(prefixes) == 0 {
		return func(next http.Handler) http.Handler { return next }, nil
	}

	forwarded := middleware.ClientIPFromXFF(xffCIDRs...)
	return func(next http.Handler) http.Handler {
		viaProxy := forwarded(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer := Peer(r)
			for _, prefix := range prefixes {
				if prefix.Contains(peer) {
					viaProxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyKey{}, true)))
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}
