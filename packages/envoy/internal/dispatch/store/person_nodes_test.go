package store

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	reachedAtVersion       = 20270102034101
	fromRecordsVersion     = 20270102034108
	noDeliveryNotesVersion = 20270102034109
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
		select owner.to_id, 'comment', reached.comment_id::text, false
		from (
			select r.comment_id, r.addressee as session_id from event_recipients r join event_delivery_state d on d.id = r.event_id
			where r.addressee_kind = 'session' and r.comment_id is not null and 'notifications.agent.' || r.addressee = any(d.published_destinations)
			union all
			select comment_id, session_id from comment_deliveries where session_id is not null and (reached_at is not null or state in ('sent', 'queued'))
		) reached
		join newest owner on owner.from_kind = 'session' and owner.from_id = reached.session_id and owner.kind = 'alias_of' and owner.to_kind = 'person' and owner.asserted
	)
	select ties.kind, ties.id, ties.login, bool_or(ties.wrote) as wrote, bool_or(not ties.wrote) as received, place.project_key, place.at,
	       ties.kind in ('comment', 'interaction', 'lens', 'risk', 'constraint') or ties.kind = 'block' and ties.id like 'lens/%' as listed
	from ties
	left join (
		select c.id::text as id, coalesce(i.project_key, a.project_key) as project_key, c.created_at as at
		from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
		where coalesce(i.project_key, a.project_key) is not null
	) place on ties.kind = 'comment' and place.id = ties.id
	where not exists (select from comments c where ties.kind = 'comment' and c.id::text = ties.id and c.issue_key is null and c.artifact_id is null)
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
		t.Fatalf("%s: compare person_nodes with its sources: %v", what, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: compare person_nodes with its sources: %v", what, err)
	}
	if want := fmt.Sprintf("listed %d", want); !slices.Equal(differ, []string{want}) {
		t.Fatalf("%s: person_nodes differs from its sources: %s; want only %q", what, strings.Join(differ, "\n"), want)
	}
}

