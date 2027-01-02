//go:build testhooks

package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func followsIn(t *testing.T, q store.Queryer, relation string) []string {
	t.Helper()
	var follows []string
	if err := q.QueryRow(context.Background(), `
		select coalesce(array_agg(session_id || ' follows ' || ask_id || ' since ' || since order by session_id, ask_id), '{}')
		from `+relation).Scan(&follows); err != nil {
		t.Fatalf("read who follows what from %s: %v", relation, err)
	}
	return follows
}

func changeFollow(t *testing.T, database *store.Store, what string, change func(context.Context, transaction) (Following, error)) {
	t.Helper()
	x := begin(t, database)
	following, err := change(context.Background(), x)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if following.Changed {
		x.wrote(Ask{}, following.Event(), nil)
	}
	x.commit()
}

func TestOneSourceFactsAskFollowsListWhoFollows(t *testing.T) {
	database := storetest.Open(t)
	seedIssues(t, database)
	facts.LetRowsDiffer(t, database.Pool)
	reader := model.Actor{Kind: "session", ID: "reader"}
	asked := question("Who follows?")
	asked.At = time.Date(2026, 12, 30, 10, 11, 12, 123456000, time.UTC)
	byPerson := question("Who else?")
	byPerson.Author = alice
	first, second := seedAsk(t, database, asked), seedAsk(t, database, byPerson)
	if listed, want := followsIn(t, database.Pool, "ask_follows"), []string{"worker follows " + first + " since 2026-12-30 10:11:12.123456+00"}; !slices.Equal(listed, want) {
		t.Errorf("after two new questions ask_follows lists %q, want the session that asked, since it asked: %q", listed, want)
	}

	follow := func(ask string) func(context.Context, transaction) (Following, error) {
		return func(ctx context.Context, x transaction) (Following, error) {
			return Follow(ctx, x.unsent, x.lock, ask, reader.ID, alice, followLockAt)
		}
	}
	unfollow := func(session string) func(context.Context, transaction) (Following, error) {
		return func(ctx context.Context, x transaction) (Following, error) {
			return Unfollow(ctx, x.unsent, x.lock, first, session, alice, followLockAt)
		}
	}
	var before []string
	for _, step := range []struct {
		name    string
		change  func(context.Context, transaction) (Following, error)
		follows []string
		moves   bool
	}{
		{"a follow", follow(first), []string{"reader " + first, "worker " + first}, true},
		{"a follow of a session that follows", follow(first), []string{"reader " + first, "worker " + first}, false},
		{"an unfollow", unfollow(reader.ID), []string{"worker " + first}, true},
		{"a follow after the unfollow", follow(first), []string{"reader " + first, "worker " + first}, true},
		{"a second unfollow", unfollow(reader.ID), []string{"worker " + first}, true},
		{"a second follow after an unfollow", follow(first), []string{"reader " + first, "worker " + first}, true},
		{"an unfollow of the author", unfollow(worker.ID), []string{"reader " + first}, true},
		{"a follow by a reply", func(ctx context.Context, x transaction) (Following, error) {
			return FollowAuthor(ctx, x.unsent, x.lock, second, worker, followLockAt)
		}, []string{"reader " + first, "worker " + second}, true},
	} {
		changeFollow(t, database, step.name, step.change)
		listed := followsIn(t, database.Pool, "ask_follows")
		var follows []string
		for _, follow := range listed {
			relation, _, _ := strings.Cut(follow, " since ")
			follows = append(follows, strings.Replace(relation, " follows ", " ", 1))
		}
		if !slices.Equal(follows, step.follows) {
			t.Errorf("after %s ask_follows lists %q, want %q", step.name, follows, step.follows)
		}
		if moved := !slices.Equal(listed, before); before != nil && moved != step.moves {
			t.Errorf("after %s ask_follows lists %q, and before it %q", step.name, listed, before)
		}
		before = listed
	}
}

