package gitlabwiki

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/Tencent/WeKnora/internal/types"
)

var _ datasource.Connector = (*Connector)(nil)

// ErrSourceWikiSync is returned by the document-fetch methods. This connector
// never produces knowledge documents: the sync service routes
// ConnectorTypeGitLabWiki to source analysis and wiki publishing instead, so
// reaching these methods means the routing was bypassed.
var ErrSourceWikiSync = errors.New(
	"gitlab_wiki: this data source publishes wiki pages and does not fetch documents")

// Connector resolves projects, branches and branch heads for the GitLab
// source-code Wiki data source. It is stateless: every call builds a client
// from the data source's own URL and token.
type Connector struct{}

// NewConnector creates the connector.
func NewConnector() *Connector { return &Connector{} }

// Type identifies the connector in the registry.
func (c *Connector) Type() string { return types.ConnectorTypeGitLabWiki }

func (c *Connector) clientFor(ds *types.DataSourceConfig) (*client, error) {
	if ds == nil {
		return nil, datasource.ErrInvalidConfig
	}
	baseURL, _ := ds.Credentials["base_url"].(string)
	token, _ := ds.Credentials["access_token"].(string)
	return newClient(baseURL, token)
}

// Validate powers the "test connection" button: the token must be accepted,
// and when a project and branch are already configured they must be readable.
func (c *Connector) Validate(ctx context.Context, ds *types.DataSourceConfig) error {
	cl, err := c.clientFor(ds)
	if err != nil {
		return err
	}
	if err := cl.ping(ctx); err != nil {
		return err
	}
	if ds == nil || ds.Settings == nil {
		return nil
	}
	if settingString(ds.Settings, "project_id") == "" {
		// Credentials only: the project is picked in the next step.
		return nil
	}
	cfg, err := ParseConfig(ds)
	if err != nil {
		return err
	}
	if _, err := cl.project(ctx, cfg.ProjectID); err != nil {
		return fmt.Errorf("read GitLab project %s: %w", cfg.ProjectID, err)
	}
	if _, err := cl.branchHead(ctx, cfg.ProjectID, cfg.Ref); err != nil {
		return fmt.Errorf("read GitLab branch %s: %w", cfg.Ref, err)
	}
	return nil
}

// ListResources lists projects at the root and that project's branches one
// level down, so the editor can offer "project → branch" without loading
// every branch of every project up front. Each branch carries its head commit
// so the UI can show the short SHA after a successful test.
func (c *Connector) ListResources(
	ctx context.Context, ds *types.DataSourceConfig, parentID string,
) ([]types.Resource, error) {
	cl, err := c.clientFor(ds)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(parentID) == "" {
		projects, err := cl.projects(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]types.Resource, 0, len(projects))
		for _, p := range projects {
			out = append(out, types.Resource{
				ExternalID:  fmt.Sprint(p.ID),
				Name:        p.PathWithNamespace,
				Type:        "project",
				URL:         p.WebURL,
				HasChildren: true,
				Metadata: map[string]interface{}{
					"default_branch": p.DefaultBranch,
					"project_path":   p.PathWithNamespace,
				},
			})
		}
		return out, nil
	}

	branches, err := cl.branches(ctx, parentID)
	if err != nil {
		return nil, err
	}
	out := make([]types.Resource, 0, len(branches))
	for _, b := range branches {
		out = append(out, types.Resource{
			ExternalID:  parentID + ":" + b.Name,
			Name:        b.Name,
			Type:        "branch",
			ParentID:    parentID,
			Description: b.Commit.ShortID,
			Metadata: map[string]interface{}{
				"commit":       b.Commit.ID,
				"commit_short": b.Commit.ShortID,
				"commit_title": b.Commit.Title,
				"default":      b.Default,
			},
		})
	}
	return out, nil
}

