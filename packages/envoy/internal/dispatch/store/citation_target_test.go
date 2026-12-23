package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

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

// openStep is one step commitBeside runs in its open transaction.
type openStep func(context.Context, pgx.Tx) error

// statements is an openStep that runs each of list in order.
func statements(list ...string) openStep {
	return func(ctx context.Context, tx pgx.Tx) error {
		for _, statement := range list {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%w\n%s", err, statement)
			}
		}
		return nil
	}
}

// commitBeside runs first in a transaction it holds open, then second on another connection,
// waits until second ends or waits on the open transaction, runs then (where it is not nil) in the
// open transaction, commits it, and waits for second to end. It fails t on any error.
func commitBeside(t *testing.T, ctx context.Context, database *Store, first openStep, second func(context.Context) error, then openStep) {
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
	if err := first(ctx, open); err != nil {
		t.Fatalf("the open transaction's first step: %v", err)
	}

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
	if then != nil {
		if err := then(ctx, open); err != nil {
			t.Fatalf("the open transaction's step after the second waits: %v", err)
		}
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
				commitBeside(t, ctx, database, statements(first...), inTransaction(database, second...), nil)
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
// Control: the write_suggestions_reread pass removed from keyPasses fails it at both suggestions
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

// suggestionPass is keyPasses' write_suggestions_reread.
func suggestionPass(t *testing.T) keyFill {
	t.Helper()
	index := slices.IndexFunc(keyPasses, func(pass keyFill) bool { return pass.Table == "write_suggestions_reread" })
	if index < 0 {
		t.Fatalf("keyPasses holds no pass write_suggestions_reread")
	}
	return keyPasses[index]
}

// runPass runs pass's first batch on q.
func runPass(ctx context.Context, q Queryer, pass keyFill) error {
	var written int64
	var cursor *string
	var notes []string
	return q.QueryRow(ctx, pass.Fill, nil, pass.Batch).Scan(&written, &cursor, &notes)
}

// TestTheSuggestionPassKeepsAKeyAMoveWritesBesideIt: a write suggestion of PUB-2 whose source is
// PUB-1, after PUB-1 moved to MOVE with no trigger firing, holds PUB as its project_key where
// dispatch_project_of_suggestion_source answers MOVE, so write_suggestions_reread's pass would
// write MOVE. While the pass runs, PUB-1 moves again, to OTHER, in a transaction whose move re-keys
// the suggestion (20261217063010) and holds it. An issue's move takes no name or session lock, so
// the pass reads past it and waits on the row; once the move commits, the pass leaves the row as
// the move wrote it, and the suggestion stores OTHER. The pass's locks order it with a placement or
// an item's write, so a move is the writer its compare-and-set meets.
//
// Control: the compare-and-set removed from dispatch_reread_write_suggestions (its last condition)
// fails it: the pass writes MOVE, the key it read before the move committed, over OTHER.
func TestTheSuggestionPassKeepsAKeyAMoveWritesBesideIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the projects, the issues and the suggestion",
		`insert into projects (key, name, default_assignee)
			values ('PUB', 'Public', 'alice'), ('MOVE', 'Moved', 'alice'), ('OTHER', 'Other', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001'),
			('PUB-2', 'PUB', 2, 'Two', '{"kind":"user","id":"alice"}', 'U0002')`,
		`insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
				role, rank, suggested_kind, suggested_id, suggested_issue_key)
			values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'issue', 'PUB-2', 'PUB-2')`)
	writeWithNoTrigger(t, ctx, database, "move PUB-1 to MOVE with no trigger", `update issues set project_key = 'MOVE' where key = 'PUB-1'`)
	pass := suggestionPass(t)
	commitBeside(t, ctx, database,
		statements(`update issues set project_key = 'OTHER' where key = 'PUB-1'`),
		func(ctx context.Context) error { return runPass(ctx, database.Pool, pass) }, nil)
	if got := readKeys(t, ctx, database.Pool, "write_suggestions", `suggested_id = 'PUB-2'`, []string{"project_key"}); !slices.Equal(got, []string{"OTHER"}) {
		t.Errorf("after the pass and the move beside it, the suggestion stores the project_key %v, want OTHER", got)
	}
}

