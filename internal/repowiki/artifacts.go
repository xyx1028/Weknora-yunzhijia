// Package repowiki holds the source-code Wiki building blocks shared by the
// GitLab source-code Wiki data source: the generator and checkout contracts,
// the artifact reader that validates what the generator produced, the stable
// page slug, and the markdown link rewriter that turns relative document links
// into wiki links and file paths into GitLab permalinks.
//
// The package is deliberately free of service/repository dependencies so the
// publish rules can be unit-tested without a database. See
// mydoc_xyx/1.GitLab源码Wiki同步设计.md.
package repowiki

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// OverviewFile is the system-overview document every generation must produce.
// Its absence means the generator failed or wrote somewhere else, and
// publishing a module-only wiki would silently drop the entry page.
const OverviewFile = "overview.md"

// ModuleTreeFile is the optional module index written alongside the Markdown.
const ModuleTreeFile = "module_tree.json"

// maxArtifactBytes bounds a single generated markdown file. Module pages are
// prose; anything larger means the generator dumped source code or looped.
const maxArtifactBytes = 8 << 20

var (
	// ErrOverviewMissing means the staging directory has no overview.md.
	ErrOverviewMissing = errors.New("repowiki: generated output has no overview.md")
	// ErrNoPages means the staging directory carries no publishable markdown.
	ErrNoPages = errors.New("repowiki: generated output has no markdown pages")
	// ErrArtifactEscape means a module_tree.json entry pointed outside the
	// staging directory (../, absolute path, symlink target).
	ErrArtifactEscape = errors.New("repowiki: artifact path escapes the output directory")
	// ErrArtifactEmpty means a listed markdown file exists but is blank.
	ErrArtifactEmpty = errors.New("repowiki: generated page is empty")
)

// Page is one generated document ready to be published as a wiki page.
type Page struct {
	// RelPath is the slash-separated path inside the generation output, e.g.
	// "overview.md" or "modules/task-scheduler.md". It is the page identity:
	// the slug is derived from it, so the same module keeps its page across
	// runs even when its title changes.
	RelPath string
	// Title is the page title: module_tree.json's title, else the first H1 of
	// the markdown, else the file name.
	Title string
	// Summary is the one-line description shown in wiki listings.
	Summary string
	// Content is the raw markdown as generated, before link rewriting.
	Content string
	// SourceFiles are repository-relative paths this page documents. Used to
	// render "view source" links pinned to the analysed commit.
	SourceFiles []string
}

// Artifacts is one validated generation output.
type Artifacts struct {
	// Pages are ordered with the overview first, then module pages by path.
	Pages []Page
}

// moduleTree holds the explicit page manifest supported by older outputs.
type moduleTree struct {
	Root    string             `json:"root"`
	Modules []moduleTreeModule `json:"modules"`
}

type moduleTreeModule struct {
	Path    string   `json:"path"`
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	Sources []string `json:"sources"`
}

// CodeWiki keys modules and their children by the Markdown filename stem.
type codeWikiModule struct {
	Components []string                  `json:"components"`
	Children   map[string]codeWikiModule `json:"children"`
}

// LoadArtifacts reads and validates the generator output in dir.
//
// module_tree.json is used when present (page order, titles, source files);
// otherwise every *.md under dir is published, sorted by path. Either way
// overview.md must exist and no page may be empty — a half-written staging
// directory must fail validation rather than wipe a published wiki.
func LoadArtifacts(dir string) (*Artifacts, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("repowiki: resolve output dir: %w", err)
	}
	if info, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("repowiki: read output dir: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("repowiki: output path %q is not a directory", dir)
	}

	relPaths, meta, err := readModulePaths(root)
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	pages := make([]Page, 0, len(relPaths))
	for _, rel := range relPaths {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		abs, err := resolveInside(root, rel)
		if err != nil {
			return nil, err
		}
		content, err := readArtifact(abs)
		if err != nil {
			return nil, fmt.Errorf("repowiki: read %s: %w", rel, err)
		}
		if strings.TrimSpace(content) == "" {
			return nil, fmt.Errorf("%w: %s", ErrArtifactEmpty, rel)
		}
		entry := meta[rel]
		pages = append(pages, Page{
			RelPath:     rel,
			Title:       pageTitle(entry.Title, content, rel),
			Summary:     strings.TrimSpace(entry.Summary),
			Content:     content,
			SourceFiles: normalizeSources(entry.Sources),
		})
	}

	if len(pages) == 0 {
		return nil, ErrNoPages
	}
	if !seen[OverviewFile] {
		return nil, ErrOverviewMissing
	}
	sortPages(pages)
	return &Artifacts{Pages: pages}, nil
}

