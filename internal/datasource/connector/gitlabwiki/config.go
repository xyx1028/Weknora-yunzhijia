// Package gitlabwiki implements the "GitLab 源码 Wiki" data source: it reads a
// GitLab project's branch, hands the checked-out source to the CodeWiki
// generator, and lets the sync service publish the result into the knowledge
// base's native Wiki. Unlike the gitlab connector it never ingests repository
// files as knowledge documents.
//
// See mydoc_xyx/1.GitLab源码Wiki同步设计.md.
package gitlabwiki

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
)

// Supported documentation languages. The first version ships Simplified
// Chinese and English; anything else is rejected at save time rather than
// being passed to the generator.
const (
	LanguageChinese = "zh"
	LanguageEnglish = "en"
)

// DefaultDocType is the CodeWiki document style the design asks for.
const DefaultDocType = "architecture"

// maxFolderDepth bounds the target wiki directory ("repo / branch" is two
// levels; three leaves room for a grouping folder).
const maxFolderDepth = 3

// modelIDRe bounds the generation model identifier. It is handed to the
// generator as a command-line value, so a name that starts with a dash (or
// carries whitespace) would be read as another option.
var modelIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

// Config is the validated settings block of one binding.
type Config struct {
	// ProjectID is the GitLab numeric id or full path ("group/project").
	ProjectID string
	// ProjectPath is the display path kept for the UI and the sync record.
	ProjectPath string
	// Ref is the analysed branch.
	Ref string
	// FolderPath is the target wiki directory, e.g. ["harness-go", "main"].
	FolderPath []string
	// IncludePaths restricts the analysis to these repository directories.
	IncludePaths []string
	// ExcludePaths are patterns the analysis skips, e.g. "vendor/**".
	ExcludePaths []string
	// Language is the documentation language.
	Language string
	// ModelID is the generation model approved for this repository.
	ModelID string
}

// ParseConfig validates settings for the GitLab source-code Wiki connector.
func ParseConfig(ds *types.DataSourceConfig) (*Config, error) {
	if ds == nil {
		return nil, datasource.ErrInvalidConfig
	}
	settings := ds.Settings
	cfg := &Config{
		ProjectID:   settingString(settings, "project_id"),
		ProjectPath: settingString(settings, "project_path"),
		Ref:         settingString(settings, "ref"),
		Language:    strings.ToLower(settingString(settings, "language")),
		ModelID:     settingString(settings, "model_id"),
	}
	if cfg.ProjectID == "" {
		return nil, fmt.Errorf("%w: settings.project_id is required", datasource.ErrInvalidConfig)
	}
	if cfg.Ref == "" {
		return nil, fmt.Errorf("%w: settings.ref is required", datasource.ErrInvalidConfig)
	}
	// The branch reaches git as a command argument; reject the names git would
	// read as options or refuse outright, at save time rather than mid-sync.
	if err := repowiki.ValidateRef(cfg.Ref); err != nil {
		return nil, fmt.Errorf("%w: %v", datasource.ErrInvalidConfig, err)
	}
	// Same for the model id, which is passed to the generator as --main-model <id>.
	if cfg.ModelID != "" && !modelIDRe.MatchString(cfg.ModelID) {
		return nil, fmt.Errorf("%w: settings.model_id %q is not a valid model id",
			datasource.ErrInvalidConfig, cfg.ModelID)
	}
	switch cfg.Language {
	case "":
		cfg.Language = LanguageChinese
	case LanguageChinese, LanguageEnglish:
	default:
		return nil, fmt.Errorf("%w: settings.language must be zh or en", datasource.ErrInvalidConfig)
	}

	includes, err := settingPaths(settings, "include_paths")
	if err != nil {
		return nil, err
	}
	cfg.IncludePaths = includes
	excludes, err := settingPatterns(settings, "exclude_paths")
	if err != nil {
		return nil, err
	}
	cfg.ExcludePaths = excludes

	folder, err := folderSegments(settingString(settings, "wiki_folder"))
	if err != nil {
		return nil, err
	}
	if len(folder) == 0 {
		folder = defaultFolder(cfg.ProjectPath, cfg.ProjectID, cfg.Ref)
	}
	cfg.FolderPath = folder
	return cfg, nil
}

