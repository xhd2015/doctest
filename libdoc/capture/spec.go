package capture

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SpecRef is one spec a level claims to verify.
//
// The binding is the datamock convention: an ASSERT.md frontmatter block may
// carry
//
//	verifies:
//	  - .specs/GeneratePayments/1.user-status-is-activated
//
// and each entry is a repo-relative directory holding spec.json. doctest does
// not interpret the spec itself — it only shows it next to the level's data, so
// a tree without .specs simply has no Spec tab content.
type SpecRef struct {
	// Path is the verifies entry, as written in the frontmatter.
	Path string `json:"path"`

	// File is the module-relative spec.json that was read.
	File string `json:"file,omitempty"`

	// Doc is the spec.json content.
	Doc json.RawMessage `json:"doc,omitempty"`

	// Error is set when the entry could not be read (missing directory,
	// missing spec.json, invalid JSON).
	Error string `json:"error,omitempty"`
}

// loadSpecs reads the level's ASSERT.md frontmatter and loads every spec it
// verifies. A level without ASSERT.md (a container) has none.
//
// A verifies entry is resolved against the module root first (the usual
// .specs/ location) and then against the tree root, so a tree checked out on
// its own — or a fixture inside a larger module — still finds its specs.
func loadSpecs(modRoot, treeRoot, levelDir string) []SpecRef {
	content, err := os.ReadFile(filepath.Join(levelDir, "ASSERT.md"))
	if err != nil {
		return nil
	}
	verify := frontmatterList(string(content), "verifies")
	if len(verify) == 0 {
		return nil
	}
	out := make([]SpecRef, 0, len(verify))
	for _, p := range verify {
		ref := SpecRef{Path: p}
		file, base := resolveSpecFile(modRoot, treeRoot, p)
		ref.File = filepath.ToSlash(filepath.Join(filepath.Base(base), filepath.FromSlash(p), "spec.json"))
		b, readErr := os.ReadFile(file)
		if readErr != nil {
			ref.Error = fmt.Sprintf("no spec.json at %s", ref.File)
			out = append(out, ref)
			continue
		}
		if !json.Valid(b) {
			ref.Error = fmt.Sprintf("%s is not valid JSON", ref.File)
			out = append(out, ref)
			continue
		}
		ref.Doc = json.RawMessage(b)
		out = append(out, ref)
	}
	return out
}

// frontmatterList reads a list-valued key from a leading YAML frontmatter block.
//
// It handles the two shapes a hand-written ASSERT.md uses:
//
//	key:
//	  - a
//	  - b
//
// and
//
//	key: [a, b]
//
// A full YAML parser is not needed here and would add a dependency to a tree
// that deliberately has none; anything more exotic is left unsupported, which
// only costs the Spec tab for that level.
// resolveSpecFile returns the spec file to read and the root it was found
// under, preferring the module root.
func resolveSpecFile(modRoot, treeRoot, p string) (string, string) {
	rel := filepath.FromSlash(p)
	cand := filepath.Join(modRoot, rel, "spec.json")
	if _, err := os.Stat(cand); err == nil {
		return cand, modRoot
	}
	cand = filepath.Join(treeRoot, rel, "spec.json")
	if _, err := os.Stat(cand); err == nil {
		return cand, treeRoot
	}
	return filepath.Join(modRoot, rel, "spec.json"), modRoot
}

func frontmatterList(content, key string) []string {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil
	}
	block := lines[1:end]

	for i := 0; i < len(block); i++ {
		line := strings.TrimRight(block[i], " ")
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, key+":") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, key+":"))
		if rest != "" {
			return parseInlineList(rest)
		}
		var out []string
		for j := i + 1; j < len(block); j++ {
			item := strings.TrimSpace(block[j])
			if item == "" {
				continue
			}
			if !strings.HasPrefix(item, "- ") && !strings.HasPrefix(item, "-\t") {
				break
			}
			v := strings.TrimSpace(strings.TrimPrefix(item, "-"))
			v = strings.Trim(v, `"'`)
			if v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	return nil
}

func parseInlineList(s string) []string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		v := strings.Trim(s, `"'`)
		if v == "" {
			return nil
		}
		return []string{v}
	}
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	var out []string
	for _, part := range strings.Split(s, ",") {
		v := strings.Trim(strings.TrimSpace(part), `"'`)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
