// SPDX-FileCopyrightText: © 2026 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"
	fabricauid "github.com/openchami/fabrica/pkg/uid"
	v1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/internal/storage"
	"github.com/openchami/metadata-service/pkg/smdclient"
)

func initTestStorageBackend(t *testing.T) {
	t.Helper()

	if err := storage.InitFileBackend(t.TempDir()); err != nil {
		t.Fatalf("InitFileBackend failed: %v", err)
	}
}

func saveClusterDefaultsFixture(t *testing.T, uid, name, baseURL string, updatedAt time.Time) {
	t.Helper()

	resource := &v1.ClusterDefaults{
		APIVersion: "v1",
		Kind:       "ClusterDefaults",
		Metadata: fabrica.Metadata{
			Name:      name,
			UID:       uid,
			CreatedAt: updatedAt,
			UpdatedAt: updatedAt,
		},
		Spec: v1.ClusterDefaultsSpec{
			BaseURL:     baseURL,
			ClusterName: name,
		},
	}

	if err := storage.SaveClusterDefaults(context.Background(), resource); err != nil {
		t.Fatalf("SaveClusterDefaults failed: %v", err)
	}
}

func saveInstanceInfoFixture(t *testing.T, uid, name, instanceID, hostname string, updatedAt time.Time) {
	t.Helper()

	resource := &v1.InstanceInfo{
		APIVersion: "v1",
		Kind:       "InstanceInfo",
		Metadata: fabrica.Metadata{
			Name:      name,
			UID:       uid,
			CreatedAt: updatedAt,
			UpdatedAt: updatedAt,
		},
		Spec: v1.InstanceInfoSpec{
			InstanceID: instanceID,
			Hostname:   hostname,
		},
	}

	if err := storage.SaveInstanceInfo(context.Background(), resource); err != nil {
		t.Fatalf("SaveInstanceInfo failed: %v", err)
	}
}

func saveGroupFixture(t *testing.T, uid, name, description, template string, updatedAt time.Time) {
	t.Helper()

	resource := &v1.Group{
		APIVersion: "v1",
		Kind:       "Group",
		Metadata: fabrica.Metadata{
			Name:      name,
			UID:       uid,
			CreatedAt: updatedAt,
			UpdatedAt: updatedAt,
		},
		Spec: v1.GroupSpec{
			Description: description,
			Template:    template,
		},
	}

	if err := storage.SaveGroup(context.Background(), resource); err != nil {
		t.Fatalf("SaveGroup failed: %v", err)
	}
}

func TestStorageAdapterGetClusterDefaultsReturnsLatestUpdated(t *testing.T) {
	initTestStorageBackend(t)

	now := time.Now().UTC()
	saveClusterDefaultsFixture(t, "clusterdefaults-old", "older", "http://old.example", now.Add(-time.Minute))
	saveClusterDefaultsFixture(t, "clusterdefaults-new", "newer", "http://new.example", now)

	got, err := NewStorageAdapter().GetClusterDefaults()
	if err != nil {
		t.Fatalf("GetClusterDefaults returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected cluster defaults, got nil")
		return
	}
	if got.BaseURL != "http://new.example" {
		t.Fatalf("expected latest cluster defaults base URL, got %q", got.BaseURL)
	}
}

func TestStorageAdapterGetInstanceInfoMatchesByNameOrSpecAndPrefersLatest(t *testing.T) {
	initTestStorageBackend(t)

	now := time.Now().UTC()
	saveInstanceInfoFixture(t, "instanceinfo-fallback", "custom-record", "x1000c0s0b0n0", "fallback-host", now.Add(-time.Minute))
	saveInstanceInfoFixture(t, "instanceinfo-latest", "x1000c0s0b0n0", "x1000c0s0b0n0", "latest-host", now)

	got, err := NewStorageAdapter().GetInstanceInfo("x1000c0s0b0n0")
	if err != nil {
		t.Fatalf("GetInstanceInfo returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected instance info, got nil")
		return
	}
	if got.Hostname != "latest-host" {
		t.Fatalf("expected latest hostname, got %q", got.Hostname)
	}
	if got.InstanceID != "x1000c0s0b0n0" {
		t.Fatalf("expected matching instance ID, got %q", got.InstanceID)
	}
}

func TestStorageAdapterGetGroupDataMatchesByNameAndPrefersLatest(t *testing.T) {
	initTestStorageBackend(t)

	now := time.Now().UTC()
	saveGroupFixture(t, "group-old", "compute", "old description", "#cloud-config\nold: true\n", now.Add(-time.Minute))
	saveGroupFixture(t, "group-new", "compute", "new description", "#cloud-config\nnew: true\n", now)

	got, err := NewStorageAdapter().GetGroupData("compute")
	if err != nil {
		t.Fatalf("GetGroupData returned error: %v", err)
	}
	if got == nil {
		t.Fatal("expected group data, got nil")
		return
	}
	if got.Spec.Description != "new description" {
		t.Fatalf("expected latest group description, got %q", got.Spec.Description)
	}
	if !strings.Contains(got.Spec.Template, "new: true") {
		t.Fatalf("expected latest group template, got %q", got.Spec.Template)
	}
}