// Fingerprint identifies everything that changes what a generation produces:
// the repository, the branch, the analysis scope, the language, the model and
// the generator contract. A changed fingerprint forces a full regeneration, so
// an edited scope never leaves half of the wiki on the old settings.
func (c *Config) Fingerprint() string {
	parts := []string{
		"project=" + c.ProjectID,
		"ref=" + c.Ref,
		"include=" + strings.Join(c.IncludePaths, ","),
		"exclude=" + strings.Join(c.ExcludePaths, ","),
		"language=" + c.Language,
		"model=" + c.ModelID,
		"folder=" + strings.Join(c.FolderPath, "/"),
		"generator=" + repowiki.GeneratorVersion,
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])[:32]
}

func settingString(settings map[string]interface{}, key string) string {
	if settings == nil {
		return ""
	}
	switch v := settings[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		// Project ids arrive as JSON numbers when the picker sends the
		// numeric GitLab id.
		return strings.TrimSuffix(fmt.Sprintf("%.0f", v), ".0")
	default:
		return ""
	}
}

// settingList accepts either an array of strings or a newline/comma separated
// string, matching how the editor collects multi-value fields.
func settingList(settings map[string]interface{}, key string) ([]string, error) {
	if settings == nil {
		return nil, nil
	}
	switch raw := settings[key].(type) {
	case nil:
		return nil, nil
	case string:
		return splitList(raw), nil
	case []string:
		return append([]string(nil), raw...), nil
	case []interface{}:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: settings.%s must contain strings", datasource.ErrInvalidConfig, key)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%w: settings.%s must be a list", datasource.ErrInvalidConfig, key)
	}
}

func splitList(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' || r == ';' })
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// settingPaths normalises analysis roots: repository-relative directories with
// no traversal. They are sorted and deduplicated so two equivalent
// configurations share one fingerprint.
func settingPaths(settings map[string]interface{}, key string) ([]string, error) {
	values, err := settingList(settings, key)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		clean, err := normalizeRepoPath(value)
		if err != nil {
			return nil, err
		}
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// settingPatterns normalises exclude globs. A pattern may contain wildcards,
// so it is not path-cleaned — only traversal and absolute roots are refused.
func settingPatterns(settings map[string]interface{}, key string) ([]string, error) {
	values, err := settingList(settings, key)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		pattern := strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
		pattern = strings.TrimPrefix(pattern, "./")
		if pattern == "" {
			continue
		}
		if path.IsAbs(pattern) || pattern == ".." || strings.HasPrefix(pattern, "../") ||
			strings.Contains(pattern, "/../") {
			return nil, fmt.Errorf("%w: settings.%s has an invalid pattern %q",
				datasource.ErrInvalidConfig, key, value)
		}
		// A pattern starting with a dash would be read as a generator option.
		if strings.HasPrefix(pattern, "-") {
			return nil, fmt.Errorf("%w: settings.%s pattern %q may not start with '-'",
				datasource.ErrInvalidConfig, key, value)
		}
		if seen[pattern] {
			continue
		}
		seen[pattern] = true
		out = append(out, pattern)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizeRepoPath(value string) (string, error) {
	v := strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
	v = strings.Trim(v, "/")
	if v == "" {
		return "", nil
	}
	// Scope values are passed to the generator as --include/--exclude values,
	// so one that starts with a dash would be read as another option.
	if strings.HasPrefix(v, "-") {
		return "", fmt.Errorf("%w: repository path %q may not start with '-'", datasource.ErrInvalidConfig, value)
	}
	clean := path.Clean(v)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: invalid repository path %q", datasource.ErrInvalidConfig, value)
	}
	return clean, nil
}

// folderSegments splits the target wiki directory. Segments are kept verbatim
// (folder names may be Chinese) but may not be empty or nested too deep.
func folderSegments(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(strings.ReplaceAll(raw, "｜", "/"), "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		segment := strings.TrimSpace(part)
		if segment == "" {
			continue
		}
		out = append(out, segment)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: settings.wiki_folder is empty", datasource.ErrInvalidConfig)
	}
	if len(out) > maxFolderDepth {
		return nil, fmt.Errorf("%w: settings.wiki_folder may not nest deeper than %d levels",
			datasource.ErrInvalidConfig, maxFolderDepth)
	}
	return out, nil
}

// defaultFolder suggests "<repository> / <branch>" when the user left the
// directory empty, which is the layout the design asks for.
func defaultFolder(projectPath, projectID, ref string) []string {
	name := strings.TrimSpace(projectPath)
	if name == "" {
		name = projectID
	}
	if idx := strings.LastIndex(name, "/"); idx >= 0 && idx < len(name)-1 {
		name = name[idx+1:]
	}
	if name == "" {
		name = "repository"
	}
	return []string{name, ref}
}