func TestOneSourceFactsAskFollowsFollowTheGraphWhereTheTableDiffers(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	facts.LetRowsDiffer(t, database.Pool)
	ask := seedAsk(t, database, question("Who follows?"))
	byHand := func(statement string, args ...any) func(*testing.T) {
		return func(t *testing.T) {
			if changed, err := database.Pool.Exec(ctx, statement, args...); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("%d rows changed, %v", changed.RowsAffected(), err)
			}
		}
	}
	const row = `insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::text::uuid, $2, 'ask', $1::text)`
	byHand(row, ask, worker.ID)(t)
	long := strings.Repeat("s", graphstore.MaxAddressBytes+1)
	for _, change := range []struct {
		name                         string
		make                         func(*testing.T)
		ask, session                 string
		listedByTable, listedByGraph bool
	}{
		{"a session whose node is gone", byHand(`update graph_nodes set state = 'gone' where kind = 'session' and id = $1`, worker.ID),
			ask, worker.ID, true, true},
		{"a session whose node is missing", byHand(`delete from graph_nodes where kind = 'session' and id = $1`, worker.ID),
			ask, worker.ID, true, true},
		{"a session whose id is too long for a node", byHand(row, ask, long), ask, long, true, false},
		{"a follow that the graph has ended", byHand(`
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, false
			from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_id = $2`, ask, worker.ID),
			ask, worker.ID, true, false},
	} {
		t.Run(change.name, func(t *testing.T) {
			change.make(t)
			follows := change.session + " follows " + change.ask + " since "
			for relation, listed := range map[string]bool{"ask_followers": change.listedByTable, "ask_follows": change.listedByGraph} {
				if got := slices.ContainsFunc(followsIn(t, database.Pool, relation), func(follow string) bool {
					return strings.HasPrefix(follow, follows)
				}); got != listed {
					t.Errorf("%s lists the follow: %t, want %t", relation, got, listed)
				}
			}
		})
	}
}

