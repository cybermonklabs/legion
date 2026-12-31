//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func pairsCostSeed(t *testing.T, database *store.Store, spread bool) {
	session := `'ses-' || case when j = 9 then (i + 1) % 20 else i % 20 end || '-' || ((i / 20) * 7 + j * 503) % 5000`
	if spread {
		session = `'ses-' || (i::bigint * 7919 + j * 10007) % 100000`
	}
	apitest.SeedExec(t, database, "the large copy", `
		insert into projects (key, name, default_assignee) select 'P' || lpad(n::text, 2, '0'), 'Project ' || n, 'alice' from generate_series(0, 19) n on conflict do nothing;
		alter table issues disable trigger user;
		alter table issue_sessions disable trigger user;
		delete from issue_sessions where issue_key like 'P%';
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'P' || lpad((i % 20)::text, 2, '0') || '-' || i, 'P' || lpad((i % 20)::text, 2, '0'), i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'n'
		from generate_series(1, 100000) i on conflict do nothing;
		insert into issue_sessions (issue_key, session_id, first_at, project_key)
		select 'P' || lpad((i % 20)::text, 2, '0') || '-' || i, `+session+`, now(), 'P' || lpad((i % 20)::text, 2, '0')
		from generate_series(1, 100000) i cross join generate_series(0, 9) j on conflict do nothing;
		alter table issue_sessions enable trigger user;
		alter table issues enable trigger user;`)
	apitest.SeedExec(t, database, "statistics", `analyze issues; analyze issue_sessions; analyze session_projects`)
}

const pairsEvents = 5_000_000

