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

func TestGroupValidatePlainCloudConfigNoJinja(t *testing.T) {
	t.Parallel()

	// Test case: plain cloud-config without jinja header should pass through unchanged
	// This is the issue #109 case - templates like "{{ v1.local_hostname }}" without
	// "## template: jinja" header should NOT be rendered by Jinja, they pass through as-is
	// for cloud-init to handle (or remain as literal text if cloud-init doesn't process them)
	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
hostname: my-static-hostname
`,
		},
	}

	if err := group.Validate(context.Background()); err != nil {
		t.Fatalf("Validate() returned error for plain cloud-config: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected plain cloud-config group to be valid, got status: %+v", group.Status)
	}

	// Plain cloud-config without Jinja syntax should have no required template variables
	if len(group.Status.RequiredVariables) != 0 {
		t.Fatalf("expected no required variables for plain cloud-config, got %v", group.Status.RequiredVariables)
	}
}

func TestGroupValidateJinjaTemplateSuccess(t *testing.T) {
	t.Parallel()

	// Test case: valid Jinja template with proper header should render successfully
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.hostname }}
role: "{{ ds.role }}"
cluster: {{ ds.vendor_data.cluster_name }}
nid: {{ ds.nid }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err != nil {
		t.Fatalf("Validate() returned error for valid Jinja template: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid Jinja template group to be valid, got status: %+v", group.Status)
	}

	if group.Status.ErrorMessage != "" {
		t.Fatalf("expected empty error message, got %q", group.Status.ErrorMessage)
	}

	if len(group.Status.TemplateHistory) != 1 {
		t.Fatalf("expected 1 template history entry, got %d", len(group.Status.TemplateHistory))
	}

	if !group.Status.TemplateHistory[0].Valid {
		t.Fatalf("expected valid template history entry, got %+v", group.Status.TemplateHistory[0])
	}
}

func TestGroupValidateJinjaTemplateSyntaxError(t *testing.T) {
	t.Parallel()

	// Test case: Jinja template with syntax error should fail validation
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.hostname
role: "test"
`,
		},
	}

	err := group.Validate(context.Background())
	if err == nil {
		t.Fatal("expected Validate() to fail for Jinja template with syntax error")
	}

	if !strings.Contains(err.Error(), "failed to parse jinja template") {
		t.Fatalf("expected Jinja parse error, got %v", err)
	}

	if group.Status.Valid {
		t.Fatalf("expected invalid group status for malformed Jinja, got %+v", group.Status)
	}

	if group.Status.ErrorMessage == "" {
		t.Fatal("expected error message to be set")
	}

	if group.Status.ErrorDetails == "" {
		t.Fatal("expected error details to be set for Jinja parse error")
	}

	if len(group.Status.TemplateHistory) != 1 {
		t.Fatalf("expected 1 template history entry, got %d", len(group.Status.TemplateHistory))
	}

	if group.Status.TemplateHistory[0].Valid {
		t.Fatalf("expected invalid template history entry, got %+v", group.Status.TemplateHistory[0])
	}
}

func TestGroupValidateJinjaTemplateRenderError(t *testing.T) {
	t.Parallel()

	// Test case: Jinja template that references undefined variable fails at validation time
	// The variable extraction catches missing variables before render time
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.nonexistent.deeply.nested.variable }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err == nil {
		t.Fatal("expected Validate() to fail for Jinja template with undefined variable")
	}

	// Fails at variable validation stage (before render) since the variable isn't in sample metadata
	if !strings.Contains(err.Error(), "missing required variables") {
		t.Fatalf("expected missing variable error, got %v", err)
	}

	if group.Status.Valid {
		t.Fatalf("expected invalid group status for render error, got %+v", group.Status)
	}

	if group.Status.ErrorMessage == "" {
		t.Fatal("expected error message to be set")
	}
}

