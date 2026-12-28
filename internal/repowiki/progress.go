package repowiki

import (
	"context"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type GenerationProgress struct {
	Phase          string
	GeneratedPages int
	BatchIndex     int
	BatchTotal     int
	BatchesDone    int
	StreamEvents   int
}

var clusterStatusPattern = regexp.MustCompile(`^\[CodeWiki cluster\] batch=([0-9]{1,6}) total=([0-9]{1,6}) state=(planned|starting|cached|complete)(?: nodes=[0-9]+)?$`)
var streamStatusPattern = regexp.MustCompile(`^\[CodeWiki stream\] request=[a-f0-9]{12} state=(starting|receiving|complete|failed) events=([0-9]{1,9}) content_chars=[0-9]+ reasoning_chars=[0-9]+ elapsed_seconds=[0-9.]+$`)

func updateTransportProgress(next *GenerationProgress, line string) {
	if match := clusterStatusPattern.FindStringSubmatch(line); match != nil {
		index, _ := strconv.Atoi(match[1])
		total, _ := strconv.Atoi(match[2])
		if total == 0 || index > total {
			return
		}
		next.BatchIndex, next.BatchTotal = index, total
		switch match[3] {
		case "planned":
			next.BatchesDone = 0
		case "cached", "complete":
			next.BatchesDone = index
		}
	}
	if match := streamStatusPattern.FindStringSubmatch(line); match != nil {
		next.StreamEvents, _ = strconv.Atoi(match[2])
	}
}

type generationObserverKey struct{}

// Keep raw CLI output private. Only recognized phase names cross into the
// progress API; source text, prompts, credentials and paths never do.
type generationOutput struct {
	mu      sync.Mutex
	tail    []byte
	line    string
	observe func(string)
}

func (w *generationOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tail = append(w.tail, p...)
	if len(w.tail) > 64*1024 {
		w.tail = w.tail[len(w.tail)-64*1024:]
	}
	for _, ch := range string(p) {
		if ch == '\n' || ch == '\r' {
			w.observe(w.line)
			w.line = ""
		} else if len(w.line) < 4096 {
			w.line += string(ch)
		}
	}
	return len(p), nil
}

func (w *generationOutput) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.observe(w.line)
	w.line = ""
}

func generationPhase(line string) string {
	for _, phase := range []struct{ label, value string }{
		{"Dependency Analysis", "dependency_analysis"},
		{"Module Clustering", "module_clustering"},
		{"Documentation Generation", "page_generation"},
		{"Incremental Update", "incremental_update"},
		{"Creating repository overview", "overview_generation"},
		{"HTML Generation", "finalizing"},
		{"Saving Metadata", "finalizing"},
	} {
		if strings.Contains(line, phase.label) {
			return phase.value
		}
	}
	return ""
}

type generatedFileStamp struct {
	size     int64
	modified time.Time
}

func generatedMarkdown(root string) map[string]generatedFileStamp {
	files := map[string]generatedFileStamp{}
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "temp") {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !strings.EqualFold(filepath.Ext(path), ".md") {
			return nil
		}
		info, err := entry.Info()
		if err == nil && info.Size() > 0 {
			files[path] = generatedFileStamp{info.Size(), info.ModTime()}
		}
		return nil
	})
	return files
}

// Existing incremental artifacts are not counted as newly generated pages.
func generatedSince(root string, baseline map[string]generatedFileStamp) int {
	n := 0
	for path, stamp := range generatedMarkdown(root) {
		if old, exists := baseline[path]; !exists || old != stamp {
			n++
		}
	}
	return n
}

func monitorGeneration(ctx context.Context, req GenerateRequest) (context.Context, func()) {
	baseline := generatedMarkdown(req.OutputDir)
	var mu sync.Mutex
	current := GenerationProgress{Phase: "preparing"}
	var lastEmit time.Time
	emit := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		next := current
		updateTransportProgress(&next, line)
		if phase := generationPhase(line); phase != "" {
			next.Phase = phase
		}
		next.GeneratedPages = generatedSince(req.OutputDir, baseline)
		if next != current || time.Since(lastEmit) >= 2*time.Second {
			current = next
			req.Progress(current)
			lastEmit = time.Now()
		}
	}
	req.Progress(current)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				// Scan drafts and serialize heartbeat callbacks with CLI output.
				emit("")
			case <-stop:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	return context.WithValue(ctx, generationObserverKey{}, emit), func() { close(stop); <-done; emit("") }
}
