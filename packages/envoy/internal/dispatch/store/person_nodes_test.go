package store

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	personNodesTableVersion     = 20261231213000
	personNodesDocumentsVersion = 20261231213003
)

const personNodesListed = `
	with newest as (
		select distinct on (from_kind, from_id, kind, to_kind, to_id) from_kind, from_id, kind, to_kind, to_id, asserted
		from graph_tuples where to_kind <> 'value'
		order by from_kind, from_id, kind, to_kind, to_id, seq desc
	), ties as (
		select to_id as login, from_kind as kind, from_id as id, true as wrote from newest
		where kind = 'authored_by' and to_kind = 'person' and asserted
		union all
		select owner.to_id, reached.from_kind, reached.from_id, false
		from newest reached
		join newest owner on owner.from_kind = 'session' and owner.from_id = reached.to_id and owner.kind = 'alias_of' and owner.to_kind = 'person' and owner.asserted
		where reached.kind = 'delivered_to' and reached.to_kind = 'session' and reached.asserted
	)
	select ties.kind, ties.id, ties.login, bool_or(ties.wrote) as wrote, bool_or(not ties.wrote) as received, place.project_key, place.at,
	       ties.kind in ('comment', 'interaction', 'lens', 'risk', 'constraint') or ties.kind = 'block' and ties.id like 'lens/%' as listed
	from ties
	left join (
		select c.id::text as id, coalesce(i.project_key, a.project_key) as project_key, c.created_at as at
		from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
		where coalesce(i.project_key, a.project_key) is not null
	) place on ties.kind = 'comment' and place.id = ties.id
	group by ties.kind, ties.id, ties.login, place.project_key, place.at`

func requirePersonNodesKept(t *testing.T, s *Store, what string, want int) {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `
		with listed as (`+personNodesListed+`),
		kept as (select kind, id, login, wrote, received, project_key, at, listed from person_nodes),
		counted as (select login, project_key, date_trunc('hour', at, 'UTC') as hour from kept where project_key is not null)
		select 'not kept: ' || l::text from (select * from listed except select * from kept) l
		union all
		select 'not listed: ' || k::text from (select * from kept except select * from listed) k
		union all
		select 'hour: ' || x::text from (
			select login, project_key, hour, sum(entries) from (
				select login, project_key, hour, 1 as entries from counted union all select login, project_key, hour, -entries from person_node_hours) h
			group by 1, 2, 3 having sum(entries) <> 0) x
		union all
		select 'a note is left: ' || n::text from person_node_notes n
		union all
		select 'listed ' || count(*) from listed`)
	if err != nil {
		t.Fatalf("%s: compare person_nodes with the graph: %v", what, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: compare person_nodes with the graph: %v", what, err)
	}
	if want := fmt.Sprintf("listed %d", want); !slices.Equal(differ, []string{want}) {
		t.Fatalf("%s: person_nodes differs from the graph: %s; want only %q", what, strings.Join(differ, "\n"), want)
	}
}

const (
	nodeOnIssue    = "7292c000-0000-4000-8000-000000000001"
	nodeOnDocument = "7292c000-0000-4000-8000-000000000002"
	nodeOfSession  = "7292c000-0000-4000-8000-000000000003"
	nodeLater      = "7292c000-0000-4000-8000-000000000004"
	nodesDocument  = "7292c000-0000-4000-8000-0000000000d1"
	sessionsFile   = "7292c000-0000-4000-8000-0000000000d2"
)

func seedPersonNodeOwners(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	seedVersionCountIssue(t, ctx, s, "PNODE", "PNODE-1", 1)
	seedVersionCountIssue(t, ctx, s, "PELSE", "PELSE-1", 1)
	execFixture(t, ctx, s, "seed the documents", `
		insert into artifacts (id, project_key, session_id, slug, name, kind, created_by) values
		('`+nodesDocument+`', 'PNODE', null, 'runbook', 'Runbook', 'doc', '{"kind":"user","id":"alice"}'),
		('`+sessionsFile+`', null, 'ses_files', 'notes-md', 'notes.md', 'doc', '{"kind":"session","id":"ses_files"}')`)
	execFixture(t, ctx, s, "seed the comments", `
		insert into comments (id, issue_key, artifact_id, author, body, created_at) values
		('`+nodeOnIssue+`', 'PNODE-1', null, '{"kind":"user","id":"alice"}', 'On an issue', '2026-12-01T10:59:59Z'),
		('`+nodeOnDocument+`', null, '`+nodesDocument+`', '{"kind":"user","id":"alice"}', 'On a document', '2026-12-01T11:00:00Z'),
		('`+nodeOfSession+`', null, '`+sessionsFile+`', '{"kind":"user","id":"alice"}', 'On a session''s file', '2026-12-01T11:00:01Z')`)
}

const insertTie = `
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
	values ($1, $2, $3, case $3 when 'delivered_to' then 'session' else 'person' end, $4, now(), '{"kind":"system","id":"test"}', 0, $5)`