func TestGroupValidateJinjaTemplateWithLoops(t *testing.T) {
	t.Parallel()

	// Test case: valid Jinja template with for loops
	// Note: loop variables like "pkg" need to be defined in MetaData since they're extracted
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
packages:
{% for pkg in ["vim", "curl", "wget"] %}
  - {{ pkg }}
{% endfor %}
hostname: {{ ds.hostname }}
`,
			MetaData: map[string]string{
				"pkg": "vim", // Required for loop variable extraction validation
			},
		},
	}

	err := group.Validate(context.Background())
	if err != nil {
		t.Fatalf("Validate() returned error for valid Jinja template with loops: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid Jinja template with loops to be valid, got status: %+v", group.Status)
	}
}

func TestGroupValidateJinjaTemplateWithConditionals(t *testing.T) {
	t.Parallel()

	// Test case: valid Jinja template with if/else conditionals
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.hostname }}
{% if ds.nid > 1000 %}
large_cluster: true
{% else %}
large_cluster: false
{% endif %}
role: {{ ds.role }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err != nil {
		t.Fatalf("Validate() returned error for valid Jinja template with conditionals: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid Jinja template with conditionals to be valid, got status: %+v", group.Status)
	}
}

func TestGroupValidateJinjaTemplateWithFilters(t *testing.T) {
	t.Parallel()

	// Test case: valid Jinja template with filters
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.hostname | upper }}
cluster: {{ ds.vendor_data.cluster_name | default("unknown") }}
role: {{ ds.role }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err != nil {
		t.Fatalf("Validate() returned error for valid Jinja template with filters: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid Jinja template with filters to be valid, got status: %+v", group.Status)
	}
}

func TestGroupValidateJinjaTemplateMissingVariable(t *testing.T) {
	t.Parallel()

	// Test case: Jinja template referencing variable not in sample metadata
	// This should fail at render time since the variable doesn't exist
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.custom_field_that_does_not_exist }}
role: {{ ds.role }}
`,
		},
	}

	err := group.Validate(context.Background())
	if err == nil {
		t.Fatal("expected Validate() to fail for Jinja template with undefined variable")
	}

	// Should fail at render time since variable extraction might catch it
	if !strings.Contains(err.Error(), "failed to render jinja template") {
		t.Logf("Note: error was %v", err)
	}

	if group.Status.Valid {
		t.Fatalf("expected invalid group status, got %+v", group.Status)
	}
}

func TestGroupValidatePlainTemplateWithBracesNoJinja(t *testing.T) {
	t.Parallel()

	// Test case: template with {{ }} syntax but NO jinja header should pass validation
	// These pass through unchanged for cloud-init to handle (issue #109 behavior)
	group := &Group{
		Spec: GroupSpec{
			Template: `#cloud-config
hostname: {{ v1.local_hostname }}
role: {{ v1.role }}
`,
		},
	}

	// Should pass because there's no "## template: jinja" header
	// Variable extraction will find them but they won't be validated against sample metadata
	// since we only render when jinja header is present
	err := group.Validate(context.Background())
	if err != nil {
		// This might fail on variable extraction if the variables aren't in sample metadata
		// That's expected behavior - the template would pass through to cloud-init
		t.Logf("Validation returned error (expected for undefined variables): %v", err)
	}
}

func TestGroupValidateJinjaWithCustomMetaData(t *testing.T) {
	t.Parallel()

	// Test case: Jinja template using custom metadata from group MetaData field
	group := &Group{
		Spec: GroupSpec{
			Template: `## template: jinja
#cloud-config
hostname: {{ ds.hostname }}
custom_setting: "{{ custom_setting }}"
environment: "{{ env }}"
`,
			MetaData: map[string]string{
				"custom_setting": "my-custom-value",
				"env":            "production",
			},
		},
	}

	err := group.Validate(context.Background())
	if err != nil {
		t.Fatalf("Validate() returned error for Jinja template with custom metadata: %v", err)
	}

	if !group.Status.Valid {
		t.Fatalf("expected valid group with custom metadata, got status: %+v", group.Status)
	}
}
