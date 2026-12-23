package repowiki

import (
	"strings"
	"testing"
)

func TestPageSlugIsStablePerBindingAndPath(t *testing.T) {
	first := PageSlug("ds-1", "modules/task-scheduler.md")
	again := PageSlug("ds-1", "modules/task-scheduler.md")
	if first != again {
		t.Fatalf("same binding + path must map to one slug: %q vs %q", first, again)
	}
	if other := PageSlug("ds-2", "modules/task-scheduler.md"); other == first {
		t.Fatalf("two bindings must not share a slug: %q", other)
	}
	if sibling := PageSlug("ds-1", "modules/tool-calls.md"); sibling == first {
		t.Fatalf("two documents must not share a slug: %q", sibling)
	}
	if !strings.HasPrefix(first, "concept/repo-") {
		t.Errorf("slug should stay in the concept namespace, got %q", first)
	}
	if strings.Count(first, "/") != 1 {
		t.Errorf("slug must keep a single namespace segment, got %q", first)
	}
}

func TestPageSlugIgnoresExtensionAndCase(t *testing.T) {
	base := PageSlug("ds-1", "modules/Task Scheduler.md")
	if base != PageSlug("ds-1", "modules/task scheduler.md") {
		t.Errorf("slug must be case-insensitive: %q", base)
	}
	if strings.Contains(base, ".md") {
		t.Errorf("slug must drop the extension, got %q", base)
	}
	if strings.Contains(base, " ") {
		t.Errorf("slug must not contain spaces, got %q", base)
	}
}

func TestPageSlugKeepsCJKAndBoundsLength(t *testing.T) {
	cjk := PageSlug("ds-1", "modules/任务调度.md")
	if !strings.Contains(cjk, "任务调度") {
		t.Errorf("CJK module names must survive, got %q", cjk)
	}
	long := PageSlug("ds-1", strings.Repeat("very-long-module-name/", 40)+"page.md")
	if len(long) > slugMaxLen {
		t.Errorf("slug length %d exceeds the %d cap", len(long), slugMaxLen)
	}
	if strings.HasSuffix(long, "-") {
		t.Errorf("truncated slug must not end with a separator: %q", long)
	}
}
