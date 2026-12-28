package repowiki

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// GeneratorVersion identifies the generation contract (CLI flags + artifact
// layout) this code expects. It is part of the configuration fingerprint, so
// upgrading the contract forces one full regeneration instead of letting an
// incremental run mix two output shapes.
const GeneratorVersion = "codewiki-v2"

// ProviderConfig points CodeWiki at an OpenAI-compatible endpoint. The sync
// service fills it from the model the knowledge base is already configured
// with, so an operator does not have to run "codewiki config set" by hand and
// the pages are written by the same LLM the rest of the knowledge base uses.
//
// CodeWiki keeps provider settings in $HOME/.codewiki/config.json, which is
// process-wide. HomeDir redirects that file per binding so two bindings (or a
// binding and an operator's own CodeWiki installation) never overwrite each
// other's provider.
type ProviderConfig struct {
	// HomeDir is the HOME the generator runs with. Empty leaves the inherited
	// HOME alone, which means whatever the operator configured is used.
	HomeDir string
	// BaseURL is the OpenAI-compatible endpoint.
	BaseURL string
	// APIKey authenticates against BaseURL.
	APIKey string
	// Model writes the pages and clusters the modules.
	Model string
}

// Configured reports whether the provider can be written to CodeWiki's config.
// All three values are required: a partial provider would leave CodeWiki with a
// configuration that fails later, in the middle of a paid run.
func (p ProviderConfig) Configured() bool {
	return strings.TrimSpace(p.HomeDir) != "" &&
		strings.TrimSpace(p.BaseURL) != "" &&
		strings.TrimSpace(p.APIKey) != "" &&
		strings.TrimSpace(p.Model) != ""
}

// GenerateRequest is one CodeWiki invocation.
type GenerateRequest struct {
	// RepoDir is the checked-out working copy to analyse.
	RepoDir string
	// OutputDir is the staging directory the artifacts are written to.
	OutputDir string
	// Provider, when configured, is written to CodeWiki's settings before the
	// run and overrides Model below.
	Provider ProviderConfig
	// Language is the documentation language ("zh" / "en").
	Language string
	// DocType selects the document style; the design uses "architecture".
	DocType string
	// ModelID is the generation model the deployment approved for this
	// repository. Empty leaves the generator on its configured default.
	ModelID string
	// Instructions come from the knowledge base Wiki settings.
	Instructions string
	// IncludePaths restricts the analysis to these repository-relative
	// directories. Empty analyses the repository root.
	IncludePaths []string
	// ExcludePaths are glob patterns excluded from the analysis.
	ExcludePaths []string
	// Incremental asks the generator to update the previous analysis state
	// already copied into OutputDir, rather than regenerate everything.
	Incremental bool
	Progress    func(GenerationProgress)
}

// Generator produces the wiki artifacts for one checkout.
type Generator interface {
	Generate(ctx context.Context, req GenerateRequest) error
}

