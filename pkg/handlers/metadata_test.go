// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package handlers_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"
	group "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/internal/requestip"
	"github.com/openchami/metadata-service/pkg/handlers"
	"github.com/openchami/metadata-service/pkg/smdclient"
	"gopkg.in/yaml.v3"
)

// mockStore implements the handlers.Store interface for testing
type mockStore struct {
	clusterDefaults *handlers.ClusterDefaults
	instanceInfo    map[string]*handlers.InstanceInfo
	groupData       map[string]*group.Group
}

func (m *mockStore) GetClusterDefaults() (*handlers.ClusterDefaults, error) {
	if m.clusterDefaults == nil {
		return nil, fmt.Errorf("no cluster defaults")
	}
	return m.clusterDefaults, nil
}

func (m *mockStore) GetInstanceInfo(id string) (*handlers.InstanceInfo, error) {
	if info, ok := m.instanceInfo[id]; ok {
		return info, nil
	}
	return nil, fmt.Errorf("no instance info for %s", id)
}

func (m *mockStore) GetGroupData(name string) (*group.Group, error) {
	if data, ok := m.groupData[name]; ok {
		return data, nil
	}
	return nil, fmt.Errorf("no data for group %s", name)
}

// mockStoreNoDefaults is a mock store that returns (nil, nil) for GetClusterDefaults
// to simulate the case where no ClusterDefault resource is defined
type mockStoreNoDefaults struct {
	instanceInfo map[string]*handlers.InstanceInfo
	groupData    map[string]*group.Group
}

func (m *mockStoreNoDefaults) GetClusterDefaults() (*handlers.ClusterDefaults, error) {
	// Return (nil, nil) to simulate no ClusterDefault resource defined
	return nil, nil
}

func (m *mockStoreNoDefaults) GetInstanceInfo(id string) (*handlers.InstanceInfo, error) {
	if info, ok := m.instanceInfo[id]; ok {
		return info, nil
	}
	return nil, fmt.Errorf("no instance info for %s", id)
}

func (m *mockStoreNoDefaults) GetGroupData(name string) (*group.Group, error) {
	if data, ok := m.groupData[name]; ok {
		return data, nil
	}
	return nil, fmt.Errorf("no data for group %s", name)
}

func TestMetaDataHandler(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		MAC:  "aa:bb:cc:dd:ee:ff",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "green"})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL:          "http://test.local",
			CloudProvider:    "OpenCHAMI",
			Region:           "us-test-1",
			AvailabilityZone: "test-az-1",
			ClusterName:      "testcluster",
			ShortName:        "tc",
			NidLength:        4,
			PublicKeys:       []string{"ssh-rsa AAAAB3... default@key"},
		},
		instanceInfo: map[string]*handlers.InstanceInfo{
			"x1000c0s0b0n0": {
				Metadata: fabrica.Metadata{
					Labels:      map[string]string{"app": "test-app", "env": "test"},
					Annotations: map[string]string{"description": "test instance", "owner": "qa-team"},
				},
			},
		},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Description: "Compute nodes",
					Template:    "#cloud-config\npackages:\n  - git\n",
					MetaData: map[string]any{
						"custom_key": "custom_value",
					},
				},
			},
			"green": {
				Spec: group.GroupSpec{
					Description: "Green nodes",
					Template:    "#cloud-config\nruncmd:\n  - echo green\n",
				},
			},
		},
	}

	// Create handler
	handler := handlers.MetaDataHandler(smd, store)

	// Create test request
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Call handler
	handler(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Parse response as YAML
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify metadata fields
	if metadata.InstanceID != "x1000c0s0b0n0" {
		t.Errorf("Expected instance ID 'x1000c0s0b0n0', got '%s'", metadata.InstanceID)
	}

	if metadata.LocalHostname != "tc1000" {
		t.Errorf("Expected local hostname 'tc1000', got '%s'", metadata.LocalHostname)
	}

	if metadata.ClusterName != "testcluster" {
		t.Errorf("Expected cluster name 'testcluster', got '%s'", metadata.ClusterName)
	}

	// Check instance data
	if metadata.InstanceData.V1.CloudProvider != "OpenCHAMI" {
		t.Errorf("Expected cloud provider 'OpenCHAMI', got '%s'", metadata.InstanceData.V1.CloudProvider)
	}

	if metadata.InstanceData.V1.LocalIPv4 != "10.0.0.100" {
		t.Errorf("Expected local IP '10.0.0.100', got '%s'", metadata.InstanceData.V1.LocalIPv4)
	}

	// Check vendor data groups
	if len(metadata.InstanceData.V1.VendorData.Groups) != 2 {
		t.Errorf("Expected 2 groups, got %d", len(metadata.InstanceData.V1.VendorData.Groups))
	}

	if computeGroup, ok := metadata.InstanceData.V1.VendorData.Groups["compute"]; !ok {
		t.Error("Expected 'compute' group in vendor data")
	} else {
		if desc, ok := computeGroup["description"].(string); !ok || desc != "Compute nodes" {
			t.Errorf("Expected compute group description 'Compute nodes', got '%v'", computeGroup["description"])
		}
	}

	// Check instance metadata labels and annotations
	if metadata.InstanceData.V1.VendorData.Instance.Labels == nil {
		t.Error("Expected instance labels to be set")
	} else {
		if labels := metadata.InstanceData.V1.VendorData.Instance.Labels; labels["app"] != "test-app" {
			t.Errorf("Expected label 'app=test-app', got '%s'", labels["app"])
		}
		if labels := metadata.InstanceData.V1.VendorData.Instance.Labels; labels["env"] != "test" {
			t.Errorf("Expected label 'env=test', got '%s'", labels["env"])
		}
	}

	if metadata.InstanceData.V1.VendorData.Instance.Annotations == nil {
		t.Error("Expected instance annotations to be set")
	} else {
		if annotations := metadata.InstanceData.V1.VendorData.Instance.Annotations; annotations["description"] != "test instance" {
			t.Errorf("Expected annotation 'description=test instance', got '%s'", annotations["description"])
		}
		if annotations := metadata.InstanceData.V1.VendorData.Instance.Annotations; annotations["owner"] != "qa-team" {
			t.Errorf("Expected annotation 'owner=qa-team', got '%s'", annotations["owner"])
		}
	}
}

