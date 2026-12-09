package core

import "strings"

// MatchImportPattern reports whether an import path matches a preview whitelist
// pattern.
//
// Patterns are matched segment by segment, not as a raw string, so `*` can never
// swallow a path separator:
//
//	`*`   matches within one element     foo/*     matches foo/bar, not foo/bar/baz
//	`**`  matches any number of elements  foo/**    matches foo, foo/bar, foo/a/b
//
// Matching `**` against zero elements is deliberate: `datamock/**` should cover
// the `datamock` package itself, not only the packages under it. A caller
// writing `datamock/**` means "datamock and everything below".
//
// An empty pattern matches nothing; that keeps a stray "" in a config file from
// whitelisting the entire import graph.
func MatchImportPattern(pattern, importPath string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	if pattern == "**" {
		return true
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(importPath, "/"))
}

func matchSegments(pat, path []string) bool {
	for len(pat) > 0 {
		// `**` may consume any number of remaining path elements, including
		// zero, so every split point has to be tried.
		if pat[0] == "**" {
			rest := pat[1:]
			// Trailing `**` accepts whatever is left.
			if len(rest) == 0 {
				return true
			}
			for i := 0; i <= len(path); i++ {
				if matchSegments(rest, path[i:]) {
					return true
				}
			}
			return false
		}
		if len(path) == 0 {
			return false
		}
		if !matchElement(pat[0], path[0]) {
			return false
		}
		pat, path = pat[1:], path[1:]
	}
	return len(path) == 0
}

// matchElement matches one path element against one pattern element, where `*`
// stands for any run of characters inside that element.
func matchElement(pat, elem string) bool {
	if pat == "*" {
		return true
	}
	if !strings.Contains(pat, "*") {
		return pat == elem
	}
	parts := strings.Split(pat, "*")
	// A leading literal must start the element.
	if !strings.HasPrefix(elem, parts[0]) {
		return false
	}
	elem = elem[len(parts[0]):]
	for i := 1; i < len(parts); i++ {
		part := parts[i]
		if part == "" {
			// Trailing `*` accepts the remainder.
			if i == len(parts)-1 {
				return true
			}
			continue
		}
		idx := strings.Index(elem, part)
		if idx < 0 {
			return false
		}
		elem = elem[idx+len(part):]
		// The final literal must end the element.
		if i == len(parts)-1 && elem != "" {
			return false
		}
	}
	return true
}

// MatchAnyImportPattern reports whether importPath matches any pattern.
func MatchAnyImportPattern(patterns []string, importPath string) bool {
	for _, p := range patterns {
		if MatchImportPattern(p, importPath) {
			return true
		}
	}
	return false
}
