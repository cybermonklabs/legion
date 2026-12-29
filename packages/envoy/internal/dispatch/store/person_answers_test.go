package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	personAnswersTableVersion     = 20261229063000
	personAnswersDocumentsVersion = 20261229063003
)

var personAnswersMigrationFiles = []migrationLockSpec{
	{"20261229063000_person_answers.up.sql", map[string][]string{"asks": {"ShareRowExclusiveLock"}}, []string{"asks", "person_answers"}},
	{"20261229063001_events_person_answers.up.sql", map[string][]string{"events": {"ShareRowExclusiveLock"}}, []string{"events"}},
	{"20261229063002_comments_person_answers.up.sql", map[string][]string{"comments": {"ShareRowExclusiveLock"}}, []string{"comments"}},
	{"20261229063003_artifacts_person_answers.up.sql", map[string][]string{"artifacts": {"ShareRowExclusiveLock"}}, []string{"artifacts"}},
}

func TestThePersonAnswersMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, personAnswersTableVersion, personAnswersMigrationFiles,
		[]string{"asks", "events", "comments", "artifacts"})
}

const personAnswersListed = `
	select a.id as ask_id, m.login, coalesce(m.reply_id::text, m.answered_at, '') as item, m.at, m.event_id, m.reply_id,
	       a.issue_key, ar.issue_key as document_issue_key, coalesce(i.project_key, ar.project_key) as project_key,
	       coalesce(m.act, 'null'::jsonb) <> 'null'::jsonb as act_recorded, m.act->>'token_name' as token_name
	from (
		select * from (
			select distinct on (user_threads_login(e.actor->>'id'), e.payload->>'id', e.payload->'answer'->>'at')
			       user_threads_login(e.actor->>'id') as login, e.created_at as at, e.payload->>'id' as ask_id, e.id as event_id,
			       null::uuid as reply_id, e.payload->'answer'->>'at' as answered_at,
			       coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') as act
			from events e
			where e.type = 'ask.answered' and e.actor->>'kind' = 'user' and e.actor->>'id' = e.payload->'answer'->>'user'
			order by user_threads_login(e.actor->>'id'), e.payload->>'id', e.payload->'answer'->>'at', e.id asc
		) answered
		union all
		select user_threads_login(c.author->>'id'), c.created_at, c.ask_id::text, null, c.id, null, c.author->'act'
		from comments c
		where c.ask_id is not null and c.author->>'kind' = 'user' and c.author->>'id' is not null
	) m
	join asks a on a.id = m.ask_id::uuid
	left join issues i on i.key = a.issue_key
	left join artifacts ar on ar.id = a.artifact_id`

func requirePersonAnswersListed(t *testing.T, s *Store, what string, want int) {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `
		with listed as (`+personAnswersListed+`),
		kept as (select ask_id, login, item, at, event_id, reply_id, issue_key, document_issue_key, project_key, act_recorded, token_name from person_answers)
		select 'not kept: ' || l::text from (select * from listed except select * from kept) l
		union all
		select 'not listed: ' || k::text from (select * from kept except select * from listed) k
		union all
		select 'listed ' || count(*) from listed`)
	if err != nil {
		t.Fatalf("%s: compare person_answers with the list: %v", what, err)
	}
	differ, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: compare person_answers with the list: %v", what, err)
	}
	if want := fmt.Sprintf("listed %d", want); !slices.Equal(differ, []string{want}) {
		t.Fatalf("%s: person_answers differs from the list: %s; want only %q", what, strings.Join(differ, "\n"), want)
	}
}

const (
	askOnIssue    = "7d1c0000-0000-4000-8000-000000000001"
	askElsewhere  = "7d1c0000-0000-4000-8000-000000000002"
	askOnDocument = "7d1c0000-0000-4000-8000-000000000003"
	issueDocument = "7d1c0000-0000-4000-8000-0000000000d1"
	projectNotes  = "7d1c0000-0000-4000-8000-0000000000d2"
	replyByAlice  = "7d1c0000-0000-4000-8000-0000000000c1"
	replyByBob    = "7d1c0000-0000-4000-8000-0000000000c2"
	replyAway     = "7d1c0000-0000-4000-8000-0000000000c3"
)

