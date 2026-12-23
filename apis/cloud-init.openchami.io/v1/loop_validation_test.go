// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package v1

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestGroupValidateLoopScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template string
		required []string
		missing  string
	}{
		{
			name:     "reference before binding remains external",
			template: `{{ iface.name }} {% for iface in ds.interfaces %}{{ iface.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "iface", "iface.name"},
			missing:  "iface.name",
		},
		{
			name:     "reference after binding remains external",
			template: `{% for iface in ds.interfaces %}{{ iface.name }}{% endfor %} {{ iface.name }}`,
			required: []string{"ds", "ds.interfaces", "iface", "iface.name"},
			missing:  "iface.name",
		},
		{
			name:     "iterable is resolved before the same name is bound",
			template: `{% for iface in iface.members %}{{ iface.name }}{% endfor %}`,
			required: []string{"iface", "iface.members"},
			missing:  "iface.members",
		},
		{
			name:     "whitespace control on loop and expressions",
			template: `{%- for iface in ds.interfaces -%}{{- iface.name -}}{%- endfor -%}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "whitespace controlled external expression is required",
			template: `{{- ds.missing_path -}}`,
			required: []string{"ds", "ds.missing_path"},
			missing:  "ds.missing_path",
		},
		{
			name:     "nested whitespace controlled loops restore outer shadowed binding",
			template: `{%- for iface in ds.interfaces -%}{%- for iface in iface.IPAddresses -%}{{- iface.IPAddress -}}{%- endfor -%}{{- iface.name -}}{%- endfor -%}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "for else target is external",
			template: `{% for iface in ds.interfaces %}{{ iface.name }}{% else %}{{ iface.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "iface", "iface.name"},
			missing:  "iface.name",
		},
		{
			name:     "inner for else retains outer binding",
			template: `{% for iface in ds.interfaces %}{% for ip in iface.IPAddresses %}{{ ip.IPAddress }}{% else %}{{ iface.name }} {{ ip.IPAddress }}{% endfor %}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "ip", "ip.IPAddress"},
			missing:  "ip.IPAddress",
		},
		{
			name:     "inner for else restores shadowed outer binding and loop",
			template: `{% for iface in ds.interfaces %}{% for iface in iface.IPAddresses %}{{ iface.IPAddress }}{% else %}{{ iface.name }} {{ loop.index }}{% endfor %}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "outermost for else has no loop builtin",
			template: `{% for iface in ds.interfaces %}{{ iface.name }}{% else %}{{ loop.index }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "loop", "loop.index"},
			missing:  "loop.index",
		},
		{
			name:     "if else does not end loop scope",
			template: `{% for iface in ds.interfaces %}{% if iface.enabled %}{{ iface.name }}{% else %}{{ iface.mac }}{% endif %}{{ iface.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "parenthesized if else does not end loop scope",
			template: `{% for iface in ds.interfaces %}{% if(iface.enabled) %}{{ iface.name }}{% else %}{{ iface.mac }}{% endif %}{{ iface.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "multiline iterable leaves the loop variable bound",
			template: "{% for iface in\n ds.interfaces %}{{ iface.name }}{% endfor %}",
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "an unfinished raw block preserves earlier requirements",
			template: `{{ missing.before }}{% raw %}{{ ignored.inside }}`,
			required: []string{"missing", "missing.before"},
			missing:  "missing.before",
		},
		{
			name:     "numeric literals are not paths",
			template: `{{ -1 }} {{ -1.5 }} {{ +2 }} {{ 1 }} {{ 1.5 }} {{- -2.5 -}} {{- ds.hostname -}}`,
			required: []string{"ds", "ds.hostname"},
		},
		{
			name:     "boolean and none literals in assignments are not paths",
			template: `{% set enabled = true %}{{ enabled }}{% with disabled = False, unset = none %}{{ disabled }} {{ unset }}{% endwith %}{{ None }}`,
		},
		{
			name:     "loop builtin is local within the body",
			template: `{% for iface in ds.interfaces %}{{ loop.index }} {{ iface.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "loop builtin is external outside the body",
			template: `{{ loop.index }} {% for iface in ds.interfaces %}{{ loop.index }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "loop", "loop.index"},
			missing:  "loop.index",
		},
		{
			name:     "unknown external remains required inside loop",
			template: `{% for iface in ds.interfaces %}{{ iface.name }} {{ unknown.value }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces", "unknown", "unknown.value"},
			missing:  "unknown.value",
		},
		{
			name:     "original IP address fields are loop locals",
			template: `{% for iface in ds.interfaces %}{% for ip_info in iface.IPAddresses %}{{ ip_info.IPAddress }}{% endfor %}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "comma separated targets are local",
			template: `{% for key, value in ds.interfaces %}{{ key.name }} {{ value.name }}{% endfor %}`,
			required: []string{"ds", "ds.interfaces"},
		},
		{
			name:     "set initializer still checks external paths",
			template: `{% set host = ds.missing_path %}{{ host }}`,
			required: []string{"ds", "ds.missing_path"},
			missing:  "ds.missing_path",
		},
		{
			name:     "set belongs to enclosing loop instead of if",
			template: `{% for iface in ds.interfaces %}{% if iface %}{% set address = iface.ip %}{% endif %}{{ address }}{% endfor %}{{ address }}`,
			required: []string{"address", "ds", "ds.interfaces"},
			missing:  "address",
		},
		{
			name:     "with initializers use outer scope",
			template: `{% with host = ds.hostname, alias = host.name %}{{ host }}{{ alias }}{% endwith %}`,
			required: []string{"ds", "ds.hostname", "host", "host.name"},
			missing:  "host.name",
		},
		{
			name:     "with locals end with the block",
			template: `{% with host = ds.hostname, labels = ['a,b'] %}{{ host }}{{ labels }}{% endwith %}{{ labels }}`,
			required: []string{"ds", "ds.hostname", "labels"},
			missing:  "labels",
		},
		{
			name:     "macro parameters with defaults end with the macro",
			template: `{% macro item(a = helper('x,y'), b = 'quoted,comma') %}{{ a }}{{ b }}{% endmacro %}{{ b }}`,
			required: []string{"b"},
			missing:  "b",
		},
		{
			name:     "comments and raw regions are ignored",
			template: `{# {% for hidden in absent %} {{ bogus.value }} #}{% raw %}{% for fake in absent %}{{ fake.name }}{% endfor %}{% endraw %}{{ hidden.name }}`,
			required: []string{"hidden", "hidden.name"},
			missing:  "hidden.name",
		},
		{
			name:     "a mismatched inner block does not leak an ended loop binding",
			template: `{% for iface in ds.interfaces %}{% if iface.enabled %}{% endfor %}{{ iface.ip }}`,
			required: []string{"ds", "ds.interfaces", "iface", "iface.ip"},
			missing:  "iface.ip",
		},
		{
			name:     "raw region accepts unmatched template delimiters",
			template: `{% raw %}{{ incomplete {% for fake in absent %}{% endraw %}{{ ds.hostname }}`,
			required: []string{"ds", "ds.hostname"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			group := &Group{Spec: GroupSpec{Template: tt.template}}

			err := group.Validate(context.Background())

			if tt.missing == "" && err != nil {
				t.Errorf("Validate() returned unexpected error: %v", err)
			}
			if tt.missing != "" && (err == nil || !strings.Contains(err.Error(), tt.missing)) {
				t.Errorf("Validate() error = %v; want missing path %q", err, tt.missing)
			}
			if !slices.Equal(group.Status.RequiredVariables, tt.required) {
				t.Errorf("required variables = %v; want %v", group.Status.RequiredVariables, tt.required)
			}
		})
	}
}

func TestGroupValidateDeeplyNestedScopes(t *testing.T) {
	t.Parallel()
	const depth = 4000
	tmpl := strings.Repeat("{% if ds %}", depth) +
		strings.Repeat("{{ ds.hostname }}", depth) + strings.Repeat("{% endif %}", depth)
	group := Group{Spec: GroupSpec{Template: tmpl}}

	err := group.Validate(t.Context())

	if err != nil {
		t.Fatalf("deeply nested template: %v", err)
	}
	if !slices.Equal(group.Status.RequiredVariables, []string{"ds", "ds.hostname"}) {
		t.Fatalf("required variables = %v", group.Status.RequiredVariables)
	}
}
