package gitlabwiki

import (
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
)

func config(settings map[string]interface{}) *types.DataSourceConfig {
	return &types.DataSourceConfig{
		Type: types.ConnectorTypeGitLabWiki,
		Credentials: map[string]interface{}{
			"base_url": "https://gitlab.example.com", "access_token": "token",
		},
		Settings: settings,
	}
}

func TestParseConfigRequiresProjectAndRef(t *testing.T) {
	if _, err := ParseConfig(config(map[string]interface{}{"ref": "main"})); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("project_id must be required, got %v", err)
	}
	if _, err := ParseConfig(config(map[string]interface{}{"project_id": "42"})); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("ref must be required, got %v", err)
	}
	if _, err := ParseConfig(nil); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("a missing config must be rejected, got %v", err)
	}
}

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := ParseConfig(config(map[string]interface{}{
		"project_id":   float64(42),
		"project_path": "platform/harness-go",
		"ref":          "main",
	}))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.ProjectID != "42" {
		t.Errorf("numeric project id must be accepted, got %q", cfg.ProjectID)
	}
	if cfg.Language != LanguageChinese {
		t.Errorf("default language should be Simplified Chinese, got %q", cfg.Language)
	}
	if len(cfg.FolderPath) != 2 || cfg.FolderPath[0] != "harness-go" || cfg.FolderPath[1] != "main" {
		t.Errorf("default wiki folder should be <repository>/<branch>, got %v", cfg.FolderPath)
	}
}

func TestParseConfigValidatesScopeAndLanguage(t *testing.T) {
	base := map[string]interface{}{"project_id": "42", "ref": "main"}

	withLanguage := map[string]interface{}{"project_id": "42", "ref": "main", "language": "fr"}
	if _, err := ParseConfig(config(withLanguage)); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("unsupported language must be rejected, got %v", err)
	}

	withTraversal := map[string]interface{}{"project_id": "42", "ref": "main", "include_paths": "../etc"}
	if _, err := ParseConfig(config(withTraversal)); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("path traversal must be rejected, got %v", err)
	}

	withBadExclude := map[string]interface{}{"project_id": "42", "ref": "main", "exclude_paths": "/abs/**"}
	if _, err := ParseConfig(config(withBadExclude)); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("absolute exclude pattern must be rejected, got %v", err)
	}

	deep := map[string]interface{}{"project_id": "42", "ref": "main", "wiki_folder": "a/b/c/d"}
	if _, err := ParseConfig(config(deep)); !errors.Is(err, datasource.ErrInvalidConfig) {
		t.Fatalf("too deep a wiki folder must be rejected, got %v", err)
	}

	base["include_paths"] = "internal/, ./cmd\nservice//"
	base["exclude_paths"] = []interface{}{"vendor/**", "vendor/**"}
	base["wiki_folder"] = " harness-go / main "
	cfg, err := ParseConfig(config(base))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	want := []string{"cmd", "internal", "service"}
	if len(cfg.IncludePaths) != len(want) {
		t.Fatalf("include paths = %v, want %v", cfg.IncludePaths, want)
	}
	for i, path := range want {
		if cfg.IncludePaths[i] != path {
			t.Errorf("include paths = %v, want %v", cfg.IncludePaths, want)
			break
		}
	}
	if len(cfg.ExcludePaths) != 1 || cfg.ExcludePaths[0] != "vendor/**" {
		t.Errorf("exclude patterns must be deduplicated, got %v", cfg.ExcludePaths)
	}
	if len(cfg.FolderPath) != 2 || cfg.FolderPath[0] != "harness-go" || cfg.FolderPath[1] != "main" {
		t.Errorf("wiki folder segments should be trimmed, got %v", cfg.FolderPath)
	}
}

func TestFingerprintTracksGenerationInputs(t *testing.T) {
	base := func() map[string]interface{} {
		return map[string]interface{}{
			"project_id": "42", "ref": "main", "include_paths": "internal",
			"exclude_paths": "vendor/**", "language": "zh", "model_id": "m-1",
		}
	}
	mustParse := func(settings map[string]interface{}) *Config {
		cfg, err := ParseConfig(config(settings))
		if err != nil {
			t.Fatalf("ParseConfig: %v", err)
		}
		return cfg
	}

	reference := mustParse(base()).Fingerprint()
	if reference != mustParse(base()).Fingerprint() {
		t.Fatal("fingerprint must be deterministic")
	}

	for name, mutate := range map[string]func(map[string]interface{}){
		"branch":   func(s map[string]interface{}) { s["ref"] = "release" },
		"scope":    func(s map[string]interface{}) { s["include_paths"] = "internal,cmd" },
		"excludes": func(s map[string]interface{}) { s["exclude_paths"] = "" },
		"language": func(s map[string]interface{}) { s["language"] = "en" },
		"model":    func(s map[string]interface{}) { s["model_id"] = "m-2" },
		"folder":   func(s map[string]interface{}) { s["wiki_folder"] = "docs/harness" },
	} {
		t.Run(name, func(t *testing.T) {
			settings := base()
			mutate(settings)
			if mustParse(settings).Fingerprint() == reference {
				t.Errorf("changing the %s must change the fingerprint", name)
			}
		})
	}
}

func TestParseConfigRejectsCommandLineInjection(t *testing.T) {
	for name, settings := range map[string]map[string]interface{}{
		"ref as git option": {
			"project_id": "42", "ref": "--upload-pack=touch /tmp/pwned",
		},
		"ref with whitespace": {
			"project_id": "42", "ref": "main --upload-pack=x",
		},
		"model as generator option": {
			"project_id": "42", "ref": "main", "model_id": "--output=/etc",
		},
		"include as generator option": {
			"project_id": "42", "ref": "main", "include_paths": "--output=/etc",
		},
		"exclude as generator option": {
			"project_id": "42", "ref": "main", "exclude_paths": "--output=/etc",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseConfig(&types.DataSourceConfig{Settings: settings})
			if !errors.Is(err, datasource.ErrInvalidConfig) {
				t.Fatalf("ParseConfig error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
