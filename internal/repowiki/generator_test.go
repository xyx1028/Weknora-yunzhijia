package repowiki

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A configured provider is written into CodeWiki's own settings before the
// run, under a HOME private to this binding, so the generation uses the
// knowledge base's LLM without touching the operator's CodeWiki config.
func TestGenerateConfiguresProviderUnderPrivateHome(t *testing.T) {
	runner := &recordingRunner{}
	home := filepath.Join(t.TempDir(), "home")
	gen := NewCLIGenerator("/opt/codewiki", runner)

	err := gen.Generate(context.Background(), GenerateRequest{
		RepoDir:   t.TempDir(),
		OutputDir: t.TempDir(),
		Language:  "zh",
		DocType:   "architecture",
		Provider: ProviderConfig{
			HomeDir: home,
			BaseURL: "https://llm.example.com/v1",
			APIKey:  "model-key",
			Model:   "claude-sonnet-4",
		},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("expected a config call then a generate call, got %d: %v", len(runner.calls), runner.calls)
	}
	if _, statErr := os.Stat(home); statErr != nil {
		t.Fatalf("the private CodeWiki home must exist before the config call: %v", statErr)
	}

	config := runner.calls[0]
	for _, want := range []string{
		"config", "set", "--provider", "openai-compatible",
		"--api-key", "model-key", "--base-url", "https://llm.example.com/v1",
	} {
		if !slices.Contains(config, want) {
			t.Fatalf("config call missing %q: %v", want, config)
		}
	}
	// Every generation path, including fallback, must use the chosen model.
	if n := strings.Count(strings.Join(config, " "), "claude-sonnet-4"); n != 3 {
		t.Fatalf("main, cluster and fallback must name the chosen model: %v", config)
	}

	for i, env := range runner.envs {
		if !slices.Contains(env, "HOME="+home) {
			t.Fatalf("call %d must run with the private HOME: %v", i, env)
		}
		// A background worker has no keyring session; without this CodeWiki
		// cannot store the key and the config call fails on a headless host.
		if !slices.Contains(env, "CODEWIKI_NO_KEYRING=1") {
			t.Fatalf("call %d must disable the keyring: %v", i, env)
		}
	}
}

// Without a provider the generator leaves the host's CodeWiki configuration
// alone, which is how a deployment on a Claude or Codex subscription works.
func TestGenerateWithoutProviderSkipsConfigCall(t *testing.T) {
	runner := &recordingRunner{}
	gen := NewCLIGenerator("", runner)

	err := gen.Generate(context.Background(), GenerateRequest{
		RepoDir:   t.TempDir(),
		OutputDir: t.TempDir(),
		ModelID:   "configured-elsewhere",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected only the generate call, got %v", runner.calls)
	}
	if !slices.Contains(runner.calls[0], "--main-model") {
		t.Fatalf("the per-binding model must still be passed: %v", runner.calls[0])
	}
	if len(runner.envs[0]) != 0 {
		t.Fatalf("no provider means no environment override: %v", runner.envs[0])
	}
}

// The knowledge base's model is written to the config, so a stale per-binding
// --main-model must not override it on the command line.
func TestGenerateProviderWinsOverBindingModel(t *testing.T) {
	runner := &recordingRunner{}
	gen := NewCLIGenerator("", runner)

	err := gen.Generate(context.Background(), GenerateRequest{
		RepoDir:   t.TempDir(),
		OutputDir: t.TempDir(),
		ModelID:   "stale-model",
		Provider: ProviderConfig{
			HomeDir: filepath.Join(t.TempDir(), "home"),
			BaseURL: "https://llm.example.com/v1",
			APIKey:  "model-key",
			Model:   "claude-sonnet-4",
		},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	generate := runner.calls[1]
	if slices.Contains(generate, "stale-model") || slices.Contains(generate, "--main-model") {
		t.Fatalf("the generate call must not carry a per-binding model: %v", generate)
	}
}

// A partial provider would let CodeWiki start a paid run and fail in the
// middle, so it is treated as "not configured" rather than written.
func TestProviderConfiguredRequiresEveryValue(t *testing.T) {
	full := ProviderConfig{HomeDir: "/home", BaseURL: "https://llm/v1", APIKey: "k", Model: "m"}
	if !full.Configured() {
		t.Fatal("a complete provider must be reported as configured")
	}
	for name, p := range map[string]ProviderConfig{
		"no home":    {BaseURL: "https://llm/v1", APIKey: "k", Model: "m"},
		"no base":    {HomeDir: "/home", APIKey: "k", Model: "m"},
		"no key":     {HomeDir: "/home", BaseURL: "https://llm/v1", Model: "m"},
		"no model":   {HomeDir: "/home", BaseURL: "https://llm/v1", APIKey: "k"},
		"all blanks": {HomeDir: " ", BaseURL: " ", APIKey: " ", Model: " "},
	} {
		if p.Configured() {
			t.Fatalf("%s must not be reported as configured", name)
		}
	}
}

// A failed config call must stop the round before generation starts: running
// on the previous provider would bill the wrong endpoint.
func TestGenerateStopsWhenProviderCannotBeConfigured(t *testing.T) {
	runner := &recordingRunner{err: errors.New("provider rejected")}
	gen := NewCLIGenerator("", runner)

	err := gen.Generate(context.Background(), GenerateRequest{
		RepoDir:   t.TempDir(),
		OutputDir: t.TempDir(),
		Provider: ProviderConfig{
			HomeDir: filepath.Join(t.TempDir(), "home"),
			BaseURL: "https://llm.example.com/v1",
			APIKey:  "model-key",
			Model:   "m",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "config set") {
		t.Fatalf("expected the config failure to surface, got %v", err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("generation must not run after a failed config call: %v", runner.calls)
	}
}

func TestRedactHidesEverySecret(t *testing.T) {
	err := errors.New("fetch https://x:git-token@host failed, --api-key model-key rejected")
	got := Redact(err, "git-token", "model-key")
	if strings.Contains(got, "git-token") || strings.Contains(got, "model-key") {
		t.Fatalf("both secrets must be hidden: %q", got)
	}
	if !strings.Contains(got, "***") {
		t.Fatalf("expected a redaction marker: %q", got)
	}
}

func TestGenerateBypassesProxyOnlyForConfiguredModelHost(t *testing.T) {
	t.Setenv("NO_PROXY", "localhost,127.0.0.1")
	t.Setenv("no_proxy", "existing.example")
	runner := &recordingRunner{}
	gen := NewCLIGenerator("codewiki", runner)
	err := gen.Generate(context.Background(), GenerateRequest{RepoDir: t.TempDir(), OutputDir: t.TempDir(), Provider: ProviderConfig{HomeDir: t.TempDir(), BaseURL: "https://model.internal:8443/v1", APIKey: "secret", Model: "configured-model"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range runner.envs {
		for _, key := range []string{"NO_PROXY=", "no_proxy="} {
			if !slices.Contains(env, key+"localhost,127.0.0.1,existing.example,model.internal") {
				t.Fatalf("missing targeted proxy bypass: %v", env)
			}
		}
		for _, value := range env {
			if strings.HasPrefix(value, "HTTP_PROXY=") || strings.HasPrefix(value, "HTTPS_PROXY=") {
				t.Fatalf("proxy must be inherited unchanged: %v", env)
			}
		}
	}
}
