package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const productionsDeployEvents = 103.0

func checkedSeed(t *testing.T, issues int) (*store.Store, time.Time, func(string, ...any)) {
	t.Helper()
	database, _, _ := copyWithIssues(t, issues)
	recovery := time.Now().UTC().Add(-2 * mixDay)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create schema loadtest_restore`)
	exec(`create table loadtest_restore.source (record jsonb not null)`)
	record, err := json.Marshal(copySource{Kind: copySourceSeed, SnapshotTime: recovery})
	if err != nil {
		t.Fatal(err)
	}
	exec(`insert into loadtest_restore.source (record) values ($1)`, string(record))
	exec(`update issues set repo = 'example/loadtest'`)
	for _, check := range []struct{ id, subject, program string }{{"seed-check", "", ""}, {"seed-check", "", ""}, {"seed-live", "production", "seed-worker"}} {
		exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict,
				session, actor, check_subject, check_program)
			select i.key, i.key, a.id, $1, 1, 'sha', 'tester', repeat('a', 40), 'pass', 'ses-seed', '{"kind": "session", "id": "ses-seed"}', $2, $3
			from issues i join artifacts a on a.issue_key = i.key and a.is_primary`, check.id, check.subject, check.program)
	}
	return database, recovery, exec
}

func runSeedLiveChecks(t *testing.T, database *store.Store) error {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), isolatedTestDatabaseURL(t, t.Context(), database))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.PgConn().Exec(t.Context(), seedLiveChecksSQL).ReadAll()
	return err
}

