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
	templateNamePattern   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	templateForPattern    = regexp.MustCompile(`(?s)^for\s+([a-zA-Z_][a-zA-Z0-9_]*(?:\s*,\s*[a-zA-Z_][a-zA-Z0-9_]*)*)\s+in\s+(.+)$`)
	templateSetPattern    = regexp.MustCompile(`(?s)^set\s+([a-zA-Z_][a-zA-Z0-9_]*(?:\s*,\s*[a-zA-Z_][a-zA-Z0-9_]*)*)\s*=\s*(.+)$`)
	templateMacroPattern  = regexp.MustCompile(`(?s)^macro\s+([a-zA-Z_][a-zA-Z0-9_]*)\s*\((.*)\)$`)
)

type templateBlock struct {
	kind    string
	targets []string
}

// extractTemplateVariables is a best-effort scan, not a Jinja syntax validator.
// It recognizes simple paths and bindings in loops, inline set, with, and macro.
// Filters, calls, indexing, compound expressions, and other Jinja block scopes are not parsed.
func extractTemplateVariables(tmpl string) []string {
	var blocks []templateBlock
	openBlocks := make(map[string]int)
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
			blocks = append(blocks, templateBlock{kind: "for", targets: targets})
			openBlocks["for"]++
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
			openBlocks["if"]++
		case "set":
			if match := templateSetPattern.FindStringSubmatch(content); match != nil {
				addTemplateVariable(variables, bindings, strings.TrimSpace(match[2]))
				targets := strings.Split(match[1], ",")
				for i := range targets {
					targets[i] = strings.TrimSpace(targets[i])
				}
				bindInTemplateScope(blocks, bindings, targets)
			}
		case "with", "macro":
			args := content[len(keyword):]
			if keyword == "macro" {
				match := templateMacroPattern.FindStringSubmatch(content)
				if match == nil {
					continue
				}
				bindInTemplateScope(blocks, bindings, []string{match[1]})
				args = match[2]
			}
			var targets []string
			for _, arg := range splitTemplateArguments(args) {
				name, value, assigned := strings.Cut(arg, "=")
				name = strings.TrimSpace(name)
				if templateNamePattern.MatchString(name) && (assigned || keyword == "macro") {
					if keyword == "with" {
						addTemplateVariable(variables, bindings, strings.TrimSpace(value))
					}
					targets = append(targets, name)
				}
			}
			changeTemplateBindings(bindings, targets, 1)
			blocks = append(blocks, templateBlock{kind: keyword, targets: targets})
			openBlocks[keyword]++
		case "else":
			if len(blocks) > 0 {
				block := &blocks[len(blocks)-1]
				if block.kind == "for" {
					changeTemplateBindings(bindings, block.targets, -1)
					block.targets = nil
				}
			}
		case "endif", "endfor", "endwith", "endmacro":
			kind := strings.TrimPrefix(keyword, "end")
			if openBlocks[kind] == 0 {
				continue
			}
			// Recover to the matching opener so a mismatched inner block
			// cannot keep an ended scope's variables in the rest of the scan.
			for len(blocks) > 0 {
				block := blocks[len(blocks)-1]
				changeTemplateBindings(bindings, block.targets, -1)
				openBlocks[block.kind]--
				blocks = blocks[:len(blocks)-1]
				if block.kind == kind {
					break
				}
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

// If statements do not introduce a Jinja scope. A binding made inside one
// belongs to the nearest enclosing scope, or to the template itself.
func bindInTemplateScope(blocks []templateBlock, bindings map[string]int, targets []string) {
	changeTemplateBindings(bindings, targets, 1)
	for i := len(blocks) - 1; i >= 0; i-- {
		if blocks[i].kind != "if" {
			blocks[i].targets = append(blocks[i].targets, targets...)
			return
		}
	}
}

// Split only top-level commas. Defaults can contain strings, calls, or collections.
func splitTemplateArguments(args string) []string {
	var parts []string
	start, depth := 0, 0
	var quote byte
	for i := 0; i < len(args); i++ {
		c := args[i]
		if quote != 0 {
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, args[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, args[start:])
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
	switch path {
	case "true", "false", "none", "True", "False", "None":
		return
	}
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
