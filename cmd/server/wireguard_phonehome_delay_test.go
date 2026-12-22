// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/openchami/fabrica/pkg/events"
	"github.com/openchami/metadata-service/internal/storage"
	"github.com/openchami/metadata-service/pkg/notifications"
	"github.com/openchami/metadata-service/pkg/reconcilers"
)

func TestPhoneHomeShutdownCorrelatesWithControllerResult(t *testing.T) {
	initTestStorageBackend(t)
	bus := newNotificationCapture(t)
	controller := newTestWireGuardController(t)
	const uid = "wireguardpeer_01jz0000000000000000000000"
	saveWireGuardPeerFixture(t, uid, "node-owned", testPublicKeyA, "100.97.0.8/32")
	if err := controller.UpsertPeer(uid, testPublicKeyA, "100.97.0.8/32"); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	registerPhoneHomeRoute(router, controller, nil)
	req := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	req.RemoteAddr = "100.97.0.8:1234"
	req.Header.Set("X-Forwarded-For", "192.0.2.99")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("got %d: %s", response.Code, response.Body.String())
	}
	receipt := capturedEvent(t, bus, notifications.PhoneHomeReceived)
	var receiptData notifications.PhoneHome
	if err := receipt.DataAs(&receiptData); err != nil {
		t.Fatal(err)
	}
	if receiptData.IdentityBasis != "wireguard_address" || receiptData.PeerUID != uid {
		t.Fatalf("unexpected receipt: %+v", receiptData)
	}
	if _, found := controller.GetPeerVPNIP(uid); !found {
		t.Fatal("receipt must not claim synchronous tunnel removal")
	}
	for _, e := range bus.snapshot() {
		if e.Type() == notifications.WireGuardShutdown {
			t.Fatal("shutdown event published before removal")
		}
	}
	runtime := &reconciliationRuntime{
		wireGuardController:     controller,
		wireGuardPeerReconciler: reconcilers.NewWireGuardPeerReconciler(storage.NewStorageClient(), controller),
	}
	deletion := capturedEvent(t, bus, "io.fabrica.wireguardpeer.deleted")
	var legacy events.ResourceChangeData
	if err := deletion.DataAs(&legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Metadata["phoneHomeID"] != uid {
		t.Fatal("legacy phoneHomeID metadata lost")
	}
	var scheduled []func()
	savedSchedule := schedulePhoneHomeRemoval
	t.Cleanup(func() { schedulePhoneHomeRemoval = savedSchedule })
	schedulePhoneHomeRemoval = func(remove func()) {
		scheduled = append(scheduled, remove)
	}
	if err := runtime.handleResourceEvent(context.Background(), deletion); err != nil {
		t.Fatal(err)
	}
	if _, found := controller.GetPeerVPNIP(uid); !found {
		t.Fatal("controller peer removed before the phone-home grace period")
	}
	if len(scheduled) != 1 {
		t.Fatalf("scheduled %d removals, want 1", len(scheduled))
	}
	scheduled[0]()
	if _, found := controller.GetPeerVPNIP(uid); found {
		t.Fatal("controller peer still present")
	}
	shutdown := capturedEvent(t, bus, notifications.WireGuardShutdown)
	var details notifications.Shutdown
	if err := shutdown.DataAs(&details); err != nil {
		t.Fatal(err)
	}
	if details.Outcome != "removed" || details.PeerUID != uid || details.Reason != "phone_home" || details.PhoneHomeEventID != receipt.ID() || details.RequestID != receiptData.RequestID {
		t.Fatalf("incorrect shutdown correlation: %+v", details)
	}
}