// CommandRunner executes one external command. The seam exists so the
// checkout and the generator can be exercised without git or CodeWiki
// installed.
type CommandRunner interface {
	Run(ctx context.Context, dir, name string, env []string, args ...string) ([]byte, error)
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct {
	// Env, when set, replaces the inherited environment.
	Env []string
	// Timeout bounds a single command. Zero means the context decides.
	Timeout time.Duration
}

// Run executes name in dir and returns its combined output. The output is
// returned to the caller rather than logged here: a generator can echo its
// configuration, and the only safe place to decide what is loggable is the
// caller that knows which values are credentials.
func (r *ExecRunner) Run(ctx context.Context, dir, name string, env []string, args ...string) ([]byte, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	baseEnv := r.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	cmd.Env = append(append([]string(nil), baseEnv...), env...)
	if observe, ok := ctx.Value(generationObserverKey{}).(func(string)); ok {
		output := &generationOutput{observe: observe}
		cmd.Stdout, cmd.Stderr = output, output
		err := cmd.Run()
		output.flush()
		if err != nil {
			return output.tail, fmt.Errorf("%s: %w", name, err)
		}
		return output.tail, nil
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// CLIGenerator drives the CodeWiki command line documented in the design:
//
//	codewiki generate --output <staging> --language zh --doc-type architecture
//	codewiki generate --output <staging> --update
//
// It runs with the checkout as the working directory so the generator sees the
// repository exactly as the analysed commit left it.
type CLIGenerator struct {
	// Binary is the CodeWiki executable; empty defaults to "codewiki".
	Binary string
	Runner CommandRunner
}

// NewCLIGenerator builds a generator for the given binary, falling back to the
// PATH lookup of "codewiki" when binary is empty.
func NewCLIGenerator(binary string, runner CommandRunner) *CLIGenerator {
	if runner == nil {
		runner = &ExecRunner{}
	}
	return &CLIGenerator{Binary: binary, Runner: runner}
}

func (g *CLIGenerator) binary() string {
	if strings.TrimSpace(g.Binary) != "" {
		return g.Binary
	}
	return "codewiki"
}

// Generate invokes CodeWiki. Failures carry the command output so the sync log
// can show why analysis stopped (missing binary, model rejected, no license).
func (g *CLIGenerator) Generate(ctx context.Context, req GenerateRequest) error {
	env, err := g.applyProvider(ctx, req)
	if err != nil {
		return err
	}
	args := []string{"generate", "--output", req.OutputDir}
	if req.Incremental {
		args = append(args, "--update")
	} else {
		if lang := strings.TrimSpace(req.Language); lang != "" {
			args = append(args, "--language", lang)
		}
		if docType := strings.TrimSpace(req.DocType); docType != "" {
			args = append(args, "--doc-type", docType)
		}
	}
	// A configured provider already names the model on both the main and the
	// cluster side; adding --main-model here would let a stale per-binding
	// value override the knowledge base's model.
	if model := strings.TrimSpace(req.ModelID); model != "" && !req.Provider.Configured() {
		args = append(args, "--main-model", model)
	}
	if instructions := strings.TrimSpace(req.Instructions); instructions != "" {
		args = append(args, "--instructions", instructions)
	}
	if len(req.IncludePaths) > 0 {
		patterns := make([]string, 0, len(req.IncludePaths))
		for _, dir := range req.IncludePaths {
			patterns = append(patterns, dir+"/**")
		}
		args = append(args, "--include", strings.Join(patterns, ","))
	}
	if len(req.ExcludePaths) > 0 {
		args = append(args, "--exclude", strings.Join(req.ExcludePaths, ","))
	}
	if req.Progress != nil {
		env = append(env, "PYTHONUNBUFFERED=1")
		var finish func()
		ctx, finish = monitorGeneration(ctx, req)
		defer finish()
	}
	out, err := g.Runner.Run(ctx, req.RepoDir, g.binary(), env, args...)
	if err != nil {
		return fmt.Errorf("codewiki generate: %w: %s", err, tailOutput(out))
	}
	return nil
}

// applyProvider writes the knowledge base's LLM into CodeWiki's settings and
// returns the environment both that call and the generation run need. It is a
// separate CodeWiki invocation because "config set" is the only interface the
// CLI offers for provider settings; writing config.json directly would couple
// this code to a file format the CLI owns.
func (g *CLIGenerator) applyProvider(ctx context.Context, req GenerateRequest) ([]string, error) {
	if !req.Provider.Configured() {
		return nil, nil
	}
	p := req.Provider
	// The keyring is unavailable to a background worker, and CodeWiki falls
	// back to the config file only when told to; without this the config call
	// fails on a headless host.
	env := []string{"HOME=" + p.HomeDir, "CODEWIKI_NO_KEYRING=1"}
	// The model is the same endpoint the backend calls directly. Python's
	// HTTP clients also discover macOS system proxies, unlike Go's client;
	// sending an internal model through that proxy can produce an immediate
	// 502. Bypass only this configured host and preserve existing exceptions.
	if endpoint, err := url.Parse(strings.TrimSpace(p.BaseURL)); err == nil && endpoint.Hostname() != "" {
		exceptions := []string{os.Getenv("NO_PROXY"), os.Getenv("no_proxy"), endpoint.Hostname()}
		bypass := strings.Trim(strings.Join(exceptions, ","), ",")
		env = append(env, "NO_PROXY="+bypass, "no_proxy="+bypass)
	}
	if err := os.MkdirAll(p.HomeDir, 0o700); err != nil {
		return nil, fmt.Errorf("codewiki config: %w", err)
	}
	model := strings.TrimSpace(p.Model)
	out, err := g.Runner.Run(ctx, req.RepoDir, g.binary(), env,
		"config", "set",
		"--provider", "openai-compatible",
		"--api-key", strings.TrimSpace(p.APIKey),
		"--base-url", strings.TrimSpace(p.BaseURL),
		"--main-model", model,
		"--cluster-model", model,
		"--fallback-model", model,
	)
	if err != nil {
		// The key reaches the CLI as an argument, so the failure output can
		// echo it back; the caller redacts, and the key never reaches a log
		// from here.
		return nil, fmt.Errorf("codewiki config set: %w: %s", err, tailOutput(out))
	}
	return env, nil
}

// tailOutput keeps the last lines of a command's output for the error message;
// a full generation log does not belong in a sync record.
func tailOutput(out []byte) string {
	const maxLen = 2000
	text := strings.TrimSpace(string(out))
	if len(text) > maxLen {
		text = "..." + text[len(text)-maxLen:]
	}
	return text
}
