package repowiki

import (
	"strings"
	"testing"
)

func testTargets(pages map[string]string, sources map[string]string) LinkTargets {
	return LinkTargets{
		Page: func(rel string) (string, bool) {
			slug, ok := pages[rel]
			return slug, ok
		},
		Source: func(rel string) (string, bool) {
			href, ok := sources[rel]
			return href, ok
		},
	}
}

func TestRewriteLinksMapsDocumentLinksToWikiLinks(t *testing.T) {
	content := "见 [任务调度](./scheduler.md) 与 [工具调用](../modules/tools.md)。"
	got := RewriteLinks(content, "modules/overview-part.md", testTargets(map[string]string{
		"modules/scheduler.md": "concept/repo-abc-modules-scheduler",
		"modules/tools.md":     "concept/repo-abc-modules-tools",
	}, nil))

	want := "见 [[concept/repo-abc-modules-scheduler|任务调度]] 与 [[concept/repo-abc-modules-tools|工具调用]]。"
	if got != want {
		t.Errorf("RewriteLinks()\n got: %s\nwant: %s", got, want)
	}
}

func TestRewriteLinksLeavesUnknownAndExternalTargets(t *testing.T) {
	content := strings.Join([]string{
		"[缺失页](./missing.md)",
		"[外部](https://example.com/a.md)",
		"[锚点](#section)",
		"![图](./diagram.png)",
	}, "\n")
	got := RewriteLinks(content, OverviewFile, testTargets(nil, map[string]string{
		"diagram.png": "https://gitlab.example.com/-/blob/sha/diagram.png",
	}))
	if got != content {
		t.Errorf("unknown pages, external links, anchors and images must be preserved:\n%s", got)
	}
}

func TestRewriteLinksPinsSourceFilesToTheCommit(t *testing.T) {
	sources := map[string]string{
		"internal/scheduler/scheduler.go": "https://gitlab.example.com/g/p/-/blob/a13f2c0/internal/scheduler/scheduler.go",
	}
	content := "实现见 [scheduler.go](internal/scheduler/scheduler.go#L42)，另见 [missing.go](internal/gone.go)。"
	got := RewriteLinks(content, OverviewFile, testTargets(nil, sources))

	if !strings.Contains(got, "[scheduler.go]("+sources["internal/scheduler/scheduler.go"]+"#L42)") {
		t.Errorf("source link must become a commit-pinned URL keeping its anchor:\n%s", got)
	}
	if !strings.Contains(got, "[missing.go](internal/gone.go)") {
		t.Errorf("a path outside the checkout must stay as written:\n%s", got)
	}
}

func TestRewriteLinksSkipsFencedCode(t *testing.T) {
	content := strings.Join([]string{
		"正文 [调度](./scheduler.md)",
		"```md",
		"示例 [调度](./scheduler.md)",
		"```",
	}, "\n")
	got := RewriteLinks(content, OverviewFile, testTargets(map[string]string{
		"scheduler.md": "concept/repo-abc-scheduler",
	}, nil))

	lines := strings.Split(got, "\n")
	if !strings.Contains(lines[0], "[[concept/repo-abc-scheduler|调度]]") {
		t.Errorf("prose link should be rewritten: %s", lines[0])
	}
	if lines[2] != "示例 [调度](./scheduler.md)" {
		t.Errorf("code sample must stay verbatim: %s", lines[2])
	}
}

func TestSourceURL(t *testing.T) {
	got := SourceURL("https://gitlab.example.com/platform/harness-go/", "a13f2c0", "internal/a b/c.go")
	want := "https://gitlab.example.com/platform/harness-go/-/blob/a13f2c0/internal/a%20b/c.go"
	if got != want {
		t.Errorf("SourceURL() = %q, want %q", got, want)
	}
	if SourceURL("", "a13f2c0", "a.go") != "" {
		t.Error("a missing project URL must produce no link")
	}
	if SourceURL("https://gitlab.example.com/p", "", "a.go") != "" {
		t.Error("a missing commit must produce no link")
	}
}

func TestAppendSourceLinks(t *testing.T) {
	if got := AppendSourceLinks("正文", "查看源码", nil); got != "正文" {
		t.Errorf("no sources must leave the content untouched, got %q", got)
	}
	got := AppendSourceLinks("正文\n\n", "查看源码", []SourceLink{
		{Path: "a.go", URL: "https://gitlab.example.com/p/-/blob/sha/a.go"},
		{Path: "b.go"},
	})
	want := "正文\n\n## 查看源码\n\n- [a.go](https://gitlab.example.com/p/-/blob/sha/a.go)\n- b.go\n"
	if got != want {
		t.Errorf("AppendSourceLinks()\n got: %q\nwant: %q", got, want)
	}
}
