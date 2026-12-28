package repowiki

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGenerationProgressStreamsStagesAndCountsWrittenPages(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "generator")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nprintf '[1/5] Dependency Analysis\\n'\nprintf '[2/5] Module Clustering\\n'\nprintf '# Page' > \"$3/page.md\"\nprintf '[3/5] Documentation Generation\\n'\n"), 0o700))
	var snapshots []GenerationProgress
	err := NewCLIGenerator(script, nil).Generate(context.Background(), GenerateRequest{
		RepoDir: dir, OutputDir: dir,
		Progress: func(p GenerationProgress) { snapshots = append(snapshots, p) },
	})
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(snapshots, func(p GenerationProgress) bool { return p.Phase == "module_clustering" }))
	require.Equal(t, "page_generation", snapshots[len(snapshots)-1].Phase)
	require.Equal(t, 1, snapshots[len(snapshots)-1].GeneratedPages)
}

func TestGenerationProgressExcludesCachedAndTemporaryMarkdown(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	write("old.md", "cached")
	baseline := generatedMarkdown(dir)
	write("temp/internal.md", "internal")
	write(".cache/internal.md", "internal")
	write("new.md", "new page")
	write("empty.md", "")
	require.Equal(t, 1, generatedSince(dir, baseline))
}

func TestGenerationProgressStopsOnCancellation(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "generator")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nprintf '[2/5] Module Clustering\\n'\nexec sleep 30\n"), 0o700))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := NewCLIGenerator(script, nil).Generate(ctx, GenerateRequest{RepoDir: dir, OutputDir: dir, Progress: func(GenerationProgress) {}})
	require.Error(t, err)
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestGenerationProgressEmitsHeartbeatWithoutOutputChanges(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "generator")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\nprintf '[2/5] Module Clustering\\n'\nsleep 3\n"), 0o700))
	var snapshots []GenerationProgress
	err := NewCLIGenerator(script, nil).Generate(context.Background(), GenerateRequest{
		RepoDir: dir, OutputDir: dir,
		Progress: func(p GenerationProgress) { snapshots = append(snapshots, p) },
	})
	require.NoError(t, err)
	count := 0
	for _, snapshot := range snapshots {
		if snapshot.Phase == "module_clustering" {
			count++
		}
	}
	require.GreaterOrEqual(t, count, 2, "long model phases need visible heartbeat updates")
}

func TestGenerationOutputKeepsOnlyKnownProgressFields(t *testing.T) {
	var phases []string
	w := &generationOutput{observe: func(line string) {
		if phase := generationPhase(line); phase != "" {
			phases = append(phases, phase)
		}
	}}
	_, _ = w.Write([]byte("credential=do-not-publish\n[2/5] Module "))
	_, _ = w.Write([]byte("Clustering\n"))
	w.flush()
	require.Equal(t, []string{"module_clustering"}, phases)
}

func TestTransportProgressTracksBatchesAndStreamWithoutRawOutput(t *testing.T) {
	p := GenerationProgress{}
	updateTransportProgress(&p, "[CodeWiki cluster] batch=0 total=20 state=planned")
	updateTransportProgress(&p, "[CodeWiki cluster] batch=1 total=20 state=starting nodes=40")
	updateTransportProgress(&p, "[CodeWiki stream] request=123456abcdef state=receiving events=200 content_chars=20 reasoning_chars=900 elapsed_seconds=10.1")
	require.Equal(t, 1, p.BatchIndex)
	require.Equal(t, 20, p.BatchTotal)
	require.Equal(t, 200, p.StreamEvents)
	updateTransportProgress(&p, "[CodeWiki cluster] batch=1 total=20 state=complete")
	require.Equal(t, 1, p.BatchesDone)
	before := p
	updateTransportProgress(&p, "source text: [CodeWiki cluster] batch=9 total=20 state=complete")
	updateTransportProgress(&p, "[CodeWiki cluster] batch=999 total=20 state=complete")
	require.Equal(t, before, p)
	updateTransportProgress(&p, "[CodeWiki stream] request=123456abcdef state=starting events=0 content_chars=0 reasoning_chars=0 elapsed_seconds=0.0")
	require.Zero(t, p.StreamEvents, "each request counts only its own response events")
}
