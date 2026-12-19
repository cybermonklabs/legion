package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// citationOf is the insert of a block reference, block of the document at citing, to the item
// kind and id name, as refs' queueBlockRefs writes one.
func citationOf(citing, block, kind, id string) string {
	return fmt.Sprintf(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select a.id, '%s', a.ref_key || '#%s', '%s', '%s', 'mentions', 1 from artifacts a where a.ref_key = '%s'`,
		block, block, kind, id, citing)
}

// citingWorld writes projects PUB and PRIV and PUB's document PUB/linking, whose blocks cite.
var citingWorld = []string{
	`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
	`insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PUB', 'linking', 'linking', 'doc', '{"kind":"user","id":"alice"}')`,
}

// commitBeside runs first in a transaction it holds open, then second on another connection,
// waits until second ends or waits on the open transaction, commits the open one, and waits for
// second to end. It fails t on any error.
func commitBeside(t *testing.T, ctx context.Context, database *Store, first []string, second func(context.Context) error) {
	t.Helper()
	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the open transaction: %v", err)
	}
	defer func() { _ = open.Rollback(context.Background()) }()
	var openPID int
	if err := open.QueryRow(ctx, `select pg_backend_pid()`).Scan(&openPID); err != nil {
		t.Fatalf("read the open transaction's backend: %v", err)
	}
	keyExec(t, ctx, open, "the open transaction's statements", first...)

	done := make(chan error, 1)
	go func() { done <- second(ctx) }()
	received := false
	waitErr := testwait.Until(t, "the second transaction to finish or to wait on the open one", func() (error, bool) {
		select {
		case err := <-done:
			received = true
			return err, true
		default:
		}
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity a where $1 = any(pg_blocking_pids(a.pid)))`, openPID).Scan(&waiting)
		return err, err != nil || waiting
	})
	if waitErr != nil {
		t.Fatalf("the second transaction, or the read of what it waits on: %v", waitErr)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the open transaction: %v", err)
	}
	if !received {
		if err := testwait.Receive(t, "the second transaction to finish once the open one commits", done); err != nil {
			t.Fatalf("the second transaction: %v", err)
		}
	}
}

// inTransaction is a second for commitBeside: statements in one transaction, then its commit.
func inTransaction(database *Store, statements ...string) func(context.Context) error {
	return func(ctx context.Context) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%w\n%s", err, statement)
			}
		}
		return tx.Commit(ctx)
	}
}

// writeWithNoTrigger runs statements in one transaction under session_replication_role replica, so
// no trigger fires: a write a release before this slice's made, which no re-read followed.
func writeWithNoTrigger(t *testing.T, ctx context.Context, database *Store, what string, statements ...string) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", what, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	keyExec(t, ctx, tx, what, append([]string{`set local session_replication_role = replica`}, statements...)...)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit: %v", what, err)
	}
}

// TestACitationOfAComponentTakesItsProjectOnceTheProjectIsMade: a block of PUB's document that
// cites NEW/component/api while no project NEW exists stores a null target; once NEW is made, it
// stores NEW, and block_refs' census counts no row.
//
// Control: projects_reread_component_citations not created fails it at the target after NEW is
// made.
func TestACitationOfAComponentTakesItsProjectOnceTheProjectIsMade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the citing document and its citation of NEW/component/api",
		append(slices.Clone(citingWorld), citationOf("PUB/linking", "c1", "component", "NEW/component/api"))...)
	const where = `to_kind = 'component' and to_id = 'NEW/component/api'`
	if got := readKeys(t, ctx, database.Pool, "block_refs", where, []string{"target_project_key"}); !slices.Equal(got, []string{keyNull}) {
		t.Errorf("before NEW is made, the citation of NEW/component/api stores the target %v, want none", got)
	}
	keyExec(t, ctx, database.Pool, "make project NEW", `insert into projects (key, name, default_assignee) values ('NEW', 'New', 'alice')`)
	if got := readKeys(t, ctx, database.Pool, "block_refs", where, []string{"target_project_key"}); !slices.Equal(got, []string{"NEW"}) {
		t.Errorf("after NEW is made, the citation of NEW/component/api stores the target %v, want NEW", got)
	}
	checkCensusOf(t, ctx, database, "after NEW is made", "block_refs")
}

// TestACitationWrittenBesideItsTargetTakesTheTarget: a block of PUB's document that cites an
// item, written on one connection beside the write that makes, removes or places that item on
// another, stores the target dispatch_project_of_item gives once both commit, in either order:
// when the citation comes first, the write waits on it (the item's name lock, which
// dispatch_lock_item_names takes exclusive and dispatch_share_item_targets shared, both naming it
// through dispatch_item_name, or the session's key lock) and its re-read sees it; when the write
// comes first, the citation waits and reads the target after it. One row each: PUB-9 beside its
// insert; a document's address beside the document's insert; a document's id beside its removal; a
// block <address>#<block> beside its document's insert; NEW/component/api beside project NEW's
// insert; and a file of an unplaced session beside that session's placement in PRIV. block_refs'
// census counts no row after each.
//
// Controls: dispatch_share_item_targets made to take no name lock fails the first five rows in both
// orders, and so does dispatch_lock_item_names made to take none; dispatch_item_name made to answer
// the raw kind:id fails the block's and the component's rows, whose kinds (block, component) are
// not their writes' (document, project), and passes the other four; dispatch_share_item_session_keys
// made to take no lock fails the session's file's row in both orders.
func TestACitationWrittenBesideItsTargetTakesTheTarget(t *testing.T) {
	t.Parallel()
	const removed = "61680000-0000-4000-8000-000000000009"
	rows := []struct {
		name     string
		setup    []string
		kind, id string
		write    []string
		want     string
	}{
		{
			name: "an issue", kind: "issue", id: "PUB-9",
			write: []string{`insert into issues (key, project_key, number, title, created_by, rank)
				values ('PUB-9', 'PUB', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`},
			want: "PUB",
		},
		{
			name: "a document's address", kind: "document", id: "PUB/later",
			write: []string{`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PUB', 'later', 'later', 'doc', '{"kind":"user","id":"alice"}')`},
			want: "PUB",
		},
		{
			name: "a document's id",
			setup: []string{`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ('` + removed + `', 'PUB', 'removed', 'removed', 'doc', '{"kind":"user","id":"alice"}')`},
			kind: "document", id: removed,
			write: []string{`delete from artifacts where id = '` + removed + `'`},
			want:  keyNull,
		},
		{
			name: "a block", kind: "block", id: "PUB/later#b1",
			write: []string{`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PUB', 'later', 'later', 'doc', '{"kind":"user","id":"alice"}')`},
			want: "PUB",
		},
		{
			name: "a component", kind: "component", id: "NEW/component/api",
			write: []string{`insert into projects (key, name, default_assignee) values ('NEW', 'New', 'alice')`},
			want:  "NEW",
		},
		{
			name: "an unplaced session's file",
			setup: []string{
				`insert into agent_sessions (id) values ('ses_cited')`,
				`insert into artifacts (session_id, slug, name, kind, created_by)
					values ('ses_cited', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')`,
			},
			kind: "document", id: "agent/ses_cited/file",
			write: []string{`update agent_sessions set project_key = 'PRIV' where id = 'ses_cited'`},
			want:  "PRIV",
		},
	}
	for _, row := range rows {
		for _, order := range []string{"the citation first", "the write first"} {
			t.Run(row.name+", "+order, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openMigratedTestStore(t, latestVersion)
				keyExec(t, ctx, database.Pool, "seed the citing document and the row's items",
					append(slices.Clone(citingWorld), row.setup...)...)
				cite := []string{citationOf("PUB/linking", "c1", row.kind, row.id)}
				first, second := cite, row.write
				if order == "the write first" {
					first, second = second, first
				}
				commitBeside(t, ctx, database, first, inTransaction(database, second...))
				where := fmt.Sprintf(`to_kind = '%s' and to_id = '%s'`, row.kind, row.id)
				if got := readKeys(t, ctx, database.Pool, "block_refs", where, []string{"target_project_key"}); !slices.Equal(got, []string{row.want}) {
					t.Errorf("%s: the citation of %s stores the target %v, want %s", order, row.name, got, row.want)
				}
				checkCensusOf(t, ctx, database, row.name+", "+order, "block_refs")
			})
		}
	}
}