func readModulePaths(root string) ([]string, map[string]moduleTreeModule, error) {
	manifest, err := resolveInside(root, ModuleTreeFile)
	if err != nil {
		return nil, nil, err
	}
	data, err := readArtifact(manifest)
	if errors.Is(err, fs.ErrNotExist) {
		paths, err := walkMarkdown(root)
		return paths, nil, err
	}
	if err != nil {
		return nil, nil, fmt.Errorf("repowiki: read %s: %w", ModuleTreeFile, err)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal([]byte(data), &entries); err != nil {
		return nil, nil, fmt.Errorf("repowiki: parse %s: %w", ModuleTreeFile, err)
	}
	// A module can itself be named "root" or "modules". Only the value
	// types identify the older manifest, which used a string and an array.
	if strings.HasPrefix(string(entries["root"]), "\"") || strings.HasPrefix(string(entries["modules"]), "[") {
		var tree moduleTree
		if err := json.Unmarshal([]byte(data), &tree); err != nil {
			return nil, nil, fmt.Errorf("repowiki: parse %s: %w", ModuleTreeFile, err)
		}
		return treePaths(&tree)
	}
	var tree map[string]codeWikiModule
	if err := json.Unmarshal([]byte(data), &tree); err != nil {
		return nil, nil, fmt.Errorf("repowiki: parse %s: %w", ModuleTreeFile, err)
	}
	paths, err := walkMarkdown(root)
	if err != nil || len(tree) == 0 {
		return paths, nil, err
	}

	available := make(map[string]bool, len(paths))
	for _, rel := range paths {
		available[rel] = true
	}
	if !available[OverviewFile] {
		return nil, nil, ErrOverviewMissing
	}
	meta := map[string]moduleTreeModule{OverviewFile: {}}
	if err := collectCodeWikiModules(tree, "", available, meta); err != nil {
		return nil, nil, err
	}
	paths = paths[:0]
	for rel := range meta {
		paths = append(paths, rel)
	}
	return paths, meta, nil
}

func collectCodeWikiModules(tree map[string]codeWikiModule, folder string, available map[string]bool, meta map[string]moduleTreeModule) error {
	for name, module := range tree {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return fmt.Errorf("%w: invalid module name %q", ErrArtifactEscape, name)
		}
		rel := path.Join(folder, name+".md")
		if !available[rel] {
			// CodeWiki also supports a flat layout with the same module names.
			if flat := name + ".md"; available[flat] {
				rel = flat
			} else {
				return fmt.Errorf("repowiki: CodeWiki did not write module page %q", rel)
			}
		}
		if _, exists := meta[rel]; exists {
			return fmt.Errorf("repowiki: duplicate module page %q", rel)
		}
		entry := moduleTreeModule{Path: rel}
		for _, component := range module.Components {
			if file, _, found := strings.Cut(component, "::"); found {
				entry.Sources = append(entry.Sources, file)
			}
		}
		meta[rel] = entry
		if err := collectCodeWikiModules(module.Children, path.Join(folder, name), available, meta); err != nil {
			return err
		}
	}
	return nil
}

