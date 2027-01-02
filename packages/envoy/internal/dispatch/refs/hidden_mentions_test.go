//go:build testhooks

package refs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var laterClosed = []string{"issues", "text_links", "refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples"}

// TestAWriterMentionsAnIssueThatTheyDoNotSee writes HID-1 in a comment and in a document, and takes it out again, by
// a person who doesn't see its project. Each time the references change and the change names HID-1.
func TestAWriterMentionsAnIssueThatTheyDoNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.CloseTables(t, database, laterClosed...)
	alice := model.Actor{Kind: "user", ID: "alice"}
	var comment, document string
	var event int64
	inTransaction(t, database, "write two projects", func(tx pgx.Tx) error {
		for _, project := range []string{"OWN", "HID"} {
			createReferenceProject(t, tx, project)
			createReferenceIssue(t, tx, project+"-1", project)
		}
		comment = createReferenceComment(t, tx, "OWN-1")
		document, _ = createReferenceArtifact(t, tx, "", "OWN", "notes")
		return tx.QueryRow(t.Context(), `insert into events (project_key, seq, type, actor, payload, notify)
			values ('OWN', 1, 'test.mention', $1, '{}', false) returning id`, alice).Scan(&event)
	})
	request := storetest.Request(t, database).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"OWN"}})

	for version, body := range []string{"See HID-1.", "See nothing."} {
		number, at := version+1, time.Date(2027, 1, 1, 0, version, 0, 0, time.UTC)
		for _, row := range []struct {
			kind, id, blocks string
			index            func(tx pgx.Tx, located []text.Located) error
		}{
			{"comment", comment, "comment_block_refs where comment_id", func(tx pgx.Tx, located []text.Located) error {
				_, err := IndexItem(ctx, tx, ItemComment, comment, body, testOrigins, at, located, nil)
				return err
			}},
			{"artifact", document, "block_refs where artifact_id", func(tx pgx.Tx, located []text.Located) error {
				if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4)`, document, number, body, at); err != nil {
					return err
				}
				_, blocks := documentOf([]part{{"b1", "paragraph", body}})
				_, _, stated, err := IndexBlocks(ctx, tx, versions.HeadForm, document, number, at, body, blocks, located, nil, testOrigins, TypedFacts{})
				if err != nil {
					return err
				}
				return graphstore.Caused(ctx, tx, stated, event)
			}},
		} {
			var changes model.ReferenceChanges
			if err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
				located := NewReader(ctx, tx, alice, row.kind, row.id, testOrigins).Mentions(body)
				replacement, err := PlanReplace(ctx, tx, row.kind, row.id, text.Refs(located), &at)
				if err != nil {
					return err
				}
				if err := row.index(tx, located); err != nil {
					return err
				}
				if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { replacement.Queue(b); return nil }); err != nil {
					return err
				}
				if changes, err = CountedChanges(ctx, tx, replacement.Changed()); err != nil {
					return err
				}
				return Stamp(ctx, tx, row.kind, row.id, event)
			}); err != nil {
				t.Fatalf("write %q in the %s: %v", body, row.kind, err)
			}
			if len(changes.Targets) != 1 || changes.Targets[0].ID != "HID-1" {
				t.Errorf("the change to %q in the %s names %v, want HID-1", body, row.kind, changes.Targets)
			}
			var want []string
			if strings.Contains(body, "HID-1") {
				want = []string{"HID-1 stamped", "HID-1 stamped"}
			}
			if held := textRows(t, database, `select to_id || case when source_seq is null then '' else ' stamped' end from refs where from_kind = $1 and from_id = $2::text
				union all select to_id || case when source_seq is null then '' else ' stamped' end from `+row.blocks+` = $2::text::uuid`, row.kind, row.id); !slices.Equal(held, want) {
				t.Errorf("after %q the %s and its blocks hold the references %q, want %q", body, row.kind, held, want)
			}
		}
	}
}

// TestAWriterRecordsADecisionByNodesThatTheyDoNotSee adds a decision and removes it again, in a document that leaves the
// rest of its index to the pass. The nodes of its type and of its writer belong to no project, so a writer who isn't a full
// member doesn't see them.
func TestAWriterRecordsADecisionByNodesThatTheyDoNotSee(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	storetest.CloseTables(t, database, laterClosed...)
	alice := model.Actor{Kind: "user", ID: "alice"}
	own := newParentDocument(t, database, "OWN", "notes")
	request := storetest.Request(t, database).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{strings.TrimSuffix(own.issue, "-1")}})

	const text = ":::requirement{#r1}\nA requirement.\n:::\n"
	decision := "\n:::decision{#d1 shaped=\"dispatch://" + own.issue + "/artifact/notes#b-r1\"}\nWe chose.\n:::\n"
	for position, version := range []struct {
		markdown string
		want     int
	}{{text, 0}, {text + decision, 1}, {text, 0}} {
		number, typed := position+1, renderTypedVersion(t, version.markdown)
		record := own.writeVersion(t, number, typed.markdown, alice)
		if err := pgx.BeginFunc(ctx, request, func(tx pgx.Tx) error {
			facts, err := versionFacts(ctx, tx, own.artifact, number, typed, writerSources(tx, own.artifact, alice))
			if err != nil {
				return err
			}
			stated, err := indexTypedAlone(ctx, tx, own.artifact, number, record.at, facts)
			if err != nil {
				return err
			}
			if err := graphstore.Caused(ctx, tx, stated, record.event); err != nil {
				return err
			}
			return Stamp(ctx, tx, graphstore.KindArtifact, own.artifact, record.event)
		}); err != nil {
			t.Fatalf("write version %d: %v", number, err)
		}
		rows := slices.DeleteFunc(typedRows(t, database.Pool, own.artifact), func(row typedRow) bool { return row.kind != graphstore.TupleShaped })
		if ties := currentTies(t, database.Pool, BlockNodeKind, own.address("d1"), graphstore.TupleShaped); len(rows) != version.want || len(ties) != version.want {
			t.Errorf("version %d leaves the rows %v and the ties %v of its decision, want %d of each", number, rows, ties, version.want)
		}
	}
}
