package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

// Throwaway: what the judge of the answers costs for an agent with some hundred deliveries whose claims have ended.
func TestZZAnswersCost(t *testing.T) {
	scene := newWriterScene(t)
	const issues, comments, history = 40, 10, 5000
	keys := make([]string, issues)
	for index := range keys {
		keys[index] = scene.issue(t, brokerTestProject, fmt.Sprintf("A long history %d", index), nil)
	}
	for _, key := range keys[:10] {
		scene.write(t, openCredential, http.MethodPost, "/api/v1/issues/"+key+"/claim", nil)
		posts := *scene.posts
		posts.issue = key
		for index := range 10 {
			posts.answer(t, posts.ask(t, "session-of-another-agent", fmt.Sprintf("Question %d of %s?", index, key)), []string{"Postgres"}, "Postgres", nil)
		}
	}
	scene.posts.publishOutbox(t)
	for _, key := range keys[:10] {
		scene.write(t, openCredential, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil)
	}
	awaitBackgroundWrites(t, scene.served)
	actor := `{"kind":"session","id":"` + readShown + `","project":"` + brokerTestProject + `"}`
	if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{"set local session_replication_role = replica", "set local statement_timeout = 0"} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(t.Context(), `create temp table said on commit drop as
			select k.key, gen_random_uuid() as id, now() - interval '40 hours' + n * interval '3 hours' as at
			from unnest($1::text[]) k(key), generate_series(1, $2::int) n`, keys, comments); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into comments (id, issue_key, project_key, author, body, created_at)
			select id, key, $1, '{"kind":"user","id":"alice"}', 'A word on ' || key, at from said`, brokerTestProject); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `
			with written as (
				select k.key, now() - n * interval '7 minutes' as at,
					case n % 100 when 0 then 'issue.claimed' when 1 then 'issue.released' when 2 then 'issue.updated' else 'comment.created' end as type,
					case n % 100
						when 0 then jsonb_build_object('key', k.key, 'claim', jsonb_build_object('at', now(), 'actor', '{"kind":"session","id":"session-of-the-past"}'::jsonb))
						when 1 then jsonb_build_object('key', k.key, 'claim', null)
						when 2 then (select e.payload from events e where e.issue_key = k.key and e.type = 'issue.created')
						else jsonb_build_object('id', gen_random_uuid(), 'body', repeat('A line of history. ', 20), 'author', '{"kind":"user","id":"alice"}'::jsonb) end as payload,
					'{"kind":"user","id":"alice"}'::jsonb as actor, '{}'::text[] as destinations
				from unnest($1::text[]) k(key), generate_series(500, $2::int + 500) n
				union all
				select key, at, 'comment.created', jsonb_build_object('id', id, 'body', 'A word on ' || key, 'issue_key', key, 'author', '{"kind":"user","id":"alice"}'::jsonb),
					'{"kind":"user","id":"alice"}', array[$3::text] from said
				union all
				select key, now() - interval '44 hours', 'issue.claimed', jsonb_build_object('key', key, 'claim', jsonb_build_object('at', now(), 'actor', $4::jsonb)), $4::jsonb, '{}'
				from unnest($1::text[]) k(key)
				union all
				select key, now() - interval '1 hour', 'issue.released', jsonb_build_object('key', key, 'claim', null), $4::jsonb, '{}'
				from unnest($1::text[]) k(key)
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations, subject_project, target_project_keys, target_owner_required, target_parties)
			select key, 1000 + row_number() over (partition by key order by at), type, actor, payload, false, at, at, destinations, $5, '{}', false, '{}'
			from written order by at`, keys, history, contracts.LegacyAgentSubject(readShown), actor, brokerTestProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedExec(t, scene.database, "statistics", "analyze")
	scene.makePrivate(t)

	insider := scene.asCaller(t, model.BrowserActor(brokerTestPerson))
	member, err := scene.served.requestViewer(insider)
	if err != nil {
		t.Fatal(err)
	}
	outsider := scene.asCaller(t, model.BrowserActor(followerReaders[0].login))
	viewer, err := scene.served.requestViewer(outsider)
	if err != nil {
		t.Fatal(err)
	}
	pool, since := scene.served.deps.Store.Pool, time.Now().Add(-72*time.Hour)
	measure := func(name string, run func() int) {
		t.Helper()
		var took []time.Duration
		rows := 0
		for range 40 {
			began := time.Now()
			rows = run()
			took = append(took, time.Since(began))
		}
		slices.Sort(took)
		t.Logf("COST %-58s %4d rows: least %8.2f ms, median %8.2f ms, ninth decile %8.2f ms", name, rows,
			float64(took[0].Microseconds())/1000, float64(took[len(took)/2].Microseconds())/1000, float64(took[len(took)*9/10].Microseconds())/1000)
	}
	list := func(ctx context.Context, viewer model.Viewer, judge sessionanswers.Judge) func() int {
		return func() int {
			items, err := sessionanswers.List(ctx, pool, viewer, judge, readShown, since, false)
			if err != nil {
				t.Fatal(err)
			}
			return len(items)
		}
	}
	for range 2 {
		measure("a member of the private project", list(insider, member, answerTies(member, readShown)))
		measure("an outsider, policies on, without the judge", list(outsider, viewer, nil))
		measure("an outsider, policies on, with the judge", list(outsider, viewer, answerTies(viewer, readShown)))
	}

	items, err := sessionanswers.List(outsider, pool, viewer, nil, readShown, since, false)
	if err != nil {
		t.Fatal(err)
	}
	var refs []model.SessionAnswerRef
	for _, item := range items {
		refs = append(refs, model.SessionAnswerRef{Kind: item.Kind, ID: item.ID})
	}
	ctx := withHeldViewer(asof.WithoutCut(outsider), viewer)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	judged := answerItemsOf(refs)
	measure("step 1: present rows", func() int {
		judged = answerItemsOf(refs)
		check(readPresentReasons(ctx, pool, viewer, readShown, judged))
		return len(judged)
	})
	follows, err := readFollowReasons(ctx, pool, readShown, judged)
	check(err)
	measure("step 2: follows of today", func() int {
		_, err := readFollowReasons(ctx, pool, readShown, judged)
		check(err)
		return len(judged)
	})
	var commentIDs []string
	for _, item := range judged {
		if item.kind == answerPostComment {
			commentIDs = append(commentIDs, item.ref.ID)
		}
	}
	measure("  of it: threads", func() int {
		_, err := threadFollowReasons(ctx, pool, commentIDs, nil)
		check(err)
		return len(commentIDs)
	})
	measure("step 3: what stood at the events", func() int {
		for _, item := range judged {
			item.explained = false
		}
		check(readPastReasons(ctx, pool, readShown, judged, follows))
		return len(judged)
	})
	measure("  of it: events, routes and claims", func() int {
		moments, err := queryAnswerItems[answerMoment](ctx, pool, answerMomentsQuery, readShown, judged)
		check(err)
		return len(moments)
	})
	for name, statement := range map[string]string{"FACTS": answerFactsQuery, "MOMENTS": answerMomentsQuery} {
		rows, err := pool.Query(ctx, "explain (analyze, buffers, settings) "+statement, readShown,
			idsOfPosts(judged, answerPostAsk), idsOfPosts(judged, answerPostComment), idsOfPosts(judged, answerPostMessage))
		check(err)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		check(err)
		for _, line := range lines {
			t.Logf("PLAN %s %.230s", name, line)
		}
	}
}