func TestPersonNodesHoldWhatEachWriteLeavesListed(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	tie := func(kind, id, relation, to string, asserted bool) []any {
		return []any{kind, id, relation, to, asserted}
	}
	for _, write := range []struct {
		what, sql string
		args      []any
		listed    int
	}{
		{"a comment that a person wrote", insertTie, tie("comment", nodeOnIssue, "authored_by", "alice", true), 1},
		{"the same tie again", insertTie, tie("comment", nodeOnIssue, "authored_by", "alice", true), 1},
		{"a comment that a session wrote", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('comment', '` + nodeOnDocument + `', 'authored_by', 'session', 'ses_a', now(), '{}', 0, true)`, nil, 1},
		{"a delivery to a session of nobody", insertTie, tie("comment", nodeOnIssue, "delivered_to", "ses_a", true), 1},
		{"the session's first tie, to another person", insertTie, tie("session", "ses_a", "alias_of", "bob", true), 2},
		{"that tie again", insertTie, tie("session", "ses_a", "alias_of", "bob", true), 2},
		{"the session tied to a second person beside the first", insertTie, tie("session", "ses_a", "alias_of", "alice", true), 2},
		{"a delivery to a session of two persons", insertTie, tie("comment", nodeOnDocument, "delivered_to", "ses_a", true), 4},
		{"a comment on a session's file", insertTie, tie("comment", nodeOfSession, "delivered_to", "ses_a", true), 6},
		{"a second session of one of them", insertTie, tie("session", "ses_b", "alias_of", "bob", true), 6},
		{"a delivery that reached both sessions", insertTie, tie("comment", nodeOnDocument, "delivered_to", "ses_b", true), 6},
		{"one of the two taken back", insertTie, tie("comment", nodeOnDocument, "delivered_to", "ses_a", false), 5},
		{"and stated again", insertTie, tie("comment", nodeOnDocument, "delivered_to", "ses_a", true), 6},
		{"a tie of the session to a person ended", insertTie, tie("session", "ses_a", "alias_of", "bob", false), 4},
		{"the ended tie ended again", insertTie, tie("session", "ses_a", "alias_of", "bob", false), 4},
		{"and stated again", insertTie, tie("session", "ses_a", "alias_of", "bob", true), 6},
		{"a tie ended and stated again in one save", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'session', 'ses_a', 'alias_of', 'person', 'bob', now(), '{}', 0, asserted from unnest(array[false, true]) asserted`, nil, 6},
		{"what a person wrote taken back, though it reached them", insertTie, tie("comment", nodeOnIssue, "authored_by", "alice", false), 6},
		{"a lens, a risk, a constraint, an interaction and a finding", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select kind, id, 'authored_by', 'person', 'carol', now(), '{}', 0, true
			from (values ('lens', 'l1'), ('risk', 'r1'), ('constraint', 'c1'), ('interaction', 'i1'), ('block', 'lens/l1#f1')) node(kind, id)`, nil, 11},
		{"nodes of the kinds the list never shows", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select kind, id, 'authored_by', 'person', 'carol', now(), '{}', 0, true
			from (values ('ask', 'a1'), ('message', 'm1'), ('issue', 'PNODE-1'), ('artifact', 'x'), ('block', 'spec#b1')) node(kind, id)`, nil, 16},
		{"a risk that reached a session", insertTie, tie("risk", "r1", "delivered_to", "ses_b", true), 17},
		{"a tie of a comment that no row holds", insertTie, tie("comment", "no-uuid", "authored_by", "carol", true), 18},
		{"a tie of a comment written later", insertTie, tie("comment", nodeLater, "authored_by", "carol", true), 19},
		{"a session tied to a third person after many deliveries, with one of its own in the same save", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('comment', '` + nodeOnIssue + `', 'delivered_to', 'session', 'ses_b', now(), '{}', 0, true),
			       ('session', 'ses_b', 'alias_of', 'person', 'dora', now(), '{}', 0, true)`, nil, 22},

		{"a comment edited", `update comments set body = 'Edited', edited_at = now() where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment's time moved to another day", `update comments set created_at = created_at - interval '1 day' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment moved to another project's issue", `update comments set issue_key = 'PELSE-1' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment moved to a session's file", `update comments set issue_key = null, artifact_id = '` + sessionsFile + `' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"and back to an issue", `update comments set issue_key = 'PNODE-1', artifact_id = null where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a document moved to another project", `update artifacts set project_key = 'PELSE' where id = '` + nodesDocument + `'`, nil, 22},
		{"a comment's row deleted", `delete from comments where id = '` + nodeOnDocument + `'`, nil, 22},
	} {
		execFixture(t, t.Context(), s, write.what, write.sql, write.args...)
		requirePersonNodesKept(t, s, write.what, write.listed)
	}

	var differ int
	if err := s.Pool.QueryRow(t.Context(), `
		select count(*) from person_nodes where kind = 'comment' and id in ('`+nodeOfSession+`', '`+nodeOnDocument+`', '`+nodeLater+`', 'no-uuid') and project_key is not null`).Scan(&differ); err != nil || differ != 0 {
		t.Errorf("%d comments of no project are counted (error %v), want none", differ, err)
	}
}

func TestThePersonNodesFunctionsRunAsTheirOwnerForTheirTriggersAlone(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	rows, err := s.Pool.Query(context.Background(), `
		select p.proname || ' definer=' || p.prosecdef || ' ' || coalesce(p.proconfig[1], '') || ' public=' ||
		       exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname like 'person\_nodes\_%'
		order by 1`)
	if err != nil {
		t.Fatalf("read the functions of person_nodes: %v", err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the functions of person_nodes: %v", err)
	}
	const owners = " definer=true search_path=pg_catalog, public, pg_temp public=false"
	if want := []string{
		"person_nodes_bring" + owners, "person_nodes_lists definer=false  public=true", "person_nodes_lock" + owners, "person_nodes_note_comment" + owners,
		"person_nodes_note_document" + owners, "person_nodes_note_tie" + owners, "person_nodes_settle" + owners,
	}; !slices.Equal(functions, want) {
		t.Errorf("the functions of person_nodes are\n%s\nwant\n%s", strings.Join(functions, "\n"), strings.Join(want, "\n"))
	}
}

func beginTies(t *testing.T, s *Store, what string, ties ...[]any) (pgx.Tx, int32) {
	t.Helper()
	tx, pid := beginTitlesWrite(t, s, what)
	for _, tie := range ties {
		if _, err := tx.Exec(t.Context(), insertTie, tie...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	return tx, pid
}

func commitBehind(t *testing.T, s *Store, what string, first pgx.Tx, second pgx.Tx, secondPID int32) {
	t.Helper()
	if _, err := first.Exec(t.Context(), `set constraints all immediate`); err != nil {
		t.Fatalf("%s: run the first save's work of the commit: %v", what, err)
	}
	committed := make(chan error, 1)
	go func() { committed <- second.Commit(context.Background()) }()
	testwait.Eventually(t, what+": the second save to wait for the first", func() bool { return waitsForALock(t, s, secondPID) })
	if err := first.Commit(t.Context()); err != nil {
		t.Fatalf("%s: commit the first save: %v", what, err)
	}
	if err := testwait.Receive(t, "the second save's commit", committed); err != nil {
		t.Fatalf("%s: commit the second save: %v", what, err)
	}
}

func TestTwoSavesThatMeetLeavePersonNodesAsTheGraph(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	delivery := func(session string) []any { return []any{"comment", nodeOnIssue, "delivered_to", session, true} }
	owner := func(session, login string, asserted bool) []any {
		return []any{"session", session, "alias_of", login, asserted}
	}

	first, _ := beginTies(t, s, "a delivery to a session of nobody", delivery("ses_one"))
	second, pid := beginTies(t, s, "that session's first tie", owner("ses_one", "alice", true))
	commitBehind(t, s, "a delivery, then the session's first tie", first, second, pid)
	requirePersonNodesKept(t, s, "a delivery, then the session's first tie", 1)

	first, _ = beginTies(t, s, "a session's first tie", owner("ses_two", "bob", true))
	second, pid = beginTies(t, s, "a delivery to that session", delivery("ses_two"))
	commitBehind(t, s, "a session's first tie, then a delivery", first, second, pid)
	requirePersonNodesKept(t, s, "a session's first tie, then a delivery", 2)

	first, _ = beginTies(t, s, "the tie ended", owner("ses_two", "bob", false))
	second, pid = beginTies(t, s, "the tie stated again meanwhile", owner("ses_two", "bob", true))
	commitBehind(t, s, "a tie ended beside a save that states it again", first, second, pid)
	requirePersonNodesKept(t, s, "a tie ended beside a save that states it again", 2)

	execFixture(t, t.Context(), s, "more comments", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('7292c000-0000-4000-8000-0000000001' || lpad(n::text, 2, '0'))::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'More', '2026-12-01T10:30:00Z' from generate_series(1, 4) n`)
	more := func(n int, session string) []any {
		return []any{"comment", fmt.Sprintf("7292c000-0000-4000-8000-0000000001%02d", n), "delivered_to", session, true}
	}
	first, _ = beginTies(t, s, "deliveries to alice, then bob", more(1, "ses_one"), more(2, "ses_two"))
	second, pid = beginTies(t, s, "deliveries to bob, then alice", more(3, "ses_two"), more(4, "ses_one"))
	commitBehind(t, s, "two persons in opposite order", first, second, pid)
	requirePersonNodesKept(t, s, "two persons in opposite order", 6)
}

func TestARepairBesideACommentsFirstTieIsBroughtRightByHand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, repair := range []struct{ what, sql string }{
		{"a comment moved to another project's issue", `update comments set issue_key = 'PELSE-1' where id = '` + nodeOnIssue + `'`},
		{"a comment's row deleted", `delete from comments where id = '` + nodeOnIssue + `'`},
		{"a comment's document moved to another project", `update artifacts set project_key = 'PELSE' where id = '` + nodesDocument + `'`},
	} {
		t.Run(repair.what, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			seedPersonNodeOwners(t, s)
			beside, _ := beginTitlesWrite(t, s, repair.what)
			if _, err := beside.Exec(ctx, repair.sql+`; set constraints all immediate`); err != nil {
				t.Fatalf("make the repair: %v", err)
			}
			execFixture(t, ctx, s, "the first tie of each comment", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'comment', id, 'authored_by', 'person', 'alice', now(), '{}', 0, true from unnest(array['`+nodeOnIssue+`', '`+nodeOnDocument+`']) id`)
			if err := beside.Commit(ctx); err != nil {
				t.Fatalf("commit the repair: %v", err)
			}
			var inProject, counted int
			const ofPNODE = `select (select count(*) from person_nodes where project_key = 'PNODE'), (select coalesce(sum(entries), 0) from person_node_hours where project_key = 'PNODE')`
			if err := s.Pool.QueryRow(ctx, ofPNODE).Scan(&inProject, &counted); err != nil {
				t.Fatalf("read the rows and the counts of the old project: %v", err)
			}
			if inProject != 2 || counted != 2 {
				t.Fatalf("the repair left %d rows and %d counted entries in the old project, want the 2 that the tie wrote, so this proves nothing of the call by hand", inProject, counted)
			}
			execFixture(t, ctx, s, "the call by hand", `
				select person_nodes_bring(array_agg(login), array_agg(kind), array_agg(id), array_agg(null::text))
				from person_nodes where kind = 'comment' and id = any('{`+nodeOnIssue+`,`+nodeOnDocument+`}')`)
			requirePersonNodesKept(t, s, "after the call by hand", 2)
		})
	}
}

// A comment can reach a hundred sessions, one save each, and each save of a session states the tie to
// its person again. A save that read every delivery of its comment, or of its session, would read as
// many rows as all the saves before it have written.
func TestASaveReadsNoTieThatItDoesNotChange(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	const others = 300
	execFixture(t, t.Context(), s, "deliveries of one comment to the sessions of others", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', $1, 'delivered_to', 'session', 'other-' || n, now(), '{}'::jsonb, 0, true from generate_series(1, $2::int) n
		union all
		select 'session', 'other-' || n, 'alias_of', 'person', 'other-' || n % 7, now(), '{}'::jsonb, 0, true from generate_series(1, $2::int) n
		union all
		select 'comment', 'gone-' || n, 'delivered_to', 'session', 'ses_a', now(), '{}'::jsonb, 0, true from generate_series(1, $2::int) n
		union all
		select 'session', 'ses_a', 'alias_of', 'person', 'alice', now(), '{}'::jsonb, 0, true`, nodeOnIssue, others)
	if err := testdb.ExecSetupMaintenance(t.Context(), s.Pool, `vacuum (analyze) graph_tuples`); err != nil {
		t.Fatalf("vacuum graph_tuples: %v", err)
	}
	visited := func(what, statement string, args ...any) (rows int) {
		t.Helper()
		tx, _ := beginTitlesWrite(t, s, what)
		for _, step := range []string{statement, `set constraints all immediate`} {
			if _, err := tx.Exec(t.Context(), step, args...); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			args = nil
		}
		if err := tx.QueryRow(t.Context(), `
			select sum(pg_stat_get_xact_tuples_returned(relation)) from (
				select 'graph_tuples'::regclass::oid as relation union all select indexrelid from pg_index where indrelid = 'graph_tuples'::regclass) read`).Scan(&rows); err != nil {
			t.Fatalf("%s: read how many ties it visited: %v", what, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := visited("a delivery to a session of alice", insertTie, "comment", nodeOnIssue, "delivered_to", "ses_a", true); rows > 20 {
		t.Errorf("a delivery visits %d ties at its commit, want the few that it and its session hold, not the %d that the comment has", rows, others)
	}
	if rows := visited("the tie of a session to its person stated again", insertTie, "session", "ses_a", "alias_of", "alice", true); rows > 20 {
		t.Errorf("a repeated tie of a session visits %d ties at its commit, want the session's newest few, not its %d deliveries", rows, others)
	}
	if rows := visited("the first tie of the session to another person", insertTie, "session", "ses_a", "alias_of", "bob", true); rows < others {
		t.Errorf("the first tie of a session visits %d ties, want its %d deliveries, so the count would not notice a repeated tie that reads them", rows, others)
	}
	if rows := visited("the same entry with no session named", `select person_nodes_bring(array['alice'], array['comment'], array[$1::text], array[null::text])`, nodeOnIssue); rows < others {
		t.Errorf("without a session named the function visits %d ties, want the comment's %d, so the count would not notice a save that reads them", rows, others)
	}
}

func TestASaveUnderAFixedSnapshotThatTiesANodeIsRefused(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	err := pgx.BeginTxFunc(t.Context(), s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), insertTie, "comment", nodeOnIssue, "authored_by", "alice", true)
		return err
	})
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) || !strings.Contains(err.Error(), "READ COMMITTED") {
		t.Errorf("a tie written under REPEATABLE READ answers %v, want a refusal that names READ COMMITTED", err)
	}
	requirePersonNodesKept(t, s, "after the refused save", 0)
}

func TestACommitWaitsForAPersonAfterItsEveryOtherLock(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	holder, _ := beginTitlesWrite(t, s, "a save that holds the person")
	if _, err := holder.Exec(t.Context(), `select person_nodes_lock('person-nodes-person', array['alice'])`); err != nil {
		t.Fatalf("hold the person: %v", err)
	}
	save, pid := beginTies(t, s, "a tie before an issue's parent changes", []any{"comment", nodeOnIssue, "authored_by", "alice", true})
	if _, err := save.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
		values ('PNODE-2', 'PNODE', 2, 'A child', '{"kind":"user","id":"alice"}', 'V', 'PNODE-1')`); err != nil {
		t.Fatalf("write a child issue after the tie: %v", err)
	}
	committed := make(chan error, 1)
	go func() { committed <- save.Commit(context.Background()) }()
	testwait.Eventually(t, "the save to wait for the person", func() bool { return waitsForALock(t, s, pid) })
	var held bool
	if err := s.Pool.QueryRow(t.Context(), `
		select exists (select from pg_locks where pid = $1 and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
			and classid::bigint = hashtext('dispatch-priority-members')::bigint & 4294967295 and objid = 0)`, pid).Scan(&held); err != nil {
		t.Fatalf("read what the waiting save holds: %v", err)
	}
	if !held {
		t.Error("the save waits for the person before its commit has taken the priority members' lock, so a save that holds the person and waits for that lock would deadlock with it")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("give the person back: %v", err)
	}
	if err := testwait.Receive(t, "the save's commit", committed); err != nil {
		t.Fatalf("commit the save: %v", err)
	}
	requirePersonNodesKept(t, s, "after the save", 1)
}

var (
	functionCall     = regexp.MustCompile(`\b(\w+)\s*\(`)
	functionInserts  = regexp.MustCompile(`\binsert\s+into\s+(?:public\.)?(\w+)`)
	functionUpdates  = regexp.MustCompile(`\bupdate\s+(?:only\s+)?(?:public\.)?(\w+)\s+(?:as\s+)?(?:\w+\s+)?set\b`)
	functionDeletes  = regexp.MustCompile(`\bdelete\s+from\s+(?:only\s+)?(?:public\.)?(\w+)`)
	triggerCondition = regexp.MustCompile(`(?s) WHEN \((.*)\) EXECUTE FUNCTION `)
	functionUpserts  = regexp.MustCompile(`\binsert\s+into\s+(?:public\.)?(\w+)[^;]*?\bdo\s+update\b`)
)

func eventTriggersThatPassOver(t *testing.T, s *Store, appends string) []string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a save that appends one event")
	if _, err := tx.Exec(t.Context(), appends); err != nil {
		t.Fatalf("append an event: %v", err)
	}
	idle := insertTriggersThatPassOver(t, tx, "events", `select * from events order by id desc limit 1`)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return idle
}

