package repowiki

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recordingRunner captures the command lines a checkout issues.
type recordingRunner struct {
	calls [][]string
	envs  [][]string
	err   error
}

func (r *recordingRunner) Run(_ context.Context, _, name string, env []string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	r.envs = append(r.envs, append([]string(nil), env...))
	return nil, r.err
}

func (r *recordingRunner) find(sub string) []string {
	for _, call := range r.calls {
		for _, arg := range call {
			if arg == sub {
				return call
			}
		}
	}
	return nil
}

func TestPrepareKeepsRefPositional(t *testing.T) {
	runner := &recordingRunner{}
	checkout := NewGitCheckout("", runner)
	err := checkout.Prepare(context.Background(), CheckoutRequest{
		Dir:       filepath.Join(t.TempDir(), "repo"),
		RemoteURL: "https://gitlab.example.com/platform/harness-go.git",
		Token:     "secret",
		Ref:       "main",
		Commit:    "a13f2c0bb5cf1b7d6a4b1b4a2a0e6b0a1c2d3e4f",
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	fetch := runner.find("fetch")
	if fetch == nil {
		t.Fatal("no fetch command was issued")
	}
	// Without "--" git reads a dash-leading refspec as an option, and
	// --upload-pack=<cmd> runs a command.
	last := fetch[len(fetch)-2:]
	if last[0] != "https://gitlab.example.com/platform/harness-go.git" || last[1] != "main" {
		t.Fatalf("unexpected fetch tail: %v", fetch)
	}
	for i, call := range runner.calls {
		if strings.Contains(strings.Join(call, " "), "secret") || strings.Contains(strings.Join(call, " "), gitBasicAuth("secret")) {
			t.Fatal("the Git token was passed as an argument")
		}
		hasAuth := slices.Contains(runner.envs[i], "WEKNORA_REPO_WIKI_GIT_AUTH=Authorization: Basic "+gitBasicAuth("secret"))
		if hasAuth != slices.Contains(call, "fetch") {
			t.Fatal("only fetch should receive the Git authorization header")
		}
	}
	if fetch[len(fetch)-3] != "--" {
		t.Fatalf("fetch does not separate options from arguments: %v", fetch)
	}
	if co := runner.find("checkout"); co == nil ||
		co[len(co)-1] != "a13f2c0bb5cf1b7d6a4b1b4a2a0e6b0a1c2d3e4f" {
		t.Fatalf("unexpected checkout command: %v", co)
	}
}

func TestPrepareRejectsUntrustedArguments(t *testing.T) {
	const commit = "a13f2c0bb5cf1b7d6a4b1b4a2a0e6b0a1c2d3e4f"
	cases := map[string]CheckoutRequest{
		"option as ref": {
			RemoteURL: "https://gitlab.example.com/p.git",
			Ref:       "--upload-pack=touch /tmp/pwned",
			Commit:    commit,
		},
		"option as commit": {
			RemoteURL: "https://gitlab.example.com/p.git",
			Ref:       "main",
			Commit:    "--upload-pack=touch /tmp/pwned",
		},
		"non-hex commit": {
			RemoteURL: "https://gitlab.example.com/p.git",
			Ref:       "main",
			Commit:    "refs/heads/main",
		},
		"command transport": {
			RemoteURL: "ext::sh -c touch% /tmp/pwned",
			Ref:       "main",
			Commit:    commit,
		},
		"local transport": {
			RemoteURL: "file:///etc",
			Ref:       "main",
			Commit:    commit,
		},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			runner := &recordingRunner{}
			req.Dir = filepath.Join(t.TempDir(), "repo")
			if err := NewGitCheckout("", runner).Prepare(context.Background(), req); err == nil {
				t.Fatalf("prepare accepted %+v", req)
			}
			for _, call := range runner.calls {
				if len(call) > 1 && call[1] == "fetch" {
					t.Fatalf("fetch ran with rejected input: %v", call)
				}
			}
		})
	}
}

func TestValidateRef(t *testing.T) {
	for _, ok := range []string{"main", "release/2.1", "feature/a_b-c", "开发分支"} {
		if err := ValidateRef(ok); err != nil {
			t.Errorf("ValidateRef(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "-main", "/main", "main/", ".main", "main.", "a..b", "a//b",
		"main.lock", "@", "ma in", "ma\tin", "ma^in", "ma:in", "ma?in", "ma*in", "ma[in", `ma\in`} {
		if err := ValidateRef(bad); err == nil {
			t.Errorf("ValidateRef(%q) = nil, want an error", bad)
		}
	}
}

func TestPrepareRedactsTokenFromErrors(t *testing.T) {
	runner := &recordingRunner{err: errors.New("denied secret Basic " + gitBasicAuth("secret"))}
	err := NewGitCheckout("", runner).Prepare(context.Background(), CheckoutRequest{
		Dir:       filepath.Join(t.TempDir(), "repo"),
		RemoteURL: "https://gitlab.example.com/p.git",
		Token:     "secret",
		Ref:       "main",
		Commit:    "a13f2c0bb5cf1b7d6a4b1b4a2a0e6b0a1c2d3e4f",
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), gitBasicAuth("secret")) {
		t.Fatalf("error leaks the token: %v", err)
	}
}

func TestCLIGeneratorUsesCodeWikiArguments(t *testing.T) {
	runner := &recordingRunner{}
	request := GenerateRequest{
		RepoDir: "repo", OutputDir: "output", Language: "zh", DocType: "architecture",
		ModelID: "team/wiki", IncludePaths: []string{"cmd", "internal"}, ExcludePaths: []string{"testdata/**", "vendor/**"},
	}
	if err := NewCLIGenerator("", runner).Generate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	want := []string{"codewiki", "generate", "--output", "output", "--language", "zh", "--doc-type", "architecture",
		"--main-model", "team/wiki", "--include", "cmd/**,internal/**", "--exclude", "testdata/**,vendor/**"}
	if !slices.Equal(runner.calls[0], want) {
		t.Fatalf("CodeWiki command = %v, want %v", runner.calls[0], want)
	}
}