func TestMetaDataHandler_WithInterfaces(t *testing.T) {
	// Setup mock SMD client with EthernetInterface data
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		MAC:  "b4:2e:99:be:1a:6d",
		IP:   "10.252.0.26",
	})

	// Add EthernetNICInfo (2 NICs)
	smd.AddEthernetNICInfo("x1000c0s0b0n0", []smdclient.EthernetNIC{
		{
			RedfishID:           "1",
			Description:         "Node Management Network",
			MACAddress:          "b4:2e:99:be:1a:6d",
			PermanentMACAddress: "b4:2e:99:be:1a:6d",
			InterfaceEnabled:    true,
		},
		{
			RedfishID:           "2",
			Description:         "High Speed Network",
			MACAddress:          "b4:2e:99:be:1a:6e",
			PermanentMACAddress: "b4:2e:99:be:1a:6e",
			InterfaceEnabled:    true,
		},
	})

	// Add EthernetInterfaces (IP/Network mappings)
	smd.AddEthernetInterfaces("x1000c0s0b0n0", []smdclient.EthernetInterface{
		{
			ID:          "b42e99be1a6d",
			Description: "Node Management Network",
			MACAddress:  "b4:2e:99:be:1a:6d",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.252.0.26", Network: "HMN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
		{
			ID:          "b42e99be1a6e",
			Description: "High Speed Network",
			MACAddress:  "b4:2e:99:be:1a:6e",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.100.0.26", Network: "HSN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
	})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
			ShortName:   "tc",
			NidLength:   4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData:    map[string]*group.Group{},
	}

	// Create handler
	handler := handlers.MetaDataHandler(smd, store)

	// Create test request
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.252.0.26:12345"
	w := httptest.NewRecorder()

	// Call handler
	handler(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Parse response as YAML
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify interfaces are included in vendor data
	if len(metadata.InstanceData.V1.VendorData.Interfaces) != 2 {
		t.Fatalf("Expected 2 interfaces in vendor data, got %d", len(metadata.InstanceData.V1.VendorData.Interfaces))
	}

	// Verify first interface
	iface0 := metadata.InstanceData.V1.VendorData.Interfaces[0]
	if iface0["name"] != "eth0" {
		t.Errorf("Expected interface name 'eth0', got '%v'", iface0["name"])
	}
	if iface0["mac"] != "b4:2e:99:be:1a:6d" {
		t.Errorf("Expected first MAC 'b4:2e:99:be:1a:6d', got '%v'", iface0["mac"])
	}
	if iface0["ip"] != "10.252.0.26" {
		t.Errorf("Expected first IP '10.252.0.26', got '%v'", iface0["ip"])
	}
	if iface0["network"] != "HMN" {
		t.Errorf("Expected first network 'HMN', got '%v'", iface0["network"])
	}

	// Verify second interface
	iface1 := metadata.InstanceData.V1.VendorData.Interfaces[1]
	if iface1["name"] != "eth1" {
		t.Errorf("Expected interface name 'eth1', got '%v'", iface1["name"])
	}
	if iface1["mac"] != "b4:2e:99:be:1a:6e" {
		t.Errorf("Expected second MAC 'b4:2e:99:be:1a:6e', got '%v'", iface1["mac"])
	}
	if iface1["ip"] != "10.100.0.26" {
		t.Errorf("Expected second IP '10.100.0.26', got '%v'", iface1["ip"])
	}
	if iface1["network"] != "HSN" {
		t.Errorf("Expected second network 'HSN', got '%v'", iface1["network"])
	}
}

func TestMetaDataHandler_XForwardedFor(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData:    map[string]*group.Group{},
	}

	// Create handler
	trustProxies, err := requestip.TrustProxies([]string{"192.168.1.1/32"})
	if err != nil {
		t.Fatal(err)
	}
	handler := trustProxies(handlers.MetaDataHandler(smd, store))

	// Create test request with X-Forwarded-For header
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "192.168.1.1:54321" // Proxy IP
	req.Header.Set("X-Forwarded-For", "10.0.0.100, 192.168.1.1")
	w := httptest.NewRecorder()

	// Call handler
	handler.ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Parse response as YAML
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify it resolved to the correct component
	if metadata.InstanceID != "x1000c0s0b0n0" {
		t.Errorf("Expected instance ID 'x1000c0s0b0n0', got '%s'", metadata.InstanceID)
	}
}