func followTriggersThatPassOver(t *testing.T, s *Store) []string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a save that stores a follow and its end")
	for _, follows := range []bool{true, false} {
		if _, err := tx.Exec(t.Context(), `set constraints comment_thread_follows_link deferred`); err != nil {
			t.Fatalf("let the link wait for its event: %v", err)
		}
		followAsBefore(t, t.Context(), tx, nodeOnIssue, "ses_follower", follows, "alice")
		if _, err := tx.Exec(t.Context(), `set constraints comment_thread_follows_link immediate`); err != nil {
			t.Fatalf("link the follow: %v", err)
		}
	}
	var idle []string
	for _, relation := range []string{"graph_nodes", "graph_tuples"} {
		idle = append(idle, insertTriggersThatPassOver(t, tx, relation, `select * from `+relation+` where xmin = pg_current_xact_id()::xid`)...)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return idle
}

// textEditionsTriggersThatPassOver answers the triggers that do nothing when text_editions_follow writes, which it
// does with dispatch.copy_mirrors on.
func textEditionsTriggersThatPassOver(t *testing.T, s *Store) []string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a save whose words text_editions takes over")
	for _, statement := range []string{
		`select set_config('dispatch.copy_mirrors', 'on', true)`,
		`insert into comments (id, issue_key, author, body) values ('00000000-0000-4000-8000-00000000ed17', 'PNODE-1', '{"kind":"user","id":"alice"}', 'Words')`,
		`insert into text_editions (comment_id, place, words_in, words, text_sha256) values ('00000000-0000-4000-8000-00000000ed17', 1, 'here', 'Words', 'x')`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	idle := insertTriggersThatPassOver(t, tx, "text_editions", `select * from text_editions where comment_id = '00000000-0000-4000-8000-00000000ed17'`)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return idle
}

