// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2025 OpenCHAMI a Series of LF Projects, LLC

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The phone-home reply travels back through the node's tunnel, so the event
// that removes the device peer must not fire before the reply is written.
func TestPhoneHomeRemovesThePeerOnlyAfterReplying(t *testing.T) {
	initTestStorageBackend(t)
	router := chi.NewRouter()
	controller := newTestWireGuardController(t)
	registerWireGuardRoutes(router, controller, nil)

	uid, err := wireGuardPeerUIDFromPublicKey(testPublicKeyA)
	if err != nil {
		t.Fatal(err)
	}
	saveWireGuardPeerFixture(t, uid, "node-a", testPublicKeyA, "100.97.0.8/32")

	var scheduled []func()
	oldSchedule, oldPublish := schedulePhoneHomeRemoval, publishWireGuardPeerDeleted
	defer func() { schedulePhoneHomeRemoval, publishWireGuardPeerDeleted = oldSchedule, oldPublish }()
	schedulePhoneHomeRemoval = func(f func()) { scheduled = append(scheduled, f) }
	published := 0
	publishWireGuardPeerDeleted = func(_ context.Context, gotUID, _ string, _ map[string]interface{}) error {
		if gotUID != uid {
			t.Errorf("deleted %s, want %s", gotUID, uid)
		}
		published++
		return nil
	}

	req := httptest.NewRequest(http.MethodPost, "/phone-home/"+uid, nil)
	req.RemoteAddr = "10.0.0.8:1234"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("phone-home: %d", w.Code)
	}
	if published != 0 {
		t.Fatal("the peer's delete event was published before the reply")
	}
	if len(scheduled) != 1 {
		t.Fatalf("scheduled %d removals, want 1", len(scheduled))
	}
	scheduled[0]()
	if published != 1 {
		t.Fatalf("published %d delete events after the grace period, want 1", published)
	}
}