func TestMetaDataHandler_WireGuardIP(t *testing.T) {
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	if err := smd.AddWGIP("x1000c0s0b0n0", "10.100.1.25"); err != nil {
		t.Fatalf("AddWGIP returned error: %v", err)
	}
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
			ShortName:   "tc",
			NidLength:   4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData:    map[string]*group.Group{},
	}

	handler := handlers.MetaDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.100.1.25:12345"
	resp := httptest.NewRecorder()

	handler(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.Code)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	if metadata.InstanceID != "x1000c0s0b0n0" {
		t.Fatalf("Expected instance ID 'x1000c0s0b0n0', got '%s'", metadata.InstanceID)
	}
}

func TestMetaDataHandler_UnknownIP(t *testing.T) {
	// Setup mock SMD client (empty)
	smd := smdclient.NewMockSMDClient()

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{},
		instanceInfo:    map[string]*handlers.InstanceInfo{},
		groupData:       map[string]*group.Group{},
	}

	// Create handler
	handler := handlers.MetaDataHandler(smd, store)

	// Create test request from unknown IP
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "192.168.99.99:12345"
	w := httptest.NewRecorder()

	// Call handler
	handler(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("Expected status 404, got %d", resp.StatusCode)
	}
}

func TestUserDataHandler(t *testing.T) {
	handler := http.HandlerFunc(handlers.UserDataHandler)

	req := httptest.NewRequest("GET", "/user-data", nil)
	w := httptest.NewRecorder()

	handler.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	expected := "#cloud-config\n{}\n"
	if string(body) != expected {
		t.Errorf("Expected body '%s', got '%s'", expected, string(body))
	}
}

// TestGroupUserDataHandler_NoGroupData checks that a member of a group with no
// stored data gets a config that parses as an empty mapping. A null document
// makes cloud-init finish degraded.
func TestGroupUserDataHandler_NoGroupData(t *testing.T) {
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	r := chi.NewRouter()
	r.Get(handlers.GroupUserDataRoute, handlers.GroupUserDataHandler(smd, &mockStore{}))
	req := httptest.NewRequest("GET", "/compute.yaml", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", w.Code)
	}
	if !strings.HasPrefix(w.Body.String(), "#cloud-config\n") {
		t.Errorf("Expected a #cloud-config header, got %q", w.Body.String())
	}
	var config map[string]any
	if err := yaml.Unmarshal(w.Body.Bytes(), &config); err != nil {
		t.Fatalf("Failed to parse response: %v", err)
	}
	if config == nil || len(config) != 0 {
		t.Errorf("Expected an empty mapping, got %#v from %q", config, w.Body.String())
	}
}

func TestVendorDataHandler(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "green"})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://test.local",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\npackages: []\n",
				},
			},
			"green": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\nruncmd: []\n",
				},
			},
		},
	}

	// Create handler
	handler := handlers.VendorDataHandler(smd, store)

	// Create test request
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Call handler
	handler(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	expected := "#include\nhttp://test.local/compute.yaml\nhttp://test.local/green.yaml\n"
	if string(body) != expected {
		t.Errorf("Expected body:\n%s\nGot:\n%s", expected, string(body))
	}
}

func TestGroupUserDataHandler(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	// Setup mock store with group template
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
			ShortName:   "tc",
			NidLength:   4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Description: "Compute nodes",
					Template: `#cloud-config
hostname: {{ ds.hostname }}
fqdn: {{ ds.hostname }}.testcluster.local
`,
					MetaData: map[string]any{},
				},
			},
		},
	}

	// Create handler
	handler := handlers.GroupUserDataHandler(smd, store)

	// Setup router with group parameter
	r := chi.NewRouter()
	r.Get(handlers.GroupUserDataRoute, handler)

	// Create test request
	req := httptest.NewRequest("GET", "/compute.yaml", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Call handler
	r.ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	expected := `#cloud-config
hostname: {{ ds.hostname }}
fqdn: {{ ds.hostname }}.testcluster.local
`
	if string(body) != expected {
		t.Errorf("Expected body:\n%s\nGot:\n%s", expected, string(body))
	}
}

func TestGroupUserDataHandler_NotMember(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{},
		instanceInfo:    map[string]*handlers.InstanceInfo{},
		groupData:       map[string]*group.Group{},
	}

	// Create handler
	handler := handlers.GroupUserDataHandler(smd, store)

	// Setup router with group parameter
	r := chi.NewRouter()
	r.Get(handlers.GroupUserDataRoute, handler)

	// Create test request for group node is NOT a member of
	req := httptest.NewRequest("GET", "/storage.yaml", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Call handler
	r.ServeHTTP(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("Expected status 404, got %d", resp.StatusCode)
	}
}

// TestMetaDataHandler_Issue100_FilterEmptyGroups verifies that vendor_data.Groups includes
// all group memberships, even when templates are empty (legacy-compatible metadata behavior)
func TestMetaDataHandler_Issue100_FilterEmptyGroups(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store with groups - some empty, some with content
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL:       "http://localhost:8888",
			ClusterName:   "testcluster",
			CloudProvider: "OpenCHAMI",
			Region:        "us-west-1",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Template:    "#cloud-config\npackages:\n  - git\n",
					Description: "Compute nodes",
				},
			},
			"empty-group": {
				Spec: group.GroupSpec{
					Template:    "", // Empty template
					Description: "Empty group",
				},
			},
			"storage": {
				Spec: group.GroupSpec{
					Template:    "#cloud-config\nvolume_groups: []\n",
					Description: "Storage nodes",
				},
			},
		},
	}

	// Add node to multiple groups including empty one
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "empty-group", "storage"})

	// Create handler and request
	handler := handlers.MetaDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Execute
	handler(w, req)

	// Verify response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Parse YAML response
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify empty groups ARE included in vendor_data
	if _, ok := metadata.InstanceData.V1.VendorData.Groups["empty-group"]; !ok {
		t.Error("Empty group should be in vendor_data")
	}

	// Verify non-empty groups ARE included
	if _, ok := metadata.InstanceData.V1.VendorData.Groups["compute"]; !ok {
		t.Error("Compute group should be in vendor_data")
	}
	if _, ok := metadata.InstanceData.V1.VendorData.Groups["storage"]; !ok {
		t.Error("Storage group should be in vendor_data")
	}
}