func linkTriggersThatPassOver(t *testing.T, s *Store) map[string][]string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a copy of a link")
	if _, err := tx.Exec(t.Context(), `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		select 'comment', '`+nodeOnIssue+`', '', 'mentions', 'issue', 'PNODE-1', now() from set_config('dispatch.copy_mirrors', 'on', true)`); err != nil {
		t.Fatalf("write a link as a copy does: %v", err)
	}
	behindAFollow := triggersThatPassOver(t, tx, "text_links", onInsert|onUpdate|onDelete, `select * from text_links where from_id = '`+nodeOnIssue+`'`)
	const document = "d0c00000-0000-4000-8000-000000000001"
	if _, err := tx.Exec(t.Context(), `select set_config('dispatch.text_links_queued', $1, true)`, ",artifact "+document+","); err != nil {
		t.Fatalf("name the document whose links a fact changes: %v", err)
	}
	idle := map[string][]string{
		"graph_tuples.text_links_back_decided": triggersThatPassOver(t, tx, "block_refs", onInsert|onUpdate|onDelete, `select '`+document+`'::uuid as artifact_id`),
	}
	for _, table := range []string{"refs", "block_refs", "comment_block_refs", "ask_block_refs"} {
		for _, event := range []string{"insert", "update", "delete"} {
			idle[table+".text_links_follow_"+event] = behindAFollow
		}
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return idle
}