func TestFollowFromTheGraph(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	facts.LetRowsDiffer(t, database.Pool)
	ask := seedAsk(t, database, question("Who follows?"))
	const session = "reader"
	change := func(make func(context.Context, *Unsent, store.OwnerLock, string, string, model.Actor, time.Time) (Following, error)) bool {
		t.Helper()
		x := begin(t, database)
		following, err := make(ctx, x.unsent, x.lock, ask, session, alice, followLockAt)
		if err != nil {
			t.Fatal(err)
		}
		if following.Changed {
			x.wrote(Ask{}, following.Event(), nil)
		}
		x.commit()
		return following.Changed
	}
	requireFollowers := func(when string, want ...string) {
		t.Helper()
		follows, err := FollowsUnchecked(ctx, database.Pool, ask, session)
		if err != nil {
			t.Fatal(err)
		}
		if wanted := slices.Contains(want, session); follows != wanted {
			t.Errorf("%s: the session follows the question: %t, want %t", when, follows, wanted)
		}
		alone, err := FollowersUnchecked(ctx, database.Pool, ask)
		if err != nil {
			t.Fatal(err)
		}
		var queued []model.AskFollower
		b := &pgx.Batch{}
		QueueFollowersUnchecked(b, ask, &queued)
		histories := (&Reads{db: database.Pool}).QueueHistoriesUnchecked(ctx, b, []string{ask}, false)
		if err := database.Pool.SendBatch(ctx, b).Close(); err != nil {
			t.Fatal(err)
		}
		var shared []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(f.session_id order by f.since, f.session_id), '{}') from `+
			rows.FollowersUnchecked+` f where f.ask_id = $1`, ask).Scan(&shared); err != nil {
			t.Fatal(err)
		}
		for read, listed := range map[string][]string{
			"the read of one question": followerSessions(alone), "the read in a batch": followerSessions(queued),
			"the read of its history": followerSessions(histories()[ask].Followers), "the select that the lists share": shared,
		} {
			if !slices.Equal(listed, want) {
				t.Errorf("%s: %s lists %q, want %q", when, read, listed, want)
			}
		}
	}
	byHand := func(statement string) {
		t.Helper()
		if changed, err := database.Pool.Exec(ctx, statement, ask, session); err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows changed, %v", statement, changed.RowsAffected(), err)
		}
	}

	since := func() time.Time {
		t.Helper()
		var since time.Time
		if err := database.Pool.QueryRow(ctx, `select since from ask_follows where ask_id = $1::text::uuid and session_id = $2`, ask, session).Scan(&since); err != nil {
			t.Fatal(err)
		}
		return since
	}

	if !change(Follow) {
		t.Error("the first follow changed nothing")
	}
	requireFollowers("a follow that has no row", worker.ID, session)
	first := since()
	if change(Follow) {
		t.Error("the follow of a session that follows changed the graph")
	}
	if !change(Unfollow) {
		t.Error("the unfollow of a session that has no row changed nothing")
	}
	byHand(`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::text::uuid, $2, 'ask', $1::text)`)
	requireFollowers("a row whose follow has ended", worker.ID)
	if change(Unfollow) {
		t.Error("the unfollow of a session that has only a row changed the graph")
	}
	if !change(Follow) {
		t.Error("the follow of a session that has only a row changed nothing")
	}
	requireFollowers("a follow after an unfollow", worker.ID, session)
	if again := since(); !again.After(first) {
		t.Errorf("the follow after an unfollow counts since %s, and the follow that ended since %s", again, first)
	}
}

func followerSessions(followers []model.AskFollower) []string {
	sessions := make([]string, len(followers))
	for index, follower := range followers {
		sessions[index] = follower.SessionID
	}
	return sessions
}

func TestOneSourceFactsAskFollowsReadEachFollowOfASessionAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	const follows, pagesForEach = 400, 20
	for _, statement := range []string{
		`alter table asks disable trigger user`,
		`with asked as materialized (select gen_random_uuid() as id, n from generate_series(1, 2000) n),
		 made as (insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
			select 'ask', id::text, 'ask', 'project', 'live', 'FLOCK', now(), '{"kind":"user","id":"alice"}', 0 from asked)
		 insert into asks (id, issue_key, author, created_at, question, node_kind, node_address)
		 select id, 'FLOCK-1', '{"kind":"user","id":"alice"}', now(), 'question ' || n, 'ask', id::text from asked`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		 select 'ask', k.id::text, said.kind, said.to_kind, said.to_kind || ' ' || k.n, now(), '{"kind":"user","id":"alice"}', 0
		 from (select id, row_number() over (order by question) as n from asks) k,
		      (values ('followed_by', 'session'), ('answered_by', 'person')) said (kind, to_kind)`,
		`analyze asks, graph_tuples`,
		fmt.Sprintf(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		 select 'ask', id::text, 'followed_by', 'session', 'reader', now(), '{"kind":"user","id":"alice"}', 0
		 from (select id from asks order by question limit %d) k`, follows),
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	pages := func(relation string) float64 {
		t.Helper()
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, `select ask_id from `+relation+` where session_id = 'reader'`, nil)
		explaintest.LogPlan(t, relation, plan)
		top := explaintest.Nodes(t, plan)[0]
		if top.Rows != follows {
			t.Fatalf("%s lists %v follows of the session, want %d", relation, top.Rows, follows)
		}
		return (top.SharedHitBlocks + top.SharedReadBlocks) / follows
	}
	if read := pages("ask_follows"); read > pagesForEach {
		t.Errorf("ask_follows reads %v pages for each follow of a session, want at most %d", read, pagesForEach)
	}
	if read := pages(`(
		select asked.id as ask_id, fact.to_id as session_id
		from asks asked join graph_tuples fact on fact.from_id = asked.id::text and asked.id = fact.from_id::uuid
		where fact.from_kind = 'ask' and fact.kind = 'followed_by' and fact.to_kind = 'session' and fact.asserted
		  and not exists (select from graph_tuples newer
		    where newer.from_kind = 'ask' and newer.from_id = fact.from_id and newer.kind = 'followed_by'
		      and newer.to_kind = 'session' and newer.to_id = fact.to_id and newer.seq > fact.seq)
	) follows`); read <= pagesForEach {
		t.Errorf("a lookup of the newest fact by the session reads %v pages for each follow, so %d pages do not tell it from ask_follows", read, pagesForEach)
	}
}

func letPoliciesHoldAsksAndFacts(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range []string{"asks", "graph_tuples"} {
		rule, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, "", store.RowSecurityViewer{
			Projects: "(select public.dispatch_viewer_projects())",
			Open:     "(select public.dispatch_viewer_open())",
			Parties:  "(select public.dispatch_viewer_parties())",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(context.Background(), `
			alter table `+table+` enable row level security;
			create policy viewer on `+table+` to dispatch_app using (`+rule+`)`); err != nil {
			t.Fatalf("protect %s: %v", table, err)
		}
	}
}

func TestOneSourceFactsAskFollowsReadTheirQuestionOrTheirSessionAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	letPoliciesHoldAsksAndFacts(t, database)
	for _, statement := range []string{
		`alter table asks disable trigger user`,
		`alter table graph_tuples disable trigger user`,
		`insert into asks (issue_key, author, question, project_key)
		 select 'FLOCK-1', '{"kind":"user","id":"alice"}', 'question ' || n, 'FLOCK' from generate_series(1, 5000) n`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted,
		                           project_key, target_project_keys, target_owner_required, target_parties)
		 select 'ask', k.id::text, 'followed_by', 'session', 'follower-' || (n * 7 + s * 13) % 400, now(), '{"kind":"user","id":"alice"}', 0, true,
		        'FLOCK', '{}', false, '{}'
		 from (select id, row_number() over (order by question) as n from asks) k, generate_series(1, 2) s`,
		`analyze asks, graph_tuples`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var questions, nobody []string
	if err := database.Pool.QueryRow(ctx, `
		select (select array_agg(id::text) from (select id from asks order by question limit 20) k),
		       (select array_agg('nobody-' || n) from generate_series(1, 100) n)`).Scan(&questions, &nobody); err != nil {
		t.Fatal(err)
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	list := func(values []string) string { return "'{" + strings.Join(values, ",") + "}'" }
	for _, login := range []struct {
		name     string
		settings []string
	}{
		{"owner", nil},
		{"server", []string{"set local role dispatch_app", "set local dispatch.viewer_sees = 'FLOCK'"}},
	} {
		for _, read := range []struct {
			name, statement, parameter, literal string
			argument                            any
		}{
			{"question", `select session_id, since from ask_follows where ask_id = $1::text::uuid`, "text", "'" + questions[0] + "'", questions[0]},
			{"questions", `select ask_id, session_id, since from ask_follows where ask_id = any($1::uuid[])`, "uuid[]", list(questions), questions},
			{"list", rows.FollowersOfUnchecked("$1::uuid[]"), "uuid[]", list(questions), questions},
			{"inbox", `with page_asks as materialized (select $1::uuid[] as ids)
				select array(select row(f.*) from (` + rows.FollowersOfUnchecked(`(select ids from page_asks)::uuid[]`) + `) f)`, "uuid[]", list(questions), questions},
			{"recipients", recipients.Followers(rows.FollowersUnchecked, "$1::uuid[]"), "uuid[]", list(questions), questions},
			{"session", `select ask_id from ask_follows where session_id = $1`, "text", "'follower-7'", "follower-7"},
			{"unknown", `
				select asked.id from unnest($1::text[]) asked (id)
				where asked.id = '' or exists (select from ask_follows f where f.session_id = asked.id)`, "text[]", list(nobody), nobody},
		} {
			for mode, plan := range map[string]json.RawMessage{
				"custom": explaintest.AnalyzedPlanUnder(t, ctx, connection, read.statement, login.settings, read.argument),
				"generic": explaintest.AnalyzedGenericPlan(t, ctx, connection, "ask_follows_"+login.name+"_"+read.name, read.statement,
					[]string{read.parameter}, []string{read.literal}, login.settings...),
			} {
				subject := fmt.Sprintf("the %s plan of the %s's read by %s", mode, login.name, read.name)
				requireReadByID(t, subject, plan, "asks", "graph_tuples")
				explaintest.LogPlan(t, subject, plan)
			}
		}
	}
	control := explaintest.AnalyzedPlanUnder(t, ctx, connection, `select ask_id, session_id, since from ask_follows`, nil)
	explaintest.RequireControlFails(t, "the reads", "for every follow", "a read by its key from a read of the whole table", control, func(t testing.TB) {
		requireReadByID(t, "the control", control, "asks", "graph_tuples")
	})
}

func TestOneSourceFactsAskFollowsPassOverAFactOfNoQuestion(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	ask := seedAsk(t, database, question("Who follows?"))
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('ask', 'word', 'followed_by', 'session', $1, now(), '{}', 0)`, worker.ID); err != nil {
		t.Fatal(err)
	}
	for _, read := range []struct {
		name, from string
		arguments  []any
	}{
		{"by the question", `ask_follows where ask_id = $1`, []any{ask}},
		{"by the session", `ask_follows where session_id = $1`, []any{worker.ID}},
		{"as a whole", `ask_follows`, nil},
		{"beside the table", `ask_followers full join ask_follows using (ask_id, session_id)`, nil},
	} {
		for _, path := range []string{"enable_nestloop", "enable_hashjoin", "enable_seqscan"} {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var asks string
			if _, err = tx.Exec(ctx, `set local `+path+` = off`); err == nil {
				err = tx.QueryRow(ctx, `select coalesce(string_agg(ask_id::text, ' '), '') from `+read.from, read.arguments...).Scan(&asks)
			}
			_ = tx.Rollback(ctx)
			if err != nil || asks != ask {
				t.Errorf("a read %s without %s lists %q, %v, want %q alone", read.name, path, asks, err, ask)
			}
		}
	}
}

type recordedTx struct{ *explaintest.RecordedTx }

func (t recordedTx) Unwrapped() pgx.Tx { return t.Tx }

func TestTheReadOfOneFollowReadsTheFactsOfItsQuestionAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	const factsOfOneQuestion = 5
	firstFollow := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	analyze := func() {
		t.Helper()
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze asks, graph_tuples`); err != nil {
			t.Fatalf("analyze: %v", err)
		}
	}
	seed := func(statement string, args ...any) {
		t.Helper()
		if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, statement, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const fact = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) `
	seed(`alter table asks set (autovacuum_enabled = false)`)
	seed(`alter table graph_tuples set (autovacuum_enabled = false)`)
	seed(`insert into asks (id, issue_key, author, question, project_key)
		select md5('question ' || n)::uuid, 'FLOCK-1', '{"kind":"user","id":"alice"}', 'question ' || n, 'FLOCK' from generate_series(1, 3000) n`)
	seed(fact + `
		select 'ask', md5('question ' || 1 + n % 3000)::uuid::text, 'followed_by', 'session', 'session-' || n % 1000, now(), '{}', 0, true
		from generate_series(1, 6000) n`)
	seed(fact + `
		select 'comment', md5('comment ' || n)::uuid::text, 'authored_by', 'session', 'session-' || n % 3000, now(), '{}', 0, true
		from generate_series(1, 20000) n`)
	analyze()
	seed(fact+`
		select 'ask', md5('question ' || n)::uuid::text, 'followed_by', 'session', 'busy', $1::timestamptz + change * interval '1 minute', '{}', 0, change <> 2
		from generate_series(1, 600) n, generate_series(1, 3) change
		where change = 1 or change = 2 and n % 3 = 0 or change = 3 and n % 9 = 0
		order by change`, firstFollow)
	seed(fact+`
		values ('ask', md5('question 1')::uuid::text, 'followed_by', 'session', 'lone', $1::timestamptz + interval '1 minute', '{}', 0, true)`, firstFollow)

	sent := recordedTx{&explaintest.RecordedTx{Tx: beginLocked(t, database)}}
	lock := holdOwner(t, sent, store.IssueOwner("FLOCK-1"))
	unsent := NewUnsent(writequeue.New(sent, writequeue.Hooks{}), text.Origins{})
	type read struct {
		name      string
		statement explaintest.Statement
	}
	var reads []read
	for _, follow := range []struct {
		name, session string
		question      int
		held          bool
	}{
		{"one of hundreds of follows", "busy", 1, true},
		{"one of hundreds that has ended", "busy", 3, false},
		{"one of hundreds that began again", "busy", 9, true},
		{"no follow of a session with hundreds", "busy", 2000, false},
		{"the one follow of a session", "lone", 1, true},
		{"no follow of a session with one", "lone", 2, false},
	} {
		var ask string
		if err := sent.QueryRow(ctx, `select id::text from asks where question = 'question ' || $1::int`, follow.question).Scan(&ask); err != nil {
			t.Fatal(err)
		}
		sent.Sent = nil
		row, err := unsent.follower(ctx, lock, ask, follow.session)
		if err != nil {
			t.Fatal(err)
		}
		if row.held != follow.held {
			t.Errorf("%s: the write reads that the session follows the question: %t, want %t", follow.name, row.held, follow.held)
		}
		follows, err := FollowsUnchecked(ctx, sent, ask, follow.session)
		if err != nil {
			t.Fatal(err)
		}
		if follows != follow.held {
			t.Errorf("%s: the session follows the question: %t, want %t", follow.name, follows, follow.held)
		}
		if len(sent.Sent) != 2 {
			t.Fatalf("%s: the two reads sent %d statements, want 2", follow.name, len(sent.Sent))
		}
		reads = append(reads, read{"the read before a write of " + follow.name, sent.Sent[0]}, read{"the read alone of " + follow.name, sent.Sent[1]})
	}
	question, session := reads[0].statement.Args[0], reads[0].statement.Args[1]
	view := explaintest.Statement{SQL: `select from ask_follows where ask_id = $1::uuid and session_id = $2`, Args: []any{question, session}}

	plan := func(statement explaintest.Statement, mode string) json.RawMessage {
		t.Helper()
		return explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
	}
	requireFactsOfOneQuestion := func(t testing.TB, subject string, plan json.RawMessage) {
		t.Helper()
		var facts float64
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Node.Relation == "graph_tuples" {
				facts += scan.RowsRead
			}
		}
		if facts > factsOfOneQuestion {
			t.Errorf("%s reads %.0f facts, and its question has at most %d:\n%s", subject, facts, factsOfOneQuestion, explaintest.Outline(t, plan))
		}
	}
	for _, statistics := range []string{"stale", "fresh"} {
		if statistics == "fresh" {
			analyze()
		}
		for _, mode := range explaintest.PlanCacheModes {
			for _, read := range reads {
				subject := fmt.Sprintf("%s under %s with %s statistics", read.name, mode, statistics)
				found := plan(read.statement, mode)
				requireFactsOfOneQuestion(t, subject, found)
				explaintest.LogPlan(t, subject, found)
			}
			if statistics == "fresh" {
				continue
			}
			control := plan(view, mode)
			explaintest.LogPlan(t, "ask_follows under "+mode, control)
			explaintest.RequireControlFails(t, "the read of one follow under "+mode, "through ask_follows", "a read of one question from a read of a session", control, func(t testing.TB) {
				requireFactsOfOneQuestion(t, "the control", control)
			})
		}
	}
}
