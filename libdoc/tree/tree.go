// Package tree reads a test/doctests directory into the MECE tree a reviewer or
// a page renders.
//
// It is the single implementation of doctest's *document grammar*: which
// directories are trees, which files declare a level, and how SETUP.md and
// ASSERT.md prose is reduced to a label, a split dimension and an expectation.
// Consumers (the CLI's own report, ai-workshop's cards) read this model instead
// of re-parsing the markdown, so a change in the grammar moves every reader at
// once.
//
// What it deliberately does not do: git, worktrees, run status, specs. Those
// belong to the caller. The input is a directory; the output is what the files
// say.
package tree

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Tree kinds, from the directory a tree sits in. A repository may keep its
// trees flat under test/doctests/<Tree>; then every tree is an API tree.
const (
	KindAPI       = "api"
	KindComponent = "component"
)

// Node kinds, from whether the directory carries an ASSERT.md.
const (
	NodeBranch = "branch"
	NodeLeaf   = "leaf"
)

// Tree is one DOCTEST.md root.
type Tree struct {
	// Path is the tree directory relative to the doctests root, slash-separated.
	Path string `json:"path"`

	// Name is the directory's base name.
	Name string `json:"name"`

	// API is the interface this tree covers, from DOCTEST.md `api:`.
	API string `json:"api,omitempty"`

	// Kind is "api" or "component".
	Kind string `json:"kind"`

	// Root is the tree itself, one node per directory.
	Root *Node `json:"root"`
}

// Node is one directory of a tree.
type Node struct {
	// ID is the slash-separated path inside the tree; a root node's ID is its name.
	ID string `json:"id"`

	// Label is the directory name, which is also the condition it states.
	Label string `json:"label"`

	// Kind is "branch" or "leaf".
	Kind string `json:"kind"`

	// Split is SETUP.md's `# split: <dimension>` marker, when it has one.
	Split string `json:"split,omitempty"`

	// Setup is SETUP.md's prose with the Scenario envelope, the **Feature** line
	// and Go fences removed.
	Setup string `json:"setup,omitempty"`

	// Explanation is ASSERT.md's frontmatter `explanation`.
	Explanation string `json:"explanation,omitempty"`

	// Expect is ASSERT.md's `## Expected` section.
	Expect string `json:"expect,omitempty"`

	Children []*Node `json:"children,omitempty"`
}

// Scan reads every DOCTEST.md root under doctestsDir.
//
// The layout is read from the repositories rather than imposed: trees may sit
// flat (test/doctests/<Tree>), under api/ and component/ (which set Kind), or in
// any mix. A directory carrying DOCTEST.md is one tree and is not descended
// into — a nested DOCTEST.md is a separate tree, never a child.
func Scan(doctestsDir string) ([]*Tree, error) {
	info, err := os.Stat(doctestsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	var trees []*Tree
	err = filepath.WalkDir(doctestsDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		if path != doctestsDir && skipDir(d.Name()) {
			return filepath.SkipDir
		}
		if _, statErr := os.Stat(filepath.Join(path, "DOCTEST.md")); statErr != nil {
			if os.IsNotExist(statErr) {
				return nil
			}
			return statErr
		}
		rel, err := filepath.Rel(doctestsDir, path)
		if err != nil {
			return err
		}
		t, err := Parse(path, filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		trees = append(trees, t)
		// Keep walking: a directory nested inside this tree that carries its own
		// DOCTEST.md is a separate tree, not a child of this one.
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(trees, func(i, j int) bool { return trees[i].Path < trees[j].Path })
	return trees, nil
}

// Parse reads one tree root. relPath is the tree's path relative to the doctests
// root (it determines Kind); pass the directory name when scanning a single tree.
func Parse(dir, relPath string) (*Tree, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(absDir)
	root, err := parseNode(absDir, name, name, name)
	if err != nil {
		return nil, err
	}
	api, err := rootAPI(filepath.Join(absDir, "DOCTEST.md"))
	if err != nil {
		return nil, err
	}
	return &Tree{
		Path: filepath.ToSlash(relPath),
		Name: name,
		API:  api,
		Kind: kindOf(relPath),
		Root: root,
	}, nil
}

// Leaves counts the leaf nodes of a tree.
func (t *Tree) Leaves() int { return countLeaves(t.Root) }

func countLeaves(n *Node) int {
	if n == nil {
		return 0
	}
	if n.Kind == NodeLeaf {
		return 1
	}
	total := 0
	for _, c := range n.Children {
		total += countLeaves(c)
	}
	return total
}

// parseNode mirrors the walk ai-workshop grew against real repositories; it is
// the grammar, so it moves here rather than being reimplemented per consumer.
func parseNode(absDir, id, dirName, rootID string) (*Node, error) {
	setupRaw, err := readOptional(filepath.Join(absDir, "SETUP.md"))
	if err != nil {
		return nil, err
	}
	assertRaw, err := readOptional(filepath.Join(absDir, "ASSERT.md"))
	if err != nil {
		return nil, err
	}
	split, setup := parseSetupMarkdown(setupRaw)
	explanation, expect := parseAssertMarkdown(assertRaw)

	node := &Node{
		ID:          id,
		Label:       dirName,
		Split:       split,
		Setup:       setup,
		Explanation: explanation,
		Expect:      expect,
	}
	if _, err := os.Stat(filepath.Join(absDir, "ASSERT.md")); err == nil {
		node.Kind = NodeLeaf
		return node, nil
	}

	node.Kind = NodeBranch
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, ent := range entries {
		if !ent.IsDir() || skipDir(ent.Name()) {
			continue
		}
		names = append(names, ent.Name())
	}
	sort.Strings(names)
	for _, childName := range names {
		childAbs := filepath.Join(absDir, childName)
		if _, err := os.Stat(filepath.Join(childAbs, "DOCTEST.md")); err == nil {
			continue // a nested root is its own tree
		} else if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		childID := childName
		if id != rootID {
			childID = id + "/" + childName
		}
		child, err := parseNode(childAbs, childID, childName, rootID)
		if err != nil {
			return nil, err
		}
		// An empty branch says nothing: no prose, no children.
		if child.Kind == NodeBranch && len(child.Children) == 0 && child.Setup == "" && child.Expect == "" {
			continue
		}
		node.Children = append(node.Children, child)
	}
	return node, nil
}

func kindOf(relPath string) string {
	first := strings.SplitN(filepath.ToSlash(strings.TrimPrefix(relPath, "./")), "/", 2)[0]
	switch first {
	case KindAPI, KindComponent:
		return first
	}
	return KindAPI
}

func skipDir(name string) bool {
	switch name {
	case "testdata", "bridge", "fixtures":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func readOptional(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}