const (
	nodeOnIssue    = "7292c000-0000-4000-8000-000000000001"
	nodeOnDocument = "7292c000-0000-4000-8000-000000000002"
	nodeOfSession  = "7292c000-0000-4000-8000-000000000003"
	nodeLater      = "7292c000-0000-4000-8000-000000000004"
	nodeGone       = "7292c000-0000-4000-8000-000000000005"
	nodeDirect     = "7292c000-0000-4000-8000-000000000006"
	nodeRefused    = "7292c000-0000-4000-8000-000000000007"
	nodeKept       = "7292c000-0000-4000-8000-000000000008"
	nodeSentLater  = "7292c000-0000-4000-8000-000000000009"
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

const eventJustWritten = `currval(pg_get_serial_sequence('events', 'id'))`

func copyReaches(comment, session string) string {
	return eventAbout(comment) + `; ` + recipientOf(eventJustWritten, session) + `; ` + sendingTo(eventJustWritten, session)
}

func eventAbout(comment string) string {
	return `insert into events (seq, type, actor, payload, notify)
		values (0, 'comment.created', '{"kind":"session","id":"ses_writer"}', jsonb_build_object('id', '` + comment + `'), false)`
}

func recipientOf(event, session string) string {
	return `insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		values (` + event + `, 'session', '` + session + `', 'route', 1, false, false, now())`
}

func sendingTo(event, session string) string {
	return `update event_delivery_state set published_destinations = array_append(published_destinations, 'notifications.agent.` + session + `') where id = ` + event
}

func attemptReaches(comment, session string) string {
	return `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ('` + comment + `', 'session:` + session + `', 1, 'btw', '` + session + `', 'sent')`
}

func attemptWaits(comment, target string, attempt int, session, state string) string {
	return fmt.Sprintf(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ('%s', '%s', %d, 'btw', nullif('%s', ''), '%s')`, comment, target, attempt, session, state)
}

func attemptFails(comment string, attempt int, author string) string {
	return fmt.Sprintf(`update comment_deliveries set state = 'failed', error = 'not taken', error_author = nullif('%s', '')::jsonb
		where comment_id = '%s' and attempt = %d`, author, comment, attempt)
}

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
		{"a mention that reached a session of nobody", attemptReaches(nodeOnIssue, "ses_a"), nil, 1},
		{"the session's first tie, to another person", insertTie, tie("session", "ses_a", "alias_of", "bob", true), 2},
		{"that tie again", insertTie, tie("session", "ses_a", "alias_of", "bob", true), 2},
		{"the session tied to a second person beside the first", insertTie, tie("session", "ses_a", "alias_of", "alice", true), 2},
		{"a copy to a session of two persons", copyReaches(nodeOnDocument, "ses_a"), nil, 4},
		{"a comment on a session's file", attemptReaches(nodeOfSession, "ses_a"), nil, 6},
		{"a second session of one of them", insertTie, tie("session", "ses_b", "alias_of", "bob", true), 6},
		{"a comment that reached both sessions", copyReaches(nodeOnDocument, "ses_b"), nil, 6},
		{"the same copy sent again", copyReaches(nodeOnDocument, "ses_b"), nil, 6},
		{"an attempt that failed after it reached its session", `update comment_deliveries set state = 'failed', error = 'not taken' where comment_id = '` + nodeOnIssue + `'`, nil, 6},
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
		{"a link of a delivery with no record of it", insertTie, tie("comment", nodeOfSession, "delivered_to", "ses_b", true), 16},
		{"a tie of a comment that no row holds", insertTie, tie("comment", "no-uuid", "authored_by", "carol", true), 17},
		{"a tie of a comment written later", insertTie, tie("comment", nodeLater, "authored_by", "carol", true), 18},
		{"a session tied to a third person after many deliveries, with one of its own in the same save", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('session', 'ses_b', 'alias_of', 'person', 'dora', now(), '{}', 0, true);
			` + attemptReaches(nodeOnIssue, "ses_b"), nil, 20},
		{"a copy of a comment that no row holds", copyReaches(nodeGone, "ses_b"), nil, 22},
		{"a direct post that reached a session, and that a person wrote", `
			insert into comments (id, direct_session_id, author, body) values ('` + nodeDirect + `', 'ses_b', '{"kind":"user","id":"alice"}', 'To an agent');
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('comment', '` + nodeDirect + `', 'authored_by', 'person', 'alice', now(), '{}', 0, true);
			` + attemptReaches(nodeDirect, "ses_b") + `;
			` + copyReaches(nodeDirect, "ses_b"), nil, 22},

		{"a comment edited", `update comments set body = 'Edited', edited_at = now() where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment's time moved to another day", `update comments set created_at = created_at - interval '1 day' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment moved to another project's issue", `update comments set issue_key = 'PELSE-1' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a comment moved to a session's file", `update comments set issue_key = null, artifact_id = '` + sessionsFile + `' where id = '` + nodeOnIssue + `'`, nil, 22},
		{"and back to an issue", `update comments set issue_key = 'PNODE-1', artifact_id = null where id = '` + nodeOnIssue + `'`, nil, 22},
		{"a document moved to another project", `update artifacts set project_key = 'PELSE' where id = '` + nodesDocument + `'`, nil, 22},
		{"a comment's row deleted", `delete from comments where id = '` + nodeOnDocument + `'`, nil, 22},

		{"three comments of a session that reached nobody", `
			insert into comments (id, issue_key, author, body)
			select id::uuid, 'PNODE-1', '{"kind":"session","id":"ses_writer"}', 'To an agent'
			from unnest(array['` + nodeRefused + `', '` + nodeKept + `', '` + nodeSentLater + `']) id`, nil, 22},
		{"an attempt that waits for its session", attemptWaits(nodeRefused, "session:ses_a", 1, "ses_a", "pending"), nil, 22},
		{"that attempt failed with no author", attemptFails(nodeRefused, 1, ""), nil, 22},
		{"a second one that waits", attemptWaits(nodeRefused, "session:ses_a", 2, "ses_a", "pending"), nil, 22},
		{"the second failed by another session", attemptFails(nodeRefused, 2, `{"kind":"session","id":"ses_b"}`), nil, 22},
		{"a third one that waits", attemptWaits(nodeRefused, "session:ses_a", 3, "ses_a", "pending"), nil, 22},
		{"the third refused by its own session", attemptFails(nodeRefused, 3, `{"kind":"session","id":"ses_a"}`), nil, 24},
		{"and then failed with no author", attemptFails(nodeRefused, 3, ""), nil, 24},
		{"an attempt kept for whoever takes a role", attemptWaits(nodeKept, "role:reviewer", 1, "", "queued"), nil, 24},
		{"the role's attempt answered by its holder", `update comment_deliveries set session_id = 'ses_a' where comment_id = '` + nodeKept + `'`, nil, 26},
		{"an attempt that is sent later", attemptWaits(nodeSentLater, "session:ses_a", 1, "ses_a", "pending"), nil, 26},
		{"the sending of it", `update comment_deliveries set state = 'sent' where comment_id = '` + nodeSentLater + `'`, nil, 28},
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
		"person_nodes_bring" + owners, "person_nodes_lists definer=false  public=true", "person_nodes_lock" + owners, "person_nodes_note_attempt" + owners,
		"person_nodes_note_comment" + owners, "person_nodes_note_document" + owners, "person_nodes_note_published" + owners,
		"person_nodes_note_reached" + owners, "person_nodes_note_recipient" + owners, "person_nodes_note_tie" + owners, "person_nodes_settle" + owners,
	}; !slices.Equal(functions, want) {
		t.Errorf("the functions of person_nodes are\n%s\nwant\n%s", strings.Join(functions, "\n"), strings.Join(want, "\n"))
	}
}

func tieOf(kind, id, relation, login string, asserted bool) string {
	return fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('%s', '%s', '%s', 'person', '%s', now(), '{"kind":"system","id":"test"}', 0, %t)`, kind, id, relation, login, asserted)
}

func beginSave(t *testing.T, s *Store, what string, statements ...string) (pgx.Tx, int32) {
	t.Helper()
	tx, pid := beginTitlesWrite(t, s, what)
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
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

func TestTwoSavesThatMeetLeavePersonNodesAsTheirSources(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	owner := func(session, login string, asserted bool) string {
		return tieOf("session", session, "alias_of", login, asserted)
	}

	first, _ := beginSave(t, s, "a mention that reached a session of nobody", attemptReaches(nodeOnIssue, "ses_one"))
	second, pid := beginSave(t, s, "that session's first tie", owner("ses_one", "alice", true))
	commitBehind(t, s, "a mention, then the session's first tie", first, second, pid)
	requirePersonNodesKept(t, s, "a mention, then the session's first tie", 1)

	first, _ = beginSave(t, s, "a session's first tie", owner("ses_two", "bob", true))
	second, pid = beginSave(t, s, "a copy to that session", copyReaches(nodeOnIssue, "ses_two"))
	commitBehind(t, s, "a session's first tie, then a copy", first, second, pid)
	requirePersonNodesKept(t, s, "a session's first tie, then a copy", 2)

	first, _ = beginSave(t, s, "the tie ended", owner("ses_two", "bob", false))
	second, pid = beginSave(t, s, "the tie stated again meanwhile", owner("ses_two", "bob", true))
	commitBehind(t, s, "a tie ended beside a save that states it again", first, second, pid)
	requirePersonNodesKept(t, s, "a tie ended beside a save that states it again", 2)

	more := func(n int) string { return fmt.Sprintf("7292c000-0000-4000-8000-0000000001%02d", n) }
	execFixture(t, t.Context(), s, "more comments", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('7292c000-0000-4000-8000-0000000001' || lpad(n::text, 2, '0'))::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'More', '2026-12-01T10:30:00Z' from generate_series(1, 8) n`)
	first, _ = beginSave(t, s, "mentions to alice, then bob", attemptReaches(more(1), "ses_one"), attemptReaches(more(2), "ses_two"))
	second, pid = beginSave(t, s, "mentions to bob, then alice", attemptReaches(more(3), "ses_two"), attemptReaches(more(4), "ses_one"))
	commitBehind(t, s, "two persons in opposite order", first, second, pid)
	requirePersonNodesKept(t, s, "two persons in opposite order", 6)

	for n, order := range []string{"the row of the recipient, then the sending", "the sending, then the row of the recipient"} {
		var event string
		if err := s.Pool.QueryRow(t.Context(), eventAbout(more(5+n))+` returning id::text`).Scan(&event); err != nil {
			t.Fatalf("append an event about a comment: %v", err)
		}
		halves := []string{recipientOf(event, "ses_one"), sendingTo(event, "ses_one")}
		if n == 1 {
			slices.Reverse(halves)
		}
		first, _ = beginSave(t, s, order, halves[0])
		second, pid = beginSave(t, s, order, halves[1])
		commitBehind(t, s, order, first, second, pid)
		requirePersonNodesKept(t, s, order, 7+n)
	}
}