const onInsert, onDelete, onUpdate = 4, 8, 16

func insertTriggersThatPassOver(t *testing.T, tx pgx.Tx, relation, inserted string) []string {
	t.Helper()
	return triggersThatPassOver(t, tx, relation, onInsert, inserted)
}

func triggersThatPassOver(t *testing.T, tx pgx.Tx, relation string, events int, written string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select tgname, pg_get_triggerdef(oid) from pg_trigger where not tgisinternal and tgrelid = $1::text::regclass and tgtype & $2::int <> 0`, relation, events)
	if err != nil {
		t.Fatalf("read the triggers of %s: %v", relation, err)
	}
	definitions := map[string]string{}
	var name, definition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
		definitions[name] = definition
		return nil
	}); err != nil {
		t.Fatalf("read the triggers of %s: %v", relation, err)
	}
	var idle []string
	for name, definition := range definitions {
		condition := triggerCondition.FindStringSubmatch(definition)
		if condition == nil {
			continue
		}
		var held int
		var fires bool
		if err := tx.QueryRow(t.Context(), `select count(*), coalesce(bool_or(`+condition[1]+`), false) from (`+written+`) "new" cross join lateral (select "new".*) "old"`).Scan(&held, &fires); err != nil {
			t.Fatalf("ask the condition of %s of the new rows of %s: %v", name, relation, err)
		}
		if held == 0 {
			t.Fatalf("the save wrote no row of %s, so the condition of %s was asked of nothing", relation, name)
		}
		if !fires {
			idle = append(idle, relation+"."+name)
		}
	}
	return idle
}

func projectTriggersThatPassOver(t *testing.T, s *Store, appends string) []string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a save that appends one event")
	marksOf := func(what, write string) int {
		t.Helper()
		if _, err := tx.Exec(t.Context(), `delete from pull_request_item_claim_marks`); err != nil {
			t.Fatalf("remove the marks before the test can %s: %v", what, err)
		}
		if _, err := tx.Exec(t.Context(), write); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		var marks int
		if err := tx.QueryRow(t.Context(), `select count(*) from pull_request_item_claim_marks`).Scan(&marks); err != nil {
			t.Fatalf("count the marks of %s: %v", what, err)
		}
		return marks
	}
	marksOf("store a pull request without a head row", `insert into delivery_pull_requests (repo, number, title, url, author, issue_key)
		values ('acme/pnode', 7, 'A change', 'https://github.com/acme/pnode/pull/7', 'octocat', 'PNODE-1')`)
	marksOf("make its repository the project's", `update projects set default_repo = 'acme/pnode' where key = 'PNODE'`)
	if marks := marksOf("append an event", appends); marks != 0 {
		t.Errorf("an event of the feed marks %d pull requests, want none", marks)
	}
	if marks := marksOf("give the project another repository", `update projects set default_repo = 'acme/elsewhere' where key = 'PNODE'`); marks != 1 {
		t.Errorf("another default repository marks %d pull requests, want 1", marks)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return []string{"projects.projects_item_claims_update"}
}

func commitTimeTriggersThatStartAnother(t *testing.T, s *Store, idleBehind map[string][]string) map[string][]string {
	t.Helper()
	type trigger struct {
		Relation, Name, Function string
		Deferred                 bool
		Events                   int
		Columns                  []string
	}
	const deferrable = `
		select c.relname, t.tgname, p.proname, t.tgdeferrable, t.tgtype::int,
			array(select a.attname::text from pg_attribute a where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr::int2[]))
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and t.tgenabled <> 'D' and c.relnamespace = 'public'::regnamespace`
	rows, err := s.Pool.Query(t.Context(), deferrable)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trigger])
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	sources := map[string]string{}
	var name, source string
	rows, err = s.Pool.Query(t.Context(), `
		select p.proname, coalesce(nullif(p.prosrc, ''), pg_get_functiondef(p.oid)) from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and p.prolang in (select oid from pg_language where lanname in ('sql', 'plpgsql'))`)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&name, &source}, func() error {
		sources[name] += "\n" + strings.ToLower(sqlCommentLine.ReplaceAllString(source, ""))
		return nil
	}); err != nil {
		t.Fatalf("read the functions: %v", err)
	}

	starts := map[string][]string{}
	for _, first := range triggers {
		if !first.Deferred {
			continue
		}
		reached, waiting := map[string]bool{}, []string{first.Function}
		for len(waiting) > 0 {
			function := waiting[0]
			waiting = waiting[1:]
			if reached[function] {
				continue
			}
			reached[function] = true
			body := sources[function]
			for _, call := range functionCall.FindAllStringSubmatch(body, -1) {
				if _, ours := sources[call[1]]; ours {
					waiting = append(waiting, call[1])
				}
			}
			for event, writes := range map[int]*regexp.Regexp{onInsert: functionInserts, onUpdate: functionUpdates, onDelete: functionDeletes, onInsert | onUpdate: functionUpserts} {
				for _, write := range writes.FindAllStringSubmatch(body, -1) {
					for _, next := range triggers {
						if next.Relation != write[1] || next.Events&event == 0 || slices.Contains(idleBehind[first.Relation+"."+first.Name], next.Relation+"."+next.Name) {
							continue
						}
						if event == onUpdate && len(next.Columns) > 0 && !slices.ContainsFunc(next.Columns, func(column string) bool { return strings.Contains(body, column) }) {
							continue
						}
						if next.Deferred {
							starts[first.Relation+"."+first.Name] = append(starts[first.Relation+"."+first.Name], next.Relation+"."+next.Name)
							continue
						}
						waiting = append(waiting, next.Function)
					}
				}
			}
		}
	}
	for first, others := range starts {
		slices.Sort(others)
		starts[first] = slices.Compact(others)
	}
	return starts
}

// PostgreSQL runs a trigger that a commit-time trigger starts after every one that waited when the
// commit began. person_nodes_settle has to be alone there: another one could then ask, after it, for
// a lock that a save holds while it waits for a person.
// decision_keeps_make_agreement starts one as well, and has it run before its own end
// (TestTheOldPlacesFollowAnOlderBuildBeforeACommitLocksAPerson).
func TestNoOtherCommitTimeTriggerRunsBesideOrBehindPersonNodes(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	settle := []string{"person_node_notes.person_nodes_settle"}
	want := map[string][]string{
		"artifacts.person_nodes_note_document":         settle,
		"comments.person_nodes_note_comment_deleted":   settle,
		"comments.person_nodes_note_comment_updated":   settle,
		"graph_tuples.person_nodes_note_tie":           settle,
		"decision_keeps.decision_keeps_make_agreement": {"agreements.agreements_state_old_decision_written"},
	}
	const feedEvent = `select append_controller_feed('PNODE', 1, 'issue.created', '{"kind":"user","id":"alice"}', '[]', 'Created')`
	const followLink = "comment_thread_follows.comment_thread_follows_link"
	idle := map[string][]string{
		"events.events_controller_feed": append(eventTriggersThatPassOver(t, s, feedEvent), projectTriggersThatPassOver(t, s, feedEvent)...),
		followLink:                      followTriggersThatPassOver(t, s),
	}
	maps.Copy(idle, triggersThatPassOverAnAgreement(t))
	editionsIdle := textEditionsTriggersThatPassOver(t, s)
	for _, relation := range []string{"comment_block_state", "comment_block_texts", "ask_block_state", "post_body_history"} {
		idle[relation+".text_editions_follow_once"] = editionsIdle
	}
	maps.Copy(idle, linkTriggersThatPassOver(t, s))
	if starts := commitTimeTriggersThatStartAnother(t, s, idle); !maps.EqualFunc(starts, want, slices.Equal) {
		t.Errorf("the commit-time triggers that start another one are %v, want %v", starts, want)
	}

	if idle := eventTriggersThatPassOver(t, s, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('PNODE-1', 1000, 'comment.created', '{"kind":"session","id":"ses_a"}', '{}', false)`); slices.Contains(idle, "events.events_issue_sessions_inserted") {
		t.Error("the check takes a trigger for idle that a session's event starts")
	}
	execFixture(t, t.Context(), s, "a commit-time trigger that writes an issue through a function", `
		create function planted_write() returns void language sql as $$ update issues set rank = rank where false $$;
		create function planted() returns trigger language plpgsql as $$ begin perform planted_write(); return null; end $$;
		create constraint trigger planted after insert on projects deferrable initially deferred for each row execute function planted();
		create constraint trigger planted_behind_a_follow after insert on graph_tuples deferrable initially deferred
			for each row when (new.kind = 'followed_by') execute function planted()`)
	idle[followLink] = followTriggersThatPassOver(t, s)
	starts := commitTimeTriggersThatStartAnother(t, s, idle)
	if len(starts["projects.planted"]) == 0 {
		t.Error("the check does not see a planted commit-time trigger whose function starts others through a second function")
	}
	if want := []string{"graph_tuples.planted_behind_a_follow"}; !slices.Equal(starts[followLink], want) {
		t.Errorf("behind the link of a follow the check sees %v, want %v: the planted trigger alone fires for it", starts[followLink], want)
	}
}