// suggestionSourceWorld writes projects PUB and PRIV, issue PUB-1, session ses_source of no
// project, its conversation file agent/ses_source/asking with an ask on it, and a write
// suggestion of PUB-1 whose source is that ask, as persistSuggestions writes one for an ask on a
// document no issue owns (source_artifact_id the document, source_ask_id the ask).
var suggestionSourceWorld = []string{
	`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice'), ('PRIV', 'Private', 'alice')`,
	`insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
	`insert into agent_sessions (id) values ('ses_source')`,
	`insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_source', 'asking', 'asking', 'doc', '{"kind":"user","id":"alice"}')`,
	`insert into asks (artifact_id, author, question)
		select id, '{"kind":"session","id":"ses_source"}', 'Which?' from artifacts where ref_key = 'agent/ses_source/asking'`,
	`insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
			role, rank, suggested_kind, suggested_id, suggested_issue_key)
		select 'ask', null, k.artifact_id, k.id, 'user', 'alice', 'related', 0, 'issue', 'PUB-1', 'PUB-1'
		from asks k where k.question = 'Which?'`,
}

// sourcedSuggestion selects suggestionSourceWorld's suggestion.
const sourcedSuggestion = `source_kind = 'ask'`

// TestASuggestionFollowsItsSourceFilesPlacement: a write suggestion whose source is an ask on a
// file of session ses_source, which has no project, stores a null project_key and PUB, its
// target's, as target_project_key; once the session is placed in PRIV, it stores PRIV, and
// write_suggestions' census counts no row.
//
// Control: the write_suggestions update removed from dispatch_rekey_session_documents fails it at
// the project_key after the placement.
func TestASuggestionFollowsItsSourceFilesPlacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the session's file, its ask and the suggestion", suggestionSourceWorld...)
	keys := []string{"project_key", "target_project_key"}
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", sourcedSuggestion, keys); !slices.Equal(got, []string{keyNull, "PUB"}) {
		t.Errorf("before the placement, the suggestion stores the keys %v, want none and PUB", got)
	}
	keyExec(t, ctx, database.Pool, "place ses_source in PRIV", `update agent_sessions set project_key = 'PRIV' where id = 'ses_source'`)
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", sourcedSuggestion, keys); !slices.Equal(got, []string{"PRIV", "PUB"}) {
		t.Errorf("after the placement, the suggestion stores the keys %v, want PRIV and PUB", got)
	}
	checkCensusOf(t, ctx, database, "after the placement", "write_suggestions")
}