// TestVendorDataHandler_Issue100_FilterEmptyGroups verifies that groups with empty templates
// are excluded from vendor-data include list to prevent issue #100
func TestVendorDataHandler_Issue100_FilterEmptyGroups(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store with groups
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://localhost:8888",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\npackages: [git]\n",
				},
			},
			"empty-group": {
				Spec: group.GroupSpec{
					Template: "", // Empty
				},
			},
			"storage": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\nvolume_groups: []\n",
				},
			},
		},
	}

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "empty-group", "storage"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	response := string(body)

	// Verify format
	if !strings.HasPrefix(response, "#include\n") {
		t.Error("Response should start with #include")
	}

	// Verify empty group is NOT in include list
	if strings.Contains(response, "empty-group.yaml") {
		t.Error("Empty group should not be in vendor-data include list")
	}

	// Verify non-empty groups ARE in include list
	if !strings.Contains(response, "compute.yaml") {
		t.Error("Compute group should be in vendor-data include list")
	}
	if !strings.Contains(response, "storage.yaml") {
		t.Error("Storage group should be in vendor-data include list")
	}
}

// TestVendorDataHandler_Issue100_AllGroupsEmpty verifies behavior when all groups are empty
func TestVendorDataHandler_Issue100_AllGroupsEmpty(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://localhost:8888",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"empty1": {
				Spec: group.GroupSpec{
					Template: "",
				},
			},
			"empty2": {
				Spec: group.GroupSpec{
					Template: "",
				},
			},
		},
	}

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"empty1", "empty2"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	response := strings.TrimSpace(string(body))

	// Should only have header, no group includes
	lines := strings.Split(response, "\n")
	if len(lines) != 1 {
		t.Errorf("Should only have #include header, got %d lines", len(lines))
	}
	if lines[0] != "#include" {
		t.Errorf("Expected '#include', got '%s'", lines[0])
	}
}

// TestMetaDataHandler_WithInstanceMetadata verifies that instance labels and annotations
// are correctly included in the vendor_data.instance section
func TestMetaDataHandler_WithInstanceMetadata(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	// Setup mock store with instance metadata (labels and annotations)
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName:   "testcluster",
			ShortName:     "tc",
			NidLength:     4,
			CloudProvider: "OpenCHAMI",
			Region:        "us-test-1",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{
			"x1000c0s0b0n0": {
				InstanceID:    "x1000c0s0b0n0",
				LocalHostname: "tc1000",
				Hostname:      "tc1000.testcluster.local",
				Metadata: fabrica.Metadata{
					Labels: map[string]string{
						"app":     "my-app",
						"env":     "production",
						"version": "1.2.3",
					},
					Annotations: map[string]string{
						"description": "Production compute node",
						"owner":       "platform-team",
						"cost-center": "engineering",
					},
				},
			},
		},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Description: "Compute nodes",
					Template:    "#cloud-config\npackages:\n  - git\n",
				},
			},
		},
	}

	// Create handler
	handler := handlers.MetaDataHandler(smd, store)

	// Create test request
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	// Call handler
	handler(w, req)

	// Check response
	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Parse response as YAML
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify instance labels
	if metadata.InstanceData.V1.VendorData.Instance.Labels == nil {
		t.Fatal("Expected instance labels to be set")
	}

	labels := metadata.InstanceData.V1.VendorData.Instance.Labels
	if labels["app"] != "my-app" {
		t.Errorf("Expected label 'app=my-app', got '%s'", labels["app"])
	}
	if labels["env"] != "production" {
		t.Errorf("Expected label 'env=production', got '%s'", labels["env"])
	}
	if labels["version"] != "1.2.3" {
		t.Errorf("Expected label 'version=1.2.3', got '%s'", labels["version"])
	}

	// Verify instance annotations
	if metadata.InstanceData.V1.VendorData.Instance.Annotations == nil {
		t.Fatal("Expected instance annotations to be set")
	}

	annotations := metadata.InstanceData.V1.VendorData.Instance.Annotations
	if annotations["description"] != "Production compute node" {
		t.Errorf("Expected annotation 'description=Production compute node', got '%s'", annotations["description"])
	}
	if annotations["owner"] != "platform-team" {
		t.Errorf("Expected annotation 'owner=platform-team', got '%s'", annotations["owner"])
	}
	if annotations["cost-center"] != "engineering" {
		t.Errorf("Expected annotation 'cost-center=engineering', got '%s'", annotations["cost-center"])
	}
}

