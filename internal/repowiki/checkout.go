package repowiki

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CheckoutRequest describes the working copy one sync round needs.
type CheckoutRequest struct {
	// Dir is the per-binding working copy. It is reused across rounds so
	// history stays available for incremental analysis.
	Dir string
	// RemoteURL is the repository HTTPS URL without credentials.
	RemoteURL string
	// Token is passed to the fetch command's environment only.
	Token string
	// Ref is the branch to fetch.
	Ref string
	// Commit is the exact commit the round pinned, and the one checked out.
	Commit string
}

// Checkout materialises the analysed commit in a working copy.
type Checkout interface {
	Prepare(ctx context.Context, req CheckoutRequest) error
}

// GitCheckout is the git(1)-backed Checkout. Each binding keeps its own
// working copy, so one repository's sync never disturbs another's.
type GitCheckout struct {
	// Binary is the git executable; empty defaults to "git".
	Binary string
	Runner CommandRunner
}

// NewGitCheckout builds a checkout over the given runner, defaulting to a real
// process runner.
func NewGitCheckout(binary string, runner CommandRunner) *GitCheckout {
	if runner == nil {
		runner = &ExecRunner{}
	}
	return &GitCheckout{Binary: binary, Runner: runner}
}

func (c *GitCheckout) binary() string {
	if strings.TrimSpace(c.Binary) != "" {
		return c.Binary
	}
	return "git"
}

// Prepare makes req.Commit the checked-out revision of req.Dir, initialising
// the repository on first use.
func (c *GitCheckout) Prepare(ctx context.Context, req CheckoutRequest) error {
	if strings.TrimSpace(req.Dir) == "" {
		return fmt.Errorf("repowiki: checkout dir is required")
	}
	// The commit, the ref and the remote all reach git as command arguments,
	// and git reads a leading "-" as an option (`--upload-pack=<cmd>` runs a
	// command). They come from an API response, so they are validated here
	// rather than trusted.
	if err := ValidateCommit(req.Commit); err != nil {
		return err
	}
	if ref := strings.TrimSpace(req.Ref); ref != "" {
		if err := ValidateRef(ref); err != nil {
			return err
		}
	}
	if err := validateFetchURL(req.RemoteURL); err != nil {
		return err
	}
	remote := strings.TrimSpace(req.RemoteURL)
	token := strings.TrimSpace(req.Token)
	if token != "" && !strings.HasPrefix(strings.ToLower(remote), "https://") {
		return fmt.Errorf("repowiki: authenticated repository fetch requires HTTPS")
	}
	if err := os.MkdirAll(req.Dir, 0o700); err != nil {
		return fmt.Errorf("repowiki: create checkout dir: %w", err)
	}
	if _, err := os.Stat(filepath.Join(req.Dir, ".git")); err != nil {
		if err := c.run(ctx, req, "init", nil, "init", "-q"); err != nil {
			return err
		}
	}
	fetchArgs := []string{"-c", "http.followRedirects=false", "-c", "credential.helper="}
	fetchEnv := []string{"GIT_TERMINAL_PROMPT=0", "GIT_TRACE_REDACT=1"}
	if token != "" {
		const authEnv = "WEKNORA_REPO_WIKI_GIT_AUTH"
		fetchArgs = append(fetchArgs, "--config-env=http."+remote+".extraHeader="+authEnv)
		fetchEnv = append(fetchEnv, authEnv+"=Authorization: Basic "+gitBasicAuth(token))
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		ref = req.Commit
	}
	// "--" keeps the repository and refspec positional: without it a ref that
	// starts with a dash is parsed as a fetch option.
	fetchArgs = append(fetchArgs, "fetch", "--no-tags", "--force", "--", remote, ref)
	if err := c.run(ctx, req, "fetch", fetchEnv, fetchArgs...); err != nil {
		return err
	}
	if err := c.run(ctx, req, "checkout", nil, "checkout", "--force", "--detach", strings.TrimSpace(req.Commit)); err != nil {
		return err
	}
	// Drop files left by a previous generation so the analysis sees the
	// commit's tree and nothing else. Ignored files are kept: they hold the
	// generator's per-binding cache.
	if err := c.run(ctx, req, "clean", nil, "clean", "-fd"); err != nil {
		return err
	}
	return nil
}