// TestTheDocumentFillReReadsSuggestionsWrittenBeforeIt: a write suggestion of the document
// PUB/gone, and one whose source is an ask on a file of session ses_source, then the document's
// removal and the session's placement in PRIV, each written with no trigger firing as a release
// before this slice's wrote them, leave the first with PUB as its target and the second with no
// project_key; after FillKeys the first stores no target and the second PRIV, and
// write_suggestions' census counts no row.
//
// Control: the write_suggestions_reread entry removed from keyFills fails it at both suggestions
// after FillKeys, and the census counts them.
func TestTheDocumentFillReReadsSuggestionsWrittenBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the document, the session's file and the two suggestions",
		append(slices.Clone(suggestionSourceWorld),
			`insert into artifacts (project_key, slug, name, kind, created_by)
				values ('PUB', 'gone', 'gone', 'doc', '{"kind":"user","id":"alice"}')`,
			`insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
					role, rank, suggested_kind, suggested_id, suggested_issue_key)
				values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'document', 'PUB/gone', null)`)...)
	writeWithNoTrigger(t, ctx, database, "remove PUB/gone and place ses_source in PRIV with no trigger",
		`delete from artifacts where ref_key = 'PUB/gone'`,
		`update agent_sessions set project_key = 'PRIV' where id = 'ses_source'`)
	keys := []string{"project_key", "target_project_key"}
	const ofGone = `suggested_id = 'PUB/gone'`
	check := func(after string, gone, sourced []string) {
		t.Helper()
		if got := readKeys(t, ctx, database.Pool, "write_suggestions", ofGone, keys); !slices.Equal(got, gone) {
			t.Errorf("%s: the suggestion of PUB/gone stores the keys %v, want %v", after, got, gone)
		}
		if got := readKeys(t, ctx, database.Pool, "write_suggestions", sourcedSuggestion, keys); !slices.Equal(got, sourced) {
			t.Errorf("%s: the suggestion from ses_source's file stores the keys %v, want %v", after, got, sourced)
		}
	}
	check("before FillKeys", []string{"PUB", "PUB"}, []string{keyNull, "PUB"})
	if err := FillKeys(ctx, database, keyTestLog); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	check("after FillKeys", []string{"PUB", keyNull}, []string{"PRIV", "PUB"})
	checkCensusOf(t, ctx, database, "after FillKeys", "write_suggestions")
}

// TestTheSuggestionPassKeepsAKeyAPlacementWritesBesideIt: a write suggestion whose source is an
// ask on a file of session ses_source, placed in PUB with no trigger firing, holds no project_key,
// so write_suggestions_reread's pass would write PUB; while the pass runs, the session is placed
// again, in PRIV, by a transaction that re-keys the suggestion to PRIV and holds it. The pass waits
// on that row, and once the placement commits it leaves the row as the placement wrote it: the
// suggestion stores PRIV.
//
// Control: the compare-and-set removed from writeSuggestionsReread (its last condition) fails it:
// the pass writes PUB, the key it read before the placement committed, over PRIV.
func TestTheSuggestionPassKeepsAKeyAPlacementWritesBesideIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the session's file, its ask and the suggestion", suggestionSourceWorld...)
	writeWithNoTrigger(t, ctx, database, "place ses_source in PUB with no trigger",
		`update agent_sessions set project_key = 'PUB' where id = 'ses_source'`)
	index := slices.IndexFunc(keyFills, func(fill keyFill) bool { return fill.Table == "write_suggestions_reread" })
	if index < 0 {
		t.Fatalf("keyFills holds no entry write_suggestions_reread")
	}
	pass := keyFills[index]
	commitBeside(t, ctx, database,
		[]string{`update agent_sessions set project_key = 'PRIV' where id = 'ses_source'`},
		func(ctx context.Context) error {
			var keyed int64
			var cursor *string
			var notes []string
			return database.Pool.QueryRow(ctx, pass.Fill, nil, pass.Batch).Scan(&keyed, &cursor, &notes)
		})
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", sourcedSuggestion, []string{"project_key"}); !slices.Equal(got, []string{"PRIV"}) {
		t.Errorf("after the pass and the placement beside it, the suggestion stores the project_key %v, want PRIV", got)
	}
}
