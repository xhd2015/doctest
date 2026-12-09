package preview

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/doctest/libdoc/core"
)

// MatchAnyImportPattern is core's matcher, re-exported so this package reads as
// one thing: preview decides what to stub, core owns pattern syntax.
func MatchAnyImportPattern(patterns []string, importPath string) bool {
	return core.MatchAnyImportPattern(patterns, importPath)
}

// isStdlib reports whether an import path belongs to the standard library.
//
// The check has to be cheap and offline: a preview runs before anything is
// built, so `go list` is not an option. A first path element without a dot is
// the standard library by Go's own import-path convention.
func isStdlib(path string) bool {
	if path == "" {
		return false
	}
	first := path
	if i := strings.IndexByte(path, '/'); i >= 0 {
		first = path[:i]
	}
	return !strings.Contains(first, ".")
}

// isProjectImport reports whether path belongs to the project module.
func isProjectImport(modPath, path string) bool {
	if modPath == "" {
		return false
	}
	return path == modPath || strings.HasPrefix(path, modPath+"/")
}

// alwaysKept lists imports a preview can never stub because its own generated
// code is written against them: the Setup signature takes a *session.Doctest, so
// the real type has to exist even though nothing dereferences it.
var alwaysKept = []string{
	"github.com/xhd2015/doctest/session",
}

func isAlwaysKept(path string) bool {
	for _, p := range alwaysKept {
		if path == p {
			return true
		}
	}
	return false
}

// resolvePackageDir maps an import path to its source directory on disk.
//
// It consults the vendor tree first: a project that vendors its dependencies
// resolves imports through vendor/, and the copy there is the one that would be
// compiled. Falling back to the module cache keeps a preview working in a repo
// that does not vendor.
func resolvePackageDir(modRoot, importPath string) (string, error) {
	if modRoot != "" {
		// A package of the project itself lives at the module root, not under
		// vendor/. The module path prefix has to come off first.
		if _, modPath, ok := core.FindModuleRoot(modRoot); ok && modPath != "" {
			if importPath == modPath {
				return modRoot, nil
			}
			if rel, cut := strings.CutPrefix(importPath, modPath+"/"); cut {
				dir := filepath.Join(modRoot, filepath.FromSlash(rel))
				if st, err := os.Stat(dir); err == nil && st.IsDir() {
					return dir, nil
				}
			}
		}
		vendored := filepath.Join(modRoot, "vendor", filepath.FromSlash(importPath))
		if st, err := os.Stat(vendored); err == nil && st.IsDir() {
			return vendored, nil
		}
	}
	if dir := findInModuleCache(importPath); dir != "" {
		return dir, nil
	}
	return "", &os.PathError{Op: "resolve", Path: importPath, Err: os.ErrNotExist}
}

// findInModuleCache looks an import path up in the shared module cache.
func findInModuleCache(importPath string) string {
	cache := goModCache()
	if cache == "" {
		return ""
	}
	parts := strings.Split(importPath, "/")
	// Longest-first so the most specific module path wins.
	for i := len(parts); i > 0; i-- {
		modPath := strings.Join(parts[:i], "/")
		rest := parts[i:]
		matches, err := filepath.Glob(filepath.Join(cache, filepath.FromSlash(escapeModPath(modPath))+"@*"))
		if err != nil || len(matches) == 0 {
			continue
		}
		// Newest match last: the glob sorts lexically, close enough here.
		dir := matches[len(matches)-1]
		if len(rest) > 0 {
			dir = filepath.Join(dir, filepath.FromSlash(strings.Join(rest, "/")))
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir
		}
	}
	return ""
}

// escapeModPath applies Go's module-cache case folding (!x for X).
func escapeModPath(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func goModCache() string {
	if v := os.Getenv("GOMODCACHE"); v != "" {
		return v
	}
	if v := os.Getenv("GOPATH"); v != "" {
		first := strings.Split(v, string(os.PathListSeparator))[0]
		return filepath.Join(first, "pkg", "mod")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}