// TestMetaDataHandler_WithEmptyInstanceMetadata verifies that empty labels/annotations
// are omitted from YAML output due to omitempty behavior
func TestMetaDataHandler_WithEmptyInstanceMetadata(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store with empty metadata
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			ClusterName: "testcluster",
			ShortName:   "tc",
			NidLength:   4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{
			"x1000c0s0b0n0": {
				Metadata: fabrica.Metadata{
					Labels:      map[string]string{},
					Annotations: map[string]string{},
				},
			},
		},
		groupData: map[string]*group.Group{},
	}

	handler := handlers.MetaDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	// Verify the response is valid YAML and parses correctly
	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	if metadata.InstanceID != "x1000c0s0b0n0" {
		t.Errorf("Expected instance ID 'x1000c0s0b0n0', got '%s'", metadata.InstanceID)
	}

	// Assert that empty maps are omitted from YAML output (omitempty behavior)
	// yaml.v3's isZero recurses into structs, so the instance key should not appear
	// when both Labels and Annotations are empty maps
	responseBody := string(body)
	if strings.Contains(responseBody, "instance:") {
		t.Error("Expected 'instance:' key to be omitted from YAML when labels and annotations are empty")
	}
}

// TestMetaDataHandler_Issue100_MissingGroupData verifies that groups with missing data
// are included in vendor_data.Groups
func TestMetaDataHandler_Issue100_MissingGroupData(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store - compute group exists, missing-group does not
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://localhost:8888",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\npackages: []\n",
				},
			},
			// "missing-group" intentionally not in map
		},
	}

	// Add node to both groups
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "missing-group"})

	handler := handlers.MetaDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/meta-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	var metadata handlers.MetaData
	if err := yaml.Unmarshal(body, &metadata); err != nil {
		t.Fatalf("Failed to unmarshal metadata: %v", err)
	}

	// Verify missing group IS included
	if _, ok := metadata.InstanceData.V1.VendorData.Groups["missing-group"]; !ok {
		t.Error("Missing group should be in vendor_data")
	}
	if _, ok := metadata.InstanceData.V1.VendorData.Groups["compute"]; !ok {
		t.Error("Existing group should be in vendor_data")
	}
}

// TestVendorDataHandler_Issue100_MissingGroupData verifies that groups with missing data
// are excluded from vendor-data include list
func TestVendorDataHandler_Issue100_MissingGroupData(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://localhost:8888",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"compute": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\npackages: []\n",
				},
			},
			// "missing-group" not in map
		},
	}

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute", "missing-group"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	response := string(body)

	// Verify missing group is NOT in include list
	if strings.Contains(response, "missing-group.yaml") {
		t.Error("Missing group should not be in vendor-data include list")
	}
	if !strings.Contains(response, "compute.yaml") {
		t.Error("Existing group should be in vendor-data include list")
	}
}

func TestVendorDataHandler_BaseURL(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"compute"})

	const template = "#cloud-config\npackages: []\n"
	const configError = "vendor-data requires an absolute HTTP(S) base URL\n"
	tests := []struct {
		name        string
		clusterURL  string
		instanceURL string
		template    string
		wantStatus  int
		wantBody    string
	}{
		{
			name: "missing defaults with template", template: template,
			wantStatus: http.StatusInternalServerError, wantBody: configError,
		},
		{
			name:       "missing defaults without template",
			wantStatus: http.StatusOK, wantBody: "#include\n",
		},
		{
			name: "instance URL without defaults", instanceURL: "https://node.example/metadata/", template: template,
			wantStatus: http.StatusOK, wantBody: "#include\nhttps://node.example/metadata/compute.yaml\n",
		},
		{
			name: "cluster URL with proxy prefix", clusterURL: "http://cluster.example/metadata/", template: template,
			wantStatus: http.StatusOK, wantBody: "#include\nhttp://cluster.example/metadata/compute.yaml\n",
		},
		{
			name: "instance URL overrides defaults", clusterURL: "https://cluster.example", instanceURL: "https://node.example", template: template,
			wantStatus: http.StatusOK, wantBody: "#include\nhttps://node.example/compute.yaml\n",
		},
		{
			name: "relative cluster URL", clusterURL: "/metadata", template: template,
			wantStatus: http.StatusInternalServerError, wantBody: configError,
		},
		{
			name: "file URL override", clusterURL: "https://cluster.example", instanceURL: "file:///metadata", template: template,
			wantStatus: http.StatusInternalServerError, wantBody: configError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := &mockStore{
				instanceInfo: map[string]*handlers.InstanceInfo{},
				groupData: map[string]*group.Group{
					"compute": {Spec: group.GroupSpec{Template: tt.template}},
				},
			}
			if tt.instanceURL != "" {
				data.instanceInfo["x1000c0s0b0n0"] = &handlers.InstanceInfo{CloudInitBaseURL: tt.instanceURL}
			}
			var store handlers.Store = &mockStoreNoDefaults{instanceInfo: data.instanceInfo, groupData: data.groupData}
			if tt.clusterURL != "" {
				data.clusterDefaults = &handlers.ClusterDefaults{BaseURL: tt.clusterURL}
				store = data
			}
			req := httptest.NewRequest(http.MethodGet, "/vendor-data", nil)
			req.RemoteAddr = "10.0.0.100:12345"
			w := httptest.NewRecorder()
			handlers.VendorDataHandler(smd, store)(w, req)
			if w.Code != tt.wantStatus || w.Body.String() != tt.wantBody {
				t.Fatalf("GET /vendor-data got (%d, %q), want (%d, %q)", w.Code, w.Body, tt.wantStatus, tt.wantBody)
			}
		})
	}
}

