package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestARequestKeepsTheIndexOfEachRead: under the row rules PostgreSQL keeps a request's comparison out of an index where
// the key is computed in the comparison itself. Each read and write here keeps the searches that the tables' owner has.
//
// Control: a read of a comment by its id as text, which loses the primary key.
func TestARequestKeepsTheIndexOfEachRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writer := model.Actor{Kind: "user", ID: "bob@example.com"}
	document := newParentDocument(t, database, "KEYS", "keys-md")
	first := blockDoc{markdown: "one\n\ntwo\n", blocks: []pmdoc.BlockOffset{{ID: "b1", Type: "paragraph", From: 0, To: 4}, {ID: "b2", Type: "paragraph", From: 5, To: 9}}}
	record := document.writeVersion(t, 1, first.markdown, writer)
	document.indexVersion(t, 1, first, record)
	project := parentProject("KEYS")
	seen := model.Viewer{Person: writer.ID, Sees: []string{project}}
	reader := writer
	reader.Viewer = &seen
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: writer.ID, Sees: []string{project}})
	requests := storetest.Request(t, database).Pool
	id, prefixed := uuid.NewString(), Viewer{Human: true, Projects: seen, Documents: true}

	type read struct {
		name string
		send func(ctx context.Context, tx pgx.Tx) error
	}
	reads := []read{
		{"the targets that a text holds", func(ctx context.Context, tx pgx.Tx) error {
			_, err := HeldTargets(ctx, tx, "comment", id)
			return err
		}},
		{"the changed links of an event", func(ctx context.Context, tx pgx.Tx) error {
			_, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, []Target{
				{Kind: "issue", ID: document.issue}, {Kind: "artifact", ID: document.refKey}, {Kind: "ask", ID: id}, {Kind: "comment", ID: id},
				{Kind: "message", ID: id}, {Kind: "block", ID: document.address("b1")},
			})
			return err
		}},
		{"the short ids of a text", func(ctx context.Context, tx pgx.Tx) error {
			var ids []ShortID
			for _, kind := range []string{"ask", "comment", "message", "artifact"} {
				ids = append(ids, ShortID{Kind: kind, Scope: Scope{IssueKey: document.issue}, Prefix: id[:8]})
			}
			_, _, err := ResolvePrefixes(ctx, tx, &reader, prefixed, append(ids, ShortID{Kind: "block", Scope: Scope{Document: document.refKey}, Prefix: "b1aaaaaa"}))
			return err
		}},
		{"what the outgoing links of a document name", func(ctx context.Context, tx pgx.Tx) error {
			_, err := OutgoingRows(ctx, tx, reader, document.artifact)
			return err
		}},
		{"the marks of an event's post", func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadEventPostMarks(ctx, tx, map[ItemKind][]string{ItemComment: {id}, ItemMessage: {id}, ItemAsk: {id}})
			return err
		}},
		{"whether a document is cited", func(ctx context.Context, tx pgx.Tx) error {
			_, err := DocumentIsCited(ctx, tx, document.artifact, document.refKey)
			return err
		}},
		{"the blocks of a document that something cites", func(ctx context.Context, tx pgx.Tx) error {
			_, err := citedBlocks(ctx, tx, document.artifact, []string{"b1", "b2"})
			return err
		}},
		{"the links between two documents", func(ctx context.Context, tx pgx.Tx) error {
			_, err := BlockLinks(ctx, tx, reader, document.artifact, document.artifact)
			return err
		}},
		{"the questions of a document", func(ctx context.Context, tx pgx.Tx) error {
			_, err := questionMap(ctx, tx, &reader, document.artifact, NewQuestionBlocksCache())
			return err
		}},
		{"the references of an issue's documents", func(ctx context.Context, tx pgx.Tx) error {
			_, err := Closure(ctx, tx, reader, document.issue, text.Origins{})
			return err
		}},
		{"a result", func(ctx context.Context, tx pgx.Tx) error {
			_, err := Nodes(WithResultNodes(ctx), tx, reader, []Target{{Kind: ResultNodeKind, ID: id}})
			return err
		}},
		{"a changed version of a document", func(ctx context.Context, tx pgx.Tx) error {
			if _, err := ReadBlockIndex(ctx, tx, document.artifact); err != nil {
				return err
			}
			if _, err := retractGonePointers(ctx, tx, []string{document.address("b2")}, time.Now(), writer); err != nil {
				return err
			}
			_, err := heldSupertags(ctx, tx, document.refKey, []string{"b1"})
			return err
		}},
	}
	for _, kind := range []string{"ask", "comment", "message"} {
		reads = append(reads, read{"the scope of a " + kind, func(ctx context.Context, tx pgx.Tx) error {
			_, err := ScopeOf(ctx, tx, reader, kind, id)
			return err
		}}, read{"a prefix of a " + kind, func(ctx context.Context, tx pgx.Tx) error {
			_, err := readPrefixCandidates(ctx, tx, reader, kind, Scope{IssueKey: document.issue}, id[:8], prefixed)
			return err
		}}, read{"the links that a " + kind + "'s parts hold", func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := heldItemBlockLinks(ctx, tx, ItemKind(kind), id)
			return err
		}})
	}
	for _, edges := range nodeEdgesReads {
		reads = append(reads, read{"the edges " + edges.end + " a " + edges.kind, func(ctx context.Context, tx pgx.Tx) error {
			node := id
			if edges.kind == "component" {
				node = project + "/api"
			}
			rows, err := tx.Query(ctx, edges.keyed(), node)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}})
	}

	lost := func(send func(context.Context, pgx.Tx) error) []storetest.IndexFault {
		t.Helper()
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		if err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error { return send(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(sent.LostIndexes(t), func(fault storetest.IndexFault) bool { return fault.Function != "" })
	}
	if faults := lost(func(ctx context.Context, tx pgx.Tx) error {
		for _, read := range reads {
			if err := read.send(ctx, tx); err != nil {
				t.Errorf("%s: %v", read.name, err)
			}
		}
		return nil
	}); len(faults) != 0 {
		for _, fault := range faults {
			t.Errorf("%s", fault)
		}
	}
	control := lost(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select body from comments where id::text = $1::text`, id)
		return err
	})
	if !slices.ContainsFunc(control, func(fault storetest.IndexFault) bool { return fault.Refused == nil && fault.Table == "comments" }) {
		t.Errorf("the check answers %v of the control, want comments without its key", control)
	}
}