func seedPersonAnswerOwners(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	for number := 1; number <= 2; number++ {
		seedVersionCountIssue(t, ctx, s, "PANS", fmt.Sprintf("PANS-%d", number), number)
	}
	seedVersionCountIssue(t, ctx, s, "PELSE", "PELSE-1", 1)
	execFixture(t, ctx, s, "seed the documents and asks", `
		with documents as (
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			('`+issueDocument+`', 'PANS-1', 'PANS', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}'),
			('`+projectNotes+`', null, 'PELSE', 'runbook', 'Runbook', 'doc', '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into asks (id, issue_key, artifact_id, author, question)
		select ask.id::uuid, ask.issue_key, documents.id, '{"kind":"session","id":"ses_asker"}', ask.id
		from (values ('`+askOnIssue+`', 'PANS-1', null), ('`+askElsewhere+`', 'PELSE-1', null), ('`+askOnDocument+`', null, '`+projectNotes+`')) ask(id, issue_key, artifact_id)
		left join documents on documents.id::text = ask.artifact_id`)
}

const insertAnswer = `
	insert into events (id, issue_key, seq, type, actor, payload, notify, created_at)
	values (coalesce($1::bigint, nextval(pg_get_serial_sequence('events', 'id'))), 'PANS-2', $2::integer, 'ask.answered', $3::jsonb,
	        jsonb_build_object('id', $4::text, 'answer', jsonb_build_object('user', $5::text, 'at', $6::text)), false,
	        timestamptz '2026-12-01T00:00:00Z' + $2::integer * interval '1 minute')`

const insertReply = `
	insert into comments (id, issue_key, ask_id, author, body, turn)
	values ($1, 'PANS-2', $2, $3::jsonb, 'A reply', 'human')`

