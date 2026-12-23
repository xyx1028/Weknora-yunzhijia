package im

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiscoverYunzhijiaGroupsScopeAndFiltering(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell fixture")
	}
	dir := t.TempDir()
	cli := filepath.Join(dir, "yzj-cli")
	script := `#!/bin/sh
case "$1 $2 $3" in
  "im group recent")
    test "$4 $5 $6 $7" = "--limit 20 --page 2" || exit 1
    printf '%s' '{"list":[{"groupId":"allowed","groupName":"Example group","groupType":2},{"groupId":"allowed","groupName":"Duplicate","groupType":2},{"groupId":"private","groupName":"Private chat","groupType":1},{"groupId":"system","groupName":"Notification","groupType":8}],"more":true}'
    ;;
  "im group search")
    test "$4" = "--keyword=--example" || exit 1
    test "$5 $6 $7 $8" = "--limit 10 --page 1" || exit 1
    printf '%s' '{"list":[{"groupId":"matched","groupName":"Search match","groupType":null}],"more":false}'
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"cli": cli, "group_discovery_tenant_id": 1})
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "archive.json")
	if err := os.WriteFile(cfg, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEKNORA_YUNZHIJIA_ARCHIVE_CONFIG", cfg)

	if _, err := DiscoverYunzhijiaGroups(context.Background(), 2, "", 2, 20); !errors.Is(err, ErrArchiveGroupDiscoveryUnavailable) {
		t.Fatalf("wrong workspace: %v", err)
	}
	recent, err := DiscoverYunzhijiaGroups(context.Background(), 1, "", 2, 20)
	if err != nil || !recent.More || len(recent.Groups) != 1 || recent.Groups[0].GroupID != "allowed" {
		t.Fatalf("unexpected recent groups: %+v, %v", recent, err)
	}
	found, err := DiscoverYunzhijiaGroups(context.Background(), 1, "--example", 1, 10)
	if err != nil || found.More || len(found.Groups) != 1 || found.Groups[0].GroupID != "matched" {
		t.Fatalf("unexpected search groups: %+v, %v", found, err)
	}
}
