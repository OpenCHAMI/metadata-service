// Copyright © 2025 OpenCHAMI a Series of LF Projects, LLC
//
// SPDX-License-Identifier: MIT

package v1

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
)

var (
	templateTagPattern    = regexp.MustCompile(`(?s)\{\{.*?\}\}|\{%.*?%\}|\{#.*?#\}`)
	templateRawEndPattern = regexp.MustCompile(`\{%[-+]?\s*endraw\s*[-+]?%\}`)
	templatePathPattern   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z0-9_]+)*$`)
	templateForPattern    = regexp.MustCompile(`^for\s+([a-zA-Z_][a-zA-Z0-9_]*(?:\s*,\s*[a-zA-Z_][a-zA-Z0-9_]*)*)\s+in\s+(.+)$`)
)

type templateBlock struct {
	kind    string
	targets []string
	active  bool
}

// extractTemplateVariables is a best-effort scan, not a Jinja syntax validator.
// It recognizes simple paths in output expressions and loop iterables; filters,
// calls, indexing, compound expressions, and other Jinja block scopes are not parsed.
func extractTemplateVariables(tmpl string) []string {
	var blocks []templateBlock
	variables := make(map[string]struct{})
	bindings := make(map[string]int)
	for rest := tmpl; rest != ""; {
		location := templateTagPattern.FindStringIndex(rest)
		if location == nil {
			break
		}
		tag := rest[location[0]:location[1]]
		rest = rest[location[1]:]
		if strings.HasPrefix(tag, "{#") {
			continue
		}
		content := tag[2 : len(tag)-2]
		if len(content) > 0 && strings.ContainsRune("+-", rune(content[0])) {
			content = content[1:]
		}
		if len(content) > 0 && strings.ContainsRune("+-", rune(content[len(content)-1])) {
			content = content[:len(content)-1]
		}
		content = strings.TrimSpace(content)
		if strings.HasPrefix(tag, "{{") {
			addTemplateVariable(variables, bindings, content)
			continue
		}
		if content == "raw" {
			end := templateRawEndPattern.FindStringIndex(rest)
			if end == nil {
				break
			}
			rest = rest[end[1]:]
			continue
		}
		if match := templateForPattern.FindStringSubmatch(content); match != nil {
			addTemplateVariable(variables, bindings, strings.TrimSpace(match[2]))
			targets := strings.Split(match[1], ",")
			for i := range targets {
				targets[i] = strings.TrimSpace(targets[i])
			}
			targets = append(targets, "loop")
			changeTemplateBindings(bindings, targets, 1)
			blocks = append(blocks, templateBlock{kind: "for", targets: targets, active: true})
			continue
		}
		keyword := content
		if end := strings.IndexFunc(content, func(r rune) bool {
			return r == '(' || unicode.IsSpace(r)
		}); end >= 0 {
			keyword = content[:end]
		}
		switch keyword {
		case "if":
			blocks = append(blocks, templateBlock{kind: "if"})
		case "else":
			if len(blocks) > 0 {
				block := &blocks[len(blocks)-1]
				if block.kind == "for" && block.active {
					changeTemplateBindings(bindings, block.targets, -1)
					block.active = false
				}
			}
		case "endif", "endfor":
			if len(blocks) > 0 && "end"+blocks[len(blocks)-1].kind == keyword {
				block := blocks[len(blocks)-1]
				if block.active {
					changeTemplateBindings(bindings, block.targets, -1)
				}
				blocks = blocks[:len(blocks)-1]
			}
		}
	}

	out := make([]string, 0, len(variables))
	for variable := range variables {
		out = append(out, variable)
	}
	sort.Strings(out)
	return out
}

func changeTemplateBindings(bindings map[string]int, targets []string, delta int) {
	for _, target := range targets {
		bindings[target] += delta
		if bindings[target] == 0 {
			delete(bindings, target)
		}
	}
}

func addTemplateVariable(variables map[string]struct{}, bindings map[string]int, path string) {
	if !templatePathPattern.MatchString(path) {
		return
	}
	root, _, _ := strings.Cut(path, ".")
	if bindings[root] > 0 {
		return
	}
	variables[root] = struct{}{}
	variables[path] = struct{}{}
}
