// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

package main

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/events"
	"github.com/openchami/fabrica/pkg/fabrica"
	v1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/internal/storage"
	"github.com/openchami/metadata-service/pkg/wireguard"
)

// initTestEventBus starts the event bus through the generated feature loader
// path, as runServer does, and closes it when the test ends.
func initTestEventBus(t *testing.T) {
	t.Helper()

	previous := events.GetEventConfig()
	cleanup, err := initializeEventingAndReconciliation(DefaultConfig())
	if err != nil {
		t.Fatalf("initializeEventingAndReconciliation() failed: %v", err)
	}
	t.Cleanup(func() {
		cleanup()
		events.SetEventConfig(previous)
	})
}

func TestReconciliationRuntimeRequiresGeneratedEventBus(t *testing.T) {
	events.SetGlobalEventBus(nil)

	if _, err := initializeReconciliationRuntime(nil); err == nil || !strings.Contains(err.Error(), "event bus is not initialized") {
		t.Fatalf("expected missing event bus error, got %v", err)
	}
}

func TestReconciliationRuntimeStopLeavesGeneratedEventBusOpen(t *testing.T) {
	if err := storage.InitFileBackend(t.TempDir()); err != nil {
		t.Fatalf("InitFileBackend() failed: %v", err)
	}
	initTestEventBus(t)
	bus := events.GetGlobalEventBus()

	runtime, err := initializeReconciliationRuntime(nil)
	if err != nil {
		t.Fatalf("initializeReconciliationRuntime() failed: %v", err)
	}
	if runtime.eventBus != bus {
		t.Fatal("expected reconciliation runtime to subscribe to the generated event bus")
	}
	if err := runtime.Stop(); err != nil {
		t.Fatalf("runtime.Stop() failed: %v", err)
	}
	if events.GetGlobalEventBus() != bus {
		t.Fatal("runtime.Stop() must not replace the generated event bus")
	}
	if _, err := bus.Subscribe("**", func(context.Context, events.Event) error { return nil }); err != nil {
		t.Fatalf("generated event bus should remain usable after runtime.Stop(): %v", err)
	}
}

func TestReconciliationRuntimeStartsAndStops(t *testing.T) {
	if err := storage.InitFileBackend(t.TempDir()); err != nil {
		t.Fatalf("InitFileBackend() failed: %v", err)
	}
	initTestEventBus(t)

	runtime, err := initializeReconciliationRuntime(nil)
	if err != nil {
		t.Fatalf("initializeReconciliationRuntime() failed: %v", err)
	}

	if err := runtime.Stop(); err != nil {
		t.Fatalf("runtime.Stop() failed: %v", err)
	}
	// Stop should be idempotent.
	if err := runtime.Stop(); err != nil {
		t.Fatalf("runtime.Stop() second call failed: %v", err)
	}
}

func TestReconciliationRuntimeReconcilesExistingWireGuardPeersWithoutController(t *testing.T) {
	if err := storage.InitFileBackend(t.TempDir()); err != nil {
		t.Fatalf("InitFileBackend() failed: %v", err)
	}

	now := time.Now().UTC()
	peer := &v1.WireGuardPeer{
		APIVersion: "v1",
		Kind:       "WireGuardPeer",
		Metadata: fabrica.Metadata{
			UID:       "wireguardpeer-existing",
			Name:      "existing",
			CreatedAt: now,
			UpdatedAt: now,
		},
		Spec: v1.WireGuardPeerSpec{
			PublicKey: "8du8A89mlo7m1r8q4ScfGn6Af8Vx8gfX3E2qhW2C5VQ=",
			AllowedIP: "100.97.0.9/32",
		},
	}
	if err := storage.SaveWireGuardPeer(context.Background(), peer); err != nil {
		t.Fatalf("SaveWireGuardPeer() failed: %v", err)
	}
	initTestEventBus(t)

	runtime, err := initializeReconciliationRuntime(nil)
	if err != nil {
		t.Fatalf("initializeReconciliationRuntime() failed: %v", err)
	}
	defer func() {
		if stopErr := runtime.Stop(); stopErr != nil {
			t.Fatalf("runtime.Stop() failed: %v", stopErr)
		}
	}()

	updated, err := storage.LoadWireGuardPeer(context.Background(), peer.Metadata.UID)
	if err != nil {
		t.Fatalf("LoadWireGuardPeer() failed: %v", err)
	}
	if updated.Status.Phase != "Degraded" {
		t.Fatalf("expected degraded phase, got %q", updated.Status.Phase)
	}
	if updated.Status.Ready {
		t.Fatalf("expected non-ready status, got %+v", updated.Status)
	}
}

// Phone-home deletes the stored peer at once and the device peer later. If the
// service stops in between, the next start must finish the removal.
func TestReconciliationRuntimeRemovesPeersWithoutStoredResource(t *testing.T) {
	initTestStorageBackend(t)
	initTestEventBus(t)
	controller := newTestWireGuardController(t)
	const key = "8du8A89mlo7m1r8q4ScfGn6Af8Vx8gfX3E2qhW2C5VQ="
	saveWireGuardPeerFixture(t, "wireguardpeer-stored", "stored", key, "100.97.0.9/32")
	for id, ip := range map[string]string{
		"wireguardpeer-stored": "100.97.0.9/32",
		"wireguardpeer-gone":   "100.97.0.10/32",
		"wireguardpeer_gone":   "100.97.0.11/32",
		"10.0.0.7":             "100.97.0.12/32", // not from a resource
	} {
		if err := controller.UpsertPeer(id, "key-"+id, ip); err != nil {
			t.Fatal(err)
		}
	}

	runtime, err := initializeReconciliationRuntime(controller)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Stop() }()

	ids := controller.PeerIDs()
	sort.Strings(ids)
	if want := []string{"10.0.0.7", "wireguardpeer-stored"}; !slices.Equal(ids, want) {
		t.Fatalf("peers after start: %v, want %v", ids, want)
	}
}

func TestRunServerFailsWhenReconciliationRuntimeInitFails(t *testing.T) {
	origReconcileFn := newReconciliationRuntimeFn
	origRegisterFn := registerServerIntegrations
	newReconciliationRuntimeFn = func(_ *wireguard.Controller) (*reconciliationRuntime, error) {
		return nil, errors.New("forced runtime failure")
	}
	registerServerIntegrations = func(_ context.Context, _ chi.Router) error { return nil }
	defer func() {
		newReconciliationRuntimeFn = origReconcileFn
		registerServerIntegrations = origRegisterFn
		events.SetGlobalEventBus(nil)
	}()

	config = DefaultConfig()
	config.DataDir = t.TempDir()
	config.Host = "127.0.0.1"
	config.Port = 0

	err := serveHTTP(context.Background(), inboundSecurityConfig{InsecureDevelopment: true})
	if err == nil {
		t.Fatal("expected runServer to fail")
	}
	if !strings.Contains(err.Error(), "failed to initialize reconciliation runtime") {
		t.Fatalf("expected reconciliation runtime failure, got %v", err)
	}
}
