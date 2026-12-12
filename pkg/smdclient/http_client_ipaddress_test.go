// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package smdclient

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSMDInterfaces serves EthernetInterfaces the way SMD does: it filters on
// the IPAddress key (case-insensitive) and ignores keys it does not know. The
// BMC is listed first, as SMD lists it after `ochami discover`.
func fakeSMDInterfaces(t *testing.T, honorFilter bool, lookups *atomic.Int32) *httptest.Server {
	t.Helper()
	ifaces := []compEthInterfaceV2{
		{ID: "decafc0ffee1", ComponentID: "x1000c0s0b1", Type: "NodeBMC",
			IPAddresses: []compEthIPMapping{{IPAddress: "172.16.0.101"}}},
		{ID: "decafc0ffee2", ComponentID: "x1000c0s0b1n0", Type: "Node",
			IPAddresses: []compEthIPMapping{{IPAddress: "172.16.0.1"}}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hsm/v2/Inventory/EthernetInterfaces" {
			http.NotFound(w, r)
			return
		}
		if lookups != nil {
			lookups.Add(1)
		}
		var want []string
		for key, values := range r.URL.Query() {
			if strings.EqualFold(key, "IPAddress") {
				want = values
			}
		}
		out := []compEthInterfaceV2{}
		for _, iface := range ifaces {
			if !honorFilter || want == nil {
				out = append(out, iface)
				continue
			}
			for _, mapping := range iface.IPAddresses {
				for _, ip := range want {
					if mapping.IPAddress == ip {
						out = append(out, iface)
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestHTTPClientIDfromIPFiltersByIPAddress(t *testing.T) {
	for _, honorFilter := range []bool{true, false} {
		name := "smd filters"
		if !honorFilter {
			name = "smd returns every interface"
		}
		t.Run(name, func(t *testing.T) {
			client := NewHTTPClient(fakeSMDInterfaces(t, honorFilter, nil).URL, "")

			id, err := client.IDfromIP("172.16.0.1")
			if err != nil {
				t.Fatalf("IDfromIP returned error: %v", err)
			}
			if id != "x1000c0s0b1n0" {
				t.Fatalf("expected x1000c0s0b1n0, got %q", id)
			}

			id, err = client.IDfromIP("172.16.0.250")
			if err == nil {
				t.Fatalf("expected an unknown IP not to resolve, got %q", id)
			}
			if !strings.Contains(err.Error(), "no component found for IP 172.16.0.250") {
				t.Fatalf("expected not-found error, got %v", err)
			}
		})
	}
}

// TestSMDIntegrationServiceResolvesNodeAddedAfterSync checks the window after
// `ochami discover`: the cache is fresh but predates the node, so resolution
// falls back to SMD and must find the node, not another component.
func TestSMDIntegrationServiceResolvesNodeAddedAfterSync(t *testing.T) {
	var lookups atomic.Int32
	backend := NewHTTPClient(fakeSMDInterfaces(t, true, &lookups).URL, "")
	service := NewSMDIntegrationService(backend, IntegrationOptions{SyncEnabled: true, SyncInterval: time.Minute})
	service.mu.Lock()
	service.lastRun = time.Now().UTC() // a sync that ran before the node existed
	service.mu.Unlock()

	id, err := service.ResolveComponentID("172.16.0.1")
	if err != nil {
		t.Fatalf("ResolveComponentID returned error: %v", err)
	}
	if id != "x1000c0s0b1n0" {
		t.Fatalf("expected the new node x1000c0s0b1n0, got %q", id)
	}

	before := lookups.Load()
	if id, err := service.ResolveComponentID("172.16.0.1"); err != nil || id != "x1000c0s0b1n0" {
		t.Fatalf("expected the cached answer, got %q, %v", id, err)
	}
	if got := lookups.Load(); got != before {
		t.Fatalf("expected the second request to be answered from cache, got %d SMD lookups", got-before)
	}

	if id, err := service.ResolveComponentID("172.16.0.250"); err == nil {
		t.Fatalf("expected an unknown IP not to resolve, got %q", id)
	}
}
