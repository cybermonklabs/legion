package docs

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestRecordedMarkRefsListsOnlyTheDocumentsAnchoredRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentA := createDocument(t, database, "")
	documentB := createDocument(t, database, "")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, documentA, "The quick brown fox")
	seedServiceText(t, service, documentB, "The quick brown fox")

	insertAnchoredCommentWithID(t, service, documentA, "00000000-0000-4000-8000-0000000000a1", "quick")
	insertAnchoredAsk(t, service, documentA, "brown")
	insertAnchoredCommentWithID(t, service, documentB, "00000000-0000-4000-8000-0000000000b1", "quick")
	insertRecordedMarkRow(t, service, `
		insert into comments (id, issue_key, author, body, anchor, suggestion)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Suggestion', $2, '{"kind":"replace","content":"slow"}')
	`, "00000000-0000-4000-8000-0000000000a2", markedAnchor(t, service, documentA, MarkSuggestion, "00000000-0000-4000-8000-0000000000a2", "fox"))
	insertRecordedMarkRow(t, service, `
		insert into comments (id, issue_key, author, body)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Unanchored comment')
	`, "00000000-0000-4000-8000-0000000000c1")
	insertRecordedMarkRow(t, service, `
		insert into asks (id, issue_key, author, question, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Ask on B', $2)
	`, "00000000-0000-4000-8000-0000000000b2", markedAnchor(t, service, documentB, MarkAsk, "00000000-0000-4000-8000-0000000000b2", "brown"))
	insertRecordedMarkRow(t, service, `
		insert into asks (id, issue_key, author, question, block_id, block_artifact_id)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Ask block on A', 'ttl', $2)
	`, "00000000-0000-4000-8000-0000000000a3", documentA)

	recorded, err := service.recordedMarkRefs(context.Background(), documentA)
	if err != nil {
		t.Fatalf("recordedMarkRefs: %v", err)
	}
	want := map[pmdoc.MarkRef]struct{}{
		{Type: "dispatchAsk", ID: "00000000-0000-4000-8000-000000000001"}:     {},
		{Type: "proofComment", ID: "00000000-0000-4000-8000-0000000000a1"}:    {},
		{Type: "proofSuggestion", ID: "00000000-0000-4000-8000-0000000000a2"}: {},
	}
	if !maps.Equal(recorded, want) {
		t.Fatalf("recorded marks = %v, want %v", recorded, want)
	}
}

func TestRecordedMarkRefsSkipsAnAnchorArtifactIDThatDoesNotCast(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentA := createDocument(t, database, "")
	documentB := createDocument(t, database, "")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, documentA, "The quick brown fox")

	askID := insertAnchoredAsk(t, service, documentA, "brown")
	if _, err := database.Pool.Exec(context.Background(), `update asks set block_artifact_id = $2 where id = $1`, askID, documentB); err != nil {
		t.Fatalf("name the anchored ask's block document: %v", err)
	}
	insertRecordedMarkRow(t, service, `
		insert into asks (id, issue_key, author, question, anchor, block_artifact_id)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Ask whose anchor names no document',
			'{"artifact_id":"not-a-uuid","mark_id":"uncastable"}', $2)
	`, "00000000-0000-4000-8000-0000000000a4", documentB)
	insertRecordedMarkRow(t, service, `
		insert into asks (id, issue_key, author, question, anchor, block_artifact_id)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Ask whose anchor spells A in upper case',
			jsonb_build_object('artifact_id', $3::text, 'mark_id', 'upper-case'), $2)
	`, "00000000-0000-4000-8000-0000000000a5", documentB, strings.ToUpper(documentA))

	recorded, err := service.recordedMarkRefs(context.Background(), documentA)
	if err != nil {
		t.Fatalf("recordedMarkRefs: %v", err)
	}
	want := map[pmdoc.MarkRef]struct{}{
		{Type: "dispatchAsk", ID: askID}: {},
	}
	if !maps.Equal(recorded, want) {
		t.Fatalf("recorded marks = %v, want %v", recorded, want)
	}
}

func insertRecordedMarkRow(t *testing.T, service *Service, statement string, args ...any) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("insert row: %v", err)
	}
}