// One save writes the two records of a copy, each first once, and the outbox writes the sending alone where the event's
// own save wrote the row.
func TestAListShowsACommentWhicheverRecordOfItsCopyComesFirst(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	execFixture(t, t.Context(), s, "a session of alice", tieOf("session", "ses_a", "alias_of", "alice", true))
	atCommit := func(event string) string {
		return strings.Replace(recipientOf(event, "ses_a"), "1, false, false", "1, false, true", 1)
	}
	for n, copied := range []struct {
		what  string
		saves func(event string) []string
	}{
		{"the row, then the sending", func(event string) []string { return []string{recipientOf(event, "ses_a"), sendingTo(event, "ses_a")} }},
		{"the sending, then the row", func(event string) []string { return []string{sendingTo(event, "ses_a"), recipientOf(event, "ses_a")} }},
		{"the row with its event, then the sending", func(event string) []string { return []string{atCommit(event), sendingTo(event, "ses_a")} }},
	} {
		comment := []string{nodeOnIssue, nodeOnDocument, nodeGone}[n]
		var event string
		if err := s.Pool.QueryRow(t.Context(), eventAbout(comment)+` returning id::text`).Scan(&event); err != nil {
			t.Fatalf("%s: append the event: %v", copied.what, err)
		}
		for half, save := range copied.saves(event) {
			requirePersonNodesKept(t, s, fmt.Sprintf("%s, %d of its 2 records written", copied.what, half), n)
			execFixture(t, t.Context(), s, copied.what, save)
		}
		requirePersonNodesKept(t, s, copied.what, n+1)
	}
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
	execFixture(t, t.Context(), s, "one comment that reached the sessions of others, and others that reached alice's", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select '`+nodeOnIssue+`', 'session:other-' || n, 1, 'btw', 'other-' || n, 'sent' from generate_series(1, $1::int) n`, others)
	execFixture(t, t.Context(), s, "the persons of these sessions", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'session', 'other-' || n, 'alias_of', 'person', 'other-' || n % 7, now(), '{}'::jsonb, 0, true from generate_series(1, $1::int) n
		union all
		select 'session', 'ses_a', 'alias_of', 'person', 'alice', now(), '{}'::jsonb, 0, true`, others)
	execFixture(t, t.Context(), s, "the events of the others", `
		insert into events (seq, type, actor, payload, notify)
		select n, 'comment.created', '{"kind":"session","id":"ses_writer"}', jsonb_build_object('id', md5('gone-' || n)::uuid), false from generate_series(1, $1::int) n`, others)
	execFixture(t, t.Context(), s, "their copies to alice's session", `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', 'ses_a', 'route', 1, false, true, created_at from events where actor ->> 'id' = 'ses_writer';
		update event_delivery_state set published_destinations = '{notifications.agent.ses_a}'`)
	if err := testdb.ExecSetupMaintenance(t.Context(), s.Pool, `vacuum (analyze) graph_tuples, comment_deliveries, event_recipients, event_delivery_state`); err != nil {
		t.Fatalf("vacuum what person_nodes reads: %v", err)
	}
	visited := func(what, statement string, args ...any) int {
		t.Helper()
		tx, _ := beginTitlesWrite(t, s, what)
		read := func() (rows int) {
			t.Helper()
			if err := tx.QueryRow(t.Context(), `
				select sum(pg_stat_get_xact_tuples_returned(relation)) from (
					select unnest(array['graph_tuples', 'comment_deliveries', 'event_recipients', 'event_delivery_state']::regclass[])::oid as relation
					union all
					select indexrelid from pg_index where indrelid = any(array['graph_tuples', 'comment_deliveries', 'event_recipients', 'event_delivery_state']::regclass[])) read`).Scan(&rows); err != nil {
				t.Fatalf("%s: read how many rows it visited: %v", what, err)
			}
			return rows
		}
		before := read()
		if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !strings.HasPrefix(statement, "select") {
			before = read()
			if _, err := tx.Exec(t.Context(), `set constraints all immediate`); err != nil {
				t.Fatalf("%s: %v", what, err)
			}
		}
		rows := read() - before
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for _, delivery := range []struct{ what, statement string }{
		{"a mention that reached a session of alice", attemptReaches(nodeOnIssue, "ses_a")},
		{"a copy that reached it", copyReaches(nodeOnIssue, "ses_a")},
	} {
		if rows := visited(delivery.what, delivery.statement); rows > 40 {
			t.Errorf("%s: its commit visits %d rows, want the few of this session and comment, not the %d that the comment has", delivery.what, rows, others)
		}
	}
	if rows := visited("the tie of a session to its person stated again", insertTie, "session", "ses_a", "alias_of", "alice", true); rows > 20 {
		t.Errorf("a repeated tie of a session visits %d rows at its commit, want the session's newest few, not its %d deliveries", rows, others)
	}
	if rows := visited("the first tie of the session to another person", insertTie, "session", "ses_a", "alias_of", "bob", true); rows < others {
		t.Errorf("the first tie of a session visits %d rows, want its %d deliveries, so the count would not notice a repeated tie that reads them", rows, others)
	}
	if rows := visited("the same entry with no session named", `select person_nodes_bring(array['alice'], array['comment'], array[$1::text], array[null::text])`, nodeOnIssue); rows < others {
		t.Errorf("without a session named the function visits %d rows, want the comment's %d, so the count would not notice a save that reads them", rows, others)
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
	save, pid := beginSave(t, s, "a tie before an issue's parent changes", tieOf("comment", nodeOnIssue, "authored_by", "alice", true))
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

func eventTriggersThatPassOver(t *testing.T, s *Store, appends string, alsoWrites ...string) []string {
	t.Helper()
	tx, _ := beginTitlesWrite(t, s, "a save that appends one event")
	if _, err := tx.Exec(t.Context(), appends); err != nil {
		t.Fatalf("append an event: %v", err)
	}
	idle := append(insertTriggersThatPassOver(t, tx, "events", `select * from events order by id desc limit 1`),
		insertTriggersThatPassOver(t, tx, "event_delivery_state", `select * from event_delivery_state order by id desc limit 1`)...)
	for _, relation := range alsoWrites {
		idle = append(idle, insertTriggersThatPassOver(t, tx, relation, `select * from `+relation+` where xmin = pg_current_xact_id()::xid`)...)
	}
	var updated int
	var onUpdate []string
	if err := tx.QueryRow(t.Context(), `
		select pg_stat_get_xact_tuples_updated(tgrelid), array_agg(tgrelid::regclass || '.' || tgname) from pg_trigger
		where not tgisinternal and tgrelid = 'event_delivery_state'::regclass and tgtype & (4 | 16) = 16 group by tgrelid`).Scan(&updated, &onUpdate); err != nil {
		t.Fatalf("read how many rows of event_delivery_state the append changed: %v", err)
	}
	if updated == 0 {
		idle = append(idle, onUpdate...)
	}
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

func insertTriggersThatPassOver(t *testing.T, tx pgx.Tx, relation, inserted string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select tgname, pg_get_triggerdef(oid) from pg_trigger where not tgisinternal and tgrelid = $1::text::regclass and tgtype & 4 <> 0`, relation)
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
		if err := tx.QueryRow(t.Context(), `select count(*), coalesce(bool_or(`+condition[1]+`), false) from (`+inserted+`) "new"`).Scan(&held, &fires); err != nil {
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
		where not t.tgisinternal and c.relnamespace = 'public'::regnamespace`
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

	const onInsert, onDelete, onUpdate = 4, 8, 16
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
		"artifacts.person_nodes_note_document":       settle,
		"comments.person_nodes_note_comment_deleted": settle,
		"comments.person_nodes_note_comment_updated": settle,
		"graph_tuples.person_nodes_note_tie":         settle,

		"event_recipients.person_nodes_note_recipient":              settle,
		"event_delivery_state.person_nodes_note_published_inserted": settle,
		"event_delivery_state.person_nodes_note_published_updated":  settle,
		"comment_deliveries.person_nodes_note_attempt_inserted":     settle,
		"comment_deliveries.person_nodes_note_attempt_updated":      settle,
		"decision_keeps.decision_keeps_make_agreement":              {"agreements.agreements_state_old_decision_written"},
	}
	feedEvent := eventAbout(nodeOnIssue) + `; insert into event_recipients_written (event_id) values (` + eventJustWritten + `);
		select append_controller_feed('PNODE', ` + eventJustWritten + `, 'issue.created', '{"kind":"user","id":"alice"}', '[]', 'Created')`
	const followLink = "comment_thread_follows.comment_thread_follows_link"
	idle := map[string][]string{
		"events.events_controller_feed": eventTriggersThatPassOver(t, s, feedEvent, "event_recipients"),
		followLink:                      followTriggersThatPassOver(t, s),
	}
	maps.Copy(idle, triggersThatPassOverAnAgreement(t))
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

// Each older build left the deliveries of its time in another shape, and the link delivered_to alone stood for all of
// them. The migrations give each its record before the functions read it, so no comment leaves a list.
func TestEachDeliveryOfThePastKeepsItsCommentOnTheList(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, reachedAtVersion))
	seedPersonNodeOwners(t, s)
	past := func(n int) string { return fmt.Sprintf("7292c000-0000-4000-8000-0000000002%02d", n) }
	execFixture(t, ctx, s, "the comments and the session of alice", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('7292c000-0000-4000-8000-0000000002' || lpad(n::text, 2, '0'))::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'Past', '2026-12-01T10:30:00Z' from generate_series(1, 9) n;
		`+tieOf("session", "ses_a", "alias_of", "alice", true))
	link := func(comment string) string {
		return `; insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', '` + comment + `', 'delivered_to', 'session', 'ses_a', '2026-12-01T10:30:03Z', '{}', 0)`
	}
	attempt := func(comment, target, session, state string) string {
		return `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
			values ('` + comment + `', '` + target + `', 1, 'btw', ` + session + `, '` + state + `', '2026-12-01T10:30:00Z')`
	}
	const row, copied, sent, failed, refused, kept, answer, sentThenFailed, unnamed = 1, 2, 3, 4, 5, 6, 7, 8, 9
	published := func(kind, comment, session string) string {
		return `insert into events (seq, type, actor, payload, notify)
			values (0, '` + kind + `', '{"kind":"session","id":"ses_writer"}', jsonb_build_object('id', '` + comment + `'), false);
			` + sendingTo(eventJustWritten, session)
	}
	for _, stored := range []struct{ what, sql string }{
		{"a copy whose row has no comment_id", copyReaches(past(row), "ses_a") + `; update event_recipients set comment_id = null` + link(past(row))},
		{"an agent's comment whose copy has no row", published("comment.created", past(copied), "ses_a") + link(past(copied))},
		{"an attempt that is sent", attempt(past(sent), "session:ses_a", "'ses_a'", "sent") + link(past(sent))},
		{"an attempt that failed after it reached its session", attempt(past(failed), "session:ses_a", "'ses_a'", "failed") + link(past(failed))},
		{"an attempt that failed before", attempt(past(refused), "session:ses_a", "'ses_a'", "failed")},
		{"an attempt that waits for a role", attempt(past(kept), "role:tester", "null", "queued")},
		{"an answer sent to the session", published("ask.answered", past(answer), "ses_a")},
		{"an attempt that is sent and fails later", attempt(past(sentThenFailed), "session:ses_a", "'ses_a'", "sent") + link(past(sentThenFailed))},
		{"a copy to a session of nobody", published("comment.edited", past(unnamed), "ses_nobodys")},
	} {
		execFixture(t, ctx, s, stored.what, stored.sql)
	}
	const listed = `select count(*) from person_nodes where login = 'alice' and received`
	var before int
	if err := s.Pool.QueryRow(ctx, listed).Scan(&before); err != nil || before != 5 {
		t.Fatalf("the build before lists %d comments that alice received (error %v), want 5", before, err)
	}

	migrateAbove(t, s, migrationBefore(t, reachedAtVersion), noDeliveryNotesVersion)
	requirePersonNodesKept(t, s, "after the migrations, before the fill", 5)
	execFixture(t, ctx, s, "the later failure", `update comment_deliveries set state = 'failed', error = 'not taken' where comment_id = '`+past(sentThenFailed)+`'`)
	execFixture(t, ctx, s, "the tie of alice stated by a repair", `select person_nodes_bring(array_agg(login), array_agg(kind), array_agg(id), array_agg(null::text)) from person_nodes`)
	requirePersonNodesKept(t, s, "after each row was asked for again", 5)

	read := func(what, query string) []string {
		t.Helper()
		rows, err := s.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return found
	}
	const recipients = `select concat_ws(' ', right(comment_id::text, 1), addressee, reason, place, person_words, at_commit) from event_recipients order by event_id`
	if got, want := read("the recipients", recipients), []string{"1 ses_a route 1 f f", "2 ses_a published 1 f f", "9 ses_nobodys published 1 f f"}; !slices.Equal(got, want) {
		t.Errorf("the recipients are %q, want %q", got, want)
	}

	filled, err := FillPersonNodes(ctx, s.Pool)
	if err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	if want := (PersonNodesFilled{Attempts: 1, People: []PersonNodesOfPerson{{Rows: 5}}}); !reflect.DeepEqual(filled, want) {
		t.Errorf("the fill did %+v, want %+v", filled, want)
	}
	const reached = `select right(comment_id::text, 1) || coalesce(to_char(reached_at at time zone 'UTC', ' HH24:MI:SS'), '') from comment_deliveries order by comment_id`
	if got, want := read("the attempts", reached), []string{"3 10:30:00", "4 10:30:03", "5", "6", "8 10:30:00"}; !slices.Equal(got, want) {
		t.Errorf("the attempts reached their sessions at %q, want %q", got, want)
	}
}

func TestTheFillListsEachPastCommentThatItsOwnSessionRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, reachedAtVersion))
	seedPersonNodeOwners(t, s)
	past := func(n int) string { return fmt.Sprintf("7292c000-0000-4000-8000-0000000004%02d", n) }
	execFixture(t, ctx, s, "the comments and the session of alice", `
		insert into comments (id, issue_key, author, body, created_at)
		select ('7292c000-0000-4000-8000-0000000004' || lpad(n::text, 2, '0'))::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'Past', '2026-12-01T10:30:00Z' from generate_series(1, 8) n;
		`+tieOf("session", "ses_a", "alias_of", "alice", true))
	const own, anothers, ownInItsReceipt, personsInItsReceipt, recordedLate, sentBefore, sentBeforeNoLink, keptBefore = 1, 2, 3, 4, 5, 6, 7, 8
	const sesA, sesB = `'{"kind":"session","id":"ses_a"}'`, `'{"kind":"session","id":"ses_b"}'`
	refusedTry := func(n, attempt int, author string) string {
		return fmt.Sprintf(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author, created_at)
			values ('%s', 'session:ses_a', %d, 'btw', 'ses_a', 'failed', 'No active model.', %s, '2026-12-01T10:30:00Z')`, past(n), attempt, author)
	}
	refused := func(n int, author string) string { return refusedTry(n, 1, author) }
	receipt := func(n int, actor, said string) string {
		return `; insert into events (seq, type, actor, payload, notify)
			values (0, 'comment.delivery', ` + actor + `, jsonb_build_object('comment_id', '` + past(n) + `', 'target', 'session:ses_a', 'attempt', 1,
				'delivery', 'btw') || '` + said + `', false)`
	}
	const (
		saidFailed = `{"session_id":"ses_a","state":"failed","error":"No active model."}`
		saidSent   = `{"session_id":"ses_a","state":"sent"}`
		saidKept   = `{"session_id":null,"state":"queued"}`
	)
	for _, stored := range []struct{ what, sql string }{
		{"a refusal by the session", refused(own, sesA)},
		{"a refusal that another session wrote", refused(anothers, sesB)},
		{"a refusal whose author stands in its receipt alone", refused(ownInItsReceipt, "null") + receipt(ownInItsReceipt, sesA, saidFailed)},
		{"a failure whose receipt names a person", refused(personsInItsReceipt, "null") + receipt(personsInItsReceipt, `'{"kind":"user","id":"alice"}'`, saidFailed)},
		{"a refusal whose sending the outbox has not recorded", refused(recordedLate, sesA)},
		{"an attempt that was sent and that another session refused, and a later one that never went out",
			refused(sentBefore, sesB) + receipt(sentBefore, sesA, saidSent) + "; " + refusedTry(sentBefore, 2, sesB)},
		{"an attempt that was sent and refused so, and that the outbox records after the fill", refused(sentBeforeNoLink, sesB) + receipt(sentBeforeNoLink, sesA, saidSent)},
		{"an attempt that waited for a role and that another session refused", refused(keptBefore, sesB) + receipt(keptBefore, sesB, saidKept)},
	} {
		execFixture(t, ctx, s, stored.what, stored.sql)
	}
	requireReceived := func(when string, want ...int) {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `select right(id, 2)::int from person_nodes where login = 'alice' and received order by id`)
		if err != nil {
			t.Fatalf("read the list %s: %v", when, err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s the list holds the comments %v (error %v), want %v", when, got, err, want)
		}
	}

	beforeRecords := migrationBefore(t, fromRecordsVersion)
	migrateAbove(t, s, migrationBefore(t, reachedAtVersion), beforeRecords)
	execFixture(t, ctx, s, "the outbox records the sending", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'comment', sent.id, 'delivered_to', 'session', 'ses_a', '2026-12-01T10:30:03Z', '{}', 0
		from unnest(array['`+past(recordedLate)+`', '`+past(sentBefore)+`']) sent(id)`)
	requireReceived("while the lists read the link,", recordedLate, sentBefore)
	migrateAbove(t, s, beforeRecords, noDeliveryNotesVersion)
	requireReceived("after the migrations", recordedLate, sentBefore)

	filled, err := FillPersonNodes(ctx, s.Pool)
	if err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	if want := (PersonNodesFilled{Attempts: 5, People: []PersonNodesOfPerson{{Rows: 5}}}); !reflect.DeepEqual(filled, want) {
		t.Errorf("the fill did %+v, want %+v", filled, want)
	}
	requireReceived("after the fill", own, ownInItsReceipt, recordedLate, sentBefore, sentBeforeNoLink)
	requirePersonNodesKept(t, s, "after the fill", 5)
}

