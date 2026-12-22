// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package smdclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSMDSyncRejectsAmbiguousManagementIP(t *testing.T) {
	const ip = "172.16.0.1"
	const first, second = "x1000c0s0b1n0", "x1000c0s0b1n1"
	for _, mode := range []string{"bulk", "per component"} {
		t.Run(mode, func(t *testing.T) {
			components := map[string]*Component{
				first:  {ID: first, IP: ip},
				second: {ID: second},
			}
			ifaces := []EthernetInterface{{
				ComponentID: second,
				IPAddresses: []IPMapping{{IPAddress: ip}},
			}}
			minimal := &minimalBackend{components: components, ifaces: map[string][]EthernetInterface{second: ifaces}}
			var backend SMDClient = minimal
			bulk := NewMockSMDClient()
			if mode == "bulk" {
				for _, component := range components {
					bulk.AddComponent(component)
				}
				bulk.AddEthernetInterfaces(second, ifaces)
				backend = bulk
			}
			service := NewSMDIntegrationService(backend, IntegrationOptions{SyncEnabled: true})
			if err := service.syncOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, lookup := range []func(string) (string, error){service.IDfromIP, service.ResolveComponentID} {
				if id, err := lookup(ip); id != "" || !errors.Is(err, ErrAmbiguousIPOwner) {
					t.Fatalf("synced lookup returned %q, %v, want ambiguity", id, err)
				}
			}
			delete(minimal.ifaces, second)
			bulk.AddEthernetInterfaces(second, nil)
			if err := service.syncOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if id, err := service.ResolveComponentID(ip); id != first || err != nil {
				t.Fatalf("lookup after resolving the conflict returned %q, %v, want %q", id, err, first)
			}
		})
	}
}

// fakeSMDInterfaces serves EthernetInterfaces the way SMD does: it filters on
// the IPAddress key (case-insensitive) and ignores keys it does not know. The
// BMC is listed first, as SMD lists it after `ochami discover`.
func fakeSMDInterfaces(t *testing.T, honorFilter bool, lookups *atomic.Int32) *httptest.Server {
	t.Helper()
	ifaces := []compEthInterfaceV2{
		{ID: "decafc0ffee1", ComponentID: "x1000c0s0b1", Type: "NodeBMC",
			IPAddresses: []compEthIPMapping{{IPAddress: "172.16.0.101"}}},
		{ID: "decafc0ffee2", ComponentID: "x1000c0s0b1n0", Type: "Node",
			IPAddresses: []compEthIPMapping{{IPAddress: "172.16.0.1"}, {IPAddress: "2001:db8::1"}}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hsm/v2/Inventory/EthernetInterfaces" {
			http.NotFound(w, r)
			return
		}
		if lookups != nil {
			lookups.Add(1)
		}
		query := r.URL.Query()
		want := query["IPAddress"]
		if r.Method != http.MethodGet || len(query) != 1 || len(want) != 1 || want[0] == "" {
			t.Errorf("expected GET with exactly one IPAddress filter, got %s %s", r.Method, r.URL)
			http.Error(w, "invalid lookup", http.StatusBadRequest)
			return
		}
		out := []compEthInterfaceV2{}
		for _, iface := range ifaces {
			if !honorFilter {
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
			var lookups atomic.Int32
			client := NewHTTPClient(fakeSMDInterfaces(t, honorFilter, &lookups).URL, "")

			for _, ip := range []string{"172.16.0.1", "2001:db8::1"} {
				id, err := client.IDfromIP(ip)
				if err != nil || id != "x1000c0s0b1n0" {
					t.Fatalf("IDfromIP(%q) = %q, %v, want node x1000c0s0b1n0", ip, id, err)
				}
			}

			id, err := client.IDfromIP("172.16.0.250")
			if err == nil {
				t.Fatalf("expected an unknown IP not to resolve, got %q", id)
			}
			if !strings.Contains(err.Error(), "no component found for IP 172.16.0.250") {
				t.Fatalf("expected not-found error, got %v", err)
			}
			if got := lookups.Load(); got != 3 {
				t.Fatalf("expected one inventory request per address, got %d requests", got)
			}
		})
	}
}