// treePaths expands module_tree.json into the publish list. The overview is
// always included: a tree that forgets to list it still has to publish it.
func treePaths(tree *moduleTree) ([]string, map[string]moduleTreeModule, error) {
	meta := make(map[string]moduleTreeModule, len(tree.Modules)+1)
	paths := make([]string, 0, len(tree.Modules)+1)

	add := func(raw string, entry moduleTreeModule) error {
		rel, err := NormalizeRelPath(raw)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(strings.ToLower(rel), ".md") {
			return fmt.Errorf("repowiki: %s entry %q is not a markdown file", ModuleTreeFile, raw)
		}
		if _, dup := meta[rel]; dup {
			return nil
		}
		meta[rel] = entry
		paths = append(paths, rel)
		return nil
	}

	if root := strings.TrimSpace(tree.Root); root != "" {
		if err := add(root, moduleTreeModule{Path: root}); err != nil {
			return nil, nil, err
		}
	}
	if _, ok := meta[OverviewFile]; !ok {
		meta[OverviewFile] = moduleTreeModule{Path: OverviewFile}
		paths = append(paths, OverviewFile)
	}
	for _, module := range tree.Modules {
		if err := add(module.Path, module); err != nil {
			return nil, nil, err
		}
	}
	return paths, meta, nil
}

// walkMarkdown lists every markdown file under root, slash-separated and
// relative to it. Dot directories (the generator's cache/debug output) are
// skipped so only documents are published.
func walkMarkdown(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || p == filepath.Join(root, "temp")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(filepath.Ext(name), ".md") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("repowiki: walk output dir: %w", err)
	}
	return out, nil
}

// NormalizeRelPath cleans a generator-supplied relative path and refuses
// anything that would read outside the output directory.
func NormalizeRelPath(raw string) (string, error) {
	rel := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	rel = strings.TrimPrefix(rel, "./")
	if rel == "" {
		return "", fmt.Errorf("%w: empty path", ErrArtifactEscape)
	}
	if path.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q", ErrArtifactEscape, raw)
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q", ErrArtifactEscape, raw)
	}
	return clean, nil
}

// resolveInside joins rel onto root and verifies the result (after symlink
// evaluation) still lives under root.
func resolveInside(root, rel string) (string, error) {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		// Report the missing/unreadable file to the caller; existence is
		// checked by the read that follows.
		return abs, nil //nolint:nilerr // read reports the real error
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		rootResolved = root
	}
	if resolved != rootResolved && !strings.HasPrefix(resolved, rootResolved+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: %q", ErrArtifactEscape, rel)
	}
	return abs, nil
}

func readArtifact(abs string) (string, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("artifact is not a regular file")
	}
	if info.Size() > maxArtifactBytes {
		return "", fmt.Errorf("file exceeds %d bytes", int64(maxArtifactBytes))
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// pageTitle prefers the generator's declared title, falls back to the first
// markdown H1, then to the file name without extension.
func pageTitle(declared, content, rel string) string {
	if t := strings.TrimSpace(declared); t != "" {
		return t
	}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			if t := strings.TrimSpace(strings.TrimPrefix(line, "# ")); t != "" {
				return t
			}
		}
	}
	base := path.Base(rel)
	return strings.TrimSuffix(base, path.Ext(base))
}

func normalizeSources(sources []string) []string {
	out := make([]string, 0, len(sources))
	for _, src := range sources {
		rel, err := NormalizeRelPath(src)
		if err != nil {
			continue
		}
		out = append(out, rel)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sortPages puts the overview first and the remaining pages in path order, so
// a run publishes (and a sync log reads) in a stable sequence.
func sortPages(pages []Page) {
	sort.SliceStable(pages, func(i, j int) bool {
		if (pages[i].RelPath == OverviewFile) != (pages[j].RelPath == OverviewFile) {
			return pages[i].RelPath == OverviewFile
		}
		return pages[i].RelPath < pages[j].RelPath
	})
}