func TestRegisterCustomServerIntegrationsAllowsGeneratedCreateRoutes(t *testing.T) {
	initTestStorageBackend(t)
	originalMockSMD := mockSMD
	mockSMD = true
	t.Cleanup(func() { mockSMD = originalMockSMD })
	t.Setenv("SMD_URL", "")
	t.Setenv("SMD_JWT", "")
	t.Setenv("SMD_TOKEN", "")

	r := chi.NewRouter()
	if err := registerCustomServerIntegrations(context.Background(), r); err != nil {
		t.Fatalf("registerCustomServerIntegrations returned error: %v", err)
	}

	server := httptest.NewServer(r)
	defer server.Close()

	body := strings.NewReader(`{"metadata":{"name":"test-cluster"},"spec":{"base_url":"http://example.com","cluster_name":"testcluster"}}`)
	resp, err := http.Post(server.URL+"/clusterdefaultss", "application/json", body)
	if err != nil {
		t.Fatalf("POST /clusterdefaultss failed: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("closing response body: %v", err)
		}
	}()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response body: %v", err)
	}

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 from generated create route, got %d: %s", resp.StatusCode, string(responseBody))
	}
	var created struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(responseBody, &created); err != nil {
		t.Fatalf("decoding create response: %v: %s", err, string(responseBody))
	}
	parsed, err := fabricauid.Codec{}.Parse(created.Metadata.UID)
	if err != nil {
		t.Fatalf("expected parseable generated UID, got %q: %v", created.Metadata.UID, err)
	}
	if parsed.Format != fabricauid.FormatTypeID || parsed.Prefix != "clusterdefaults" {
		t.Fatalf("expected TypeID UID with clusterdefaults prefix, got %q (format %s, prefix %q)", created.Metadata.UID, parsed.Format, parsed.Prefix)
	}
}

func TestCloudInitRoutesFollowVendorDataIncludes(t *testing.T) {
	initTestStorageBackend(t)
	const (
		node    = "x1000c0s0b0n0"
		address = "192.0.2.10"
		baseURL = "http://metadata.example/seed"
	)
	now := time.Now().UTC()
	saveClusterDefaultsFixture(t, "clusterdefaults-test", "test", baseURL, now)
	saveGroupFixture(t, "group-rack", "rack1.row2", "Rack group", "#cloud-config\nrack: 1\n", now)
	saveGroupFixture(t, "group-compute", "compute", "Compute group", "#cloud-config\ncompute: true\n", now)

	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{ID: node, IP: address})
	smd.AddGroupMembership(node, []string{"rack1.row2", "compute"})

	router := chi.NewRouter()
	router.Route("/seed", func(r chi.Router) {
		RegisterCloudInitRoutes(r, smd, NewStorageAdapter(), false)
	})
	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.RemoteAddr = address + ":12345"
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}

	vendor := get(baseURL + "/vendor-data")
	lines := strings.Split(strings.TrimSpace(vendor.Body.String()), "\n")
	if vendor.Code != http.StatusOK || len(lines) != 3 || lines[0] != "#include" {
		t.Fatalf("vendor-data returned %d: %s", vendor.Code, vendor.Body)
	}
	for _, include := range lines[1:] {
		response := get(include)
		if response.Code != http.StatusOK || !strings.HasPrefix(response.Body.String(), "#cloud-config") {
			t.Errorf("include %s returned %d: %s", include, response.Code, response.Body)
		}
	}
	if response := get(baseURL + "/rack1.row2"); response.Code != http.StatusNotFound {
		t.Errorf("non-YAML route returned %d, want 404", response.Code)
	}
}

func TestCloudInitRoutesNetworkConfigOptIn(t *testing.T) {
	const (
		node    = "x1000c0s0b0n0"
		address = "192.0.2.10"
		mac     = "02:00:00:00:00:10"
	)
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{ID: node, IP: address})
	smd.AddEthernetNICInfo(node, []smdclient.EthernetNIC{{MACAddress: mac, InterfaceEnabled: true}})
	smd.AddEthernetInterfaces(node, []smdclient.EthernetInterface{{
		MACAddress: mac, IPAddresses: []smdclient.IPMapping{{IPAddress: address}},
	}})

	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "disabled by default"},
		{name: "enabled explicitly", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			RegisterCloudInitRoutes(router, smd, NewStorageAdapter(), tc.enabled)
			req := httptest.NewRequest(http.MethodGet, "/network-config", nil)
			req.RemoteAddr = address + ":12345"
			response := httptest.NewRecorder()
			router.ServeHTTP(response, req)

			if response.Code != http.StatusOK {
				t.Fatalf("network-config returned %d: %s", response.Code, response.Body)
			}
			if !tc.enabled && response.Body.Len() != 0 {
				t.Fatalf("disabled network-config returned %q", response.Body)
			}
			if tc.enabled && !strings.Contains(response.Body.String(), mac) {
				t.Fatalf("enabled network-config omitted the NIC: %q", response.Body)
			}
		})
	}
}

func TestNetworkConfigFlagDefaultsToDisabled(t *testing.T) {
	if flag := serveCmd.Flags().Lookup("enable-network-config"); flag == nil || flag.DefValue != "false" {
		t.Fatalf("expected --enable-network-config to default to false, got %v", flag)
	}
}