func TestAmbiguousManagementIPInvalidatesStaleIdentity(t *testing.T) {
	const (
		ip    = "172.16.0.1"
		node  = "x1000c0s0b1n0"
		other = "x1000c0s0b1n1"
	)
	for _, name := range []string{"management lookup", "request resolution"} {
		t.Run(name, func(t *testing.T) {
			var lookups, phase atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/hsm/v2/Inventory/EthernetInterfaces" || r.URL.RawQuery != "IPAddress="+ip {
					t.Errorf("unexpected SMD request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				iface := compEthInterfaceV2{ID: "001", ComponentID: node, IPAddresses: []compEthIPMapping{{IPAddress: ip}}}
				duplicate := iface
				duplicate.ID = "002"
				ifaces := []compEthInterfaceV2{iface, duplicate}
				lookups.Add(1)
				switch phase.Load() {
				case 0:
					ifaces = append(ifaces, compEthInterfaceV2{ID: "003", ComponentID: other, IPAddresses: iface.IPAddresses})
				case 1:
					http.Error(w, "temporary SMD failure", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(ifaces)
			}))
			defer server.Close()

			backend := NewHTTPClient(server.URL, "")
			service := NewSMDIntegrationService(backend, IntegrationOptions{SyncEnabled: true, SyncInterval: time.Minute})
			service.lastRun = time.Now().Add(-3 * time.Minute)
			service.ipToID[ip] = node

			lookup := service.IDfromIP
			if name == "request resolution" {
				lookup = func(ip string) (string, error) { return ResolveComponentID(service, ip) }
			}
			if id, err := lookup(ip); id != "" || !errors.Is(err, ErrAmbiguousIPOwner) {
				t.Fatalf("conflicting owners returned %q, %v, want ambiguity", id, err)
			}
			if got := lookups.Load(); got != 1 {
				t.Fatalf("expected ambiguity to stop lookup after one inventory request, got %d", got)
			}
			phase.Store(1)
			if id, err := lookup(ip); id != "" || err == nil {
				t.Fatalf("failed lookup returned stale owner %q, %v", id, err)
			}
			phase.Store(2)
			if id, err := lookup(ip); id != node || err != nil {
				t.Fatalf("duplicate claims from one owner returned %q, %v, want %q", id, err, node)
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

func TestManagementAddressLookupUsesLatestInventory(t *testing.T) {
	const (
		address = "192.0.2.10"
		node    = "x1000c0s0b0n0"
	)
	var present atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/hsm/v2/State/Components":
			_, _ = w.Write([]byte(`{"Components":[]}`))
		case "/hsm/v2/Inventory/ComponentEndpoints":
			_, _ = w.Write([]byte(`{"ComponentEndpoints":[]}`))
		case "/hsm/v2/Inventory/EthernetInterfaces":
			var interfaces []compEthInterfaceV2
			if present.Load() {
				interfaces = []compEthInterfaceV2{{ComponentID: node, IPAddresses: []compEthIPMapping{{IPAddress: address}}}}
			}
			_ = json.NewEncoder(w).Encode(interfaces)
		case "/hsm/v2/memberships":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	service := NewSMDIntegrationService(NewHTTPClient(server.URL, ""), IntegrationOptions{SyncEnabled: true})
	if err := service.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	present.Store(true)
	if id, err := service.IDfromIP(address); err != nil || id != node {
		t.Fatalf("lookup returned %q, %v, want %q", id, err, node)
	}
	present.Store(false)
	if err := service.syncOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if id, err := service.IDfromIP(address); id != "" || !errors.Is(err, ErrComponentNotFound) {
		t.Fatalf("lookup returned %q, %v, want no owner in current inventory", id, err)
	}
}
