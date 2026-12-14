// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/openchami/fabrica/pkg/events"
	fabricaStorage "github.com/openchami/fabrica/pkg/storage"
	v1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/internal/requestip"
	"github.com/openchami/metadata-service/internal/storage"
	"github.com/openchami/metadata-service/pkg/notifications"
	"github.com/openchami/metadata-service/pkg/smdclient"
	"github.com/openchami/metadata-service/pkg/wireguard"
)

const maxPhoneHomeBody = 16 << 10

var errPhoneHomePeerOwnership = errors.New("phone-home does not own WireGuard peer")

func registerPhoneHomeRoute(r chi.Router, controller *wireguard.Controller, smd smdclient.SMDClient) {
	r.Post("/phone-home/{id}", func(w http.ResponseWriter, r *http.Request) {
		receipt, status, err := parsePhoneHome(w, r)
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		peerAddress := requestip.Peer(r)
		ip := net.IP(peerAddress.AsSlice())
		if peerAddress.IsValid() {
			receipt.TransportIP = peerAddress.String()
		}
		receipt.IdentityBasis = "reported"
		var peer *v1.WireGuardPeer
		if controller != nil && !requestip.ViaProxy(r) && controller.Network.Contains(ip) {
			peerUID, err := resolvePhoneHomePeerUID(r.Context(), receipt.NodeID, smd)
			if err != nil {
				http.Error(w, "unable to resolve WireGuard peer", http.StatusInternalServerError)
				return
			}
			peer, err = storage.LoadWireGuardPeer(r.Context(), peerUID)
			if err != nil && !errors.Is(err, fabricaStorage.ErrNotFound) {
				http.Error(w, "unable to load WireGuard peer", http.StatusInternalServerError)
				return
			}
			if peer != nil {
				if !phoneHomeOwnsPeer(controller, ip, peerUID, peer) {
					http.Error(w, errPhoneHomePeerOwnership.Error(), http.StatusForbidden)
					return
				}
				receipt.IdentityBasis = "wireguard_address"
				receipt.PeerUID = peerUID
			}
		}
		receiptID, emitErr := notifications.Emit(
			r.Context(), notifications.PhoneHomeReceived, "nodes/"+receipt.NodeID, receipt,
		)
		if emitErr != nil {
			log.Printf("Phone-home notification enqueue failed: %v", emitErr)
		}
		// A report received outside the caller's tunnel cannot request peer removal.
		if peer == nil {
			w.WriteHeader(http.StatusOK)
			return
		}
		if !events.AreLifecycleEventsEnabled() || events.GetGlobalEventBus() == nil {
			http.Error(w, "WireGuard shutdown eventing unavailable", http.StatusServiceUnavailable)
			return
		}
		peerUID := receipt.PeerUID
		removed, err := deletePhoneHomePeer(r.Context(), controller, ip, peerUID, peer)
		if err != nil {
			switch {
			case errors.Is(err, fabricaStorage.ErrNotFound):
				w.WriteHeader(http.StatusOK)
			case errors.Is(err, errPhoneHomePeerOwnership):
				http.Error(w, errPhoneHomePeerOwnership.Error(), http.StatusForbidden)
			default:
				http.Error(w, "unable to delete WireGuard peer intent", http.StatusInternalServerError)
			}
			return
		}
		details := notifications.Shutdown{
			Reason: "phone_home", RequestID: receipt.RequestID, PhoneHomeEventID: receiptID,
		}
		metadata := map[string]interface{}{"phoneHomeID": receipt.NodeID, "shutdown": details}
		if err := events.PublishResourceDeleted(
			r.Context(), "WireGuardPeer", peerUID, removed.Metadata.Name, metadata,
		); err != nil {
			// Failed enqueue must not strand an active tunnel without its intent.
			if restoreErr := storage.SaveWireGuardPeer(context.WithoutCancel(r.Context()), removed); restoreErr != nil {
				log.Printf("Failed to restore WireGuard peer intent after enqueue failure: %v", restoreErr)
			}
			http.Error(w, "unable to queue WireGuard shutdown; retry phone-home", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

func phoneHomeOwnsPeer(controller *wireguard.Controller, ip net.IP, uid string, peer *v1.WireGuardPeer) bool {
	allowedIP, err := vpnIPFromAllowedCIDR(peer.Spec.AllowedIP)
	vpnIP, active := controller.GetPeerVPNIP(uid)
	return err == nil && ip.Equal(net.ParseIP(allowedIP)) && active && ip.Equal(net.ParseIP(vpnIP))
}

// A peer assignment can change while the receipt is emitted. Verify it against
// current storage and the controller inside Fabrica's mutation guard.
func deletePhoneHomePeer(ctx context.Context, controller *wireguard.Controller, ip net.IP, uid string, observed *v1.WireGuardPeer) (*v1.WireGuardPeer, error) {
	return storage.MutateWireGuardPeer(ctx, uid, func(current *v1.WireGuardPeer) (bool, error) {
		if current.Spec.PublicKey != observed.Spec.PublicKey ||
			!current.Metadata.CreatedAt.Equal(observed.Metadata.CreatedAt) ||
			!phoneHomeOwnsPeer(controller, ip, uid, current) {
			return false, errPhoneHomePeerOwnership
		}
		return true, nil
	})
}

func parsePhoneHome(w http.ResponseWriter, r *http.Request) (notifications.PhoneHome, int, error) {
	receipt := notifications.PhoneHome{
		NodeID: chi.URLParam(r, "id"), RequestID: middleware.GetReqID(r.Context()),
	}
	if len(receipt.RequestID) > 128 || strings.ContainsFunc(receipt.RequestID, unicode.IsControl) {
		receipt.RequestID = ""
	}
	if !validPhoneHomeID(receipt.NodeID) {
		return receipt, http.StatusBadRequest, fmt.Errorf("invalid phone-home id")
	}
	if r.ContentLength == 0 {
		return receipt, 0, nil
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/x-www-form-urlencoded" {
		return receipt, http.StatusUnsupportedMediaType, fmt.Errorf("phone-home requires form data")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhoneHomeBody)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return receipt, http.StatusRequestEntityTooLarge, fmt.Errorf("phone-home body too large")
		}
		return receipt, http.StatusBadRequest, fmt.Errorf("invalid phone-home form")
	}
	for name, target := range map[string]*string{
		"instance_id": &receipt.InstanceID, "hostname": &receipt.Hostname, "fqdn": &receipt.FQDN,
	} {
		values := r.PostForm[name]
		if len(values) > 1 {
			return receipt, http.StatusBadRequest, fmt.Errorf("duplicate phone-home field")
		}
		*target = r.PostForm.Get(name)
		if len(*target) > 256 || strings.ContainsAny(*target, "\r\n\x00") {
			return receipt, http.StatusBadRequest, fmt.Errorf("invalid phone-home field")
		}
	}
	return receipt, 0, nil
}

func validPhoneHomeID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	for _, ch := range id {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' {
			continue
		}
		if !strings.ContainsRune("._:-", ch) {
			return false
		}
	}
	return true
}
