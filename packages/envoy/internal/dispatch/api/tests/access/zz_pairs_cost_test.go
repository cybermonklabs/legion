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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pairsEarlierFill = `insert into public.session_projects (session_id, project_key)
select worked.session_id, worked.project_key
  from (select distinct session_id, split_part(issue_key, '-', 1) as project_key
          from public.issue_sessions
         where session_id <> '') worked
  join public.projects project on project.key = worked.project_key
 where not exists (
   select from public.session_projects recorded
    where recorded.session_id = worked.session_id and recorded.project_key = worked.project_key)`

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

func pairsCostMigrate(t *testing.T, rig *testserver.PrivateProjectRig, issue string) {
	ctx := context.Background()
	apitest.SeedExec(t, rig.Database, "the database before the migration", `
		drop function issue_sessions_session_projects_inserted() cascade;
		drop function events_session_projects_inserted() cascade;
		delete from session_projects;
		delete from session_projects_filled`)
	text, err := store.MigrationText(sessionProjectsVersion)
	if err != nil {
		t.Fatal(err)
	}
	cut := strings.LastIndex(text, "insert into public.session_projects (session_id, project_key)")
	if tx, err := rig.Database.Pool.Begin(ctx); err != nil {
		t.Fatal(err)
	} else {
		rows, err := tx.Query(ctx, "explain "+pairsEarlierFill)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			t.Logf("PAIRS plan of the earlier form: %s", line)
		}
		rows.Close()
		began := time.Now()
		_, err = tx.Exec(ctx, "set local statement_timeout = '90s'; "+pairsEarlierFill)
		t.Logf("PAIRS earlier form: %v after %v", err, time.Since(began))
		tx.Rollback(ctx)
	}
	stop, longest := make(chan struct{}), make(chan [2]time.Duration)
	go func() {
		var most, last time.Duration
		for {
			select {
			case <-stop:
				longest <- [2]time.Duration{most, last}
				return
			default:
			}
			began := time.Now()
			if got := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "While the migration runs."}); got.Code != http.StatusCreated {
				t.Errorf("a comment beside the migration: %d %s", got.Code, got.Body)
			}
			last = time.Since(began)
			most = max(most, last)
		}
	}()
	time.Sleep(200 * time.Millisecond)
	for try := 1; ; try++ {
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		if _, err := tx.Exec(ctx, "set local statement_timeout = 0;"+text[:cut]); err != nil {
			tx.Rollback(ctx)
			if try == 200 {
				t.Fatalf("no lock: %v", err)
			}
			time.Sleep(200 * time.Millisecond)
			continue
		}
		triggers := time.Since(began)
		if _, err := tx.Exec(ctx, text[cut:]); err != nil {
			t.Fatal(err)
		}
		filled := time.Since(began)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("PAIRS migration: try %d, triggers %v, fill and marker %v, whole %v", try, triggers, filled-triggers, time.Since(began))
		break
	}
	time.Sleep(200 * time.Millisecond)
	close(stop)
	waits := <-longest
	var rows, sessions, pairs int
	if err := rig.Database.Pool.QueryRow(ctx, `select (select count(*) from issue_sessions), (select count(distinct session_id) from issue_sessions), (select count(*) from session_projects)`).Scan(&rows, &sessions, &pairs); err != nil {
		t.Fatal(err)
	}
	t.Logf("PAIRS migration: %d rows of issue_sessions, %d sessions, %d pairs; the slowest comment beside it %v", rows, sessions, pairs, waits[0])
}

func TestPairsFill(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Work", nil)
	for _, spread := range []bool{true, false} {
		began := time.Now()
		pairsCostSeed(t, rig.Database, spread)
		t.Logf("PAIRS shape: spread=%t, seeded in %v", spread, time.Since(began))
		pairsCostMigrate(t, rig, issue)
	}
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
