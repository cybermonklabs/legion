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
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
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

func requireFollowsOfGraph(t *testing.T, database *store.Store, after string) []string {
	t.Helper()
	table, graph := followsIn(t, database.Pool, "ask_followers"), followsIn(t, database.Pool, "ask_follows")
	if !slices.Equal(graph, table) {
		t.Errorf("after %s ask_follows lists\n%s\nand ask_followers\n%s", after, strings.Join(graph, "\n"), strings.Join(table, "\n"))
	}
	return graph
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

func TestOneSourceFactsAskFollowsListWhoTheTableLists(t *testing.T) {
	database := storetest.Open(t)
	seedIssues(t, database)
	facts.LetRowsDiffer(t, database.Pool)
	reader := model.Actor{Kind: "session", ID: "reader"}
	asked := question("Who follows?")
	asked.At = time.Date(2026, 12, 30, 10, 11, 12, 123456000, time.UTC)
	byPerson := question("Who else?")
	byPerson.Author = alice
	first, second := seedAsk(t, database, asked), seedAsk(t, database, byPerson)
	requireFollowsOfGraph(t, database, "two new questions")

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
		listed := requireFollowsOfGraph(t, database, step.name)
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
	const withoutNode = "00000000-0000-4000-8000-000000000001"
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (id, issue_key, author, question) values ($1, 'FLOCK-1', '{"kind":"user","id":"alice"}', 'Who?')`, withoutNode); err != nil {
		t.Fatal(err)
	}
	follow := func(ask, session string) func(*testing.T) {
		return func(t *testing.T) {
			changeFollow(t, database, "a follow", func(ctx context.Context, x transaction) (Following, error) {
				return Follow(ctx, x.unsent, x.lock, ask, session, alice, followLockAt)
			})
		}
	}
	byHand := func(statement string, args ...any) func(*testing.T) {
		return func(t *testing.T) {
			if changed, err := database.Pool.Exec(ctx, statement, args...); err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("%d rows changed, %v", changed.RowsAffected(), err)
			}
		}
	}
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
		{"a session whose id is too long for a node", follow(ask, long), ask, long, true, false},
		{"a question that has no node", follow(withoutNode, "reader"), withoutNode, "reader", true, false},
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

	if !change(Follow) {
		t.Error("the first follow changed nothing")
	}
	byHand(`delete from ask_followers where ask_id = $1::text::uuid and session_id = $2`)
	requireFollowers("a follow whose row is gone", worker.ID, session)
	if !change(Unfollow) {
		t.Error("the unfollow of a session whose row is gone changed nothing")
	}
	byHand(`insert into ask_followers (ask_id, session_id, node_kind, node_address) values ($1::text::uuid, $2, 'ask', $1::text)`)
	requireFollowers("a row whose follow has ended", worker.ID)
	if change(Unfollow) {
		t.Error("the unfollow of a session that has only a row changed the graph")
	}
}

func TestAFollowWritesItsRowAsTheGraphHasIt(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	facts.LetRowsDiffer(t, database.Pool)
	ask := seedAsk(t, database, question("Who follows?"))
	const session = "reader"
	follow := func(what string, changes bool) {
		t.Helper()
		changeFollow(t, database, what, func(ctx context.Context, x transaction) (Following, error) {
			following, err := Follow(ctx, x.unsent, x.lock, ask, session, alice, followLockAt)
			if err == nil && following.Changed != changes {
				t.Errorf("%s: changed is %t, want %t", what, following.Changed, changes)
			}
			if err == nil && !following.Changed {
				err = x.writes.Queue(func(b *store.WriteBatch) error {
					following.QueueCaused(b, graphstore.NoEvent)
					return nil
				})
			}
			return following, err
		})
	}
	read := func(what string) (row string, facts int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select concat_ws(' ', f.node_kind, f.node_address = f.ask_id::text, f.since, f.xmin) from ask_followers f
			                 where f.ask_id = $1::text::uuid and f.session_id = $2), ''),
			       (select count(*) from graph_tuples t where t.from_kind = 'ask' and t.from_id = $1 and t.kind = 'followed_by' and t.to_id = $2)
		`, ask, session).Scan(&row, &facts); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return row, facts
	}

	follow("the first follow", true)
	listed := requireFollowsOfGraph(t, database, "the first follow")
	written, stated := read("the first follow")
	follow("a follow of a session that follows", false)
	if row, facts := read("a follow of a session that follows"); row != written || facts != stated {
		t.Errorf("a follow of a session that follows left the row %q with %d facts, and before it the row was %q with %d", row, facts, written, stated)
	}
	for _, differs := range []struct{ name, statement string }{
		{"a row that is gone", `delete from ask_followers where ask_id = $1::text::uuid and session_id = $2`},
		{"a row of another time", `update ask_followers set since = since - interval '1 day' where ask_id = $1::text::uuid and session_id = $2`},
		{"a row with no node", `update ask_followers set node_kind = null, node_address = null where ask_id = $1::text::uuid and session_id = $2`},
	} {
		if changed, err := database.Pool.Exec(ctx, differs.statement, ask, session); err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows changed, %v", differs.name, changed.RowsAffected(), err)
		}
		follow(differs.name, false)
		if now := requireFollowsOfGraph(t, database, "a follow over "+differs.name); !slices.Equal(now, listed) {
			t.Errorf("a follow over %s: the graph lists %q, and before it %q", differs.name, now, listed)
		}
		if row, facts := read(differs.name); !strings.HasPrefix(row, "ask t ") || facts != stated {
			t.Errorf("a follow over %s left the row %q with %d facts, want the ask's node and %d facts", differs.name, row, facts, stated)
		}
	}

	changeFollow(t, database, "an unfollow", func(ctx context.Context, x transaction) (Following, error) {
		return Unfollow(ctx, x.unsent, x.lock, ask, session, alice, followLockAt)
	})
	if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id, since) values ($1::text::uuid, $2, $3)`, ask, session, followLockAt); err != nil {
		t.Fatal(err)
	}
	follow("a follow over a row whose follow has ended", true)
	if now := requireFollowsOfGraph(t, database, "a follow over a row whose follow has ended"); slices.Equal(now, listed) {
		t.Errorf("a follow after an unfollow lists %q, with the time of the follow that ended", now)
	}
	if row, facts := read("a follow over a row whose follow has ended"); !strings.HasPrefix(row, "ask t ") || facts != stated+2 {
		t.Errorf("a follow over a row whose follow has ended left the row %q with %d facts, want the ask's node and %d facts", row, facts, stated+2)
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

func requireFollowsReadByKey(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	for _, relation := range []string{"asks", "graph_tuples"} {
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, relation); len(unkeyed) > 0 {
			t.Errorf("%s reads all of %s through %s:\n%s", subject, relation, strings.Join(unkeyed, ", "), explaintest.Outline(t, plan))
		}
		reads := 0
		for _, scan := range explaintest.IndexScans(t, plan) {
			if !strings.HasPrefix(scan.Index, relation) {
				continue
			}
			reads++
			if !strings.Contains(scan.Cond, "id = ") {
				t.Errorf("%s reads %s on %q, which names no question and no session:\n%s", subject, scan, scan.Cond, explaintest.Outline(t, plan))
			}
		}
		if reads == 0 {
			t.Errorf("%s reads no index of %s:\n%s", subject, relation, explaintest.Outline(t, plan))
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
				requireFollowsReadByKey(t, subject, plan)
				explaintest.LogPlan(t, subject, plan)
			}
		}
	}
	control := explaintest.AnalyzedPlanUnder(t, ctx, connection, `select ask_id, session_id, since from ask_follows`, nil)
	explaintest.RequireControlFails(t, "the reads", "for every follow", "a read by its key from a read of the whole table", control, func(t testing.TB) {
		requireFollowsReadByKey(t, "the control", control)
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
