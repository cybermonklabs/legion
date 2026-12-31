//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newAnchorEventRig(t *testing.T, options testserver.TestServerOptions, markdown string) (*testserver.AnchorRig, *testserver.AsOfThreadWorld) {
	t.Helper()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is %T, want *docs.Service", deps.Docs)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "ANCE", "Anchored events", markdown)
	rig := &testserver.AnchorRig{
		Handler: handler, Database: database, Documents: documents,
		Key: issue.Key, Spec: issue.PrimaryArtifactID,
	}
	return rig, &testserver.AsOfThreadWorld{Handler: handler, Served: served}
}

func rowAnchor(t *testing.T, database *store.Store, table, id string) (apitest.AnchorFields, bool) {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select anchor from `+table+` where id = $1`, id).Scan(&encoded); err != nil {
		t.Fatalf("read the anchor of the %s row %s: %v", table, id, err)
	}
	return decodeAnchorFields(t, "the "+table+" row", encoded)
}

type carriedAnchor struct {
	event   int64
	anchor  apitest.AnchorFields
	carries bool
}

func requireAppendedBefore(t *testing.T, database *store.Store, id, first, then string) {
	t.Helper()
	earlier, later := apitest.KindEventsAfter(t, database, first, id, 0)[0], apitest.KindEventsAfter(t, database, then, id, 0)[0]
	if later.ID < earlier.ID {
		t.Errorf("the write appended %s as event %d and %s as event %d, want %s first", then, later.ID, first, earlier.ID, first)
	}
}

func eventAnchors(t *testing.T, database *store.Store, kind, id string, after int64) []carriedAnchor {
	t.Helper()
	stored := apitest.KindEventsAfter(t, database, kind, id, after)
	carried := make([]carriedAnchor, 0, len(stored))
	for _, event := range stored {
		var payload struct {
			Anchor json.RawMessage `json:"anchor"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the %s event %d (%s): %v", kind, event.ID, event.Payload, err)
		}
		anchor, carries := decodeAnchorFields(t, fmt.Sprintf("the %s event %d", kind, event.ID), payload.Anchor)
		carried = append(carried, carriedAnchor{event: event.ID, anchor: anchor, carries: carries})
	}
	return carried
}

func decodeAnchorFields(t *testing.T, what string, encoded []byte) (apitest.AnchorFields, bool) {
	t.Helper()
	if len(encoded) == 0 || string(encoded) == "null" {
		return apitest.AnchorFields{}, false
	}
	var anchor apitest.AnchorFields
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode the anchor of %s (%s): %v", what, encoded, err)
	}
	return anchor, true
}

func requireEventCarriesTheRowsAnchor(t *testing.T, database *store.Store, kind string, write anchoredEventWrite) {
	t.Helper()
	held, holds := rowAnchor(t, database, write.table, write.id)
	for _, event := range eventAnchors(t, database, kind, write.id, write.after) {
		switch {
		case holds != event.carries:
			t.Errorf("the %s %d of %s carries an anchor (%t) while its row holds one (%t): %s against %s",
				kind, event.event, write.id, event.carries, holds, event.anchor, held)
		case holds && event.anchor.String() != held.String():
			t.Errorf("the %s %d of %s carries %s, want %s, the anchor its write left on the row",
				kind, event.event, write.id, event.anchor, held)
		}
	}
}

func requireAnswerCarriesTheRowsAnchor(t *testing.T, database *store.Store, what, table, id string, answered *model.Anchor) {
	t.Helper()
	held, holds := rowAnchor(t, database, table, id)
	if (answered != nil) != holds {
		t.Errorf("%s of %s carries an anchor (%t) while its row holds one (%t): %+v against %s", what, id, answered != nil, holds, answered, held)
		return
	}
	if answered == nil {
		return
	}
	carried := apitest.AnchorFields{Quote: answered.Quote, Orphaned: answered.Orphaned, BlockID: answered.BlockID}
	if carried.String() != held.String() {
		t.Errorf("%s of %s carries %s, want %s, the anchor its write left on the row", what, id, carried, held)
	}
}

type anchoredEventWrite struct {
	table, id string
	after     int64
}

func refreshEventOrphanedBefore(t *testing.T, database *store.Store, kind, id string, after int64) (bool, bool, bool) {
	t.Helper()
	var stands bool
	var flag *bool
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, bool_or((payload->>'orphaned_before')::boolean) from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &flag); err != nil {
		t.Fatalf("read the orphaned_before of the newest %s of %s: %v", kind, id, err)
	}
	if flag == nil {
		return stands, false, false
	}
	return stands, true, *flag
}

func refreshEventBlockID(t *testing.T, database *store.Store, kind, id string, after int64) (string, bool) {
	t.Helper()
	var stands bool
	var block *string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, max(payload->'anchor'->>'block_id') from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &block); err != nil {
		t.Fatalf("read the block id of the newest %s of %s: %v", kind, id, err)
	}
	if block == nil {
		return "", stands
	}
	return *block, stands
}

func requireOrphanedBefore(t *testing.T, database *store.Store, when, kind, id string, after int64, want bool) {
	t.Helper()
	stands, carried, flag := refreshEventOrphanedBefore(t, database, kind, id, after)
	if !stands || !carried || flag != want {
		t.Errorf("%s: the newest %s of %s stands (%t) and carries orphaned_before (%t) as %t; want one carrying %t, the flag the refresh read on the row",
			when, kind, id, stands, carried, flag, want)
	}
}

