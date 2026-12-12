// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package v1

import (
	"context"
	"strings"
	"testing"
)

func TestGroupValidateSuccess(t *testing.T) {
	t.Parallel()

	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
hostname: {{ ds.hostname }}
role: "{{ ds.role }}"
syslog: "{{ ds.vendor_data.groups.rack1.syslog_forwarder }}"
note: "{{ custom_message }}"
`,
			MetaData: map[string]string{
				"custom_message": "hello from test",
			},
		},
	}

	if err := group.Validate(context.Background()); err != nil {
		t.Fatalf("Validate() returned error: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected group to be valid, got status: %+v", group.Status)
	}

	if group.Status.ErrorMessage != "" {
		t.Fatalf("expected empty error message, got %q", group.Status.ErrorMessage)
	}

	if group.Status.CurrentTemplateVersion == "" {
		t.Fatal("expected current template version to be set")
	}

	if len(group.Status.TemplateHistory) != 1 {
		t.Fatalf("expected 1 template history entry, got %d", len(group.Status.TemplateHistory))
	}

	if group.Status.TemplateHistory[0].Version != group.Status.CurrentTemplateVersion {
		t.Fatalf("expected current version %q to match history entry %q", group.Status.CurrentTemplateVersion, group.Status.TemplateHistory[0].Version)
	}

	required := make(map[string]bool, len(group.Status.RequiredVariables))
	for _, variable := range group.Status.RequiredVariables {
		required[variable] = true
	}

	for _, expected := range []string{"ds", "ds.hostname", "ds.role", "ds.vendor_data.groups.rack1.syslog_forwarder", "custom_message"} {
		if !required[expected] {
			t.Fatalf("expected required variables to contain %q, got %v", expected, group.Status.RequiredVariables)
		}
	}
}

func TestGroupValidateMissingRequiredVariable(t *testing.T) {
	t.Parallel()

	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
hostname: {{ missing_value }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err == nil {
		t.Fatal("expected Validate() to fail for missing variables")
	}

	if !strings.Contains(err.Error(), "missing required variables") {
		t.Fatalf("expected missing variable error, got %v", err)
	}

	if group.Status.Valid {
		t.Fatalf("expected invalid group status, got %+v", group.Status)
	}

	if !strings.Contains(group.Status.ErrorMessage, "missing_value") {
		t.Fatalf("expected missing variable in status error, got %q", group.Status.ErrorMessage)
	}

	if len(group.Status.TemplateHistory) != 1 {
		t.Fatalf("expected 1 template history entry, got %d", len(group.Status.TemplateHistory))
	}

	if group.Status.TemplateHistory[0].Valid {
		t.Fatalf("expected invalid template history entry, got %+v", group.Status.TemplateHistory[0])
	}
}

func TestGroupValidateDatasourcePaths(t *testing.T) {
	t.Parallel()

	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
hostname: {{ ds.hostname }}
merge_how:
- name: list
  settings: [append]
- name: dict
  settings: [no_replace, recurse_list]
users:
  - name: root
    ssh_authorized_keys: {{ ds.meta_data.instance_data.v1.public_keys }}
disable_root: false
`,
		},
	}

	if err := group.Validate(context.Background()); err != nil {
		t.Fatalf("Validate() returned error for ds.* paths: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected group with ds.* paths to be valid, got status: %+v", group.Status)
	}

	if group.Status.ErrorMessage != "" {
		t.Fatalf("expected empty error message, got %q", group.Status.ErrorMessage)
	}

	required := make(map[string]bool, len(group.Status.RequiredVariables))
	for _, variable := range group.Status.RequiredVariables {
		required[variable] = true
	}

	for _, expected := range []string{"ds", "ds.hostname", "ds.meta_data.instance_data.v1.public_keys"} {
		if !required[expected] {
			t.Fatalf("expected required variables to contain %q, got %v", expected, group.Status.RequiredVariables)
		}
	}
}

func TestGroupValidateExcludesInterfaces(t *testing.T) {
	t.Parallel()

	// Test that "interfaces" and "ds.*" are excluded from required variables
	// Templates can reference ds.interfaces directly without custom metadata
	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
# Template uses ds.interfaces for network configuration
{% for iface in ds.interfaces %}
interface: {{ iface.name }}
{% endfor %}
custom_var: {{ my_custom_value }}
`,
			MetaData: map[string]string{
				"my_custom_value": "test-value",
			},
		},
	}

	if err := group.Validate(context.Background()); err != nil {
		t.Fatalf("Validate() returned error for ds.interfaces template: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected group with ds.interfaces to be valid, got status: %+v", group.Status)
	}

	required := make(map[string]bool, len(group.Status.RequiredVariables))
	for _, variable := range group.Status.RequiredVariables {
		required[variable] = true
	}

	// Loop variable "iface" and its properties should be excluded
	for _, excluded := range []string{"iface", "iface.name"} {
		if required[excluded] {
			t.Fatalf("expected loop variable %q to be excluded from required variables, got %v", excluded, group.Status.RequiredVariables)
		}
	}

	// ds.interfaces should be in required list but pass validation
	if !required["ds.interfaces"] {
		t.Fatalf("expected required variables to contain %q, got %v", "ds.interfaces", group.Status.RequiredVariables)
	}

	// Custom variable should still be required
	if !required["my_custom_value"] {
		t.Fatalf("expected required variables to contain %q, got %v", "my_custom_value", group.Status.RequiredVariables)
	}
}

func TestGroupValidateNestedLoopVariables(t *testing.T) {
	t.Parallel()

	// Test the exact template pattern from the error report:
	// {% for iface in ds.interfaces %} ... {% for ip_info in iface.IPAddresses %}
	// Loop variables (iface, ip_info) and their properties should be excluded
	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
write_files:
{% for iface in ds.interfaces %}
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
`,
		},
	}

	// This should pass because:
	// - ds.interfaces is a built-in datasource path
	// - iface and ip_info are loop variables
	// - iface.ip_addresses and ip_info.ip are properties of loop variables
	if err := group.Validate(context.Background()); err != nil {
		t.Fatalf("Validate() should succeed for nested loop template, got error: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid group status, got: %+v", group.Status)
	}

	// Verify no loop variables or their properties are in required list
	required := make(map[string]bool, len(group.Status.RequiredVariables))
	for _, variable := range group.Status.RequiredVariables {
		required[variable] = true
	}

	for _, excluded := range []string{"iface", "ip_info", "iface.ip_addresses", "ip_info.ip"} {
		if required[excluded] {
			t.Fatalf("expected loop variable %q to be excluded from required variables, got %v", excluded, group.Status.RequiredVariables)
		}
	}

	// ds.interfaces should be in required list (it exists in sampleMetadata)
	if !required["ds.interfaces"] {
		t.Fatalf("expected required variables to contain %q, got %v", "ds.interfaces", group.Status.RequiredVariables)
	}
}
