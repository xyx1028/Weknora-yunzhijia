package repowiki

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// writeFile creates dir/name with content, creating parents.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestLoadArtifactsUsesModuleTree(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, OverviewFile, "# 系统概览\n\n内容")
	writeFile(t, dir, "modules/scheduler.md", "# 任务调度\n\n内容")
	writeFile(t, dir, "modules/tools.md", "内容，没有标题")
	writeFile(t, dir, ModuleTreeFile, `{
      "root": "overview.md",
      "modules": [
        {"path": "modules/scheduler.md", "title": "任务调度", "summary": "调度模块",
         "sources": ["internal/scheduler/scheduler.go", "../etc/passwd"]},
        {"path": "modules/tools.md"}
      ]
    }`)

	got, err := LoadArtifacts(dir)
	if err != nil {
		t.Fatalf("LoadArtifacts: %v", err)
	}
	if len(got.Pages) != 3 {
		t.Fatalf("expected 3 pages, got %d", len(got.Pages))
	}
	if got.Pages[0].RelPath != OverviewFile {
		t.Errorf("overview must publish first, got %q", got.Pages[0].RelPath)
	}
	scheduler := got.Pages[1]
	if scheduler.Title != "任务调度" || scheduler.Summary != "调度模块" {
		t.Errorf("tree metadata not applied: %+v", scheduler)
	}
	if len(scheduler.SourceFiles) != 1 || scheduler.SourceFiles[0] != "internal/scheduler/scheduler.go" {
		t.Errorf("traversal source path must be dropped, got %v", scheduler.SourceFiles)
	}
	if got.Pages[2].Title != "tools" {
		t.Errorf("title should fall back to the file name, got %q", got.Pages[2].Title)
	}
}

func TestLoadArtifactsWalksWhenNoModuleTree(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, OverviewFile, "# 概览")
	writeFile(t, dir, "modules/a.md", "# A")
	writeFile(t, dir, ".codewiki/cache/ignored.md", "# 缓存")
	writeFile(t, dir, "debug.log", "noise")

	got, err := LoadArtifacts(dir)
	if err != nil {
		t.Fatalf("LoadArtifacts: %v", err)
	}
	if len(got.Pages) != 2 {
		t.Fatalf("expected overview + one module, got %d: %+v", len(got.Pages), got.Pages)
	}
	for _, page := range got.Pages {
		if page.RelPath != OverviewFile && page.RelPath != "modules/a.md" {
			t.Errorf("unexpected page %q", page.RelPath)
		}
	}
}

func TestLoadArtifactsReadsCodeWikiNamedModules(t *testing.T) {
	for _, childPath := range []string{"scheduler/jobs.md", "jobs.md"} {
		t.Run(childPath, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, OverviewFile, "# 概览\n\n[调度](scheduler.md)")
			writeFile(t, dir, "scheduler.md", "# 调度")
			writeFile(t, dir, childPath, "# 任务")
			writeFile(t, dir, "temp/debug.md", "# 忽略中间产物")
			writeFile(t, dir, ModuleTreeFile, `{"scheduler":{"components":["scheduler.go::Start"],"children":{
				"jobs":{"components":["scheduler/jobs.go::Run"],"children":{}}}}}`)

			got, err := LoadArtifacts(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Pages) != 3 || got.Pages[0].RelPath != OverviewFile {
				t.Fatalf("missing overview or module pages: %+v", got.Pages)
			}
			for _, page := range got.Pages {
				if page.RelPath == childPath {
					if len(page.SourceFiles) != 1 || page.SourceFiles[0] != "scheduler/jobs.go" {
						t.Fatalf("missing source reference for %s: %v", childPath, page.SourceFiles)
					}
					return
				}
			}
			t.Fatalf("child module %q was not imported", childPath)
		})
	}
}

func TestLoadArtifactsRejectsIncompleteOutput(t *testing.T) {
	t.Run("missing overview", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "modules/a.md", "# A")
		if _, err := LoadArtifacts(dir); !errors.Is(err, ErrOverviewMissing) {
			t.Fatalf("expected ErrOverviewMissing, got %v", err)
		}
	})

	t.Run("empty page", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, OverviewFile, "# 概览")
		writeFile(t, dir, "modules/a.md", "   \n")
		if _, err := LoadArtifacts(dir); !errors.Is(err, ErrArtifactEmpty) {
			t.Fatalf("expected ErrArtifactEmpty, got %v", err)
		}
	})

	t.Run("no markdown", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "notes.txt", "hello")
		if _, err := LoadArtifacts(dir); !errors.Is(err, ErrNoPages) {
			t.Fatalf("expected ErrNoPages, got %v", err)
		}
	})

	t.Run("path escape in module tree", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, OverviewFile, "# 概览")
		writeFile(t, dir, ModuleTreeFile, `{"modules":[{"path":"../outside.md"}]}`)
		if _, err := LoadArtifacts(dir); !errors.Is(err, ErrArtifactEscape) {
			t.Fatalf("expected ErrArtifactEscape, got %v", err)
		}
	})

	t.Run("missing listed page", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, OverviewFile, "# 概览")
		writeFile(t, dir, ModuleTreeFile, `{"modules":[{"path":"modules/gone.md"}]}`)
		if _, err := LoadArtifacts(dir); err == nil {
			t.Fatal("expected an error for a page listed but not written")
		}
	})
}

func TestNormalizeRelPath(t *testing.T) {
	cases := map[string]struct {
		in      string
		want    string
		wantErr bool
	}{
		"plain":            {in: "modules/a.md", want: "modules/a.md"},
		"dot prefix":       {in: "./modules/a.md", want: "modules/a.md"},
		"backslashes":      {in: `modules\a.md`, want: "modules/a.md"},
		"inner traversal":  {in: "modules/../a.md", want: "a.md"},
		"escaping":         {in: "../a.md", wantErr: true},
		"absolute":         {in: "/etc/passwd", wantErr: true},
		"empty":            {in: "   ", wantErr: true},
		"current dir only": {in: ".", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := NormalizeRelPath(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %q, got %q", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeRelPath(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("NormalizeRelPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