// Two sorts of delivery left no link: a copy from before the outbox wrote one, and the attempt of a message that the
// release before carried into a comment. The fill reads their records, so it adds them to the lists.
func TestTheFillAddsEachDeliveryOfThePastThatLeftNoLink(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openMigratedTestStore(t, migrationBefore(t, reachedAtVersion))
	seedPersonNodeOwners(t, s)
	const carried = "7292c000-0000-4000-8000-000000000301"
	execFixture(t, ctx, s, "the session of alice and a copy with no link", tieOf("session", "ses_a", "alias_of", "alice", true)+`;
		`+eventAbout(nodeOnIssue)+`; `+sendingTo(eventJustWritten, "ses_a"))
	execFixture(t, ctx, s, "a message and its attempt, which the bridge carries into a comment", `
		insert into messages (id, issue_key, author, body, target, created_at)
		values ('`+carried+`', 'PNODE-1', '{"kind":"user","id":"alice"}', 'A message', 'session:ses_a', '2026-12-01T10:30:00Z');
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		values ('`+carried+`', 1, 'btw', 'ses_a', 'sent', '2026-12-01T10:30:00Z')`)
	migrateAbove(t, s, migrationBefore(t, reachedAtVersion), noDeliveryNotesVersion)

	filled, err := FillPersonNodes(ctx, s.Pool)
	if err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	if want := (PersonNodesFilled{Attempts: 1, People: []PersonNodesOfPerson{{Rows: 2, Added: 2}}}); !reflect.DeepEqual(filled, want) {
		t.Errorf("the fill did %+v, want %+v", filled, want)
	}
	requirePersonNodesKept(t, s, "after the fill", 2)
}

