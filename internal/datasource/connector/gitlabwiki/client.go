package gitlabwiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
)

// maxJSONResponseBytes bounds the project / branch listings this connector
// reads. They are metadata only; a larger body means a broken or hostile
// server, not a bigger repository.
const maxJSONResponseBytes int64 = 8 << 20

// requestTimeout bounds one GitLab API call.
const requestTimeout = 30 * time.Second

// client is a minimal GitLab REST client: this connector only needs to list
// projects and branches and to resolve a branch head. Repository content is
// read by git(1) from the working copy, not through the API.
type client struct {
	baseURL string
	token   string
	http    *http.Client
	// jsonLimit is a field so tests can lower it.
	jsonLimit int64
}

type project struct {
	ID                int64  `json:"id"`
	Name              string `json:"name"`
	PathWithNamespace string `json:"path_with_namespace"`
	WebURL            string `json:"web_url"`
	HTTPURLToRepo     string `json:"http_url_to_repo"`
	DefaultBranch     string `json:"default_branch"`
}

type branch struct {
	Name    string `json:"name"`
	Default bool   `json:"default"`
	Commit  struct {
		ID        string `json:"id"`
		ShortID   string `json:"short_id"`
		Title     string `json:"title"`
		CreatedAt string `json:"created_at"`
	} `json:"commit"`
}

func newClient(baseURL, token string) (*client, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" || strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%w: GitLab URL and access token are required", datasource.ErrInvalidConfig)
	}
	if err := datasource.ValidateConnectorBaseURL(base); err != nil {
		return nil, err
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	return &client{
		baseURL:   base + "/api/v4",
		token:     strings.TrimSpace(token),
		http:      datasource.NewConnectorHTTPClient(requestTimeout),
		jsonLimit: maxJSONResponseBytes,
	}, nil
}

// instanceURL is the GitLab root (without /api/v4), used to build a clone URL
// when the project API did not report one.
func (c *client) instanceURL() string {
	return strings.TrimSuffix(c.baseURL, "/api/v4")
}

func (c *client) get(ctx context.Context, endpoint string, query url.Values, out interface{}) error {
	// Metadata GETs are safe to replay when the peer closes a connection or
	// a transient network timeout occurs. Never retry an API/configuration
	// error (especially authentication failures), or a canceled caller.
	for attempt := 0; ; attempt++ {
		err := c.getOnce(ctx, endpoint, query, out)
		var networkErr net.Error
		transient := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			(errors.As(err, &networkErr) && networkErr.Timeout())
		if err == nil || !transient || attempt == 2 || ctx.Err() != nil {
			return err
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *client) getOnce(ctx context.Context, endpoint string, query url.Values, out interface{}) error {
	target := c.baseURL + endpoint
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("gitlab API %s: status %d", endpoint, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, c.jsonLimit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > c.jsonLimit {
		return fmt.Errorf("gitlab API %s: response exceeds %d bytes", endpoint, c.jsonLimit)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// ping verifies the token is accepted by this instance.
func (c *client) ping(ctx context.Context) error {
	var user struct {
		ID int64 `json:"id"`
	}
	return c.get(ctx, "/user", nil, &user)
}

func (c *client) project(ctx context.Context, id string) (*project, error) {
	var p project
	if err := c.get(ctx, "/projects/"+projectPath(id), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// projects lists the projects the token is a member of, for the picker.
func (c *client) projects(ctx context.Context) ([]project, error) {
	var out []project
	err := c.get(ctx, "/projects", url.Values{
		"membership": {"true"}, "per_page": {"100"}, "simple": {"false"},
	}, &out)
	return out, err
}

// branches lists a project's branches, newest activity first as GitLab
// returns them.
func (c *client) branches(ctx context.Context, projectID string) ([]branch, error) {
	var out []branch
	err := c.get(ctx, "/projects/"+projectPath(projectID)+"/repository/branches",
		url.Values{"per_page": {"100"}}, &out)
	return out, err
}

// branchHead resolves one branch, which is how a round pins the commit it
// analyses. See https://docs.gitlab.com/api/branches/.
func (c *client) branchHead(ctx context.Context, projectID, ref string) (*branch, error) {
	var b branch
	endpoint := "/projects/" + projectPath(projectID) + "/repository/branches/" + url.PathEscape(ref)
	if err := c.get(ctx, endpoint, nil, &b); err != nil {
		return nil, err
	}
	if strings.TrimSpace(b.Commit.ID) == "" {
		return nil, fmt.Errorf("gitlab branch %q has no head commit", ref)
	}
	return &b, nil
}

// projectPath escapes a project identifier: a numeric id passes through, a
// path is URL-encoded as GitLab requires ("group%2Fproject").
func projectPath(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if _, err := strconv.ParseInt(id, 10, 64); err == nil {
		return id
	}
	decoded := id
	if strings.Contains(id, "%") {
		if unescaped, err := url.PathUnescape(id); err == nil {
			decoded = unescaped
		}
	}
	parts := strings.Split(decoded, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "%2F")
}