// ResolveResourceAncestors reveals the project a saved "project:branch"
// selection lives under, so the picker can expand straight to it.
func (c *Connector) ResolveResourceAncestors(
	_ context.Context, _ *types.DataSourceConfig, resourceIDs []string,
) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(resourceIDs))
	for _, id := range resourceIDs {
		project, _, found := strings.Cut(id, ":")
		if !found || project == "" || seen[project] {
			continue
		}
		seen[project] = true
		out = append(out, project)
	}
	return out, nil
}

// FetchAll is never used: wiki publishing replaces document ingestion.
func (c *Connector) FetchAll(
	context.Context, *types.DataSourceConfig, []string,
) ([]types.FetchedItem, error) {
	return nil, ErrSourceWikiSync
}

// FetchIncremental is never used, for the same reason as FetchAll.
func (c *Connector) FetchIncremental(
	context.Context, *types.DataSourceConfig, *types.SyncCursor,
) ([]types.FetchedItem, *types.SyncCursor, error) {
	return nil, nil, ErrSourceWikiSync
}

// Target is the pinned revision one sync round works from.
type Target struct {
	// ProjectID is the identifier used for API calls.
	ProjectID string
	// ProjectPath is "group/project", for display and the sync record.
	ProjectPath string
	// WebURL is the project page, used to build commit-pinned source links.
	WebURL string
	// CloneURL is the HTTPS repository URL (no credentials).
	CloneURL string
	// Ref is the analysed branch.
	Ref string
	// Commit is the branch head at the moment the round started. Commits
	// pushed after this point are left to the next round.
	Commit string
	// ShortCommit is the display form of Commit.
	ShortCommit string
}

// ResolveTarget pins the branch head for one round. It is the first thing a
// sync does, so everything downstream (checkout, generation, source links)
// refers to one immutable revision.
func (c *Connector) ResolveTarget(ctx context.Context, ds *types.DataSourceConfig) (*Target, error) {
	cfg, err := ParseConfig(ds)
	if err != nil {
		return nil, err
	}
	cl, err := c.clientFor(ds)
	if err != nil {
		return nil, err
	}
	p, err := cl.project(ctx, cfg.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("read GitLab project %s: %w", cfg.ProjectID, err)
	}
	head, err := cl.branchHead(ctx, cfg.ProjectID, cfg.Ref)
	if err != nil {
		return nil, fmt.Errorf("read GitLab branch %s: %w", cfg.Ref, err)
	}
	// The head commit is handed to git as a command argument; a value that is
	// not an object name means the API answer cannot be trusted.
	if err := repowiki.ValidateCommit(head.Commit.ID); err != nil {
		return nil, fmt.Errorf("read GitLab branch %s: %w", cfg.Ref, err)
	}
	cloneURL := strings.TrimSpace(p.HTTPURLToRepo)
	if cloneURL == "" && p.PathWithNamespace != "" {
		cloneURL = cl.instanceURL() + "/" + p.PathWithNamespace + ".git"
	}
	webURL := strings.TrimSpace(p.WebURL)
	if webURL == "" && p.PathWithNamespace != "" {
		webURL = cl.instanceURL() + "/" + p.PathWithNamespace
	}
	short := head.Commit.ShortID
	if short == "" && len(head.Commit.ID) >= 8 {
		short = head.Commit.ID[:8]
	}
	return &Target{
		ProjectID:   cfg.ProjectID,
		ProjectPath: firstNonEmpty(p.PathWithNamespace, cfg.ProjectPath, cfg.ProjectID),
		WebURL:      webURL,
		CloneURL:    cloneURL,
		Ref:         cfg.Ref,
		Commit:      head.Commit.ID,
		ShortCommit: short,
	}, nil
}

// AccessToken returns the credential used to authenticate the Git fetch.
func (c *Connector) AccessToken(ds *types.DataSourceConfig) string {
	if ds == nil {
		return ""
	}
	token, _ := ds.Credentials["access_token"].(string)
	return strings.TrimSpace(token)
}

// GeneratorVersion exposes the generation contract so callers can record it
// alongside a run without importing repowiki.
func (c *Connector) GeneratorVersion() string { return repowiki.GeneratorVersion }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
