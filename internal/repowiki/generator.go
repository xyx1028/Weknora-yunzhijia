package repowiki

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// GeneratorVersion identifies the generation contract (CLI flags + artifact
// layout) this code expects. It is part of the configuration fingerprint, so
// upgrading the contract forces one full regeneration instead of letting an
// incremental run mix two output shapes.
const GeneratorVersion = "codewiki-v1"

// GenerateRequest is one CodeWiki invocation.
type GenerateRequest struct {
	// RepoDir is the checked-out working copy to analyse.
	RepoDir string
	// OutputDir is the staging directory the artifacts are written to.
	OutputDir string
	// Language is the documentation language ("zh" / "en").
	Language string
	// DocType selects the document style; the design uses "architecture".
	DocType string
	// ModelID is the generation model the deployment approved for this
	// repository. Empty leaves the generator on its configured default.
	ModelID string
	// IncludePaths restricts the analysis to these repository-relative
	// directories. Empty analyses the repository root.
	IncludePaths []string
	// ExcludePaths are glob patterns excluded from the analysis.
	ExcludePaths []string
	// Incremental asks the generator to update the previous analysis state
	// already copied into OutputDir, rather than regenerate everything.
	Incremental bool
}

// Generator produces the wiki artifacts for one checkout.
type Generator interface {
	Generate(ctx context.Context, req GenerateRequest) error
}

// CommandRunner executes one external command. The seam exists so the
// checkout and the generator can be exercised without git or CodeWiki
// installed.
type CommandRunner interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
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
func (r *ExecRunner) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(r.Env) > 0 {
		cmd.Env = r.Env
	} else {
		cmd.Env = os.Environ()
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
	if model := strings.TrimSpace(req.ModelID); model != "" {
		args = append(args, "--model", model)
	}
	for _, include := range req.IncludePaths {
		args = append(args, "--include", include)
	}
	for _, exclude := range req.ExcludePaths {
		args = append(args, "--exclude", exclude)
	}
	out, err := g.Runner.Run(ctx, req.RepoDir, g.binary(), args...)
	if err != nil {
		return fmt.Errorf("codewiki generate: %w: %s", err, tailOutput(out))
	}
	return nil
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
