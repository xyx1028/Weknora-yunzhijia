package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/repowiki"
	"github.com/stretchr/testify/require"
)

type blockingRepoWikiGenerator struct {
	started chan struct{}
}

func (g *blockingRepoWikiGenerator) Generate(ctx context.Context, _ repowiki.GenerateRequest) error {
	close(g.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestRepoWikiSyncCancelStopsActiveGeneration(t *testing.T) {
	h := newRepoWikiHarness(t)
	generator := &blockingRepoWikiGenerator{started: make(chan struct{})}
	h.svc = NewRepoWikiSyncService(h.wiki, h.resolver, h.checkout, generator, h.models, t.TempDir())

	type result struct {
		out *RepoWikiSyncOutput
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
			DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config,
			Trigger: "manual", SyncLogID: "active-log",
		})
		done <- result{out: out, err: err}
	}()

	select {
	case <-generator.started:
	case <-time.After(5 * time.Second):
		t.Fatal("source-Wiki generator did not start")
	}
	require.True(t, h.svc.Cancel(h.ds.ID, "active-log"))

	select {
	case got := <-done:
		require.Nil(t, got.out)
		require.ErrorIs(t, got.err, datasource.ErrSyncCanceled)
	case <-time.After(5 * time.Second):
		t.Fatal("canceled source-Wiki sync did not return")
	}
	require.Empty(t, h.wiki.pages)
}

type cancelBeforePageWriteWiki struct {
	*repoWikiFakeWiki
	canceled *bool
}

func (w *cancelBeforePageWriteWiki) FindOrCreateFolderPath(
	ctx context.Context,
	kbID string,
	tenantID uint64,
	path []string,
) (string, []string, error) {
	folderID, folders, err := w.repoWikiFakeWiki.FindOrCreateFolderPath(ctx, kbID, tenantID, path)
	if err == nil {
		*w.canceled = true
	}
	return folderID, folders, err
}

func TestRepoWikiSyncDurableCancellationPreventsRemotePublish(t *testing.T) {
	h := newRepoWikiHarness(t)
	canceled := false
	wiki := &cancelBeforePageWriteWiki{repoWikiFakeWiki: h.wiki, canceled: &canceled}
	h.svc = NewRepoWikiSyncService(wiki, h.resolver, h.checkout, h.generator, h.models, t.TempDir())

	out, err := h.svc.Sync(context.Background(), RepoWikiSyncInput{
		DataSource: h.ds, KnowledgeBase: h.kb, Config: h.config,
		Trigger: "manual", SyncLogID: "remote-log",
		EnsureActive: func(context.Context) error {
			if canceled {
				return datasource.ErrSyncCanceled
			}
			return nil
		},
	})
	require.Nil(t, out)
	require.ErrorIs(t, err, datasource.ErrSyncCanceled)
	require.Empty(t, h.wiki.pages, "a durable cancellation must prevent every page write")
}
