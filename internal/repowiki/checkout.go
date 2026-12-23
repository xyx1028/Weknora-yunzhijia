package repowiki

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckoutRequest describes the working copy one sync round needs.
type CheckoutRequest struct {
	// Dir is the per-binding working copy. It is reused across rounds so
	// history stays available for incremental analysis.
	Dir string
	// RemoteURL is the repository HTTPS URL without credentials.
	RemoteURL string
	// Token is the GitLab access token used for this fetch. It is passed as
	// part of the fetch URL and never written into .git/config or logs.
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
//
// The credentialed URL is passed to `git fetch` as an argument instead of being
// stored as a remote, so the token never lands in .git/config. Errors are
// returned with the token stripped from the message.
func (c *GitCheckout) Prepare(ctx context.Context, req CheckoutRequest) error {
	if strings.TrimSpace(req.Dir) == "" {
		return fmt.Errorf("repowiki: checkout dir is required")
	}
	if strings.TrimSpace(req.Commit) == "" {
		return fmt.Errorf("repowiki: checkout commit is required")
	}
	if err := os.MkdirAll(req.Dir, 0o700); err != nil {
		return fmt.Errorf("repowiki: create checkout dir: %w", err)
	}
	if _, err := os.Stat(filepath.Join(req.Dir, ".git")); err != nil {
		if _, err := c.run(ctx, req, "init", "-q"); err != nil {
			return err
		}
	}
	fetchURL, err := AuthenticatedRemoteURL(req.RemoteURL, req.Token)
	if err != nil {
		return err
	}
	ref := strings.TrimSpace(req.Ref)
	if ref == "" {
		ref = req.Commit
	}
	if _, err := c.run(ctx, req, "fetch", "--no-tags", "--force", fetchURL, ref); err != nil {
		return err
	}
	if _, err := c.run(ctx, req, "checkout", "--force", "--detach", req.Commit); err != nil {
		return err
	}
	// Drop files left by a previous generation so the analysis sees the
	// commit's tree and nothing else. Ignored files are kept: they hold the
	// generator's per-binding cache.
	if _, err := c.run(ctx, req, "clean", "-fd"); err != nil {
		return err
	}
	return nil
}

func (c *GitCheckout) run(ctx context.Context, req CheckoutRequest, args ...string) ([]byte, error) {
	out, err := c.Runner.Run(ctx, req.Dir, c.binary(), args...)
	if err != nil {
		return out, fmt.Errorf("git %s: %s: %s",
			args[0], Redact(err, req.Token), Redact(tailOutput(out), req.Token))
	}
	return out, nil
}

// AuthenticatedRemoteURL embeds the access token into an HTTPS clone URL the
// way GitLab expects for token authentication (oauth2:<token>@host).
func AuthenticatedRemoteURL(remoteURL, token string) (string, error) {
	remote := strings.TrimSpace(remoteURL)
	if remote == "" {
		return "", fmt.Errorf("repowiki: repository URL is required")
	}
	if strings.TrimSpace(token) == "" {
		return remote, nil
	}
	const scheme = "https://"
	if !strings.HasPrefix(remote, scheme) {
		// Only HTTPS carries the token; anything else (ssh, git) is returned
		// untouched so credentials are never leaked into another protocol.
		return remote, nil
	}
	return scheme + "oauth2:" + token + "@" + strings.TrimPrefix(remote, scheme), nil
}

// Redact replaces every occurrence of secret in v's text form. Used on command
// output and errors, which may echo the credentialed fetch URL.
func Redact(v any, secret string) string {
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
	if s := strings.TrimSpace(secret); s != "" {
		text = strings.ReplaceAll(text, s, "***")
	}
	return text
}
