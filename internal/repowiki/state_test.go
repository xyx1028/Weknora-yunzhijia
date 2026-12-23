package repowiki

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestStateCursorRoundTrip(t *testing.T) {
	state := State{
		PublishedCommit: "a13f2c0",
		GeneratedCommit: "b72d610",
		Fingerprint:     "fp-1",
		Pending:         []string{"concept/repo-x-b", "concept/repo-x-a"},
	}
	cursor := state.ToCursor(time.Unix(0, 0).UTC())

	// The cursor is persisted as JSON, so the round trip has to survive
	// json.Unmarshal turning []string into []interface{}.
	blob, err := cursor.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON: %v", err)
	}
	var decoded types.SyncCursor
	if err := json.Unmarshal(blob, &decoded); err != nil {
		t.Fatalf("unmarshal cursor: %v", err)
	}

	got := StateFromCursor(&decoded)
	if got.PublishedCommit != state.PublishedCommit || got.GeneratedCommit != state.GeneratedCommit ||
		got.Fingerprint != state.Fingerprint {
		t.Fatalf("commits/fingerprint lost in round trip: %+v", got)
	}
	if len(got.Pending) != 2 || got.Pending[0] != "concept/repo-x-a" || got.Pending[1] != "concept/repo-x-b" {
		t.Fatalf("pending slugs lost or unsorted: %+v", got.Pending)
	}
}

func TestStateFromCursorEmpty(t *testing.T) {
	if got := StateFromCursor(nil); got.PublishedCommit != "" || got.Fingerprint != "" {
		t.Fatalf("a missing cursor must yield a zero state, got %+v", got)
	}
}

func TestStateUpToDate(t *testing.T) {
	state := State{PublishedCommit: "sha-1", GeneratedCommit: "sha-1", Fingerprint: "fp-1"}

	if !state.UpToDate("sha-1", "fp-1") {
		t.Error("same commit and configuration means nothing to do")
	}
	if state.UpToDate("sha-2", "fp-1") {
		t.Error("a new commit must trigger a round")
	}
	if state.UpToDate("sha-1", "fp-2") {
		t.Error("a configuration change must trigger a round")
	}
	withPending := state
	withPending.Pending = []string{"concept/repo-x-a"}
	if withPending.UpToDate("sha-1", "fp-1") {
		t.Error("a page waiting to be published must trigger a round")
	}
}

func TestStateCanUpdateIncrementally(t *testing.T) {
	state := State{GeneratedCommit: "sha-1", Fingerprint: "fp-1"}
	if !state.CanUpdateIncrementally("fp-1") {
		t.Error("previous analysis under the same configuration can be extended")
	}
	if state.CanUpdateIncrementally("fp-2") {
		t.Error("a changed configuration must force a full generation")
	}
	if (State{Fingerprint: "fp-1"}).CanUpdateIncrementally("fp-1") {
		t.Error("without a previous generation there is nothing to extend")
	}
}

func TestDigestDetectsContentChange(t *testing.T) {
	if Digest("a") == Digest("b") {
		t.Fatal("different content must produce different digests")
	}
	if Digest("a") != Digest("a") {
		t.Fatal("digest must be deterministic")
	}
}