func TestPersonAnswersHoldWhatEachWriteLeavesListed(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	seedPersonAnswerOwners(t, s)
	const (
		alice        = `{"kind":"user","id":"alice"}`
		bob          = `{"kind":"user","id":"bob"}`
		first        = "2026-12-01T00:00:00Z"
		second       = "2026-12-01T01:00:00Z"
		throughToken = `{"kind":"user","id":"alice","act":{"session":"ses_agent","token_id":"t1","token_name":"laptop"}}`
	)
	var longestName strings.Builder
	for n := 0; longestName.Len() < 1<<20; n++ {
		fmt.Fprintf(&longestName, "%x", sha256.Sum256([]byte{byte(n), byte(n >> 8)}))
	}
	for _, write := range []struct {
		what, sql string
		args      []any
		listed    int
	}{
		{"an answer", insertAnswer, []any{nil, 1, alice, askOnIssue, "alice", first}, 1},
		{"the answer restored by the same person", insertAnswer, []any{nil, 2, alice, askOnIssue, "alice", first}, 1},
		{"the answer restored by another person", insertAnswer, []any{nil, 3, bob, askOnIssue, "alice", first}, 1},
		{"a lower event id of the answer, written last", insertAnswer, []any{-7, 4, alice, askOnIssue, "alice", first}, 1},
		{"a second answer of the same ask", insertAnswer, []any{nil, 5, throughToken, askOnIssue, "alice", second}, 2},
		{"an answer of a login in another case", insertAnswer, []any{nil, 6, `{"kind":"user","id":"Bob "}`, askOnIssue, "Bob ", second}, 3},
		{"an answer with no time of its own", insertAnswer, []any{nil, 7, bob, askElsewhere, "bob", nil}, 4},
		{"an answer on a project's document", insertAnswer, []any{nil, 8, alice, askOnDocument, "alice", first}, 5},
		{"a session's answer", insertAnswer, []any{nil, 9, `{"kind":"session","id":"ses_agent"}`, askElsewhere, "ses_agent", first}, 5},
		{"two answers and a restored one in one statement", `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'PANS-2', 10 + n, 'ask.answered', '{"kind":"user","id":"carol"}', jsonb_build_object('id', ask, 'answer', jsonb_build_object('user', 'carol', 'at', '2026-12-02T00:00:00Z')), false
			from (values (1, '` + askOnIssue + `'), (2, '` + askElsewhere + `'), (3, '` + askOnIssue + `')) v(n, ask)`, nil, 7},
		{"the publisher's mark on every event", `update events set published_at = now()`, nil, 7},
		{"the lowest event of a restored answer deleted", `delete from events where id = -7`, nil, 7},
		{"the last events of an answer deleted", `delete from events where payload->>'id' = '` + askOnIssue + `' and actor->>'id' = 'carol'`, nil, 6},
		{"an answer's actor and person moved to another login", `
			update events set actor = jsonb_set(actor, '{id}', '"dora"'), payload = jsonb_set(payload, '{answer,user}', '"dora"') where seq = 5`, nil, 6},
		{"an answer moved to another ask", `update events set payload = jsonb_set(payload, '{id}', '"` + askElsewhere + `"') where seq = 5`, nil, 6},
		{"an answer's time moved", `update events set created_at = created_at - interval '1 day' where seq = 6`, nil, 6},
		{"an answer's act taken away", `update events set actor = actor - 'act', payload = jsonb_set(payload, '{answer,act}', 'null') where seq = 5`, nil, 6},
		{"an act that only the answer records", `update events set payload = jsonb_set(payload, '{answer,act}', '{"session":"ses_agent"}') where seq = 5`, nil, 6},
		{"an answer that stops being one", `update events set type = 'ask.edited' where seq = 6`, nil, 5},
		{"an event that becomes an answer", `update events set type = 'ask.answered' where seq = 6`, nil, 6},

		{"a reply", insertReply, []any{replyByAlice, askOnIssue, throughToken}, 7},
		{"another person's reply", insertReply, []any{replyByBob, askOnIssue, bob}, 8},
		{"a reply on a project's document", insertReply, []any{replyAway, askOnDocument, alice}, 9},
		{"a session's reply", insertReply, []any{"7d1c0000-0000-4000-8000-0000000000c4", askOnIssue, `{"kind":"session","id":"ses_agent"}`}, 9},
		{"a person's comment on no ask", `insert into comments (issue_key, author, body) values ('PANS-2', '` + alice + `', 'No ask')`, nil, 9},
		{"a reply that names no login", insertReply, []any{"7d1c0000-0000-4000-8000-0000000000c5", askOnIssue, `{"kind":"user"}`}, 9},
		{"a reply edited", `update comments set body = 'Edited', edited_at = now() where id = '` + replyByAlice + `'`, nil, 9},
		{"a reply deleted, as its route deletes it", `update comments set body = '', deleted_at = now(), deleted_by = '` + alice + `' where id = '` + replyByAlice + `'`, nil, 9},
		{"a reply's author moved to another case", `update comments set author = '{"kind":"user","id":"ALICE"}' where id = '` + replyByAlice + `'`, nil, 9},
		{"a reply's time moved", `update comments set created_at = created_at - interval '1 day' where id = '` + replyByBob + `'`, nil, 9},
		{"a reply moved to another ask", `update comments set ask_id = '` + askElsewhere + `' where id = '` + replyByBob + `'`, nil, 9},
		{"a reply taken off its ask", `update comments set ask_id = null, turn = null where id = '` + replyByBob + `'`, nil, 8},
		{"a comment put on an ask", `update comments set ask_id = '` + askOnIssue + `' where id = '` + replyByBob + `'`, nil, 9},
		{"a reply's row deleted", `delete from comments where id = '` + replyByBob + `'`, nil, 8},

		{"an ask given to an issue's document", `update asks set issue_key = null, artifact_id = '` + issueDocument + `' where id = '` + askOnIssue + `'`, nil, 8},
		{"that document moved to another issue", `update artifacts set issue_key = 'PANS-2' where id = '` + issueDocument + `'`, nil, 8},
		{"that document moved to another project", `update artifacts set issue_key = null, project_key = 'PELSE' where id = '` + issueDocument + `'`, nil, 8},
		{"an ask given to another issue", `update asks set issue_key = 'PANS-2', artifact_id = null where id = '` + askOnIssue + `'`, nil, 8},
		{"an ask with answers alone deleted", `delete from asks where id = '` + askElsewhere + `'`, nil, 5},
		{"the event log reset", `truncate events restart identity cascade`, nil, 2},
		{"an answer after the reset", insertAnswer, []any{nil, 1, alice, askOnIssue, "alice", first}, 3},
		{"an answer through a token whose name fills a request", insertAnswer, []any{nil, 2, strings.Replace(throughToken, "laptop", longestName.String(), 1), askOnIssue, "alice", second}, 4},
		{"every comment truncated, and with them every ask", `truncate comments cascade`, nil, 0},
	} {
		execFixture(t, context.Background(), s, write.what, write.sql, write.args...)
		requirePersonAnswersListed(t, s, write.what, write.listed)
	}

	for _, ask := range []string{"not-an-id", askOnIssue} {
		if _, err := s.Pool.Exec(context.Background(), insertAnswer, nil, 100+len(ask), alice, ask, "alice", first); err != nil {
			t.Errorf("an answer that names the ask %q, which no row holds, is refused: %v", ask, err)
		}
	}
	var kept int
	if err := s.Pool.QueryRow(context.Background(), `select count(*) from person_answers`).Scan(&kept); err != nil || kept != 0 {
		t.Errorf("answers that name no stored ask left %d rows (error %v), want none", kept, err)
	}
}

