// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC

package reconcilers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"reflect"
	"strings"

	"github.com/openchami/fabrica/pkg/reconcile"
	v1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/pkg/notifications"
	"github.com/openchami/metadata-service/pkg/wireguard"
)

const (
	wireGuardPeerPhaseReady    = "Ready"
	wireGuardPeerPhaseError    = "Error"
	wireGuardPeerPhaseDegraded = "Degraded"
)

// WireGuardPeerController captures the controller methods used by the reconciler.
type WireGuardPeerController interface {
	UpsertPeer(peerID, publicKey, allowedIP string) error
	RemovePeerByID(peerID string) error
}

// WireGuardPeerReconciler reconciles WireGuardPeer resources into WireGuard device state.
type WireGuardPeerReconciler struct {
	reconcile.BaseReconciler
	controller WireGuardPeerController
}

// NewWireGuardPeerReconciler builds a WireGuardPeer reconciler instance.
func NewWireGuardPeerReconciler(client reconcile.ClientInterface, controller WireGuardPeerController) *WireGuardPeerReconciler {
	return &WireGuardPeerReconciler{
		BaseReconciler: reconcile.BaseReconciler{Client: client},
		controller:     controller,
	}
}

// GetResourceKind returns the resource kind this reconciler handles.
func (r *WireGuardPeerReconciler) GetResourceKind() string {
	return "WireGuardPeer"
}

// Reconcile applies a WireGuardPeer intent to the WireGuard controller.
func (r *WireGuardPeerReconciler) Reconcile(ctx context.Context, resource interface{}) (reconcile.Result, error) {
	peer, err := decodeWireGuardPeer(resource)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("decode WireGuardPeer: %w", err)
	}

	publicKey, err := wireguard.NormalizePublicKey(peer.Spec.PublicKey)
	if err != nil {
		return reconcile.Result{}, r.updateStatus(ctx, peer, wireGuardPeerPhaseError, err.Error(), false)
	}
	if _, _, err := net.ParseCIDR(peer.Spec.AllowedIP); err != nil {
		return reconcile.Result{}, r.updateStatus(ctx, peer, wireGuardPeerPhaseError, fmt.Sprintf("invalid allowed_ip %q: %v", peer.Spec.AllowedIP, err), false)
	}

	if !r.controllerConfigured() {
		if err := r.updateStatus(ctx, peer, wireGuardPeerPhaseDegraded, "wireguard controller not configured; reconcile skipped", false); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{}, nil
	}

	if err := r.controller.UpsertPeer(peer.Metadata.UID, publicKey, peer.Spec.AllowedIP); err != nil {
		statusErr := r.updateStatus(ctx, peer, wireGuardPeerPhaseError, fmt.Sprintf("failed to upsert peer: %v", err), false)
		if statusErr != nil {
			return reconcile.Result{}, fmt.Errorf("upsert peer: %w (status update failed: %v)", err, statusErr)
		}
		return reconcile.Result{}, fmt.Errorf("upsert peer: %w", err)
	}

	if err := r.updateStatus(ctx, peer, wireGuardPeerPhaseReady, "wireguard peer reconciled", true); err != nil {
		return reconcile.Result{}, err
	}

	return reconcile.Result{}, nil
}

// Delete removes a WireGuard peer from controller state.
func (r *WireGuardPeerReconciler) Delete(ctx context.Context, uid string) error {
	if uid == "" {
		return nil
	}
	details := notifications.ShutdownFromContext(ctx, uid)
	details.Outcome = "skipped_controller_disabled"
	var removeErr error
	if r.controllerConfigured() {
		removeErr = r.controller.RemovePeerByID(uid)
		switch {
		case removeErr == nil:
			details.Outcome = "removed"
		case isPeerNotFound(removeErr):
			details.Outcome = "already_absent"
			removeErr = nil
		default:
			details.Outcome = "failed"
		}
	}
	if _, err := notifications.Emit(ctx, notifications.WireGuardShutdown, "wireguardpeers/"+uid, details); err != nil {
		log.Printf("WireGuard shutdown notification enqueue failed: %v", err)
	}
	if removeErr != nil {
		return fmt.Errorf("remove peer %q: %w", uid, removeErr)
	}
	return nil
}

func (r *WireGuardPeerReconciler) updateStatus(ctx context.Context, peer *v1.WireGuardPeer, phase, message string, ready bool) error {
	peer.Status.Phase = phase
	peer.Status.Message = message
	peer.Status.Ready = ready
	if peer.APIVersion != "" {
		peer.Status.Version = peer.APIVersion
	} else {
		peer.Status.Version = "v1"
	}

	if err := r.UpdateStatus(ctx, peer); err != nil {
		return fmt.Errorf("update status for WireGuardPeer %s: %w", peer.Metadata.UID, err)
	}
	return nil
}

func decodeWireGuardPeer(resource interface{}) (*v1.WireGuardPeer, error) {
	switch typed := resource.(type) {
	case *v1.WireGuardPeer:
		return typed, nil
	case v1.WireGuardPeer:
		peer := typed
		return &peer, nil
	case []byte:
		var peer v1.WireGuardPeer
		if err := json.Unmarshal(typed, &peer); err != nil {
			return nil, err
		}
		return &peer, nil
	default:
		return nil, fmt.Errorf("unsupported resource type %T", resource)
	}
}

func isPeerNotFound(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "peer not found")
}

func (r *WireGuardPeerReconciler) controllerConfigured() bool {
	if r.controller == nil {
		return false
	}

	value := reflect.ValueOf(r.controller)
	switch value.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		return !value.IsNil()
	default:
		return true
	}
}