// TestGroupUserDataHandler_WithNetworkConfig verifies that EthernetInterface data
// is injected into group templates as the interfaces array
func TestGroupUserDataHandler_WithNetworkConfig(t *testing.T) {
	// Setup mock SMD client with EthernetInterface data
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		MAC:  "b4:2e:99:be:1a:6d",
		IP:   "10.252.0.26",
	})

	// Add EthernetNICInfo (2 NICs)
	smd.AddEthernetNICInfo("x1000c0s0b0n0", []smdclient.EthernetNIC{
		{
			RedfishID:           "1",
			Description:         "Node Management Network",
			MACAddress:          "b4:2e:99:be:1a:6d",
			PermanentMACAddress: "b4:2e:99:be:1a:6d",
			InterfaceEnabled:    true,
		},
		{
			RedfishID:           "2",
			Description:         "High Speed Network",
			MACAddress:          "b4:2e:99:be:1a:6e",
			PermanentMACAddress: "b4:2e:99:be:1a:6e",
			InterfaceEnabled:    true,
		},
	})

	// Add EthernetInterfaces (IP/Network mappings)
	smd.AddEthernetInterfaces("x1000c0s0b0n0", []smdclient.EthernetInterface{
		{
			ID:          "b42e99be1a6d",
			Description: "Node Management Network",
			MACAddress:  "b4:2e:99:be:1a:6d",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.252.0.26", Network: "HMN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
		{
			ID:          "b42e99be1a6e",
			Description: "High Speed Network",
			MACAddress:  "b4:2e:99:be:1a:6e",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.100.0.26", Network: "HSN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
	})

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"network-config"})

	// Setup mock store with network config template
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL:       "http://localhost:8888",
			CloudProvider: "OpenCHAMI",
			Region:        "us-west-1",
			ClusterName:   "testcluster",
			ShortName:     "tc",
			NidLength:     4,
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"network-config": {
				Spec: group.GroupSpec{
					Description: "Network configuration for nodes",
					Template: `#cloud-config
network:
  version: 1
  config:
{% for iface in ds.interfaces %}    - type: physical
      name: {{ iface.name }}
      mac_address: {{ iface.mac }}
      subnets:
        - type: static
          address: {{ iface.ip }}/24
{% endfor %}`,
					MetaData: map[string]any{},
				},
			},
		},
	}

	handler := handlers.GroupUserDataHandler(smd, store)

	// Setup router with group parameter
	r := chi.NewRouter()
	r.Get(handlers.GroupUserDataRoute, handler)

	// Create test request
	req := httptest.NewRequest("GET", "/network-config.yaml", nil)
	req.RemoteAddr = "10.252.0.26:12345"
	w := httptest.NewRecorder()

	// Call handler via router
	r.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	template := string(body)

	// Verify output matches the original template, un-rendered
	if template != store.groupData["network-config"].Spec.Template {
		t.Errorf("Expected same template, got other template:\n%s", template)
	}
}

// TestMetaDataHandler_InterfacesFromBothSources checks that /meta-data lists
// the interfaces SMD knows from Redfish, from EthernetInterfaces, or from both.
func TestMetaDataHandler_InterfacesFromBothSources(t *testing.T) {
	const node = "x1000c0s0b0n0"
	nic := smdclient.EthernetNIC{RedfishID: "1", Description: "Redfish NIC", MACAddress: "B4:2E:99:BE:1A:6D", InterfaceEnabled: true}
	sameMAC := smdclient.EthernetInterface{MACAddress: "b4:2e:99:be:1a:6d", IPAddresses: []smdclient.IPMapping{{IPAddress: "10.252.0.26", Network: "HMN"}}}
	smdOnly := smdclient.EthernetInterface{Description: "SMD only", MACAddress: "b4:2e:99:be:1a:6e", IPAddresses: []smdclient.IPMapping{{IPAddress: "10.100.0.26", Network: "HSN"}}}

	redfishAndIP := map[string]any{"name": "eth0", "mac": nic.MACAddress, "description": "Redfish NIC", "enabled": true, "redfishid": "1", "ip": "10.252.0.26", "network": "HMN"}
	redfishOnly := map[string]any{"name": "eth0", "mac": nic.MACAddress, "description": "Redfish NIC", "enabled": true, "redfishid": "1"}
	smdOnlyAs := func(name string) map[string]any {
		return map[string]any{"name": name, "mac": smdOnly.MACAddress, "description": "SMD only", "ip": "10.100.0.26", "network": "HSN"}
	}

	for _, tt := range []struct {
		name   string
		nics   []smdclient.EthernetNIC
		ifaces []smdclient.EthernetInterface
		want   []map[string]any
	}{
		{"neither", nil, nil, nil},
		{"EthernetInterfaces only", nil, []smdclient.EthernetInterface{smdOnly}, []map[string]any{smdOnlyAs("eth0")}},
		{"Redfish only", []smdclient.EthernetNIC{nic}, nil, []map[string]any{redfishOnly}},
		{"both, joined by MAC", []smdclient.EthernetNIC{nic}, []smdclient.EthernetInterface{smdOnly, sameMAC}, []map[string]any{redfishAndIP, smdOnlyAs("eth1")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			smd := smdclient.NewMockSMDClient()
			smd.AddComponent(&smdclient.Component{ID: node, NID: 1000, Role: "compute", IP: "10.252.0.26"})
			smd.AddEthernetNICInfo(node, tt.nics)
			smd.AddEthernetInterfaces(node, tt.ifaces)

			req := httptest.NewRequest("GET", "/meta-data", nil)
			req.RemoteAddr = "10.252.0.26:12345"
			w := httptest.NewRecorder()
			handlers.MetaDataHandler(smd, &mockStore{clusterDefaults: &handlers.ClusterDefaults{}})(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("Expected status 200, got %d", w.Code)
			}
			var metadata handlers.MetaData
			if err := yaml.Unmarshal(w.Body.Bytes(), &metadata); err != nil {
				t.Fatalf("Failed to parse response: %v", err)
			}
			if got := metadata.InstanceData.V1.VendorData.Interfaces; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("interfaces:\n got %v\nwant %v", got, tt.want)
			}
		})
	}
}

