package repowiki

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Cursor keys used inside types.SyncCursor.ConnectorCursor.
const (
	cursorKeyPublishedCommit = "published_commit"
	cursorKeyGeneratedCommit = "generated_commit"
	cursorKeyFingerprint     = "config_fingerprint"
	cursorKeyPending         = "pending_slugs"
)

// State is the per-binding sync position persisted in
// data_sources.last_sync_cursor.
//
// PublishedCommit and GeneratedCommit are kept apart on purpose: a round that
// generated pages but could not publish all of them must not advertise its
// commit as published, otherwise the next round would see "no changes" and the
// missing pages would never appear.
type State struct {
	// PublishedCommit is the newest commit whose pages are all published.
	PublishedCommit string
	// GeneratedCommit is the commit the last generation ran against,
	// published or not. It is what makes an incremental run possible.
	GeneratedCommit string
	// Fingerprint is the configuration fingerprint behind those artifacts.
	Fingerprint string
	// Pending are slugs whose publish still has to be retried.
	Pending []string
}

// StateFromCursor reads the stored cursor. A nil or foreign cursor yields a
// zero state, which forces a full generation — the safe default.
func StateFromCursor(cursor *types.SyncCursor) State {
	var state State
	if cursor == nil || cursor.ConnectorCursor == nil {
		return state
	}
	state.PublishedCommit = cursorString(cursor.ConnectorCursor[cursorKeyPublishedCommit])
	state.GeneratedCommit = cursorString(cursor.ConnectorCursor[cursorKeyGeneratedCommit])
	state.Fingerprint = cursorString(cursor.ConnectorCursor[cursorKeyFingerprint])
	if raw, ok := cursor.ConnectorCursor[cursorKeyPending].([]interface{}); ok {
		for _, item := range raw {
			if slug := cursorString(item); slug != "" {
				state.Pending = append(state.Pending, slug)
			}
		}
	}
	if raw, ok := cursor.ConnectorCursor[cursorKeyPending].([]string); ok {
		state.Pending = append(state.Pending, raw...)
	}
	sort.Strings(state.Pending)
	return state
}

func cursorString(v interface{}) string {
	s, _ := v.(string)
	return s
}

// ToCursor serialises the state for persistence.
func (s State) ToCursor(now time.Time) *types.SyncCursor {
	pending := append([]string(nil), s.Pending...)
	sort.Strings(pending)
	connector := map[string]interface{}{
		cursorKeyPublishedCommit: s.PublishedCommit,
		cursorKeyGeneratedCommit: s.GeneratedCommit,
		cursorKeyFingerprint:     s.Fingerprint,
	}
	if len(pending) > 0 {
		connector[cursorKeyPending] = pending
	}
	return &types.SyncCursor{LastSyncTime: now, ConnectorCursor: connector}
}

// UpToDate reports whether the binding has nothing to do this round: the
// branch head is already fully published under the current configuration and
// no page is waiting for a retry.
func (s State) UpToDate(commit, fingerprint string) bool {
	return commit != "" &&
		s.PublishedCommit == commit &&
		s.Fingerprint == fingerprint &&
		len(s.Pending) == 0
}

// CanUpdateIncrementally reports whether the previous artifacts can be
// extended instead of regenerated: same configuration, and a previous
// generation to build on.
func (s State) CanUpdateIncrementally(fingerprint string) bool {
	return s.GeneratedCommit != "" && s.Fingerprint == fingerprint
}

// Digest is the content fingerprint stored with a published page. It is what
// lets a later round tell "a human edited this page" from "the generator wants
// to change it".
func Digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
