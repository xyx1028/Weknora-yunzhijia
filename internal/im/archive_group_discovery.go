package im

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	ErrArchiveGroupDiscoveryUnavailable = errors.New("Yunzhijia group discovery is not configured for this workspace")
	ErrArchiveGroupCLISignIn            = errors.New("sign in to Yunzhijia CLI on the WeKnora host")
)

const (
	ArchiveGroupMaxPage     = 200
	ArchiveGroupMaxPageSize = 20
	// Project only group metadata. The recent feed also contains message bodies.
	archiveGroupProjection = `{list: [.data.list[]? | {groupId, groupName, groupType}], more: .data.more}`
)

type ArchiveGroupChoice struct {
	GroupID string `json:"group_id"`
	Name    string `json:"name"`
}

type ArchiveGroupChoicePage struct {
	Groups []ArchiveGroupChoice `json:"groups"`
	More   bool                 `json:"more"`
}

// DiscoverYunzhijiaGroups uses the host CLI account only for its configured workspace.
func DiscoverYunzhijiaGroups(ctx context.Context, tenantID uint64, keyword string, page, pageSize int) (ArchiveGroupChoicePage, error) {
	path := os.Getenv("WEKNORA_YUNZHIJIA_ARCHIVE_CONFIG")
	if path == "" {
		return ArchiveGroupChoicePage{}, ErrArchiveGroupDiscoveryUnavailable
	}
	var config struct {
		CLI       string `json:"cli"`
		Workspace uint64 `json:"group_discovery_tenant_id"`
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &config) != nil || tenantID == 0 ||
		config.Workspace != tenantID || !filepath.IsAbs(config.CLI) {
		return ArchiveGroupChoicePage{}, ErrArchiveGroupDiscoveryUnavailable
	}

	keyword = strings.TrimSpace(keyword)
	args := []string{"im", "group"}
	if keyword == "" {
		args = append(args, "recent")
	} else {
		args = append(args, "search", "--keyword="+keyword)
	}
	args = append(args, "--limit", strconv.Itoa(pageSize), "--page", strconv.Itoa(page), "--jq", archiveGroupProjection)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, config.CLI, args...)
	command.WaitDelay = time.Second
	// The npm CLI wrapper needs Node when invoked by a macOS LaunchAgent.
	command.Env = append(command.Environ(), "PATH="+os.Getenv("PATH")+":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin")
	out, err := command.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 3 {
			return ArchiveGroupChoicePage{}, ErrArchiveGroupCLISignIn
		}
		return ArchiveGroupChoicePage{}, errors.New("failed to query Yunzhijia CLI")
	}

	var result struct {
		List []struct {
			GroupID   string `json:"groupId"`
			GroupName string `json:"groupName"`
			GroupType *int   `json:"groupType"`
		} `json:"list"`
		More bool `json:"more"`
	}
	if json.Unmarshal(out, &result) != nil || result.List == nil {
		return ArchiveGroupChoicePage{}, errors.New("invalid response from Yunzhijia CLI")
	}

	response := ArchiveGroupChoicePage{Groups: make([]ArchiveGroupChoice, 0, len(result.List)), More: result.More && page < ArchiveGroupMaxPage}
	seen := make(map[string]bool, len(result.List))
	for _, row := range result.List {
		// Group search returns groups only and does not always include a type.
		if (row.GroupType != nil && *row.GroupType != 2) || (keyword == "" && row.GroupType == nil) {
			continue
		}
		id, name := strings.TrimSpace(row.GroupID), strings.TrimSpace(row.GroupName)
		if seen[id] || !ValidArchiveGroupID(id) || !ValidArchiveGroupName(name) {
			continue
		}
		seen[id] = true
		response.Groups = append(response.Groups, ArchiveGroupChoice{GroupID: id, Name: name})
	}
	return response, nil
}