func TestThePersonAnswersFunctionsRunAsTheirOwnerForTheirTriggersAlone(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	rows, err := s.Pool.Query(context.Background(), `
		select p.oid::regprocedure::text || ' definer=' || p.prosecdef || ' ' || coalesce(array_to_string(p.proconfig, ' '), '') || ' public=' ||
		       exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE')
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosrc ~ '\mperson_answers'
		order by 1`)
	if err != nil {
		t.Fatalf("read the functions that write person_answers: %v", err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the functions that write person_answers: %v", err)
	}
	if len(functions) != 9 {
		t.Errorf("%d functions name person_answers, want the 9 of its migrations: %q", len(functions), functions)
	}
	for _, function := range functions {
		if !strings.HasSuffix(function, " definer=true search_path=pg_catalog, public, pg_temp public=false") {
			t.Errorf("%s: want its owner's rights, that search_path and no EXECUTE for PUBLIC", function)
		}
	}
}

func startPersonAnswersFill(t *testing.T, s *Store) chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	filled := make(chan error, 1)
	wg.Go(func() {
		_, err := FillPersonAnswers(ctx, s.Pool)
		filled <- err
	})
	if ended := testwait.Until(t, "the fill to wait for a lock", func() (bool, bool) {
		if len(filled) == 1 {
			return true, true
		}
		var waits bool
		if err := s.Pool.QueryRow(ctx, `
			select exists (select from pg_locks l join pg_stat_activity a on a.pid = l.pid
			               where not l.granted and a.datname = current_database() and a.query like '%person_answers_keep%')`).Scan(&waits); err != nil {
			t.Fatalf("read whether the fill waits for a lock: %v", err)
		}
		return false, waits
	}); ended {
		t.Fatalf("the fill ended before it waited for a lock: %v", <-filled)
	}
	return filled
}

