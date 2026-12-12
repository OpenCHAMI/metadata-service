// SPDX-FileCopyrightText: 2026 OpenCHAMI Contributors
//
// SPDX-License-Identifier: MIT

package v1

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func BenchmarkExtractTemplateVariablesDeepScopes(b *testing.B) {
	for _, depth := range []int{1000, 2000, 4000} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			tmpl := strings.Repeat("{% if ds %}", depth) +
				strings.Repeat("{{ ds.hostname }}", depth) + strings.Repeat("{% endif %}", depth)
			b.SetBytes(int64(len(tmpl)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if got := extractTemplateVariables(tmpl); !slices.Equal(got, []string{"ds", "ds.hostname"}) {
					b.Fatalf("required variables = %v", got)
				}
			}
		})
	}
}