func (c *GitCheckout) run(ctx context.Context, req CheckoutRequest, action string, env []string, args ...string) error {
	out, err := c.Runner.Run(ctx, req.Dir, c.binary(), env, args...)
	if err != nil {
		detail := err.Error()
		output := string(out)
		if token := strings.TrimSpace(req.Token); token != "" {
			auth := gitBasicAuth(token)
			detail = strings.ReplaceAll(detail, auth, "***")
			output = strings.ReplaceAll(output, auth, "***")
		}
		return fmt.Errorf("git %s: %s: %s", action, Redact(detail, req.Token), tailOutput([]byte(Redact(output, req.Token))))
	}
	return nil
}

func gitBasicAuth(token string) string {
	return base64.StdEncoding.EncodeToString([]byte("oauth2:" + token))
}

// commitRe is a full or abbreviated git object name. A commit reaches git as
// a command argument, so it is held to the hexadecimal shape instead of being
// forwarded as the API reported it.
var commitRe = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// ValidateCommit refuses anything that is not a git object name.
func ValidateCommit(commit string) error {
	c := strings.TrimSpace(commit)
	if c == "" {
		return fmt.Errorf("repowiki: checkout commit is required")
	}
	if !commitRe.MatchString(c) {
		return fmt.Errorf("repowiki: %q is not a valid commit id", commit)
	}
	return nil
}

// ValidateRef applies the parts of git's refname rules that matter for a
// branch passed on a command line: no leading dash (git would read it as an
// option), no whitespace or shell-significant characters, no path traversal.
// See git-check-ref-format(1).
func ValidateRef(ref string) error {
	r := strings.TrimSpace(ref)
	switch {
	case r == "":
		return fmt.Errorf("repowiki: branch is required")
	case strings.HasPrefix(r, "-"):
		return fmt.Errorf("repowiki: branch %q may not start with '-'", ref)
	case strings.HasPrefix(r, "/") || strings.HasSuffix(r, "/"):
		return fmt.Errorf("repowiki: branch %q may not start or end with '/'", ref)
	case strings.HasPrefix(r, ".") || strings.HasSuffix(r, "."):
		return fmt.Errorf("repowiki: branch %q may not start or end with '.'", ref)
	case strings.Contains(r, ".."), strings.Contains(r, "//"):
		return fmt.Errorf("repowiki: branch %q contains an invalid sequence", ref)
	case strings.HasSuffix(r, ".lock"):
		return fmt.Errorf("repowiki: branch %q may not end with '.lock'", ref)
	case r == "@":
		return fmt.Errorf("repowiki: branch %q is not a branch name", ref)
	}
	for _, c := range r {
		if c <= 0x20 || c == 0x7f || strings.ContainsRune("~^:?*[\\", c) {
			return fmt.Errorf("repowiki: branch %q contains an invalid character", ref)
		}
	}
	return nil
}

// validateFetchURL keeps git on the transports this feature is meant to use.
// A clone URL comes from the GitLab API, and git transports such as ext:: or
// file:// run commands or read local paths, so only HTTP(S) is accepted.
func validateFetchURL(remoteURL string) error {
	remote := strings.TrimSpace(remoteURL)
	if remote == "" {
		return fmt.Errorf("repowiki: repository URL is required")
	}
	if strings.ContainsAny(remote, " \t\r\n") {
		return fmt.Errorf("repowiki: repository URL contains whitespace")
	}
	u, err := url.Parse(remote)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("repowiki: repository URL must be HTTP or HTTPS")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("repowiki: repository URL must not contain credentials, a query or a fragment")
	}
	return nil
}

// Redact replaces every occurrence of each secret in v's text form. Used on
// command output and errors, which may echo the credentialed fetch URL or the
// generator's API key.
func Redact(v any, secrets ...string) string {
	var text string
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		text = typed
	case error:
		text = typed.Error()
	default:
		text = fmt.Sprint(v)
	}
	for _, secret := range secrets {
		if s := strings.TrimSpace(secret); s != "" {
			text = strings.ReplaceAll(text, s, "***")
		}
	}
	return text
}
