// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package main

import (
	"net"
	"net/http"

	"github.com/openchami/metadata-service/internal/requestip"
	"github.com/openchami/metadata-service/pkg/wireguard"
)

// wireGuardOnlyMiddleware rejects requests whose client IP is not within the WireGuard network when enabled.
func wireGuardOnlyMiddleware(controller *wireguard.Controller) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if controller == nil {
				next.ServeHTTP(w, r)
				return
			}
			peer := requestip.Peer(r)
			if requestip.ViaProxy(r) || !controller.Network.Contains(net.IP(peer.AsSlice())) {
				http.Error(w, "wireguard-only access required", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func requireDirectWireGuardPeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestip.ViaProxy(r) || !requestip.Peer(r).IsValid() {
			http.Error(w, "direct connection required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