func TestTheFillTakesABatchAgainThatADeadlockWithADeletionEnded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	execFixture(t, ctx, s, "the mark's trigger off", `alter table comment_deliveries disable trigger comment_deliveries_reached`)
	execFixture(t, ctx, s, "an attempt from before the mark", attemptReaches(nodeOnIssue, "ses_a"))
	execFixture(t, ctx, s, "the mark's trigger on", `alter table comment_deliveries enable trigger comment_deliveries_reached`)
	for _, table := range []string{"comments", "comment_deliveries"} {
		execFixture(t, ctx, s, "the rows of "+table+" that the key fill has not reached", `
			alter table `+table+` disable trigger user;
			update `+table+` set project_key = null, target_project_keys = null;
			alter table `+table+` enable trigger user`)
	}
	beginFillsOf(t, s, "comments", "comment_deliveries")
	execFixture(t, ctx, s, "a gate between the two locks of a batch", `
		create function wait_at_the_gate() returns trigger language plpgsql as $$
			begin perform pg_advisory_xact_lock_shared(10517); return new; end $$;
		create trigger wait_at_the_gate before update of reached_at on comment_deliveries for each row execute function wait_at_the_gate()`)
	gate, gatePID := beginTitlesWrite(t, s, "the gate")
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(10517)`); err != nil {
		t.Fatalf("close the gate: %v", err)
	}
	var filled PersonNodesFilled
	ended := make(chan error, 1)
	go func() {
		var err error
		filled, err = FillPersonNodes(ctx, s.Pool)
		ended <- err
	}()
	var fillPID int32
	testwait.Eventually(t, "the fill to hold the attempt and to wait at the gate", func() bool {
		if err := s.Pool.QueryRow(ctx, `select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and $1::int = any(pg_blocking_pids(pid))`, gatePID).Scan(&fillPID); err != nil {
			t.Fatalf("read who waits at the gate: %v", err)
		}
		return fillPID != 0
	})

	deletion, deletionPID := beginTitlesWrite(t, s, "the deletion")
	for _, step := range []struct{ what, sql string }{
		{"leave the circle to the fill to find", `set local deadlock_timeout = '1min'`},
		{"delete the comment, which gives it its keys", `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = '` + nodeOnIssue + `'`},
	} {
		if _, err := deletion.Exec(ctx, step.sql); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	deleted := make(chan error, 1)
	go func() {
		_, err := deletion.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 for update`, nodeOnIssue)
		deleted <- err
	}()
	if err, early := awaitBlockedBy(t, s, uint32(fillPID), uint32(deletionPID), deleted); early {
		t.Fatalf("the deletion did not wait for the batch: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("open the gate: %v", err)
	}
	if err := testwait.Receive(t, "the deletion to get the attempt that the batch held", deleted); err != nil {
		t.Fatalf("the deletion: %v", err)
	}
	if err := deletion.Commit(ctx); err != nil {
		t.Fatalf("commit the deletion: %v", err)
	}
	if err := testwait.Receive(t, "the fill", ended); err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	if filled.Attempts != 1 {
		t.Errorf("the fill marked %d attempts, want 1", filled.Attempts)
	}
}