func tableRows(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select relname, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I', relname), false, true, '')))[1]::text::int
		from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	var table string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&table, &n}, func() error { out[table] = n; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTheSeedsDeploysTellAsManyIssuesAsProductions(t *testing.T) {
	t.Parallel()
	database, recovery, exec := checkedSeed(t, 45)
	before := tableRows(t, database)
	if err := runSeedLiveChecks(t, database); err != nil {
		t.Fatal(err)
	}
	after := tableRows(t, database)
	for table, changed := range map[string]int{"check_results": -10, "deploys": 819, "search_coverage_deltas": 1, "search_upkeep_marks": 1} {
		before[table] += changed
	}
	if !maps.Equal(after, before) {
		for table, n := range after {
			if n != before[table] {
				t.Errorf("the step leaves %d rows in %s, want %d", n, table, before[table])
			}
		}
	}
	rec := copyRecord{Multiple: 1, Source: copySource{Kind: copySourceSeed}, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 45}}}
	rec.Clone.RecoveryPoint = recovery
	route := targetRoute("POST /api/v1/deploys", "shared-token", map[string]float64{"2xx": 1000})
	from := time.Now().UTC().Truncate(24 * time.Hour)
	s, err := prepareAsTheRunDoes(t, database, mixDocument{Schema: mixSchema, Source: mixSource{From: from, To: from.Add(24 * time.Hour)}, Routes: []mixRoute{route}}, rec)
	if err != nil {
		t.Fatal(err)
	}
	drawn := map[[2]string]int{}
	d, r := newMixDrawer(s, s.sessionIDs(), 7159, func() int64 { return 1 }), rand.New(rand.NewPCG(7159, 9502))
	const draws = 20000
	for range draws {
		req, ok := d.draw(r)
		if !ok {
			t.Fatal("the deploy draw names no pair")
		}
		body := req.body.(map[string]any)
		drawn[[2]string{body["repo"].(string), body["program"].(string)}]++
	}
	if share := float64(drawn[[2]string{"example/loadtest", "seed-worker-b"}]) / draws; len(drawn) != 43 || !within(share, 53.0/819, 0.01) {
		t.Errorf("the draw names %d pairs, the busiest live one at %.3f of the deploys, want 43 and %.3f", len(drawn), share, 53.0/819)
	}
	exec(`update deploys set fanned_out_at = null`)
	if _, err := delivery.FanOutDeploys(t.Context(), database.Pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	var told float64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where type = 'deploy.recorded'`).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if !within(told, productionsDeployEvents, 0.2*productionsDeployEvents) {
		t.Errorf("the server tells %.0f issues of a day's 819 deploys, want production's %.0f within 20%%", told, productionsDeployEvents)
	}
	if err := runSeedLiveChecks(t, database); err == nil {
		t.Error("the step ran a second time, on a copy that holds deploys")
	}
}

func TestTheSeedStepRefusesASeedWithTooFewLiveChecks(t *testing.T) {
	t.Parallel()
	database, _, _ := checkedSeed(t, 34)
	before := tableRows(t, database)
	if err := runSeedLiveChecks(t, database); err == nil {
		t.Error("the step ran on a seed of 34 open issues with a live check, and production's copy has 35")
	}
	if after := tableRows(t, database); after["deploys"] != 0 || after["check_results"] != before["check_results"] {
		t.Errorf("the refused step left %d deploys and %d results, want none and %d", after["deploys"], after["check_results"], before["check_results"])
	}
}

func TestTheSeedStepChangesNoClose(t *testing.T) {
	t.Parallel()
	database, _, exec := checkedSeed(t, 45)
	handler := newAgentTestServer(t, database)
	verification := fmt.Sprintf("# Verification\n\n:::check{#%s when=\"after_merge\" subject=\"production\" program=\"%s\" surface=\"api\" run=\"GET /healthz\" negative_control=\"%s\"}\nThe deployed program answers its health check.\n:::\n",
		seedLiveCheckID, seedDeployProgram, seedLiveControl)
	keys := make([]string, 12)
	for i := range keys {
		keys[i] = fmt.Sprintf("ACME-%d", i+1)
		exec(`delete from check_results where check_issue_key = $1 and check_block_id = $2`, keys[i], seedLiveCheckID)
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+keys[i]+"/artifacts", "", map[string]any{"name": "verification.md", "content": verification, "actor": sessionActor("ses-seed")})
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+keys[i]+"/results", "", map[string]any{"check": seedLiveCheckID, "verdict": "pass", "commit": seedCommit(keys[i], 2),
			"surface": "api", "run": "GET /healthz", "observed": "The deployed program answered.", "negative_control": seedLiveControl, "actor": sessionActor("ses-seed")})
	}
	exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, merged_at)
		select 'example/loadtest', number, repeat('b', 40), 'work', 'main', 'merged', key, now(), now() from issues where number % 2 = 0`)
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{seedDeployRepo}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(fake)
	t.Cleanup(github.Close)
	_, pem := githubtest.Key(t)
	tokens, err := auth.ParseSharedAgentTokens(mixAgentToken)
	if err != nil {
		t.Fatal(err)
	}
	onTheFake := newWholeTestServer(t, database, func(o *dispatchroutes.AppContextOptions) {
		o.AgentTokens = tokens
		o.App, o.GitHubAPIBase = &auth.AppConfig{ID: 4242, ClientID: "Iv1.closes", PEM: pem}, github.URL
	})
	closes := func() map[string]string {
		out := map[string]string{}
		for _, key := range keys {
			answer := sendAsTheReplay(t, t.Context(), onTheFake, mixRequest{method: http.MethodPost, path: "/api/v1/issues/" + key + "/status-change",
				body: map[string]any{"status": mixDoneStatus, "dry_run": true, "actor": sessionActor("ses-seed")}})
			var refusal struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatal(err)
			}
			out[key] = fmt.Sprintf("%d %s", answer.Code, refusal.Code)
		}
		return out
	}
	before := closes()
	for i, key := range keys {
		want := "200 "
		if (i+1)%2 == 0 {
			want = "409 " + apicode.IssueChecksNotPassing.Name()
		}
		if before[key] != want {
			t.Errorf("a close of %s answers %q before the step, want %q", key, before[key], want)
		}
	}
	if err := runSeedLiveChecks(t, database); err != nil {
		t.Fatal(err)
	}
	if after := closes(); !maps.Equal(after, before) {
		t.Errorf("the closes answer %v after the step and %v before it", after, before)
	}
	var kept, lost [2]int
	for i, key := range keys {
		var live bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from check_results where check_issue_key = $1 and check_block_id = $2)`, key, seedLiveCheckID).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live {
			kept[i%2]++
		} else {
			lost[i%2]++
		}
	}
	if min(kept[0], kept[1], lost[0], lost[1]) == 0 {
		t.Errorf("of the issues without and with a merged pull request the step keeps the live result of %v and deletes that of %v, and the closes must cover each", kept, lost)
	}
}