func TestThePersonNodesFillWritesWhatWasStoredBeforeTheTriggers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, personNodesTableVersion))
	seedPersonNodeOwners(t, s)
	const stored = 2*PersonNodesFillBatch + 1
	execFixture(t, ctx, s, "comments stored before the triggers", `
		insert into comments (id, issue_key, author, body, created_at)
		select md5('stored-' || n)::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'Stored ' || n, timestamptz '2026-11-01T00:00:00Z' + n * interval '7 minutes'
		from generate_series(1, $1::int) n`, stored)
	execFixture(t, ctx, s, "their deliveries, and what the person wrote", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', md5('stored-' || n)::uuid::text, 'delivered_to', 'session', 'ses_' || n % 3, now(), '{}'::jsonb, 0, true from generate_series(1, $1::int) n
		union all
		select 'comment', '`+nodeOfSession+`', 'authored_by', 'person', 'bob', now(), '{}', 0, true
		union all
		select 'session', 'ses_' || n % 3, 'alias_of', 'person', 'alice', now(), '{}', 0, true from generate_series(1, 30) n`, stored)
	const ofOthers = stored/3 + 1 + 8
	for _, tie := range []struct{ what, rows string }{
		{"a session of alice that is carol's too, and one that was dave's", `('session', 'ses_0', 'alias_of', 'person', 'carol', true), ('session', 'ses_1', 'alias_of', 'person', 'dave', true)`},
		{"the end of dave's", `('session', 'ses_1', 'alias_of', 'person', 'dave', false)`},
		{"a session of carol alone, with a delivery stated two times and one that ends", `('session', 'ses_c', 'alias_of', 'person', 'carol', true),
			('comment', md5('stored-1')::uuid::text, 'delivered_to', 'session', 'ses_c', true), ('comment', md5('stored-2')::uuid::text, 'delivered_to', 'session', 'ses_c', true)`},
		{"the second statement and the end", `('comment', md5('stored-1')::uuid::text, 'delivered_to', 'session', 'ses_c', true), ('comment', md5('stored-2')::uuid::text, 'delivered_to', 'session', 'ses_c', false)`},
		{"what erin, who has no session, wrote", `('comment', md5('stored-3')::uuid::text, 'authored_by', 'person', 'erin', true), ('comment', md5('stored-4')::uuid::text, 'authored_by', 'person', 'erin', true),
			('comment', md5('stored-5')::uuid::text, 'authored_by', 'person', 'erin', true), ('comment', md5('stored-6')::uuid::text, 'authored_by', 'person', 'erin', true),
			('risk', 'r-erins', 'authored_by', 'person', 'erin', true), ('block', 'lens/l-erins#f1', 'authored_by', 'person', 'erin', true)`},
		{"one that she wrote no more", `('comment', md5('stored-6')::uuid::text, 'authored_by', 'person', 'erin', false)`},
		{"a delivery to alice's session of a comment that she writes later", `('comment', '` + nodeOnIssue + `', 'delivered_to', 'session', 'ses_2', true)`},
		{"nodes of kinds that no list shows, and a delivery to a session of nobody", `('issue', 'PNODE-1', 'authored_by', 'person', 'erin', true), ('block', 'PNODE-1/spec#b1', 'authored_by', 'person', 'erin', true),
			('ask', 'ask-1', 'delivered_to', 'session', 'ses_c', true), ('comment', md5('stored-7')::uuid::text, 'delivered_to', 'session', 'ses_nobodys', true)`},
	} {
		execFixture(t, ctx, s, tie.what, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, asserted, at, who, source_event)
			select held.*, now(), '{}'::jsonb, 0 from (values `+tie.rows+`) held`)
	}

	migrateAbove(t, s, migrationBefore(t, personNodesTableVersion), personNodesDocumentsVersion)
	execFixture(t, ctx, s, "after the triggers, that alice wrote what had reached her", insertTie, "comment", nodeOnIssue, "authored_by", "alice", true)
	execFixture(t, ctx, s, "erin's first session", insertTie, "session", "ses_e", "alias_of", "erin", true)
	execFixture(t, ctx, s, "after the triggers, a delivery to erin of what she had written", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('comment', md5('stored-3')::uuid::text, 'delivered_to', 'session', 'ses_e', now(), '{}', 0, true)`)
	var both int
	const wroteAndReceived = `select count(*) from person_nodes where wrote and received and (id, login) in (('` + nodeOnIssue + `', 'alice'), (md5('stored-3')::uuid::text, 'erin'))`
	if err := s.Pool.QueryRow(ctx, wroteAndReceived).Scan(&both); err != nil {
		t.Fatalf("read the rows that a save wrote before the fill: %v", err)
	}
	if both != 2 {
		t.Errorf("%d of the 2 rows that a save wrote before the fill say both that the person wrote the comment and that it reached them, want both: the fill does not look at them again", both)
	}
	execFixture(t, ctx, s, "a fill that stopped after one batch", `
		select person_nodes_bring(array_agg('alice'::text), array_agg('comment'::text), array_agg(id::text), array_agg(null::text))
		from (select id from comments where body like 'Stored %' order by created_at limit $1) c`, PersonNodesFillBatch)

	beside, besidePID := beginTies(t, s, "a delivery beside the fill", []any{"comment", nodeOnDocument, "delivered_to", "ses_1", true})
	if _, err := beside.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("run the save's work of the commit: %v", err)
	}
	var wrote int64
	filled := make(chan error, 1)
	go func() {
		var err error
		wrote, err = FillPersonNodes(ctx, s.Pool)
		filled <- err
	}()
	testwait.Eventually(t, "the fill to wait for the person that the save holds", func() bool {
		var waits bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))`, besidePID).Scan(&waits); err != nil {
			t.Fatalf("read who waits for the save beside the fill: %v", err)
		}
		return waits
	})
	if err := beside.Commit(ctx); err != nil {
		t.Fatalf("commit the delivery beside the fill: %v", err)
	}
	if err := testwait.Receive(t, "the fill", filled); err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	if want := int64(stored - PersonNodesFillBatch + 1 + ofOthers - 1); wrote != want {
		t.Errorf("the fill wrote %d rows, want the %d that no batch and no trigger had written", wrote, want)
	}
	requirePersonNodesKept(t, s, "after the fill", stored+3+ofOthers)

	var vacuums int
	if err := s.Pool.QueryRow(ctx, `select vacuum_count from pg_stat_user_tables where relid = 'person_nodes'::regclass`).Scan(&vacuums); err != nil {
		t.Fatalf("read how often the table was vacuumed: %v", err)
	}
	if vacuums != 1 {
		t.Errorf("the fill vacuumed the table %d times, want once, so that a page can read its index alone", vacuums)
	}
	if again, err := FillPersonNodes(ctx, s.Pool); err != nil || again != 0 {
		t.Errorf("a second fill wrote %d rows (error %v), want none", again, err)
	}
}