func TestThePersonNodesFillPutsEachRowThatDiffersRightAndCountsIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	seedPersonNodeOwners(t, s)
	const stored = 2*PersonNodesFillBatch + 1
	execFixture(t, ctx, s, "the comments", `
		insert into comments (id, issue_key, author, body, created_at)
		select md5('stored-' || n)::uuid, 'PNODE-1', '{"kind":"user","id":"alice"}', 'Stored ' || n, timestamptz '2026-11-01T00:00:00Z' + n * interval '7 minutes'
		from generate_series(1, `+strconv.Itoa(stored)+`) n;
		insert into comments (id, direct_session_id, author, body) values ('`+nodeDirect+`', 'ses_0', '{"kind":"user","id":"alice"}', 'To an agent');
		alter table comment_deliveries disable trigger comment_deliveries_reached`)
	execFixture(t, ctx, s, "the attempts from before the mark", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		select md5('stored-' || n)::uuid, 'session:ses_' || n % 3, 1, 'btw', 'ses_' || n % 3, 'sent' from generate_series(1, `+strconv.Itoa(stored)+`) n;
		`+attemptReaches(nodeDirect, "ses_0"))
	execFixture(t, ctx, s, "the persons of their sessions", `
		alter table comment_deliveries enable trigger comment_deliveries_reached;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'session', 'ses_' || n % 3, 'alias_of', 'person', 'alice', now(), '{}'::jsonb, 0, true from generate_series(1, 30) n
		union all
		select 'session', 'ses_0', 'alias_of', 'person', 'carol', now(), '{}'::jsonb, 0, true
		union all
		select 'session', 'ses_1', 'alias_of', 'person', 'dave', now(), '{}'::jsonb, 0, asserted from unnest(array[true, false]) asserted`)
	execFixture(t, ctx, s, "comments that erin wrote and received, wrote, and wrote no more", tieOf("session", "ses_e", "alias_of", "erin", true)+`;
		`+tieOf("comment", nodeOfSession, "authored_by", "erin", true)+`;
		`+tieOf("comment", nodeOnDocument, "authored_by", "erin", true)+`;
		`+tieOf("comment", nodeOnIssue, "authored_by", "erin", true)+`;
		`+tieOf("comment", nodeOnIssue, "authored_by", "erin", false)+`;
		`+attemptReaches(nodeOfSession, "ses_e"))
	const ofCarol = stored / 3
	requirePersonNodesKept(t, s, "before the rows go wrong", stored+ofCarol+2)

	execFixture(t, ctx, s, "the rows lost, and three that are wrong", `
		truncate person_nodes, person_node_hours;
		insert into person_nodes (kind, id, login, wrote, received) values
		('comment', '`+nodeOfSession+`', 'erin', true, false), ('comment', '`+nodeGone+`', 'erin', true, false), ('comment', '`+nodeDirect+`', 'alice', true, true)`)
	execFixture(t, ctx, s, "a fill that stopped after one batch", `
		select person_nodes_bring(array_agg('alice'::text), array_agg('comment'::text), array_agg(id::text), array_agg(null::text))
		from (select id from comments where body like 'Stored %' order by created_at limit $1) c`, PersonNodesFillBatch)

	beside, _ := beginSave(t, s, "a mention that reached alice, and a send that holds an attempt", attemptReaches(nodeOnDocument, "ses_1"),
		`update comment_deliveries set claimed_at = now() where comment_id = md5('stored-1')::uuid`, `set constraints all immediate`)
	var filled PersonNodesFilled
	ended := make(chan error, 1)
	go func() {
		var err error
		filled, err = FillPersonNodes(ctx, s.Pool)
		ended <- err
	}()
	testwait.Eventually(t, "the fill to mark each attempt but the one that the send holds", func() bool {
		var unmarked int
		if err := s.Pool.QueryRow(ctx, `select count(*) from comment_deliveries where reached_at is null`).Scan(&unmarked); err != nil {
			t.Fatalf("count the attempts with no mark: %v", err)
		}
		return unmarked == 1
	})
	if err := beside.Commit(ctx); err != nil {
		t.Fatalf("commit the save beside the fill: %v", err)
	}
	if err := testwait.Receive(t, "the fill", ended); err != nil {
		t.Fatalf("FillPersonNodes: %v", err)
	}
	want := PersonNodesFilled{Attempts: stored + 1, People: []PersonNodesOfPerson{
		{Rows: stored + 1, Added: stored - PersonNodesFillBatch, Removed: 1, Direct: 1},
		{Rows: ofCarol, Added: ofCarol},
		{Rows: 2, Added: 1, Changed: 1, Removed: 1},
		{},
	}}
	if !reflect.DeepEqual(filled, want) {
		t.Errorf("the fill did %+v, want %+v", filled, want)
	}
	requirePersonNodesKept(t, s, "after the fill", stored+ofCarol+3)

	var vacuums int
	if err := s.Pool.QueryRow(ctx, `select vacuum_count from pg_stat_user_tables where relid = 'person_nodes'::regclass`).Scan(&vacuums); err != nil {
		t.Fatalf("read how often the table was vacuumed: %v", err)
	}
	if vacuums != 1 {
		t.Errorf("the fill vacuumed the table %d times, want once, so that a page can read its index alone", vacuums)
	}
	for n := range want.People {
		want.People[n] = PersonNodesOfPerson{Rows: want.People[n].Rows}
	}
	want.Attempts = 0
	if again, err := FillPersonNodes(ctx, s.Pool); err != nil || !reflect.DeepEqual(again, want) {
		t.Errorf("a second fill did %+v (error %v), want %+v", again, err, want)
	}
}