// TestVendorDataHandler_GroupSorting verifies that groups are sorted by their Order field
// in the vendor-data include list
func TestVendorDataHandler_GroupSorting(t *testing.T) {
	// Setup mock SMD client
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	// Setup mock store with groups in random order
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://test.local",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"network": {
				Metadata: fabrica.Metadata{
					Name: "network",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\nnetwork: {}\n",
					Order:    10,
				},
			},
			"base": {
				Metadata: fabrica.Metadata{
					Name: "base",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\npackages: []\n",
					Order:    0,
				},
			},
			"applications": {
				Metadata: fabrica.Metadata{
					Name: "applications",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\nruncmd: []\n",
					Order:    100,
				},
			},
			"monitoring": {
				Metadata: fabrica.Metadata{
					Name: "monitoring",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\napt_packages: []\n",
					Order:    50,
				},
			},
		},
	}

	// Add node to groups in random order
	smd.AddGroupMembership("x1000c0s0b0n0", []string{"applications", "base", "monitoring", "network"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	response := string(body)
	lines := strings.Split(response, "\n")

	// Verify #include header
	if lines[0] != "#include" {
		t.Errorf("Expected first line '#include', got '%s'", lines[0])
	}

	// Verify groups are in sorted order by Order field
	// Expected order: base (0), network (10), monitoring (50), applications (100)
	expectedOrder := []string{
		"http://test.local/base.yaml",
		"http://test.local/network.yaml",
		"http://test.local/monitoring.yaml",
		"http://test.local/applications.yaml",
	}

	for i, expected := range expectedOrder {
		if i+1 >= len(lines) {
			t.Fatalf("Expected at least %d lines, got %d", len(expectedOrder)+1, len(lines))
		}
		if lines[i+1] != expected {
			t.Errorf("Line %d: expected '%s', got '%s'", i+1, expected, lines[i+1])
		}
	}
}

// TestVendorDataHandler_GroupSorting_MixedEmpty verifies sorting works correctly
// when some groups have empty templates and should be filtered out
func TestVendorDataHandler_GroupSorting_MixedEmpty(t *testing.T) {
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://test.local",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"z-last": {
				Metadata: fabrica.Metadata{
					Name: "z-last",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\nz: last\n",
					Order:    100,
				},
			},
			"empty-middle": {
				Metadata: fabrica.Metadata{
					Name: "empty-middle",
				},
				Spec: group.GroupSpec{
					Template: "", // Empty - should be filtered
					Order:    50,
				},
			},
			"a-first": {
				Metadata: fabrica.Metadata{
					Name: "a-first",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\na: first\n",
					Order:    0,
				},
			},
			"m-middle": {
				Metadata: fabrica.Metadata{
					Name: "m-middle",
				},
				Spec: group.GroupSpec{
					Template: "#cloud-config\nm: middle\n",
					Order:    25,
				},
			},
		},
	}

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"z-last", "empty-middle", "a-first", "m-middle"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", w.Code)
	}

	response := w.Body.String()

	// Verify empty group is filtered out
	if strings.Contains(response, "empty-middle.yaml") {
		t.Error("Empty group should be filtered out")
	}

	// Verify remaining groups are in sorted order: a-first (0), m-middle (25), z-last (100)
	expectedOrder := []string{
		"http://test.local/a-first.yaml",
		"http://test.local/m-middle.yaml",
		"http://test.local/z-last.yaml",
	}

	lines := strings.Split(strings.TrimSpace(response), "\n")
	for i, expected := range expectedOrder {
		if i+1 >= len(lines) {
			t.Fatalf("Expected at least %d lines, got %d", len(expectedOrder)+1, len(lines))
		}
		if lines[i+1] != expected {
			t.Errorf("Line %d: expected '%s', got '%s'", i+1, expected, lines[i+1])
		}
	}
}

// TestVendorDataHandler_GroupSorting_NoOrderField verifies backward compatibility
// when groups have no Order field set (all default to 0)
func TestVendorDataHandler_GroupSorting_NoOrderField(t *testing.T) {
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		IP:   "10.0.0.100",
	})

	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL: "http://test.local",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData: map[string]*group.Group{
			"group-a": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\ngroup: a\n",
					// No Order field - defaults to 0
				},
			},
			"group-b": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\ngroup: b\n",
					// No Order field - defaults to 0
				},
			},
			"group-c": {
				Spec: group.GroupSpec{
					Template: "#cloud-config\ngroup: c\n",
					// No Order field - defaults to 0
				},
			},
		},
	}

	smd.AddGroupMembership("x1000c0s0b0n0", []string{"group-c", "group-b", "group-a"})

	handler := handlers.VendorDataHandler(smd, store)
	req := httptest.NewRequest("GET", "/vendor-data", nil)
	req.RemoteAddr = "10.0.0.100:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", w.Code)
	}

	response := w.Body.String()
	lines := strings.Split(response, "\n")

	// Verify #include header
	if lines[0] != "#include" {
		t.Errorf("Expected first line '#include', got '%s'", lines[0])
	}

	// Verify the order matches the SMD membership slice: group-c, group-b, group-a
	expectedOrder := []string{
		"http://test.local/group-c.yaml",
		"http://test.local/group-b.yaml",
		"http://test.local/group-a.yaml",
	}
	for i, expected := range expectedOrder {
		if i+1 >= len(lines) {
			t.Fatalf("Expected at least %d lines, got %d", len(expectedOrder)+1, len(lines))
		}
		if lines[i+1] != expected {
			t.Errorf("Line %d: expected '%s', got '%s'", i+1, expected, lines[i+1])
		}
	}
}

