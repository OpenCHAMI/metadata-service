// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/metadata-service/internal/requestip"
	"github.com/openchami/metadata-service/internal/storage"
	"github.com/openchami/metadata-service/pkg/notifications"
)

func TestPhoneHomeOutsideTunnelCannotDeletePeer(t *testing.T) {
	initTestStorageBackend(t)
	controller := newTestWireGuardController(t)
	const uid = "wireguardpeer-victim"
	saveWireGuardPeerFixture(t, uid, "node-victim", testPublicKeyA, "100.97.0.8/32")
	router := chi.NewRouter()
	registerWireGuardRoutes(router, controller, nil)
	registerPhoneHomeRoute(router, controller, nil)
	request := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	request.RemoteAddr = "192.0.2.5:1234"
	request.Header.Set("X-Forwarded-For", "100.97.0.8")
	request.Header.Set("Forwarded", "for=100.97.0.8")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("expected report-only 200, got %d: %s", response.Code, response.Body.String())
	}
	if _, err := storage.LoadWireGuardPeer(context.Background(), uid); err != nil {
		t.Fatalf("outside caller removed peer: %v", err)
	}
}

func TestPhoneHomeCannotDeleteAnotherTunnelPeer(t *testing.T) {
	initTestStorageBackend(t)
	controller := newTestWireGuardController(t)
	const uid = "wireguardpeer-victim"
	saveWireGuardPeerFixture(t, uid, "node-victim", testPublicKeyA, "100.97.0.8/32")
	router := chi.NewRouter()
	registerWireGuardRoutes(router, controller, nil)
	registerPhoneHomeRoute(router, controller, nil)
	request := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	request.RemoteAddr = "100.97.0.9:1234"
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("expected ownership rejection, got %d: %s", response.Code, response.Body.String())
	}
	if _, err := storage.LoadWireGuardPeer(context.Background(), uid); err != nil {
		t.Fatalf("another peer was removed: %v", err)
	}
}

func TestPhoneHomeLoopbackProxyCannotRemovePeer(t *testing.T) {
	initTestStorageBackend(t)
	bus := newNotificationCapture(t)
	controller := newTestWireGuardController(t)
	const uid = "wireguardpeer-victim"
	saveWireGuardPeerFixture(t, uid, "node-victim", testPublicKeyA, "100.97.0.8/32")
	router := chi.NewRouter()
	trustProxy, err := requestip.TrustProxies([]string{"127.0.0.1/32", "::1/128"})
	if err != nil {
		t.Fatal(err)
	}
	router.Use(trustProxy)
	registerPhoneHomeRoute(router, controller, nil)
	backend := httptest.NewServer(router)
	defer backend.Close()
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	defer proxy.Close()
	for _, address := range []string{backend.URL, proxy.URL} {
		req, err := http.NewRequest(http.MethodPost, address+"/phone-home/"+uid, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", "100.97.0.8")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("body read=%v close=%v", readErr, closeErr)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("got %d", response.StatusCode)
		}
	}
	if _, err := storage.LoadWireGuardPeer(context.Background(), uid); err != nil {
		t.Fatalf("peer removed by forwarded address: %v", err)
	}
	if len(bus.snapshot()) != 2 {
		t.Fatalf("expected two report events, got %d", len(bus.snapshot()))
	}
}

func TestPhoneHomeTrustedProxyInsideVPNReportsWithoutRemovingPeer(t *testing.T) {
	initTestStorageBackend(t)
	bus := newNotificationCapture(t)
	controller := newTestWireGuardController(t)
	const (
		uid     = "wireguardpeer_01jz0000000000000000000000"
		peerIP  = "100.97.0.8"
		allowed = peerIP + "/32"
	)
	saveWireGuardPeerFixture(t, uid, "node-1", testPublicKeyA, allowed)
	if err := controller.UpsertPeer(uid, testPublicKeyA, allowed); err != nil {
		t.Fatal(err)
	}
	trustProxy, err := requestip.TrustProxies([]string{allowed})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Use(trustProxy)
	registerPhoneHomeRoute(router, controller, nil)
	request := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	request.RemoteAddr = peerIP + ":1234"
	request.Header.Set("X-Forwarded-For", "192.0.2.9")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("expected report-only 200, got %d: %s", response.Code, response.Body.String())
	}
	if _, err := storage.LoadWireGuardPeer(context.Background(), uid); err != nil {
		t.Fatalf("proxied report changed peer intent: %v", err)
	}
	if _, active := controller.GetPeerVPNIP(uid); !active {
		t.Fatal("proxied report changed active peer")
	}
	event := capturedEvent(t, bus, notifications.PhoneHomeReceived)
	var receipt notifications.PhoneHome
	if err := event.DataAs(&receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.IdentityBasis != "reported" || receipt.TransportIP != peerIP || receipt.PeerUID != "" {
		t.Fatalf("unexpected proxy attribution: %+v", receipt)
	}
	if len(bus.snapshot()) != 1 {
		t.Fatal("proxied report must only emit a receipt")
	}
}

func TestPhoneHomeInactivePeerCannotRequestShutdown(t *testing.T) {
	initTestStorageBackend(t)
	controller := newTestWireGuardController(t)
	const uid = "wireguardpeer-inactive"
	saveWireGuardPeerFixture(t, uid, "node-inactive", testPublicKeyA, "100.97.0.8/32")
	router := chi.NewRouter()
	registerPhoneHomeRoute(router, controller, nil)
	request := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	request.RemoteAddr = "100.97.0.8:1234"
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("inactive peer authorized cleanup: %d", response.Code)
	}
	if _, err := storage.LoadWireGuardPeer(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
}

func TestPhoneHomeKeepsPeerWhoseAssignmentChanged(t *testing.T) {
	initTestStorageBackend(t)
	controller := newTestWireGuardController(t)
	const (
		uid        = "wireguardpeer-owned"
		originalIP = "100.97.0.8"
		reassigned = "100.97.0.9/32"
	)
	ctx := t.Context()
	saveWireGuardPeerFixture(t, uid, "node-1", testPublicKeyA, originalIP+"/32")
	if err := controller.UpsertPeer(uid, testPublicKeyA, originalIP+"/32"); err != nil {
		t.Fatal(err)
	}
	observed, err := storage.LoadWireGuardPeer(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	saveWireGuardPeerFixture(t, uid, "node-1", testPublicKeyB, reassigned)
	_, err = deletePhoneHomePeer(ctx, controller, net.ParseIP(originalIP), uid, observed)
	if !errors.Is(err, errPhoneHomePeerOwnership) {
		t.Fatalf("delete after reassignment = %v, want ownership error", err)
	}
	current, err := storage.LoadWireGuardPeer(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if current.Spec.AllowedIP != reassigned {
		t.Fatalf("assignment = %q, want %q", current.Spec.AllowedIP, reassigned)
	}
}