func pairsEventsSeed(t *testing.T, database *store.Store) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`set local statement_timeout = 0`,
		`set local session_replication_role = replica`,
		`insert into artifacts (id, slug, name, kind, created_by, project_key)
		 select md5('doc-' || n)::uuid, 'doc-' || n, 'doc-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}', 'P' || lpad((n % 20)::text, 2, '0')
		 from generate_series(0, 19999) n`,
		fmt.Sprintf(`insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, published_at, created_at)
		 select case when n %% 20 <> 0 then 'P' || lpad((k %% 20)::text, 2, '0') || '-' || k end,
		   case when n %% 20 = 0 and n %% 200 <> 0 then md5('doc-' || (n / 20) %% 20000)::uuid end,
		   case when n %% 200 = 0 then 'P' || lpad(((n / 200) %% 20)::text, 2, '0') end,
		   1000 + n, 'pairs.measured',
		   case when n %% 10 < 7 then jsonb_build_object('kind', 'session', 'id', 'ses-' || (n::bigint * 7919) %% 100000) else '{"kind":"user","id":"alice"}' end,
		   '{}', false, now(), now() - n * interval '1 second'
		 from (select n, 1 + n %% 100000 as k from generate_series(1, %d) n) drawn`, pairsEvents),
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement[:min(60, len(statement))], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `set statement_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `vacuum analyze events, artifacts`, pgx.QueryExecModeExec); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `reset statement_timeout`); err != nil {
		t.Fatal(err)
	}
}

func pairsText(t *testing.T, version int) string {
	text, err := store.MigrationText(version)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func pairsApply(t *testing.T, database *store.Store, text string) (time.Duration, int) {
	ctx := context.Background()
	for try := 1; ; try++ {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err = tx.Exec(ctx, "set local statement_timeout = '5min';"+text, pgx.QueryExecModeSimpleProtocol); err == nil {
			if err = tx.Commit(ctx); err == nil {
				return time.Since(began), try
			}
		}
		tx.Rollback(ctx)
		if try == 200 {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func pairsPlan(t *testing.T, database *store.Store, name, statement string) {
	rows, err := database.Pool.Query(context.Background(), "explain "+statement)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		t.Logf("PAIRS plan %s: %s", name, line)
	}
}

func TestPairsFill(t *testing.T) {
	ctx := context.Background()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work", nil)
	apitest.SeedExec(t, rig.Database, "the database before the migrations", `
		drop function issue_sessions_session_projects_inserted() cascade;
		drop function events_session_projects_inserted() cascade;
		delete from session_projects;
		delete from session_projects_filled`)
	began := time.Now()
	pairsCostSeed(t, rig.Database, true)
	pairsEventsSeed(t, rig.Database)
	t.Logf("PAIRS seeded in %v", time.Since(began))

	comments := func(until <-chan struct{}) []time.Duration {
		var times []time.Duration
		for {
			select {
			case <-until:
				slices.Sort(times)
				return times
			default:
			}
			began := time.Now()
			if got := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "While the migration runs."}); got.Code != http.StatusCreated {
				t.Errorf("a comment beside the migration: %d %s", got.Code, got.Body)
			}
			times = append(times, time.Since(began))
		}
	}
	beside := func(name string, run func()) {
		stop, times := make(chan struct{}), make(chan []time.Duration)
		go func() { times <- comments(stop) }()
		run()
		close(stop)
		got := <-times
		t.Logf("PAIRS comments beside %s: n=%d median=%v longest=%v", name, len(got), got[len(got)/2], got[len(got)-1])
	}
	beside("nothing, for 5 s", func() { time.Sleep(5 * time.Second) })
	beside("the triggers", func() {
		took, tries := pairsApply(t, rig.Database, pairsText(t, sessionProjectsMigrations[0]))
		t.Logf("PAIRS the triggers: %v, try %d", took, tries)
	})
	text := pairsText(t, sessionProjectsMigrations[1])
	fill := text[strings.Index(text, "insert into public.session_projects (session_id"):strings.LastIndex(text, "insert into public.session_projects_filled")]
	pairsPlan(t, rig.Database, "of the fill", fill)
	pairsPlan(t, rig.Database, "of the fill without the || ''", strings.ReplaceAll(fill, " || ''", ""))
	beside("the fill", func() {
		took, tries := pairsApply(t, rig.Database, text)
		t.Logf("PAIRS the fill and the row: %v, try %d", took, tries)
	})
	var events, apart, sessions, pairs int
	if err := rig.Database.Pool.QueryRow(ctx, `select (select count(*) from events), (select count(*) from events where issue_key is null), (select count(*) from issue_sessions), (select count(*) from session_projects)`).Scan(&events, &apart, &sessions, &pairs); err != nil {
		t.Fatal(err)
	}
	t.Logf("PAIRS %d events, %d of them outside an issue, %d rows of issue_sessions, %d pairs", events, apart, sessions, pairs)
}

func TestPairsRequests(t *testing.T) {
	live, sent := true, []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issues := make([]string, 500)
	for index := range issues {
		issues[index] = rig.Issue(t, apitest.BrokerTestProject, fmt.Sprintf("Work %d", index), nil)
	}
	t.Logf("PAIRS requests begin")

	comment := func(issue, session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Measured.", "actor": map[string]any{"kind": "session", "id": session}})
	}
	made := 0
	kinds := []struct {
		name string
		send func(int) *httptest.ResponseRecorder
	}{
		{"a comment, its pair known", func(n int) *httptest.ResponseRecorder {
			return comment(issues[n%len(issues)], fmt.Sprintf("ses-known-%d", n%len(issues)))
		}},
		{"a comment, its pair new", func(n int) *httptest.ResponseRecorder {
			made++
			return comment(issues[n%len(issues)], fmt.Sprintf("ses-new-%d", made))
		}},
		{"a direct message", func(n int) *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{"body": "Measured.", "delivery": "btw"}, "alice")
			request.Header.Set("Idempotency-Key", uuid.NewString())
			return rig.Serve(request)
		}},
	}
	const samples, block = 5000, 50
	for _, kind := range kinds {
		for n := range 200 {
			if got := kind.send(n); got.Code >= 300 {
				t.Fatalf("%s: %d %s", kind.name, got.Code, got.Body)
			}
		}
		times := map[bool][]time.Duration{}
		for round := range 2 * samples / block {
			with := (round+round/2)%2 == 0
			word := "disable"
			if with {
				word = "enable"
			}
			apitest.SeedExec(t, rig.Database, word, `alter table events `+word+` trigger events_session_projects_inserted; alter table issue_sessions `+word+` trigger issue_sessions_session_projects_inserted`)
			for n := range block {
				began := time.Now()
				got := kind.send(round*block + n)
				took := time.Since(began)
				if got.Code >= 300 {
					t.Fatalf("%s: %d %s", kind.name, got.Code, got.Body)
				}
				times[with] = append(times[with], took)
			}
		}
		for _, with := range []bool{false, true} {
			slices.Sort(times[with])
			t.Logf("PAIRS cost of %s: with=%t n=%d median=%v p95=%v", kind.name, with, len(times[with]), times[with][len(times[with])/2], times[with][len(times[with])*95/100])
		}
	}
	var pairs int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from session_projects where session_id like 'ses-new-%'`).Scan(&pairs); err != nil {
		t.Fatal(err)
	}
	t.Logf("PAIRS new pairs written: %d", pairs)
}
