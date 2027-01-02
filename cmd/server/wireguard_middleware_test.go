// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openchami/metadata-service/pkg/wireguard"
	"github.com/spf13/viper"
)

// TestWireGuardOnlyMiddlewareWithValidIP tests in-network access passes through.
func TestWireGuardOnlyMiddlewareWithValidIP(t *testing.T) {
	_, network, _ := net.ParseCIDR("100.97.0.0/16")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("allowed")); err != nil {
			t.Fatalf("write response: %v", err)
		}
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "100.97.1.5:1234"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for in-network IP, got %d", w.Code)
	}
	if body := w.Body.String(); body != "allowed" {
		t.Fatalf("expected 'allowed', got %s", body)
	}
}

// TestWireGuardOnlyMiddlewareWithInvalidIP tests out-of-network access denied.
func TestWireGuardOnlyMiddlewareWithInvalidIP(t *testing.T) {
	_, network, _ := net.ParseCIDR("100.97.0.0/16")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-network IP, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareWithNilController allows all when controller is nil.
func TestWireGuardOnlyMiddlewareWithNilController(t *testing.T) {
	handler := wireGuardOnlyMiddleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "1.2.3.4:5678"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 when controller is nil, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareEdgeCaseLocalhost tests localhost access.
func TestWireGuardOnlyMiddlewareEdgeCaseLocalhost(t *testing.T) {
	_, network, _ := net.ParseCIDR("127.0.0.0/8")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for localhost in allowed network, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareIPv6 tests IPv6 address handling.
func TestWireGuardOnlyMiddlewareIPv6(t *testing.T) {
	_, network, _ := net.ParseCIDR("2001:db8::/32")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "[2001:db8::1]:8080"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for IPv6 in allowed network, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareRejectsIPv6OutOfNetwork tests IPv6 rejection.
func TestWireGuardOnlyMiddlewareRejectsIPv6OutOfNetwork(t *testing.T) {
	_, network, _ := net.ParseCIDR("2001:db8::/32")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "[2001:db9::1]:8080"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for IPv6 out-of-network, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareInvalidRemoteAddr tests handling of malformed RemoteAddr.
func TestWireGuardOnlyMiddlewareInvalidRemoteAddr(t *testing.T) {
	_, network, _ := net.ParseCIDR("100.97.0.0/16")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "not-an-ip"
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid IP, got %d", w.Code)
	}
}

// TestWireGuardOnlyMiddlewareNetworkBoundary tests exact network boundaries.
func TestWireGuardOnlyMiddlewareNetworkBoundary(t *testing.T) {
	_, network, _ := net.ParseCIDR("192.168.0.0/24")
	ctrl := &wireguard.Controller{Network: *network}

	handler := wireGuardOnlyMiddleware(ctrl)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Test network address (allowed)
	req := httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "192.168.0.0:1234"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for network address, got %d", w.Code)
	}

	// Test broadcast address (allowed)
	req = httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "192.168.0.255:1234"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for broadcast address, got %d", w.Code)
	}

	// Test just outside network (denied)
	req = httptest.NewRequest("GET", "/test", nil)
	req.RemoteAddr = "192.168.1.0:1234"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for IP outside network, got %d", w.Code)
	}
}

// TestWireGuardOnlyLeavesEnrollmentReachable drives the real route registration:
// a node has no tunnel yet when it calls /wg-init.
func TestWireGuardOnlyLeavesEnrollmentReachable(t *testing.T) {
	_, network, err := net.ParseCIDR("100.97.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	viper.Reset()
	viper.Set("wireguard_only", true)
	previousMock, previousHealth, previousWG, previousNew := mockSMD, currentSMDHealth, currentWGController, newWireGuardController
	mockSMD = true
	newWireGuardController = func() *wireguard.Controller { return &wireguard.Controller{Network: *network} }
	t.Cleanup(func() {
		viper.Reset()
		mockSMD, currentSMDHealth, currentWGController, newWireGuardController = previousMock, previousHealth, previousWG, previousNew
	})
	cfg := DefaultConfig()
	cfg.TrustedProxyCIDRs = []string{"192.0.2.10/32"}
	router := newFeatureRouterWithConfig(t, cfg, registerCustomServerIntegrations)

	const node, tunnel, proxy = "10.252.0.26:1234", "100.97.0.9:1234", "192.0.2.10:1234"
	for _, tc := range []struct {
		name, method, path, peer string
		want                     int
	}{
		// The empty body is rejected by the handler, so the request got through.
		{"enrollment outside the tunnel", http.MethodPost, "/wg-init", node, http.StatusBadRequest},
		{"enrollment through a proxy", http.MethodPost, "/wg-init", proxy, http.StatusForbidden},
		{"meta-data outside the tunnel", http.MethodGet, "/meta-data", node, http.StatusForbidden},
		{"group file outside the tunnel", http.MethodGet, "/compute.yaml", node, http.StatusForbidden},
		{"phone-home outside the tunnel", http.MethodPost, "/phone-home/x1000c0s0b0n0", node, http.StatusForbidden},
		{"API outside the tunnel", http.MethodGet, "/groups", node, http.StatusForbidden},
		{"API through the tunnel", http.MethodGet, "/groups", tunnel, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.RemoteAddr = tc.peer
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body)
			}
		})
	}
}
