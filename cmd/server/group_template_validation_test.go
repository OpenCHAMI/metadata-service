// SPDX-FileCopyrightText: 2026 OpenCHAMI Contributors
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openchami/fabrica/pkg/fabrica"
	v1 "github.com/openchami/metadata-service/apis/cloud-init.openchami.io/v1"
	"github.com/openchami/metadata-service/pkg/smdclient"
)

const nestedNetworkTemplate = `## template: jinja
#cloud-config
write_files:
{% for iface in ds.meta_data.instance_data.v1.vendor_data.interfaces %}
  {% for ip_info in iface.ip_addresses %}
    {% if "10.22." in ip_info.ip %}
  - path: /etc/NetworkManager/system-connections/ibp22s0.nmconnection
    permissions: '0600'
    content: |
      [connection]
      id=ibp22s0
      type=infiniband
      interface-name=ibp22s0
      [infiniband]
      transport-mode=datagram
      [ipv4]
      method=manual
      addresses={{ ip_info.ip }}/16
    {% endif %}
  {% endfor %}
{% endfor %}
`

func TestGroupTemplateValidationHTTP(t *testing.T) {
	tests := []struct {
		name     string
		template string
		status   int
		missing  string
	}{
		{"nested template without fake metadata", nestedNetworkTemplate, http.StatusCreated, ""},
		{"unknown external variable", nestedNetworkTemplate + "{{ absent.value }}", http.StatusBadRequest, "absent.value"},
		{"loop variable used after its scope", nestedNetworkTemplate + "{{ iface.name }}", http.StatusBadRequest, "iface.name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given a real resource router, isolated file storage and a known node.
			initTestStorageBackend(t)
			if err := registerResourcePrefixesSafely(); err != nil {
				t.Fatal(err)
			}
			saveClusterDefaultsFixture(t, "clusterdefaults-test", "test", "http://example.com", time.Now())
			smd := smdclient.NewMockSMDClient()
			smd.AddComponent(&smdclient.Component{ID: "x1000c0s0b0n0", IP: "192.0.2.10", NID: 1})
			smd.AddGroupMembership("x1000c0s0b0n0", []string{"cardinal-compute"})
			router := chi.NewRouter()
			RegisterGeneratedRoutes(router)
			RegisterCloudInitRoutes(router, smd, NewStorageAdapter())
			server := httptest.NewServer(router)
			t.Cleanup(server.Close)
			group := v1.Group{
				Metadata: fabrica.Metadata{Name: "cardinal-compute"},
				Spec:     v1.GroupSpec{Template: tt.template, OSVersion: "rhel-9"},
			}
			payload, err := json.Marshal(group)
			if err != nil {
				t.Fatal(err)
			}

			// When the group is created through the generated POST handler.
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/groups", bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := response.Body.Close(); err != nil {
					t.Error(err)
				}
			})
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}

			// Then validation rejects external requirements, not bound loop locals.
			if response.StatusCode != tt.status {
				t.Fatalf("POST /groups: status %d, want %d; body: %s", response.StatusCode, tt.status, body)
			}
			if tt.missing != "" {
				if !strings.Contains(string(body), tt.missing) {
					t.Fatalf("response does not identify missing path %q: %s", tt.missing, body)
				}
				return
			}
			var created v1.Group
			if err := json.Unmarshal(body, &created); err != nil {
				t.Fatal(err)
			}
			if !created.Status.Valid || !slices.Equal(created.Status.RequiredVariables, []string{"ds", "ds.meta_data.instance_data.v1.vendor_data.interfaces"}) {
				t.Fatalf("unexpected validation status: %+v", created.Status)
			}

			get, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/cardinal-compute.yaml", nil)
			if err != nil {
				t.Fatal(err)
			}
			get.Header.Set("X-Forwarded-For", "192.0.2.10")
			served, err := server.Client().Do(get)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := served.Body.Close(); err != nil {
					t.Error(err)
				}
			})
			cloudConfig, err := io.ReadAll(served.Body)
			if err != nil {
				t.Fatal(err)
			}
			if served.StatusCode != http.StatusOK || string(cloudConfig) != tt.template {
				t.Fatalf("NoCloud delivery: status %d, body %q", served.StatusCode, cloudConfig)
			}
		})
	}
}