func TestARefreshEventSaysTheOrphanedFlagItRead(t *testing.T) {
	t.Parallel()

	t.Run("a first orphaning, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
		comment := rig.Comment(t, "On beta.", "beta", nil)
		ask := rig.Ask(t, "Is beta right?", "beta")
		before := apitest.LastEventID(t, rig.Database)
		testserver.PeerDeletesTheAnchoredBlock(t, rig)
		rig.SettlePeerUpdates(t)

		requireOrphanedBefore(t, rig.Database, "after the deletion that orphaned it",
			"comment.anchor_refreshed", comment.ID, before, false)
		requireOrphanedBefore(t, rig.Database, "after the deletion that orphaned it",
			"ask.anchor_refreshed", ask.ID, before, false)

		asked := rig.ReadAsk(t, ask.ID)
		if asked.AnchorArtifact == nil {
			t.Fatalf("the ask reads %+v, want the document of its anchor", asked)
		}
		payloadcases.RequireNewest(t, rig.Database.Pool, apitest.RecordedPayloads+"comment.anchor_refreshed-writer-cleared.json", map[string]any{
			"id": comment.ID, "issue_key": rig.Key, "author": comment.Author, "body": comment.Body,
			"anchor.artifact_id": rig.Spec, "anchor.mark_id": comment.Anchor.MarkID,
			"anchor.version": comment.Anchor.Version, "anchor.quote": comment.Anchor.Quote,
			"created_at": comment.CreatedAt, "mentions": comment.Mentions,
			"artifact_name": asked.AnchorArtifact.Name, "project_key": asked.AnchorArtifact.Project,
			"cleared_block_id": *comment.Anchor.BlockID,
		})
		payloadcases.RequireNewest(t, rig.Database.Pool, apitest.RecordedPayloads+"ask.anchor_refreshed-writer-cleared.json", map[string]any{
			"id": ask.ID, "issue_key": rig.Key, "author": asked.Author, "question": asked.Question, "options": asked.Options,
			"anchor.artifact_id": rig.Spec, "anchor.mark_id": ask.Anchor.MarkID,
			"anchor.version": ask.Anchor.Version, "anchor.quote": ask.Anchor.Quote,
			"anchor_artifact": asked.AnchorArtifact, "opened_event_id": asked.OpenedEventID, "created_at": asked.CreatedAt,
			"referenced_by_count": asked.ReferencedByCount, "revision": asked.Revision,
			"asked_of": asked.AskedOf, "asked_of_by": asked.AskedOfBy, "asked_of_at": asked.AskedOfAt,
			"scope_artifact_id": rig.Spec, "cleared_block_id": *ask.Anchor.BlockID,
		})
	})

	t.Run("an explicit restoration of the mark, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
		comment := rig.Comment(t, "On beta.", "beta", nil)
		ask := rig.Ask(t, "Is beta right?", "beta")
		peer := rig.Peer(t)
		peer.Edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)
		if read := rig.ReadComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v before the restoration, want it orphaned", read.Anchor)
		}
		before := apitest.LastEventID(t, rig.Database)

		peer.Edit(t, func(tree *pmdoc.Node) error {
			return restoreMarkedRun(tree, "beta", []pmdoc.Mark{
				{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(comment.Anchor.MarkID)}}},
				{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(ask.Anchor.MarkID)}}},
			})
		})
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)
		if read := rig.ReadComment(t, comment.ID); read.Anchor == nil || read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v after the restoration, want it attached again", read.Anchor)
		}

		requireOrphanedBefore(t, rig.Database, "after the restoration of its mark",
			"comment.anchor_refreshed", comment.ID, before, true)
		requireOrphanedBefore(t, rig.Database, "after the restoration of its mark",
			"ask.anchor_refreshed", ask.ID, before, true)
	})

	t.Run("a split that moves an attached anchor's block id", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
		comment := rig.Comment(t, "On beta.", "beta", nil)
		before := apitest.LastEventID(t, rig.Database)
		peer := rig.Peer(t)
		peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.SplitPeerBlock(tree, "beta", "later-half") })
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)

		requireOrphanedBefore(t, rig.Database, "after the split that moved its block id",
			"comment.anchor_refreshed", comment.ID, before, false)
		if moved, stands := refreshEventBlockID(t, rig.Database, "comment.anchor_refreshed", comment.ID, before); stands &&
			moved != "later-half" {
			t.Errorf("the split's comment.anchor_refreshed names the block %q, want the later half's id", moved)
		}
	})

	t.Run("a clear of an already-orphaned row", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
		comment := rig.Comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.Peer(t)
		peer.Edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)
		if read := rig.ReadComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v, want it orphaned before its block goes", read.Anchor)
		}
		before := apitest.LastEventID(t, rig.Database)

		peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha") })
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)

		requireOrphanedBefore(t, rig.Database, "after the block of an orphan was deleted",
			"comment.anchor_refreshed", comment.ID, before, true)
		if cleared := rig.ClearEvents(t, comment.ID); !slices.Contains(cleared, held) {
			t.Errorf("the clear's events carry the cleared block ids %v, want the %q the row held among them", cleared, held)
		}
	})
}

func restoreMarkedRun(tree *pmdoc.Node, words string, marks []pmdoc.Mark) error {
	for _, child := range tree.Children {
		if !strings.HasPrefix(apitest.BlockText(child), "Alpha") {
			continue
		}
		child.Children = append(child.Children, &pmdoc.Node{
			Type: "text", Text: " " + words, Marks: marks,
		})
		return nil
	}
	return fmt.Errorf("the document holds no block the marks of %q stood in", words)
}