// TestNetworkConfigHandler verifies the /network-config endpoint
// returns cloud-init network config v1 format with SMD data
func TestNetworkConfigHandler(t *testing.T) {
	// Setup mock SMD client with EthernetInterface data
	smd := smdclient.NewMockSMDClient()
	smd.AddComponent(&smdclient.Component{
		ID:   "x1000c0s0b0n0",
		NID:  1000,
		Role: "compute",
		MAC:  "b4:2e:99:be:1a:6d",
		IP:   "10.252.0.26",
	})

	// Add EthernetNICInfo (2 NICs)
	smd.AddEthernetNICInfo("x1000c0s0b0n0", []smdclient.EthernetNIC{
		{
			RedfishID:           "1",
			Description:         "Node Management Network",
			MACAddress:          "b4:2e:99:be:1a:6d",
			PermanentMACAddress: "b4:2e:99:be:1a:6d",
			InterfaceEnabled:    true,
		},
		{
			RedfishID:           "2",
			Description:         "High Speed Network",
			MACAddress:          "b4:2e:99:be:1a:6e",
			PermanentMACAddress: "b4:2e:99:be:1a:6e",
			InterfaceEnabled:    true,
		},
	})

	// Add EthernetInterfaces (IP/Network mappings)
	smd.AddEthernetInterfaces("x1000c0s0b0n0", []smdclient.EthernetInterface{
		{
			ID:          "b42e99be1a6d",
			Description: "Node Management Network",
			MACAddress:  "b4:2e:99:be:1a:6d",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.252.0.26", Network: "HMN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
		{
			ID:          "b42e99be1a6e",
			Description: "High Speed Network",
			MACAddress:  "b4:2e:99:be:1a:6e",
			IPAddresses: []smdclient.IPMapping{
				{IPAddress: "10.100.0.26", Network: "HSN"},
			},
			ComponentID: "x1000c0s0b0n0",
			Type:        "Node",
		},
	})

	// Setup mock store
	store := &mockStore{
		clusterDefaults: &handlers.ClusterDefaults{
			BaseURL:       "http://localhost:8888",
			CloudProvider: "OpenCHAMI",
			Region:        "us-west-1",
			ClusterName:   "testcluster",
		},
		instanceInfo: map[string]*handlers.InstanceInfo{},
		groupData:    map[string]*group.Group{},
	}

	handler := handlers.NetworkConfigHandler(smd, store)

	req := httptest.NewRequest("GET", "/network-config", nil)
	req.RemoteAddr = "10.252.0.26:12345"
	w := httptest.NewRecorder()

	handler(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("Failed to read response body: %v", err)
	}

	rendered := string(body)

	// cloud-init's network-config v1 schema allows no other keys here
	var parsed struct {
		Config []map[string]any `yaml:"config"`
	}
	if err := yaml.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("Failed to parse network-config: %v", err)
	}
	for _, item := range parsed.Config {
		for key := range item {
			switch key {
			case "type", "name", "mac_address", "mtu", "subnets", "accept-ra":
			default:
				t.Errorf("Key %q is not in cloud-init's schema for a physical interface", key)
			}
		}
	}

	// Verify network-config structure
	if !strings.Contains(rendered, "version: 1") {
		t.Error("Expected network-config version 1 in output")
	}
	if !strings.Contains(rendered, "config:") {
		t.Error("Expected 'config' section in network-config")
	}
	if !strings.Contains(rendered, "type: physical") {
		t.Error("Expected physical interface type in network-config")
	}

	// Verify interfaces are present
	if !strings.Contains(rendered, "eth0") {
		t.Error("Expected eth0 in network-config")
	}
	if !strings.Contains(rendered, "eth1") {
		t.Error("Expected eth1 in network-config")
	}

	// Verify MAC addresses
	if !strings.Contains(rendered, "b4:2e:99:be:1a:6d") {
		t.Error("Expected first MAC address in network-config")
	}
	if !strings.Contains(rendered, "b4:2e:99:be:1a:6e") {
		t.Error("Expected second MAC address in network-config")
	}

	// Verify IP addresses
	if !strings.Contains(rendered, "10.252.0.26") {
		t.Error("Expected first IP address in network-config")
	}
	if !strings.Contains(rendered, "10.100.0.26") {
		t.Error("Expected second IP address in network-config")
	}

	// Verify subnet format
	if !strings.Contains(rendered, "subnets:") {
		t.Error("Expected subnets section in network-config")
	}
	if !strings.Contains(rendered, "address:") {
		t.Error("Expected address in subnets")
	}
}
