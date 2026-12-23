package gitlabwiki

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// allowLocalGitLabServer lets the SSRF guard reach the test server.
func allowLocalGitLabServer(t *testing.T) {
	t.Helper()
	t.Setenv("SSRF_WHITELIST", "127.0.0.1,::1,localhost")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)
}

// fakeGitLab serves the handful of endpoints this connector reads.
func fakeGitLab(t *testing.T, token string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("PRIVATE-TOKEN"); got != token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v4/user":
			_, _ = w.Write([]byte(`{"id":7}`))
		case "/api/v4/projects":
			_, _ = w.Write([]byte(`[{"id":42,"name":"harness-go",
			  "path_with_namespace":"platform/harness-go","default_branch":"main",
			  "web_url":"https://gitlab.example.com/platform/harness-go",
			  "http_url_to_repo":"https://gitlab.example.com/platform/harness-go.git"}]`))
		case "/api/v4/projects/42":
			_, _ = w.Write([]byte(`{"id":42,"name":"harness-go",
			  "path_with_namespace":"platform/harness-go","default_branch":"main",
			  "web_url":"https://gitlab.example.com/platform/harness-go",
			  "http_url_to_repo":"https://gitlab.example.com/platform/harness-go.git"}`))
		case "/api/v4/projects/42/repository/branches":
			_, _ = w.Write([]byte(`[{"name":"main","default":true,
			  "commit":{"id":"a13f2c0deadbeef","short_id":"a13f2c0","title":"fix scheduler"}}]`))
		case "/api/v4/projects/42/repository/branches/main":
			_, _ = w.Write([]byte(`{"name":"main","default":true,
			  "commit":{"id":"a13f2c0deadbeef","short_id":"a13f2c0","title":"fix scheduler"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func serverConfig(url string, settings map[string]interface{}) *types.DataSourceConfig {
	return &types.DataSourceConfig{
		Type: types.ConnectorTypeGitLabWiki,
		Credentials: map[string]interface{}{
			"base_url": url, "access_token": "per-source-token",
		},
		Settings: settings,
	}
}

func TestConnectorType(t *testing.T) {
	if got := NewConnector().Type(); got != types.ConnectorTypeGitLabWiki {
		t.Fatalf("Type() = %q", got)
	}
}

func TestValidateChecksTokenProjectAndBranch(t *testing.T) {
	allowLocalGitLabServer(t)
	server := fakeGitLab(t, "per-source-token")
	defer server.Close()

	connector := NewConnector()
	// Credentials only: the project has not been picked yet.
	if err := connector.Validate(context.Background(), serverConfig(server.URL, nil)); err != nil {
		t.Fatalf("Validate(credentials only) = %v", err)
	}
	// With a project and branch the connector verifies both are readable.
	full := serverConfig(server.URL, map[string]interface{}{"project_id": "42", "ref": "main"})
	if err := connector.Validate(context.Background(), full); err != nil {
		t.Fatalf("Validate(project+branch) = %v", err)
	}
	missingBranch := serverConfig(server.URL, map[string]interface{}{"project_id": "42", "ref": "nope"})
	if err := connector.Validate(context.Background(), missingBranch); err == nil {
		t.Fatal("an unreadable branch must fail the connection test")
	}
}

func TestValidateRejectsMissingCredentials(t *testing.T) {
	err := NewConnector().Validate(context.Background(), &types.DataSourceConfig{
		Credentials: map[string]interface{}{"base_url": "https://gitlab.example.com"},
	})
	if err == nil {
		t.Fatal("a missing token must be reported")
	}
}

func TestListResourcesWalksProjectsThenBranches(t *testing.T) {
	allowLocalGitLabServer(t)
	server := fakeGitLab(t, "per-source-token")
	defer server.Close()

	connector := NewConnector()
	cfg := serverConfig(server.URL, nil)

	projects, err := connector.ListResources(context.Background(), cfg, "")
	if err != nil {
		t.Fatalf("ListResources(root) = %v", err)
	}
	if len(projects) != 1 || projects[0].ExternalID != "42" || !projects[0].HasChildren {
		t.Fatalf("unexpected project listing: %+v", projects)
	}

	branches, err := connector.ListResources(context.Background(), cfg, "42")
	if err != nil {
		t.Fatalf("ListResources(project) = %v", err)
	}
	if len(branches) != 1 || branches[0].ExternalID != "42:main" || branches[0].Description != "a13f2c0" {
		t.Fatalf("branch listing must carry the head commit: %+v", branches)
	}
}

func TestResolveResourceAncestorsRevealsProject(t *testing.T) {
	got, err := NewConnector().ResolveResourceAncestors(
		context.Background(), nil, []string{"42:main", "42:release", "bare"})
	if err != nil {
		t.Fatalf("ResolveResourceAncestors: %v", err)
	}
	if len(got) != 1 || got[0] != "42" {
		t.Fatalf("expected the project id once, got %v", got)
	}
}

func TestResolveTargetPinsTheBranchHead(t *testing.T) {
	allowLocalGitLabServer(t)
	server := fakeGitLab(t, "per-source-token")
	defer server.Close()

	cfg := serverConfig(server.URL, map[string]interface{}{"project_id": "42", "ref": "main"})
	target, err := NewConnector().ResolveTarget(context.Background(), cfg)
	if err != nil {
		t.Fatalf("ResolveTarget: %v", err)
	}
	if target.Commit != "a13f2c0deadbeef" || target.ShortCommit != "a13f2c0" {
		t.Errorf("commit not pinned: %+v", target)
	}
	if target.ProjectPath != "platform/harness-go" || target.Ref != "main" {
		t.Errorf("project/branch not reported: %+v", target)
	}
	if target.CloneURL != "https://gitlab.example.com/platform/harness-go.git" {
		t.Errorf("clone URL = %q", target.CloneURL)
	}
	if target.WebURL != "https://gitlab.example.com/platform/harness-go" {
		t.Errorf("web URL = %q", target.WebURL)
	}
}

func TestFetchMethodsAreNotUsed(t *testing.T) {
	connector := NewConnector()
	if _, err := connector.FetchAll(context.Background(), nil, nil); !errors.Is(err, ErrSourceWikiSync) {
		t.Errorf("FetchAll must refuse document ingestion, got %v", err)
	}
	if _, _, err := connector.FetchIncremental(context.Background(), nil, nil); !errors.Is(err, ErrSourceWikiSync) {
		t.Errorf("FetchIncremental must refuse document ingestion, got %v", err)
	}
}

func TestAccessTokenReadsCredentials(t *testing.T) {
	cfg := serverConfig("https://gitlab.example.com", nil)
	if got := NewConnector().AccessToken(cfg); got != "per-source-token" {
		t.Errorf("AccessToken() = %q", got)
	}
	if got := NewConnector().AccessToken(nil); got != "" {
		t.Errorf("AccessToken(nil) = %q", got)
	}
}
