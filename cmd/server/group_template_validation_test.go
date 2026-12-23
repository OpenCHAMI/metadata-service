// SPDX-FileCopyrightText: 2026 OpenCHAMI Contributors
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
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

const reportedNetworkTemplate = `#cloud-config
write_files:
{% for iface in ds.meta_data.instance_data.v1.vendor_data.interfaces %}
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
`

func TestGroupTemplateValidationHTTP(t *testing.T) {
	const jinja = "## template: jinja\n#cloud-config\n"
	// Issue #86 uses ip_info inside an iface loop without binding ip_info.
	// A loop over that interface's IP addresses supplies the missing binding.
	boundNetworkTemplate := strings.Replace(reportedNetworkTemplate,
		`  {% if "10.22." in ip_info.ip %}`,
		"  {% for ip_info in iface.ip_addresses %}\n    {% if \"10.22.\" in ip_info.ip %}", 1)
	boundNetworkTemplate = strings.Replace(boundNetworkTemplate, "  {% endfor %}", "  {% endfor %}\n{% endfor %}", 1)
	// Flat group metadata cannot bind a loop local or supply nested ip_info.ip.
	reportedMetadata := map[string]any{"cluster": "cardinal", "ip_info": "", "ip_info.ip": ""}
	tests := []struct {
		name     string
		group    string
		template string
		metadata map[string]any
		status   int
		missing  string
		required []string
	}{
		{
			name:     "nested template with the NoCloud interface path",
			template: nestedNetworkTemplate,
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.instance_data.v1.vendor_data.interfaces"},
		},
		{
			name:     "unknown external variable",
			template: nestedNetworkTemplate + "{{ absent.value }}",
			status:   http.StatusBadRequest,
			missing:  "absent.value",
		},
		{
			name:     "loop variable used after its scope",
			template: nestedNetworkTemplate + "{{ iface.name }}",
			status:   http.StatusBadRequest,
			missing:  "iface.name",
		},
		{
			name:     "issue 86 template with unbound ip_info",
			template: reportedNetworkTemplate,
			metadata: reportedMetadata,
			status:   http.StatusBadRequest,
			missing:  "ip_info.ip",
		},
		{
			name:     "issue 86 template with scoped ip_info",
			template: boundNetworkTemplate,
			metadata: map[string]any{"cluster": "cardinal"},
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.instance_data.v1.vendor_data.interfaces"},
		},
		{
			name:     "cloud-init hostname",
			template: jinja + "hostname: {{ v1.local_hostname }}\n",
			status:   http.StatusCreated,
			required: []string{"v1", "v1.local_hostname"},
		},
		{
			name:     "cloud-init platform and machine",
			template: jinja + "platform: {{ v1.platform }}/{{ v1.machine }}\n",
			status:   http.StatusCreated,
			required: []string{"v1", "v1.machine", "v1.platform"},
		},
		{
			name:     "set binding",
			template: jinja + "{% set h = ds.meta_data.hostname %}hostname: {{ h }}\n",
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.hostname"},
		},
		{
			name:     "with binding",
			template: jinja + "{% with h = ds.meta_data.hostname %}hostname: {{ h }}{% endwith %}\n",
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.hostname"},
		},
		{
			name:     "macro parameter",
			template: jinja + "{% macro m(a) %}{{ a }}{% endmacro %}value: {{ m('x') }}\n",
			status:   http.StatusCreated,
		},
		{
			name:     "own group metadata",
			group:    "compute",
			template: jinja + "color: {{ ds.meta_data.instance_data.v1.vendor_data.groups.compute.color }}\n",
			metadata: map[string]any{"color": "blue"},
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.instance_data.v1.vendor_data.groups.compute.color"},
		},
		{
			name:     "own nested group metadata",
			group:    "compute",
			template: jinja + "partition: {{ ds.meta_data.instance_data.v1.vendor_data.groups.compute.slurm.partition }}\n",
			metadata: map[string]any{"slurm": map[string]any{"partition": "batch", "enabled": true}},
			status:   http.StatusCreated,
			required: []string{"ds", "ds.meta_data.instance_data.v1.vendor_data.groups.compute.slurm.partition"},
		},
		{
			name:     "site-specific labels and annotations",
			template: jinja + "interface: {{ ds.meta_data.instance_data.v1.vendor_data.instance.labels.ipoib_interface }}\nexport: {{ ds.meta_data.instance_data.v1.vendor_data.instance.annotations.apps_volume }}\n",
			status:   http.StatusCreated,
			required: []string{
				"ds",
				"ds.meta_data.instance_data.v1.vendor_data.instance.annotations.apps_volume",
				"ds.meta_data.instance_data.v1.vendor_data.instance.labels.ipoib_interface",
			},
		},
		{
			name:     "unknown key in own group metadata",
			group:    "compute",
			template: jinja + "color: {{ ds.meta_data.instance_data.v1.vendor_data.groups.compute.colour }}\n",
			metadata: map[string]any{"color": "blue"},
			status:   http.StatusBadRequest,
			missing:  "ds.meta_data.instance_data.v1.vendor_data.groups.compute.colour",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groupName := tt.group
			if groupName == "" {
				groupName = "cardinal-compute"
			}
			// Given a real resource router, isolated file storage and a known node.
			initTestStorageBackend(t)
			if err := registerResourcePrefixesSafely(); err != nil {
				t.Fatal(err)
			}
			saveClusterDefaultsFixture(t, "clusterdefaults-test", "test", "http://example.com", time.Now())
			smd := smdclient.NewMockSMDClient()
			smd.AddGroupMembership("x1000c0s0b0n0", []string{groupName})
			router := chi.NewRouter()
			RegisterGeneratedRoutes(router)
			RegisterCloudInitRoutes(router, smd, NewStorageAdapter(), false)
			server := httptest.NewServer(router)
			t.Cleanup(server.Close)
			peerIP, _, err := net.SplitHostPort(server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			smd.AddComponent(&smdclient.Component{ID: "x1000c0s0b0n0", IP: peerIP, NID: 1})
			group := v1.Group{
				Metadata: fabrica.Metadata{Name: groupName},
				Spec:     v1.GroupSpec{Template: tt.template, MetaData: tt.metadata, OSVersion: "rhel-9"},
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
			if !created.Status.Valid || !slices.Equal(created.Status.RequiredVariables, tt.required) {
				t.Fatalf("unexpected validation status: %+v", created.Status)
			}

			get, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/"+groupName+".yaml", nil)
			if err != nil {
				t.Fatal(err)
			}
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
