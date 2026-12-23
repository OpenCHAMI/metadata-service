// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package handlers_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	cloudinitv1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/pkg/handlers"
	"github.com/openchami/metadata-service/pkg/smdclient"
)

func TestVendorDataHandlerCacheFirstWithBackendChange(t *testing.T) {
	const loopback = "127.0.0.1"
	backend := smdclient.NewMockSMDClient()
	backend.AddComponent(&smdclient.Component{ID: "x1000c0s0b0n0", NID: 1000, Role: "compute", IP: loopback})
	backend.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	service := smdclient.NewSMDIntegrationService(backend, smdclient.IntegrationOptions{SyncEnabled: false, SyncInterval: time.Hour})
	if _, err := service.IDfromIP(loopback); err != nil {
		t.Fatalf("failed to warm ID cache: %v", err)
	}
	if groups, err := service.GroupMembership("x1000c0s0b0n0"); err != nil || len(groups) != 1 || groups[0] != "compute" {
		t.Fatalf("failed to warm group cache, groups=%v err=%v", groups, err)
	}

	backend.AddGroupMembership("x1000c0s0b0n0", []string{"storage"})

	store := &integrationStore{
		clusterDefaults: &handlers.ClusterDefaults{BaseURL: "http://placeholder"},
		instanceInfo:    map[string]*handlers.InstanceInfo{},
		groupData: map[string]*cloudinitv1.Group{
			"compute": {
				Spec: cloudinitv1.GroupSpec{Template: "#cloud-config\ncompute: true\n"},
			},
			"storage": {
				Spec: cloudinitv1.GroupSpec{Template: "#cloud-config\nstorage: true\n"},
			},
		},
	}

	r := chi.NewRouter()
	r.Get("/vendor-data", handlers.VendorDataHandler(service, store))

	srv := httptest.NewServer(r)
	defer srv.Close()
	store.clusterDefaults.BaseURL = srv.URL

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/vendor-data", nil)
	if err != nil {
		t.Fatalf("new request failed: %v", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("closing response body: %v", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	text := string(body)
	if !strings.Contains(text, srv.URL+"/compute.yaml") {
		t.Fatalf("expected cached compute group include, got %q", text)
	}
	if strings.Contains(text, srv.URL+"/storage.yaml") {
		t.Fatalf("did not expect storage group include from unsynced backend change, got %q", text)
	}
}

func TestMetaDataHandlerLiveFallbackWhenCacheEmpty(t *testing.T) {
	backend := smdclient.NewMockSMDClient()
	backend.AddComponent(&smdclient.Component{ID: "x1000c0s0b0n0", NID: 1000, Role: "compute", IP: "10.0.0.100"})
	backend.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	service := smdclient.NewSMDIntegrationService(backend, smdclient.IntegrationOptions{SyncEnabled: true, SyncInterval: time.Minute})
	store := &integrationStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
			ShortName:   "tc",
			NidLength:   4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*cloudinitv1.Group{
			"compute": {Spec: cloudinitv1.GroupSpec{Template: "#cloud-config\ncompute: true\n"}},
		},
	}

	r := chi.NewRouter()
	r.Get("/meta-data", handlers.MetaDataHandler(service, store))

	req := httptest.NewRequest(http.MethodGet, "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with live fallback, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "instance-id: x1000c0s0b0n0") {
		t.Fatalf("expected instance-id in response, got %s", w.Body.String())
	}
}

func TestMetaDataHandlerRejectsAmbiguousManagementIP(t *testing.T) {
	const ip = "10.0.0.100"
	smd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/hsm/v2/Inventory/EthernetInterfaces" || r.URL.Query().Get("IPAddress") != ip {
			t.Errorf("unexpected SMD request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
			{"ID":"001","ComponentID":"x1000c0s0b0n0","IPAddresses":[{"IPAddress":"10.0.0.100"}]},
			{"ID":"002","ComponentID":"x1000c0s0b0n1","IPAddresses":[{"IPAddress":"10.0.0.100"}]}
		]`)
	}))
	defer smd.Close()

	backend := smdclient.NewHTTPClient(smd.URL, "")
	service := smdclient.NewSMDIntegrationService(backend, smdclient.IntegrationOptions{})
	store := &integrationStore{clusterDefaults: &handlers.ClusterDefaults{}}
	req := httptest.NewRequest(http.MethodGet, "/meta-data", nil)
	req.RemoteAddr = ip + ":12345"
	w := httptest.NewRecorder()
	handlers.MetaDataHandler(service, store).ServeHTTP(w, req)

	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "instance-id:") {
		t.Fatalf("expected a 404 without instance metadata, got %d: %s", w.Code, w.Body.String())
	}
}

type bootstrapBackend struct {
	*smdclient.MockSMDClient
	lookupErr error
	groupErr  error
}

func (b *bootstrapBackend) IDfromIP(ip string) (string, error) {
	if b.lookupErr != nil {
		return "", b.lookupErr
	}
	return b.MockSMDClient.IDfromIP(ip)
}

func (b *bootstrapBackend) GroupMembership(id string) ([]string, error) {
	if b.groupErr != nil {
		return nil, b.groupErr
	}
	return b.MockSMDClient.GroupMembership(id)
}

func TestVendorDataForNodeAddedBetweenSyncs(t *testing.T) {
	const node = "x1000c0s0b0n0"
	backend := smdclient.NewMockSMDClient()
	service := smdclient.NewSMDIntegrationService(backend, smdclient.IntegrationOptions{SyncEnabled: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	service.SignalTokenReady()
	service.StartSyncWorker(ctx)
	deadline := time.Now().Add(time.Second)
	for ready, _ := service.InitialSyncStatus(); !ready; ready, _ = service.InitialSyncStatus() {
		if time.Now().After(deadline) {
			t.Fatal("SMD snapshot did not initialize")
		}
		time.Sleep(time.Millisecond)
	}

	backend.AddComponent(&smdclient.Component{ID: node, IP: "192.0.2.10"})
	backend.AddGroupMembership(node, []string{"compute"})
	store := &integrationStore{
		clusterDefaults: &handlers.ClusterDefaults{BaseURL: "http://metadata.example/seed"},
		groupData: map[string]*cloudinitv1.Group{
			"compute": {Spec: cloudinitv1.GroupSpec{Template: "#cloud-config\n{}\n"}},
		},
	}

	router := chi.NewRouter()
	router.Get("/meta-data", handlers.MetaDataHandler(service, store))
	router.Get("/vendor-data", handlers.VendorDataHandler(service, store))

	// A live lookup can populate just the component even when the node was
	// absent from the most recent successful background snapshot.
	if _, err := service.ComponentInformation(node); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/meta-data", "/vendor-data"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "192.0.2.10:12345"
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s returned %d: %s", path, response.Code, response.Body)
		}
		if path == "/vendor-data" && !strings.Contains(response.Body.String(), "/seed/compute.yaml") {
			t.Fatalf("missing group include: %s", response.Body)
		}
	}
}

func TestBootHandlersDistinguishUnavailableInventory(t *testing.T) {
	const node = "x1000c0s0b0n0"
	unavailable := errors.New("SMD is temporarily unavailable")
	for _, tc := range []struct {
		name       string
		address    string
		lookupErr  error
		groupErr   error
		wantStatus int
	}{
		{name: "unknown address", address: "192.0.2.99:12345", wantStatus: http.StatusNotFound},
		{name: "identity lookup unavailable", address: "192.0.2.10:12345", lookupErr: unavailable, wantStatus: http.StatusServiceUnavailable},
		{name: "membership unavailable on partially cached node", address: "192.0.2.10:12345", groupErr: unavailable, wantStatus: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &bootstrapBackend{MockSMDClient: smdclient.NewMockSMDClient(), lookupErr: tc.lookupErr, groupErr: tc.groupErr}
			backend.AddComponent(&smdclient.Component{ID: node, IP: "192.0.2.10"})
			service := smdclient.NewSMDIntegrationService(backend, smdclient.IntegrationOptions{SyncEnabled: true})
			if _, err := service.ComponentInformation(node); err != nil {
				t.Fatal(err)
			}

			store := &integrationStore{}
			router := chi.NewRouter()
			router.Get("/meta-data", handlers.MetaDataHandler(service, store))
			router.Get("/vendor-data", handlers.VendorDataHandler(service, store))
			for _, path := range []string{"/meta-data", "/vendor-data"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.RemoteAddr = tc.address
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				if response.Code != tc.wantStatus {
					t.Errorf("%s returned %d: %s, want %d", path, response.Code, response.Body, tc.wantStatus)
				}
			}
		})
	}
}

func TestBootHandlersDistinguishAbsentSMDComponent(t *testing.T) {
	const node = "x1000c0s0b0n0"
	for _, tc := range []struct {
		name            string
		addressStatus   int
		componentStatus int
		groupStatus     int
		want            map[string]int
	}{
		{
			name:            "orphaned interface",
			componentStatus: http.StatusNotFound,
			groupStatus:     http.StatusNotFound,
			want:            map[string]int{"/meta-data": http.StatusNotFound, "/vendor-data": http.StatusNotFound, "/compute.yaml": http.StatusNotFound},
		},
		{
			name:            "component missing with group still present",
			componentStatus: http.StatusNotFound,
			want:            map[string]int{"/meta-data": http.StatusNotFound, "/compute.yaml": http.StatusNotFound},
		},
		{
			name:        "SMD group service unavailable",
			groupStatus: http.StatusInternalServerError,
			want:        map[string]int{"/meta-data": http.StatusServiceUnavailable, "/vendor-data": http.StatusServiceUnavailable, "/compute.yaml": http.StatusServiceUnavailable},
		},
		{
			name:          "inventory endpoint missing",
			addressStatus: http.StatusNotFound,
			want:          map[string]int{"/meta-data": http.StatusServiceUnavailable, "/vendor-data": http.StatusServiceUnavailable, "/compute.yaml": http.StatusServiceUnavailable},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var status int
				var body string
				switch r.URL.Path {
				case "/hsm/v2/Inventory/EthernetInterfaces":
					status, body = tc.addressStatus, `[{"ComponentID":"x1000c0s0b0n0","IPAddresses":[{"IPAddress":"192.0.2.10"}]}]`
				case "/hsm/v2/State/Components/" + node:
					status, body = tc.componentStatus, `{"ID":"x1000c0s0b0n0"}`
				case "/hsm/v2/memberships/" + node:
					status, body = tc.groupStatus, `{"groupLabels":["compute"]}`
				default:
					t.Errorf("unexpected SMD path %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if status != 0 {
					w.WriteHeader(status)
					return
				}
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(backend.Close)

			service := smdclient.NewSMDIntegrationService(smdclient.NewHTTPClient(backend.URL, ""), smdclient.IntegrationOptions{})
			store := &integrationStore{groupData: map[string]*cloudinitv1.Group{
				"compute": {Spec: cloudinitv1.GroupSpec{Template: "#cloud-config\n{}\n"}},
			}}
			router := chi.NewRouter()
			router.Get("/meta-data", handlers.MetaDataHandler(service, store))
			router.Get("/vendor-data", handlers.VendorDataHandler(service, store))
			router.Get(handlers.GroupUserDataRoute, handlers.GroupUserDataHandler(service, store))
			for path, want := range tc.want {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.RemoteAddr = "192.0.2.10:12345"
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				if response.Code != want {
					t.Errorf("%s returned %d: %s, want %d", path, response.Code, response.Body, want)
				}
			}
		})
	}
}