// TestTheSuggestionPassReadsATargetWrittenBesideIt: a write suggestion of the document PUB/gone,
// removed with no trigger firing, holds PUB as its target where dispatch_project_of_item answers
// none. A write of PUB/gone again beside write_suggestions_reread's pass finds the row already
// holding its answer, PUB, so its re-read writes nothing, and only the document's name lock, which
// the pass takes shared before it reads, orders the two: when the write comes first, the pass
// waits and reads PUB; when the pass comes first, the write waits and its re-read writes PUB over
// the pass's none. The suggestion stores PUB in both orders, and write_suggestions' census counts
// no row.
//
// Control: the lock statement removed from dispatch_reread_write_suggestions fails it in both
// orders: the pass writes none, read before the write committed, and the write's re-read, which
// read the row as PUB, leaves it.
func TestTheSuggestionPassReadsATargetWrittenBesideIt(t *testing.T) {
	t.Parallel()
	const write = `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PUB', 'gone', 'gone', 'doc', '{"kind":"user","id":"alice"}')`
	for _, order := range []string{"the write first", "the pass first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the document and its suggestion",
				`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
					values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
				write,
				`insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
						role, rank, suggested_kind, suggested_id, suggested_issue_key)
					values ('issue', 'PUB-1', null, null, 'user', 'alice', 'related', 0, 'document', 'PUB/gone', null)`)
			writeWithNoTrigger(t, ctx, database, "remove PUB/gone with no trigger", `delete from artifacts where ref_key = 'PUB/gone'`)
			pass := suggestionPass(t)
			if order == "the write first" {
				commitBeside(t, ctx, database, statements(write),
					func(ctx context.Context) error { return runPass(ctx, database.Pool, pass) }, nil)
			} else {
				commitBeside(t, ctx, database,
					func(ctx context.Context, tx pgx.Tx) error { return runPass(ctx, tx, pass) },
					inTransaction(database, write), nil)
			}
			if got := readKeys(t, ctx, database.Pool, "write_suggestions", `suggested_id = 'PUB/gone'`, []string{"target_project_key"}); !slices.Equal(got, []string{"PUB"}) {
				t.Errorf("%s: the suggestion of PUB/gone stores the target %v, want PUB", order, got)
			}
			checkCensusOf(t, ctx, database, order, "write_suggestions")
		})
	}
}

// TestABlockIndexThatDropsAndAddsACitationBesideItsTargetsWriteCommits: a version of PUB's
// document whose block index drops its citation of PUB-9 in block old and adds one in block new
// (store.DeleteDroppedBlockRefs, then the insert), beside PUB-9's insert, commits, and so does the
// insert, in either order; the new citation stores PUB, and block_refs' census counts no row. When
// the index comes first, PUB-9's insert lands between its delete and its insert: it waits on the
// name lock the delete took before it removed a row, where it would otherwise take that lock, then
// wait on the dropped row its re-read updates, while the index's insert waited on the lock.
//
// Control: the delete's one-time filter removed, so the insert's key trigger takes the lock after
// the delete, fails it when the index comes first: the two wait on each other, and Postgres aborts
// one with 40P01.
func TestABlockIndexThatDropsAndAddsACitationBesideItsTargetsWriteCommits(t *testing.T) {
	t.Parallel()
	const insertIssue = `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-9', 'PUB', 9, 'Nine', '{"kind":"user","id":"alice"}', 'U0009')`
	for _, order := range []string{"the index first", "the issue first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, latestVersion)
			keyExec(t, ctx, database.Pool, "seed the citing document and its old citation of PUB-9",
				append(slices.Clone(citingWorld), citationOf("PUB/linking", "old", "issue", "PUB-9"))...)
			var document string
			if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = 'PUB/linking'`).Scan(&document); err != nil {
				t.Fatalf("read the citing document's id: %v", err)
			}
			drop := func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, DeleteDroppedBlockRefs, document,
					[]string{"new"}, []string{"mentions"}, []string{"issue"}, []string{"PUB-9"}, []string(nil), []string(nil))
				return err
			}
			add := statements(citationOf("PUB/linking", "new", "issue", "PUB-9"))
			if order == "the index first" {
				commitBeside(t, ctx, database, drop, inTransaction(database, insertIssue), add)
			} else {
				commitBeside(t, ctx, database, statements(insertIssue), func(ctx context.Context) error {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					defer func() { _ = tx.Rollback(context.Background()) }()
					if err := drop(ctx, tx); err != nil {
						return err
					}
					if err := add(ctx, tx); err != nil {
						return err
					}
					return tx.Commit(ctx)
				}, nil)
			}
			if got := readKeys(t, ctx, database.Pool, "block_refs", `block_id = 'new'`, []string{"target_project_key"}); !slices.Equal(got, []string{"PUB"}) {
				t.Errorf("%s: the new citation of PUB-9 stores the target %v, want PUB", order, got)
			}
			var dropped int
			if err := database.Pool.QueryRow(ctx, `select count(*) from block_refs where block_id = 'old'`).Scan(&dropped); err != nil || dropped != 0 {
				t.Errorf("%s: %d rows of the dropped citation remain (read error %v), want none", order, dropped, err)
			}
			checkCensusOf(t, ctx, database, order, "block_refs")
		})
	}
}

// TestThePlacementsSuggestionUpdateReadsTheSourceIndex: placing session ses_index in PUB, which
// re-keys its conversation file and then the three write suggestions sourced on an ask on that
// file (dispatch_rekey_session_documents), walks write_suggestions not once in the placement's
// transaction, over 5,000 other suggestions of PUB-1: pg_stat_xact_user_tables reads 0 sequential
// scans of the table, and the three suggestions store PUB. It reads the trigger's own statement,
// so an edit of that statement that stops reading main's write_suggestions_source_artifact_id
// (20261125120103) fails it.
//
// Control, in the test: once write_suggestions_source_artifact_id is dropped, placing a second
// session, ses_walk, the same way reads at least one sequential scan of write_suggestions.
func TestThePlacementsSuggestionUpdateReadsTheSourceIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	seed := []string{
		`insert into projects (key, name, default_assignee) values ('PUB', 'Public', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'One', '{"kind":"user","id":"alice"}', 'U0001')`,
		`insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id)
			select 'issue', 'PUB-1', 'user', 'alice', 'related', g, 'issue', 'PUB-1' from generate_series(1, 5000) g`,
	}
	for _, session := range []string{"ses_index", "ses_walk"} {
		seed = append(seed,
			`insert into agent_sessions (id) values ('`+session+`')`,
			`insert into artifacts (session_id, slug, name, kind, created_by)
				values ('`+session+`', 'asking', 'asking', 'doc', '{"kind":"user","id":"alice"}')`,
			`insert into asks (artifact_id, author, question)
				select id, '{"kind":"session","id":"`+session+`"}', 'Which?' from artifacts where ref_key = 'agent/`+session+`/asking'`,
			`insert into write_suggestions (source_kind, source_issue_key, source_artifact_id, source_ask_id, actor_kind, actor_id,
					role, rank, suggested_kind, suggested_id)
				select 'ask', null, k.artifact_id, k.id, 'user', 'alice', 'related', g, 'issue', 'PUB-1'
				from asks k join artifacts a on a.id = k.artifact_id cross join generate_series(1, 3) g
				where a.ref_key = 'agent/`+session+`/asking'`)
	}
	keyExec(t, ctx, database.Pool, "seed 5,000 suggestions of PUB-1 and three on each session's file", append(seed, `analyze write_suggestions`)...)
	place := func(session string) int64 {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("place %s: begin: %v", session, err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `update agent_sessions set project_key = 'PUB' where id = $1`, session); err != nil {
			t.Fatalf("place %s in PUB: %v", session, err)
		}
		var scans int64
		if err := tx.QueryRow(ctx, `select coalesce(sum(seq_scan), 0) from pg_stat_xact_user_tables where relname = 'write_suggestions'`).Scan(&scans); err != nil {
			t.Fatalf("place %s: read the transaction's scans of write_suggestions: %v", session, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("place %s: commit: %v", session, err)
		}
		return scans
	}
	keyedPUB := func(session string) int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from write_suggestions
			where source_artifact_id = (select id from artifacts where ref_key = 'agent/'||$1||'/asking') and project_key = 'PUB'`,
			session).Scan(&count); err != nil {
			t.Fatalf("count the suggestions on %s's file keyed PUB: %v", session, err)
		}
		return count
	}
	if scans := place("ses_index"); scans != 0 {
		t.Errorf("with write_suggestions_source_artifact_id, placing ses_index walks write_suggestions %d times, want none", scans)
	}
	if got := keyedPUB("ses_index"); got != 3 {
		t.Errorf("after the placement, %d of the three suggestions on ses_index's file store PUB, want all three", got)
	}
	keyExec(t, ctx, database.Pool, "drop write_suggestions_source_artifact_id", `drop index write_suggestions_source_artifact_id`)
	if scans := place("ses_walk"); scans < 1 {
		t.Errorf("without write_suggestions_source_artifact_id, placing ses_walk walks write_suggestions %d times, want at least once, so the first count proves nothing", scans)
	}
}