func TestThePersonAnswersFillWritesWhatWasStoredBeforeTheTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, migrationBefore(t, personAnswersTableVersion))
	seedPersonAnswerOwners(t, s)
	const alice = `{"kind":"user","id":"alice"}`
	answeredAt := func(n int) string { return fmt.Sprintf("2026-12-01T00:%02d:00Z", n) }
	for n := range 4 {
		execFixture(t, ctx, s, "an answer stored before the triggers", insertAnswer, nil, n+1, alice, askOnIssue, "alice", answeredAt(n))
	}
	execFixture(t, ctx, s, "a restored answer stored before the triggers", insertAnswer, nil, 5, alice, askOnIssue, "alice", answeredAt(0))
	execFixture(t, ctx, s, "replies stored before the triggers", `
		insert into comments (issue_key, ask_id, author, body, turn)
		select 'PANS-2', '`+askElsewhere+`', $1::jsonb, 'Reply ' || n, 'human' from generate_series(1, $2) n`, alice, 2*PersonAnswersFillBatch+1)
	listed := 4 + 2*PersonAnswersFillBatch + 1

	migrateAbove(t, s, migrationBefore(t, personAnswersTableVersion), personAnswersDocumentsVersion)
	execFixture(t, ctx, s, "a reply after the triggers", insertReply, replyByAlice, askOnIssue, alice)
	execFixture(t, ctx, s, "a stored answer restored after the triggers", insertAnswer, nil, 6, alice, askOnIssue, "alice", answeredAt(1))
	listed++
	execFixture(t, ctx, s, "a fill that stopped after one batch", `
		select person_answers_keep_replies(array(select id from comments where ask_id = '`+askElsewhere+`' limit $1))`, PersonAnswersFillBatch)

	committed, _ := beginTitlesWrite(t, s, "a restore that commits")
	if _, err := committed.Exec(ctx, insertAnswer, nil, 7, alice, askOnIssue, "alice", answeredAt(2)); err != nil {
		t.Fatalf("restore an answer beside the fill: %v", err)
	}
	filled := startPersonAnswersFill(t, s)
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the restore beside the fill: %v", err)
	}
	if err := testwait.Receive(t, "the fill", filled); err != nil {
		t.Fatalf("FillPersonAnswers: %v", err)
	}
	requirePersonAnswersListed(t, s, "after the fill", listed)

	var vacuums int
	if err := s.Pool.QueryRow(ctx, `select vacuum_count from pg_stat_user_tables where relid = 'person_answers'::regclass`).Scan(&vacuums); err != nil {
		t.Fatalf("read how often the table was vacuumed: %v", err)
	}
	if vacuums != 1 {
		t.Errorf("the fill vacuumed the table %d times, want once, so that a count can read its index alone", vacuums)
	}
	if again, err := FillPersonAnswers(ctx, s.Pool); err != nil || again != 0 {
		t.Errorf("a second fill wrote %d rows (error %v), want none", again, err)
	}
	requirePersonAnswersListed(t, s, "after a second fill", listed)
}

func TestThePersonAnswersFillRunsABatchAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	seedPersonAnswerOwners(t, s)
	const (
		alice = `{"kind":"user","id":"alice"}`
		at    = "2026-12-01T00:00:00Z"
		gate  = `select pg_advisory_xact_lock(hashtext('person answers fill test gate'))`
	)
	for n, ask := range []string{askOnIssue, askElsewhere} {
		execFixture(t, ctx, s, "a stored answer", insertAnswer, nil, n+1, alice, ask, "alice", at)
	}
	execFixture(t, ctx, s, "take the rows of the stored answers away", `delete from person_answers`)
	execFixture(t, ctx, s, "install the fill's gate before its second row", `
		create function test_person_answers_gate() returns trigger language plpgsql as $$
		begin
			if pg_trigger_depth() = 1 and new.ask_id = '`+askElsewhere+`' then
				perform pg_advisory_xact_lock(hashtext('person answers fill test gate'));
				perform set_config('deadlock_timeout', '100ms', true);
			end if;
			return new;
		end $$;
		create trigger test_person_answers_gate before insert on person_answers for each row execute function test_person_answers_gate()`)
	gated, _ := beginTitlesWrite(t, s, "the fill's gate")
	if _, err := gated.Exec(ctx, gate); err != nil {
		t.Fatalf("hold the fill's gate: %v", err)
	}
	writer, writerPID := beginTitlesWrite(t, s, "the write of two answers")
	if _, err := writer.Exec(ctx, `set local deadlock_timeout = '1h'`); err != nil {
		t.Fatalf("leave the deadlock to the fill's backend: %v", err)
	}
	if _, err := writer.Exec(ctx, insertAnswer, nil, 3, alice, askElsewhere, "alice", at); err != nil {
		t.Fatalf("restore the second answer: %v", err)
	}
	filled := startPersonAnswersFill(t, s)
	restored := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, insertAnswer, nil, 4, alice, askOnIssue, "alice", at)
		restored <- err
	}()
	testwait.Eventually(t, "the restore of the first answer to wait for the fill", func() bool { return waitsForALock(t, s, writerPID) })
	if err := gated.Commit(ctx); err != nil {
		t.Fatalf("open the fill's gate: %v", err)
	}
	if err := testwait.Receive(t, "the restore of the first answer", restored); err != nil {
		t.Fatalf("the restore was ended by the deadlock, want the fill's batch: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the write of two answers: %v", err)
	}
	if err := testwait.Receive(t, "the fill", filled); err != nil {
		t.Fatalf("FillPersonAnswers: %v", err)
	}
	requirePersonAnswersListed(t, s, "after the batch ran again", 2)
}
