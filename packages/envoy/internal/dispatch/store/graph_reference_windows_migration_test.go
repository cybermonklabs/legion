package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// referenceWindowsVersion is 20261206174111_graph_edges_reference_windows: graph_edges answers a
// document block's links from block_refs, one row of each edge at its greatest stamp, and applies
// a reader's source_seq window before it probes the store.
const referenceWindowsVersion = 20261206174111

// referenceWindowsColumns is every column of graph_edges, and referenceWindowsUnstamped every one
// but source_seq: the columns on which the view must agree with the one before it, for every edge
// and for an edge two block_refs rows carry, whose stamp the view before it took from either row.
const (
	referenceWindowsColumns   = `from_kind, from_id, kind, to_kind, to_id, created_at, source_seq`
	referenceWindowsUnstamped = `from_kind, from_id, kind, to_kind, to_id, created_at`
)

// referenceWindow is a reader's window on source_seq as refs.Edges applies it to graph_edges: an
// edge whose stamp is above since and at or below through.
type referenceWindow struct{ since, through int64 }

// where is read narrowed to the window, its two bounds the statement's $1 and $2.
func (w referenceWindow) where(read string) string {
	return read + ` and source_seq > $1 and source_seq <= $2`
}

// openReferenceWindowsStore is a database of the test's own migrated through the migration before
// referenceWindowsVersion, with seed written, and then migrated through referenceWindowsVersion.
// The view the database held before that migration stays beside graph_edges as
// graph_edges_preceding, created from the definition the catalogue holds, so each reading can hold
// the new view to it over the same rows. The migration must leave every stored tuple and every
// block_refs row as it found them.
func openReferenceWindowsStore(t *testing.T, seed string) *Store {
	t.Helper()
	ctx := t.Context()
	database := openMigratedTestStore(t, referenceWindowsVersion-1)
	if _, err := database.Pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var preceding string
	if err := database.Pool.QueryRow(ctx, `select pg_get_viewdef('graph_edges'::regclass)`).Scan(&preceding); err != nil {
		t.Fatalf("read the view before the migration: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `create view graph_edges_preceding as `+strings.TrimSuffix(strings.TrimSpace(preceding), ";")); err != nil {
		t.Fatalf("keep the view before the migration beside it: %v", err)
	}
	before := referenceWindowsStoredRows(t, database)
	if err := database.migrate(ctx, migrationsThrough(t, referenceWindowsVersion)); err != nil {
		t.Fatal(err)
	}
	if after := referenceWindowsStoredRows(t, database); after != before {
		t.Fatalf("the migration changed a stored tuple or block_refs row:\nbefore %s\nafter  %s", before, after)
	}
	return database
}

// referenceWindowsStoredRows is a digest of every graph_tuples row, its seq, cause and stamp
// among its columns, and of every block_refs row.
func referenceWindowsStoredRows(t *testing.T, database *Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) || ' tuples ' || md5(coalesce(string_agg(t::text, ',' order by t.seq), '')) from graph_tuples t)
		       || ', ' ||
		       (select count(*) || ' links ' || md5(coalesce(string_agg(r::text, ',' order by r::text), '')) from block_refs r)
	`).Scan(&digest); err != nil {
		t.Fatalf("read the stored tuples and links: %v", err)
	}
	return digest
}

// referenceWindowsDifference is every row that graph_edges and graph_edges_preceding answer a
// different number of times under where, compared over columns with except all both ways, each
// named by the view that answers it once more. None where the two views agree.
func referenceWindowsDifference(t *testing.T, database *Store, columns, where string, args ...any) []string {
	t.Helper()
	read := func(view string) string { return `select ` + columns + ` from ` + view + ` where ` + where }
	rows, err := database.Pool.Query(t.Context(), `
		select 'graph_edges answers once more ' || to_jsonb(only_new)::text
		from (`+read("graph_edges")+` except all `+read("graph_edges_preceding")+`) only_new
		union all
		select 'graph_edges_preceding answers once more ' || to_jsonb(only_preceding)::text
		from (`+read("graph_edges_preceding")+` except all `+read("graph_edges")+`) only_preceding
	`, args...)
	if err != nil {
		t.Fatalf("compare the two views under %s: %v", where, err)
	}
	differences, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("compare the two views under %s: %v", where, err)
	}
	return differences
}

// requireReferenceWindowsRows fails unless graph_edges answers exactly want under where: one line
// a row, its seven columns with created_at in UTC to the minute and a missing stamp as null.
func requireReferenceWindowsRows(t *testing.T, database *Store, stage, where string, args []any, want ...string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' ', from_kind, from_id, kind, to_kind, to_id,
		                 to_char(created_at at time zone 'UTC', 'MM-DD HH24:MI'), coalesce(source_seq::text, 'null'))
		from graph_edges where `+where, args...)
	if err != nil {
		t.Fatalf("%s: read graph_edges under %s: %v", stage, where, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: read graph_edges under %s: %v", stage, where, err)
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: graph_edges under %s %v answers\n  %s\nwant\n  %s", stage, where, args,
			strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// referenceWindowsAsk is the ask whose shaped pointer the fixture holds, referenceWindowsLens the
// lens and referenceWindowsConstraint the constraint whose relations the store's own class states.
const (
	referenceWindowsAsk        = "00000000-0000-4000-8000-0000000000f1"
	referenceWindowsLens       = "00000000-0000-4000-8000-0000000000e1"
	referenceWindowsConstraint = "00000000-0000-4000-8000-0000000000c1"
)

// referenceWindowsSeed is one document's blocks, each a node of the store with the block_refs row
// of each link it holds naming that node, and the tuples the store holds of them:
//
//   - b1 mentions WIN-2. Its block_refs row is stamped 9 and its tuple 4, as a settlement leaves a
//     link an older build indexed first: the edge's stamp is the row's and its time the tuple's. It
//     is part of the spec through its in_document tuple, which answers a part_of with no stamp, and
//     it states a text attribute, a tuple and a row whose far end is a value, which is no edge.
//   - b2 mentions WIN-2 at 4, its row's stamp equal to its tuple's.
//   - b3 mentions WIN-2 at 6; the test later retracts and then states that mention again.
//   - b4 mentions WIN-2 at 7, from a node whose state is gone, which answers no edge.
//   - b5, a win_task, points at r1 of WIN-3's plan with serves, at 6. Its attribute node allows only
//     a win_requirement, which r1 is until the test retypes it.
//   - b6 links WIN-2 and WIN-4 under delivered_to, a name a typed block's block[] attribute may
//     take, both rows stamped 8. The link to WIN-4 was stated and then retracted by a tuple whose
//     time is earlier: the newest tuple is the retraction by seq, so it is no edge.
//   - b7 mentions WIN-2 from a block_refs row that names no node, as a build of the release before
//     the store writes one after a rollback while the tuple stands: its old arm answers it, dated
//     by the row and stamped 5.
//   - The ask's shaped pointer at r1 is carried by a block_refs row of the ask's node stamped 30 and
//     answers its tuple's legacy stamp, 12.
//   - b8, a requirement, is constrained_by a constraint, a relation of the tuple arm's class
//     `store` that no block_refs row projects, so only the tuple arm answers it. A lens stands on
//     WIN-1 by its part_of and holds a has_kind of the pre-mortem kind, both of that class too, and
//     a finding of the lens stands on it by its part_of, which the arm after the tuple arm answers
//     as lens_block. None of them carries a stamp.
const referenceWindowsSeed = `
	insert into projects (key, name, default_assignee) values ('WIN', 'Reference windows', 'alice');
	insert into issues (key, project_key, number, title, rank, created_by) values
		('WIN-1', 'WIN', 1, 'Source', 'A', '{}'), ('WIN-2', 'WIN', 2, 'Target', 'B', '{}'),
		('WIN-3', 'WIN', 3, 'Plan', 'C', '{}'), ('WIN-4', 'WIN', 4, 'Undelivered', 'D', '{}');
	insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		('00000000-0000-4000-8000-0000000000a1', 'WIN-1', 'WIN', 'spec', 'spec.md', 'doc', true, '{}'),
		('00000000-0000-4000-8000-0000000000a3', 'WIN-3', 'WIN', 'plan', 'plan.md', 'doc', true, '{}');
	insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values
		('block', 'WIN-1/spec#b1', 'block', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b2', 'block', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b3', 'block', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b4', 'block', 'public', 'gone', now(), '{}', 1),
		('block', 'WIN-1/spec#b5', 'block', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b6', 'block', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b7', 'block', 'public', 'live', now(), '{}', 1),
		('ask', '` + referenceWindowsAsk + `', 'ask', 'public', 'live', now(), '{}', 1),
		('block', 'WIN-1/spec#b8', 'block', 'project', 'live', now(), '{}', 1),
		('constraint', '` + referenceWindowsConstraint + `', 'constraint', 'project', 'live', now(), '{}', 0),
		('lens', '` + referenceWindowsLens + `', 'lens', 'project', 'live', now(), '{}', 0),
		('block', 'lens/` + referenceWindowsLens + `#f1', 'block', 'project', 'live', now(), '{}', 0);
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
		('attribute', 'win_task/serves', 'attribute', 'project', 'live', '{"name": "serves", "targets": ["win_requirement"]}', now(), '{}', 0);
	insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at) values
		('00000000-0000-4000-8000-0000000000a1', 'b1', 'WIN-1/spec#b1', 'block', 'WIN-1/spec#b1', 'paragraph', 'x', 'b1', 1, now()),
		('00000000-0000-4000-8000-0000000000a1', 'b2', 'WIN-1/spec#b2', 'block', 'WIN-1/spec#b2', 'paragraph', 'x', 'b2', 1, now()),
		('00000000-0000-4000-8000-0000000000a1', 'b3', 'WIN-1/spec#b3', 'block', 'WIN-1/spec#b3', 'paragraph', 'x', 'b3', 1, now()),
		('00000000-0000-4000-8000-0000000000a1', 'b5', 'WIN-1/spec#b5', 'block', 'WIN-1/spec#b5', 'win_task', 'x', 'b5', 1, now()),
		('00000000-0000-4000-8000-0000000000a1', 'b6', 'WIN-1/spec#b6', 'block', 'WIN-1/spec#b6', 'win_task', 'x', 'b6', 1, now()),
		('00000000-0000-4000-8000-0000000000a1', 'b7', 'WIN-1/spec#b7', 'block', 'WIN-1/spec#b7', 'paragraph', 'x', 'b7', 1, now());
	insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values
		('00000000-0000-4000-8000-0000000000a3', 'r1', 'WIN-3/plan#r1', 'win_requirement', 'x', 'r1', 1, now());
	insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, source_seq, created_at) values
		('00000000-0000-4000-8000-0000000000a1', 'b1', 'WIN-1/spec#b1', 'block', 'WIN-1/spec#b1', 'issue', 'WIN-2', 'mentions', 1, 9, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b1', 'WIN-1/spec#b1', 'block', 'WIN-1/spec#b1', 'value', 'Hello', 'text', 1, 9, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b2', 'WIN-1/spec#b2', 'block', 'WIN-1/spec#b2', 'issue', 'WIN-2', 'mentions', 1, 4, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b3', 'WIN-1/spec#b3', 'block', 'WIN-1/spec#b3', 'issue', 'WIN-2', 'mentions', 1, 6, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b4', 'WIN-1/spec#b4', 'block', 'WIN-1/spec#b4', 'issue', 'WIN-2', 'mentions', 1, 7, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b5', 'WIN-1/spec#b5', 'block', 'WIN-1/spec#b5', 'block', 'WIN-3/plan#r1', 'serves', 1, 6, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b6', 'WIN-1/spec#b6', 'block', 'WIN-1/spec#b6', 'issue', 'WIN-2', 'delivered_to', 1, 8, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'b6', 'WIN-1/spec#b6', 'block', 'WIN-1/spec#b6', 'issue', 'WIN-4', 'delivered_to', 1, 8, '2026-11-30 09:00:00+00'),
		('00000000-0000-4000-8000-0000000000a1', 'k1', 'WIN-1/spec#k1', 'ask', '` + referenceWindowsAsk + `', 'block', 'WIN-3/plan#r1', 'shaped', 1, 30, '2026-11-30 09:00:00+00');
	insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, source_seq, created_at) values
		('00000000-0000-4000-8000-0000000000a1', 'b7', 'WIN-1/spec#b7', 'issue', 'WIN-2', 'mentions', 1, 5, '2026-11-30 09:07:00+00');
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted) values
		('block', 'WIN-1/spec#b1', 'in_document', 'artifact', 'WIN-1/spec', '2026-12-01 10:00:00+00', '{}', 4, null, true),
		('block', 'WIN-1/spec#b1', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:01:00+00', '{}', 4, 4, true),
		('block', 'WIN-1/spec#b1', 'text', 'value', 'Hello', '2026-12-01 10:08:00+00', '{}', 4, 4, true),
		('block', 'WIN-1/spec#b2', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:02:00+00', '{}', 4, 4, true),
		('block', 'WIN-1/spec#b3', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:03:00+00', '{}', 6, 6, true),
		('block', 'WIN-1/spec#b4', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:04:00+00', '{}', 7, 7, true),
		('block', 'WIN-1/spec#b5', 'serves', 'block', 'WIN-3/plan#r1', '2026-12-01 10:05:00+00', '{}', 2, 2, true),
		('block', 'WIN-1/spec#b6', 'delivered_to', 'issue', 'WIN-2', '2026-12-01 10:06:00+00', '{}', 3, 3, true),
		('block', 'WIN-1/spec#b6', 'delivered_to', 'issue', 'WIN-4', '2026-12-01 12:00:00+00', '{}', 3, 3, true),
		('block', 'WIN-1/spec#b6', 'delivered_to', 'issue', 'WIN-4', '2026-12-01 11:00:00+00', '{}', 5, 5, false),
		('block', 'WIN-1/spec#b7', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:07:00+00', '{}', 5, 5, true),
		('ask', '` + referenceWindowsAsk + `', 'shaped', 'block', 'WIN-3/plan#r1', '2026-12-01 10:09:00+00', '{}', 12, 12, true),
		('attribute', 'win_task/serves', 'attribute_of', 'supertag', 'win_task', '2026-12-01 09:00:00+00', '{}', 0, null, true),
		('block', 'WIN-1/spec#b8', 'constrained_by', 'constraint', '` + referenceWindowsConstraint + `', '2026-12-01 10:10:00+00', '{}', 1, null, true),
		('lens', '` + referenceWindowsLens + `', 'part_of', 'issue', 'WIN-1', '2026-12-01 10:11:00+00', '{}', 0, null, true),
		('lens', '` + referenceWindowsLens + `', 'has_kind', 'lens_kind', 'pre-mortem', '2026-12-01 10:11:00+00', '{}', 0, null, true),
		('block', 'lens/` + referenceWindowsLens + `#f1', 'part_of', 'lens', '` + referenceWindowsLens + `', '2026-12-01 10:12:00+00', '{}', 0, null, true);
`

// A document block's link answers its block_refs row's current stamp and its newest tuple's time,
// and stands only while that tuple asserts, its block is live and, for a pointer, its target's
// type is one the attribute allows; an ask's shaped pointer keeps its tuple's stamp and needs its
// block_refs row; a row that names no node answers from its old arm; the tuple arm's class
// `store` and the lens_block arm answer their relations with no projection row; and no value is
// an edge. At each step every row of the view, the whole view and keyed on each end the readers
// key it on, unwindowed and under windows of each shape a feed sends (one with no row while the
// horizon is above every stamp, strict partial ones, the full one, and since equal to through), is
// the view before the migration's, over all seven columns both ways.
func TestGraphEdgesKeepLatestProjectionStampAndTupleMembership(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openReferenceWindowsStore(t, referenceWindowsSeed)
	exec := func(what, statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	const (
		toTarget  = `to_kind = 'issue' and to_id = 'WIN-2'`
		toRetract = `to_kind = 'issue' and to_id = 'WIN-4'`
		toPointed = `to_kind = 'block' and to_id = 'WIN-3/plan#r1'`
		fromB1    = `from_kind = 'block' and from_id = 'WIN-1/spec#b1'`
		fromB6    = `from_kind = 'block' and from_id = 'WIN-1/spec#b6'`
		fromAsk   = `from_kind = 'ask' and from_id = '` + referenceWindowsAsk + `'`
		fromB8    = `from_kind = 'block' and from_id = 'WIN-1/spec#b8'`
		fromLens  = `from_kind = 'lens' and from_id = '` + referenceWindowsLens + `'`
		toLens    = `to_kind = 'lens' and to_id = '` + referenceWindowsLens + `'`
	)
	reads := []string{`true`, toTarget, toRetract, toPointed, fromB1, fromB6, fromAsk, fromB8, fromLens, toLens}
	windows := []referenceWindow{{0, 100}, {3, 4}, {4, 6}, {5, 6}, {8, 9}, {9, 11}, {11, 12}, {9, 9}, {12, 12}}
	agree := func(stage string) {
		t.Helper()
		for _, read := range reads {
			for _, difference := range referenceWindowsDifference(t, database, referenceWindowsColumns, read) {
				t.Errorf("%s, %s: %s", stage, read, difference)
			}
			for _, window := range windows {
				for _, difference := range referenceWindowsDifference(t, database, referenceWindowsColumns, window.where(read), window.since, window.through) {
					t.Errorf("%s, %s in (%d, %d]: %s", stage, read, window.since, window.through, difference)
				}
			}
		}
	}
	rows := func(stage, read string, window *referenceWindow, want ...string) {
		t.Helper()
		if window == nil {
			requireReferenceWindowsRows(t, database, stage, read, nil, want...)
			return
		}
		requireReferenceWindowsRows(t, database, stage, window.where(read), []any{window.since, window.through}, want...)
	}
	const (
		b1     = "block WIN-1/spec#b1 mentions issue WIN-2 12-01 10:01 9"
		b1Part = "block WIN-1/spec#b1 part_of artifact WIN-1/spec 12-01 10:00 null"
		b2     = "block WIN-1/spec#b2 mentions issue WIN-2 12-01 10:02 4"
		b3     = "block WIN-1/spec#b3 mentions issue WIN-2 12-01 10:03 6"
		b5     = "block WIN-1/spec#b5 serves block WIN-3/plan#r1 12-01 10:05 6"
		b6     = "block WIN-1/spec#b6 delivered_to issue WIN-2 12-01 10:06 8"
		b7     = "block WIN-1/spec#b7 mentions issue WIN-2 11-30 09:07 5"
		shaped = "ask " + referenceWindowsAsk + " shaped block WIN-3/plan#r1 12-01 10:09 12"
		b8     = "block WIN-1/spec#b8 constrained_by constraint " + referenceWindowsConstraint + " 12-01 10:10 null"
		lensOn = "lens " + referenceWindowsLens + " part_of issue WIN-1 12-01 10:11 null"
		lensIs = "lens " + referenceWindowsLens + " has_kind lens_kind pre-mortem 12-01 10:11 null"
		found  = "lens_block lens/" + referenceWindowsLens + "#f1 part_of lens " + referenceWindowsLens + " 12-01 10:12 null"
	)

	stage := "after the migration"
	agree(stage)
	rows(stage, toTarget, nil, b1, b2, b3, b6, b7)
	rows(stage, toTarget, &referenceWindow{0, 100}, b1, b2, b3, b6, b7)
	// b1's tuple is stamped 4 and its row 9: a window on the tuple's stamp would list it here.
	rows(stage, toTarget, &referenceWindow{3, 4}, b2)
	rows(stage, toTarget, &referenceWindow{4, 6}, b3, b7)
	rows(stage, toTarget, &referenceWindow{8, 9}, b1)
	// The horizon is above every stamp of WIN-2's links, and the window holds none of them.
	rows(stage, toTarget, &referenceWindow{9, 11})
	rows(stage, toTarget, &referenceWindow{9, 9})
	rows(stage, toRetract, nil)
	rows(stage, toPointed, nil, b5, shaped)
	rows(stage, toPointed, &referenceWindow{5, 6}, b5)
	rows(stage, toPointed, &referenceWindow{11, 12}, shaped)
	rows(stage, fromB1, nil, b1, b1Part)
	rows(stage, fromB6, nil, b6)
	rows(stage, fromAsk, nil, shaped)
	rows(stage, `to_kind = 'value'`, nil)
	// The class `store` and the finding's relations: no block_refs row projects them, so they are
	// answered with no stamp, and a window on source_seq lists none of them.
	rows(stage, fromB8, nil, b8)
	rows(stage, fromLens, nil, lensOn, lensIs)
	rows(stage, toLens, nil, found)
	rows(stage, fromB8, &referenceWindow{0, 100})

	var cause, legacy, stamp int64
	if err := database.Pool.QueryRow(ctx, `
		select t.source_event, t.legacy_source_seq, r.source_seq
		from graph_tuples t join block_refs r on r.node_kind = 'block' and r.node_address = t.from_id
		  and r.kind = t.kind and r.to_kind = t.to_kind and r.to_id = t.to_id
		where t.from_kind = 'block' and t.from_id = 'WIN-1/spec#b1' and t.kind = 'mentions'
	`).Scan(&cause, &legacy, &stamp); err != nil || cause != 4 || legacy != 4 || stamp != 9 {
		t.Fatalf("b1's tuple caused by %d and stamped %d, its row stamped %d (%v); want the tuple's 4 and 4 kept beside the row's 9",
			cause, legacy, stamp, err)
	}

	stage = "after b3's mention is retracted"
	exec(stage, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('block', 'WIN-1/spec#b3', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:13:00+00', '{}', 20, 6, false)`)
	agree(stage)
	rows(stage, toTarget, nil, b1, b2, b6, b7)
	rows(stage, toTarget, &referenceWindow{4, 6}, b7)

	stage = "after b3's mention is stated again"
	exec(stage, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('block', 'WIN-1/spec#b3', 'mentions', 'issue', 'WIN-2', '2026-12-01 10:23:00+00', '{}', 21, 6, true)`)
	agree(stage)
	b3Again := "block WIN-1/spec#b3 mentions issue WIN-2 12-01 10:23 6"
	rows(stage, toTarget, nil, b1, b2, b3Again, b6, b7)
	rows(stage, toTarget, &referenceWindow{4, 6}, b3Again, b7)

	stage = "after r1 is retyped out of serves' targets"
	exec(stage, `update document_blocks set type = 'paragraph' where node_id = 'WIN-3/plan#r1'`)
	agree(stage)
	rows(stage, toPointed, nil, shaped)
	rows(stage, toPointed, &referenceWindow{5, 6})

	stage = "after r1 is retyped back"
	exec(stage, `update document_blocks set type = 'win_requirement' where node_id = 'WIN-3/plan#r1'`)
	agree(stage)
	rows(stage, toPointed, nil, b5, shaped)

	stage = "after b2's node is gone"
	exec(stage, `update graph_nodes set state = 'gone' where kind = 'block' and id = 'WIN-1/spec#b2'`)
	agree(stage)
	rows(stage, toTarget, nil, b1, b3Again, b6, b7)
	rows(stage, toTarget, &referenceWindow{3, 4})

	stage = "after the shaped pointer's block_refs row is deleted"
	exec(stage, `delete from block_refs where node_kind = 'ask' and node_address = '`+referenceWindowsAsk+`'`)
	agree(stage)
	rows(stage, toPointed, nil, b5)
	rows(stage, fromAsk, nil)
}

// Two documents that hold one node address carry one edge of that block in two block_refs rows.
// The edge is answered once, at the greatest of the two stamps, a null stamp never hiding the
// other, and with no stamp where neither row has one. The window is applied to that one row: with
// stamps 5 and 7, a window of (4, 6] lists nothing and (6, 7] lists the edge at 7. Every other
// column is what the view before the migration answered, whose stamp for such an edge was either
// row's.
func TestGraphEdgesReferenceStampCollisionsUseGreatestNonNullStamp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openReferenceWindowsStore(t, referenceWindowsCollisionSeed)
	const (
		toTarget = `to_kind = 'issue' and to_id = 'COL-9'`
		fromD4   = `from_kind = 'block' and from_id = 'COL-1/spec#d4'`
	)
	rows := func(read string, window *referenceWindow, want ...string) {
		t.Helper()
		if window == nil {
			requireReferenceWindowsRows(t, database, "two rows of one edge", read, nil, want...)
			return
		}
		requireReferenceWindowsRows(t, database, "two rows of one edge", window.where(read), []any{window.since, window.through}, want...)
	}
	const (
		d1 = "block COL-1/spec#d1 mentions issue COL-9 12-02 10:01 9"
		d2 = "block COL-1/spec#d2 mentions issue COL-9 12-02 10:02 8"
		d3 = "block COL-1/spec#d3 mentions issue COL-9 12-02 10:03 null"
		d4 = "block COL-1/spec#d4 mentions issue COL-9 12-02 10:04 7"
		d5 = "block COL-1/spec#d5 mentions issue COL-9 12-02 10:05 6"
		d6 = "block COL-1/spec#d6 mentions issue COL-9 12-02 10:06 3"
	)
	rows(toTarget, nil, d1, d2, d3, d4, d5, d6)
	rows(toTarget, &referenceWindow{0, 100}, d1, d2, d4, d5, d6)
	rows(toTarget, &referenceWindow{4, 6}, d5)
	rows(toTarget, &referenceWindow{6, 7}, d4)
	rows(toTarget, &referenceWindow{7, 8}, d2)
	rows(toTarget, &referenceWindow{8, 9}, d1)
	rows(toTarget, &referenceWindow{2, 3}, d6)
	rows(toTarget, &referenceWindow{9, 20})
	rows(fromD4, &referenceWindow{4, 6})
	rows(fromD4, &referenceWindow{6, 7}, d4)

	for _, read := range []string{`true`, toTarget, fromD4} {
		for _, difference := range referenceWindowsDifference(t, database, referenceWindowsUnstamped, read) {
			t.Errorf("%s: %s", read, difference)
		}
	}
	var broken []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(e.from_id || ' answers ' || coalesce(e.source_seq::text, 'null')
		                          || ' where its rows give ' || coalesce(rule.source_seq::text, 'null')), '{}')
		from graph_edges e
		cross join lateral (
			select max(r.source_seq) as source_seq from block_refs r
			where r.node_kind = 'block' and r.node_address = e.from_id and r.kind = e.kind
			  and r.to_kind = e.to_kind and r.to_id = e.to_id
		) rule
		where e.from_kind = 'block' and e.kind = 'mentions' and e.source_seq is distinct from rule.source_seq
	`).Scan(&broken); err != nil {
		t.Fatalf("read each block link's stamp beside its rows': %v", err)
	}
	for _, edge := range broken {
		t.Errorf("a block link's stamp is not the greatest of its rows': %s", edge)
	}
}

// referenceWindowsCollisionSeed is COL-1's spec and a copy of it that holds the same node
// addresses, each block's mention of COL-9 carried by one row of each document, the spec's
// artifact_id the lower: d1 at 5 and 9; d2 at no stamp and 8; d3 at no stamp in either; d4 at 7
// and 5, the greater on the lower artifact_id; d5 at 6 in both; d6 at 3 and no stamp. Each
// mention's tuple is stamped 2, below every row.
const referenceWindowsCollisionSeed = `
	insert into projects (key, name, default_assignee) values ('COL', 'Reference collisions', 'alice');
	insert into issues (key, project_key, number, title, rank, created_by) values
		('COL-1', 'COL', 1, 'Source', 'A', '{}'), ('COL-9', 'COL', 9, 'Target', 'B', '{}');
	insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		('00000000-0000-4000-8000-0000000000c1', 'COL-1', 'COL', 'spec', 'spec.md', 'doc', true, '{}'),
		('00000000-0000-4000-8000-0000000000c2', 'COL-1', 'COL', 'copy', 'copy.md', 'doc', false, '{}');
	insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
	select 'block', 'COL-1/spec#' || block, 'block', 'public', 'live', now(), '{}', 1
	from unnest(array['d1', 'd2', 'd3', 'd4', 'd5', 'd6']) block;
	insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at)
	select '00000000-0000-4000-8000-0000000000c1', block, 'COL-1/spec#' || block, 'block', 'COL-1/spec#' || block, 'paragraph', 'x', block, 1, now()
	from unnest(array['d1', 'd2', 'd3', 'd4', 'd5', 'd6']) block;
	insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, source_seq, created_at)
	select link.artifact::uuid, link.block, 'COL-1/spec#' || link.block, 'block', 'COL-1/spec#' || link.block,
	       'issue', 'COL-9', 'mentions', 1, link.stamp, '2026-11-30 09:00:00+00'
	from (values
		('00000000-0000-4000-8000-0000000000c1', 'd1', 5), ('00000000-0000-4000-8000-0000000000c2', 'd1', 9),
		('00000000-0000-4000-8000-0000000000c1', 'd2', null), ('00000000-0000-4000-8000-0000000000c2', 'd2', 8),
		('00000000-0000-4000-8000-0000000000c1', 'd3', null), ('00000000-0000-4000-8000-0000000000c2', 'd3', null),
		('00000000-0000-4000-8000-0000000000c1', 'd4', 7), ('00000000-0000-4000-8000-0000000000c2', 'd4', 5),
		('00000000-0000-4000-8000-0000000000c1', 'd5', 6), ('00000000-0000-4000-8000-0000000000c2', 'd5', 6),
		('00000000-0000-4000-8000-0000000000c1', 'd6', 3), ('00000000-0000-4000-8000-0000000000c2', 'd6', null)
	) link (artifact, block, stamp);
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select 'block', 'COL-1/spec#' || block, 'mentions', 'issue', 'COL-9',
	       '2026-12-02 10:00:00+00'::timestamptz + make_interval(mins => ordinal::int), '{}', 2, 2, true
	from unnest(array['d1', 'd2', 'd3', 'd4', 'd5', 'd6']) with ordinality as block (block, ordinal);
`
