package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const keptMixRoutesFile = "testdata/mix/mix-2026-11-30-routes.json"

func seedAsTheFlowDoes(t *testing.T) (*store.Store, http.Handler, copyRecord) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, mixAgentToken, 4)
	start := time.Now().UTC()
	sf, err := seed(ctx, a, seedTestProjects, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := makeRefPlan(sf, [][]int{{1, 2, 3}, {2}}, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writeRefTargets(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeRefSources(ctx, a, plan); err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC()
	conn, err := pgx.Connect(ctx, isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	finisher := seedFinisher{timeout: 30 * time.Second, lg: log.New(io.Discard, "", 0)}
	if err := finisher.settle(ctx, conn); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := finisher.settle(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return database, handler, *rec
}

func prepareKeptDay(t *testing.T, database *store.Store, rec copyRecord) (*mixSetup, error) {
	t.Helper()
	s, _, err := prepareMixDay(t, database, rec, keptMixRoutesFile)
	return s, err
}

func prepareMixDay(t *testing.T, database *store.Store, rec copyRecord, mixPath string) (s *mixSetup, minted string, err error) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	minted = filepath.Join(dir, "credentials")
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, database), rec, minted, time.Hour); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "copy.json")
	writeTestFile(t, copyPath, b)
	o := mixReplayOptions{mixPath: mixPath, copyPath: copyPath, rate: 1, sessions: 1, hour: mixHourPeak, rngSeed: 7,
		credentialFiles: map[string]string{accesslog.KindToken: filepath.Join(minted, "personal-token"),
			accesslog.KindBrokerToken: filepath.Join(minted, "broker-token")},
		brokerKeyFile: filepath.Join(minted, "broker-key.pem"), daemonBrokerTokensFile: filepath.Join(minted, "daemon-broker-tokens.json")}
	first, err := newMixSetup(o, mixPools{})
	if err != nil {
		return nil, "", err
	}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		return nil, "", err
	}
	return st.mix.setup, minted, nil
}

func closedSpecs(t *testing.T, database *store.Store, handler http.Handler) []string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select i.key, a.id::text from artifacts a join issues i on i.key = a.issue_key
		where i.closed_at is not null and a.is_primary`)
	if err != nil {
		t.Fatal(err)
	}
	type closed struct{ key, spec string }
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closed, error) {
		var c closed
		err := row.Scan(&c.key, &c.spec)
		return c, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, c := range issues {
		read := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+c.key, nil)
		read.Header.Set("Authorization", "Bearer "+mixAgentToken)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, read)
		var issue struct {
			Status string `json:"status"`
		}
		if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &issue) != nil || issue.Status != "done" {
			t.Errorf("closed issue %s reads %d with status %q, want done, the status Dispatch's close writes", c.key, answer.Code, issue.Status)
		}
		_, first, err := versions.Version(ctx, database.Pool, c.spec, 1)
		if err != nil {
			t.Fatalf("read the first version of %s's spec: %v", c.key, err)
		}
		texts = append(texts, first.Text)
	}
	return texts
}

const (
	seedPlanReviews = "POST /api/v1/artifacts/{id}/plan-reviews"
	seedRetracts    = "POST /api/v1/results/{id}/retract"
	seedCreates     = "POST /api/v1/issues"
	seedDeploys     = "POST /api/v1/deploys"
)

func TestTheKeptDayPlansOverACopyOfTheSeedWithNoRefusal(t *testing.T) {
	t.Parallel()
	database, handler, rec := seedAsTheFlowDoes(t)
	ctx := context.Background()
	s, err := prepareKeptDay(t, database, rec)
	if err != nil {
		t.Fatalf("the step's plan of the kept day over a copy of the seed refuses: %v", err)
	}
	t.Cleanup(s.edits.close)
	for _, name := range []string{seedPlanReviews, seedRetracts, seedDeploys, "POST /api/v1/asks/{id}/answer", "PUT /api/v1/me/threads/{id}/read",
		"POST /api/v1/me/inbox/dismiss", "POST /api/v1/issues/{key}/artifacts", "POST /api/v1/projects/{key}/artifacts"} {
		if s.entry(name) == nil {
			t.Errorf("the plan of the kept day over a copy of the seed sends no %s (left out: %q)", name, leftOutWhy(s, name))
		}
	}
	for _, mount := range []string{seedPlanReviews, seedRetracts} {
		if pool := s.pools.targets[mount]; pool == nil || len(pool.held) == 0 {
			t.Errorf("the copy of the seed holds no item %s writes to", mount)
		}
	}
	checkSeedDeployWrite(t, database, handler, s)
	closed := closedSpecs(t, database, handler)
	if len(closed) == 0 || len(s.pools.specs) == 0 {
		t.Fatalf("the copy of the seed holds %d closed specs and the replay's creates copy %d", len(closed), len(s.pools.specs))
	}
	var created string
	for _, mount := range []string{seedCreates, seedPlanReviews, seedRetracts} {
		e := s.entry(mount)
		if e == nil {
			t.Fatalf("the plan of the kept day sends no %s", mount)
		}
		one := *s
		one.entries = []*mixEntry{e}
		req, _ := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 }).draw(rand.New(rand.NewPCG(5, 11)))
		if mount == seedCreates {
			body, _ := req.body.(map[string]any)
			if spec, _ := body["spec"].(string); !slices.Contains(closed, spec) {
				t.Errorf("a create on the copy of the seed carries a spec of %d bytes, which is no closed issue's first spec", len(spec))
			}
			created, _ = body["title"].(string)
		}
		if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
			t.Errorf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
		}
	}
	slugReads := 0
	for i := range s.doc.Routes {
		route := &s.doc.Routes[i]
		if route.Method != http.MethodGet || !slices.Contains(routeHoles(route.Route), "slug") {
			continue
		}
		name := mixEntryName(route.Method, route.Route, "")
		e := s.entry(name)
		if e == nil {
			t.Errorf("the plan of the kept day over a copy of the seed sends no %s (left out: %q)", name, leftOutWhy(s, name))
			continue
		}
		checkRepresentedDocumentSupport(t, s, route)
		one := *s
		one.entries = []*mixEntry{e}
		d := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 })
		r := rand.New(rand.NewPCG(7, uint64(i)))
		images, sent := map[string]string{}, 0
		for range keptDayDocumentDraws {
			req, drawn := d.draw(r)
			if !drawn {
				if unsentDocumentClass(s, route.Route, req) == "" {
					t.Errorf("%s left an arrival unsent with no unavailable identity among its sources %q", name, req.sources)
				}
				continue
			}
			slug := strings.Split(strings.SplitN(req.path, "?", 2)[0], "/")[6]
			if previous, held := images[req.sources[1]]; held && previous != slug {
				t.Errorf("%s sent the slug identity %s as both %s and %s", name, req.sources[1], previous, slug)
			}
			images[req.sources[1]] = slug
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Errorf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
				break
			}
			sent++
		}
		if sent == 0 {
			t.Errorf("the replay sent no read of %s over the seed's documents in %d arrivals", name, keptDayDocumentDraws)
		}
		slugReads += sent
	}
	if slugReads == 0 {
		t.Error("UNKNOWN: the kept day holds no read of a document by its slug")
	}
	var outcome, candidates string
	if err := database.Pool.QueryRow(ctx, `select outcome, candidates::text from near_copy_checks where title = $1`, created).Scan(&outcome, &candidates); err != nil {
		t.Fatalf("read the near-copy check of the replayed create %q: %v", created, err)
	}
	if outcome != "passed" {
		t.Errorf("the near-copy check of a create carrying a closed issue's spec %s, want passed: no open issue of the seed is near its text (candidates %s)", outcome, candidates)
	}
	checkCLIOnlySeedRefusesDeploys(t, database, handler, rec)
}

func TestTheSeedClosesOneIssueInFiveAndWorksOneOpenIssueInFour(t *testing.T) {
	t.Parallel()
	database, _, _, _ := seedTestDatabase(t)
	rows, err := database.Pool.Query(t.Context(), `select i.project_key, count(*), count(*) filter (where i.closed_at is not null),
		count(*) filter (where i.closed_at is null and w.plan and w.result and w.question and w.person),
		count(*) filter (where w.plan or w.result or w.question or w.person)
		from issues i cross join lateral (select
			exists (select 1 from artifacts a where a.issue_key = i.key and a.name = 'plan.md') plan,
			exists (select 1 from check_results r where r.issue_key = i.key and r.session <> '') result,
			exists (select 1 from asks k where k.issue_key = i.key and k.kind = 'question') question,
			exists (select 1 from comments c where c.issue_key = i.key and c.author->>'kind' in ('user', 'person')) person) w
		group by i.project_key`)
	if err != nil {
		t.Fatal(err)
	}
	type tally struct{ issues, closed, worked, holding int }
	got := map[string]tally{}
	var project string
	var n tally
	if _, err := pgx.ForEachRow(rows, []any{&project, &n.issues, &n.closed, &n.worked, &n.holding}, func() error {
		got[project] = n
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]tally{"LGA": {issues: 10, closed: 2, worked: 2, holding: 2}, "LGB": {issues: 5, closed: 1, worked: 1, holding: 1}}; !maps.Equal(got, want) {
		t.Errorf("the seed's issues by project (all, closed, worked, holding any worked item) are %+v, want %+v: one in five closed and one open issue in four worked", got, want)
	}
}

func TestTheSeedSpreadsOrdinaryDocumentsInPartialOverlap(t *testing.T) {
	t.Parallel()
	database, _, _, _ := seedTestDatabase(t)
	rows, err := database.Pool.Query(t.Context(), `select coalesce(a.issue_key, a.project_key), a.issue_key is null, a.slug from artifacts a
		where a.kind = 'doc' and not a.is_primary and a.slug not in ('plan-md', 'verification-md', 'charter-md', 'architecture-md', 'runbook-md')`)
	if err != nil {
		t.Fatal(err)
	}
	held := map[bool]map[string]int{false: {}, true: {}}
	holders := map[bool]map[string]int{false: {}, true: {}}
	var owner, slug string
	var project bool
	if _, err := pgx.ForEachRow(rows, []any{&owner, &project, &slug}, func() error {
		held[project][owner]++
		holders[project][slug]++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		project                  bool
		owners, each, vocabulary int
	}{{false, 15, 3, 19}, {true, 2, 12, 20}} {
		if len(held[c.project]) != c.owners {
			t.Errorf("%d owners (projects %t) hold ordinary documents, want all %d: %v", len(held[c.project]), c.project, c.owners, held[c.project])
		}
		for owner, n := range held[c.project] {
			if n != c.each {
				t.Errorf("%s holds %d ordinary documents, want %d", owner, n, c.each)
			}
		}
		if len(holders[c.project]) != c.vocabulary {
			t.Errorf("the ordinary documents of owners (projects %t) take %d slugs, want a vocabulary of %d: %v", c.project, len(holders[c.project]), c.vocabulary, holders[c.project])
		}
		shared, partial := 0, 0
		for _, n := range holders[c.project] {
			if n > 1 {
				shared++
			}
			if n < c.owners {
				partial++
			}
		}
		if shared == 0 || partial == 0 {
			t.Errorf("of the ordinary slugs of owners (projects %t), %d are shared and %d are not on every owner, want partial overlap: %v", c.project, shared, partial, holders[c.project])
		}
	}
}

func checkSeedDeployWrite(t *testing.T, database *store.Store, handler http.Handler, s *mixSetup) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select i.key from issues i join artifacts a on a.issue_key = i.key
		where i.closed_at is null and a.name = 'plan.md' order by i.key`)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 3 {
		t.Fatalf("the small seed holds %d open worked issues, want 3", len(issues))
	}
	read := func(issue string) displaymodel.CheckBlock {
		t.Helper()
		answer := sendAsTheReplay(t, ctx, handler, mixRequest{method: http.MethodGet, path: "/api/v1/issues/" + issue + "/results"})
		var body struct {
			Checks []displaymodel.CheckBlock `json:"checks"`
		}
		if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &body) != nil {
			t.Fatalf("read %s's live check: %d %s", issue, answer.Code, answer.Body.String())
		}
		for _, check := range body.Checks {
			if check.BlockID == "seed-live" {
				return check
			}
		}
		t.Fatalf("%s holds no seed-live check", issue)
		return displaymodel.CheckBlock{}
	}
	for _, issue := range issues {
		check := read(issue)
		if check.When != "after_merge" || check.Subject != "production" || check.Program != "seed-worker" || check.Repo != "example/loadtest" ||
			len(check.Results) != 1 || check.Results[0].EventSeq == nil || check.Results[0].Session == "" ||
			check.Results[0].Surface != "api" || check.Results[0].Run != "GET /healthz" || check.Results[0].Retracted != nil || check.PassStands.Deploy != nil {
			t.Fatalf("%s's seed-live check does not hold an API-recorded live result before the first deploy: %+v", issue, check)
		}
	}
	var liveResults, recordedEvents int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(e.id) from check_results r
		join issues i on i.key = r.issue_key
		left join events e on e.issue_key = r.check_issue_key and e.seq = r.event_seq
			and e.type = 'result.recorded' and e.payload->>'result_id' = r.id::text
		where i.closed_at is null and i.repo = 'example/loadtest' and r.check_block_id = 'seed-live'
			and r.check_subject = 'production' and r.check_program = 'seed-worker'
			and not exists (select 1 from check_result_retractions x where x.result_id = r.id)`).Scan(&liveResults, &recordedEvents); err != nil {
		t.Fatal(err)
	}
	if liveResults != 3 || recordedEvents != 3 {
		t.Fatalf("the small seed holds %d canonical live results with %d result.recorded events, want 3 each", liveResults, recordedEvents)
	}
	entry := s.entry(seedDeploys)
	if entry == nil {
		t.Fatalf("the kept day has no deploy write: %s", leftOutWhy(s, seedDeploys))
	}
	one := *s
	one.entries = []*mixEntry{entry}
	req, held := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 }).draw(rand.New(rand.NewPCG(26, 7159)))
	if !held {
		t.Fatal("the kept day draws no eligible deploy")
	}
	body, ok := req.body.(map[string]any)
	if !ok || body["repo"] != "example/loadtest" || body["program"] != "seed-worker" {
		t.Fatalf("the kept day's deploy body is %#v, want repository example/loadtest and program seed-worker", req.body)
	}
	wrong := req
	wrong.body = maps.Clone(body)
	wrong.body.(map[string]any)["program"] = "Seed_Worker"
	if answer := sendAsTheReplay(t, ctx, handler, wrong); answer.Code != http.StatusBadRequest {
		t.Fatalf("the deploy with an invalid program answered %d: %s", answer.Code, answer.Body.String())
	}
	answer := sendAsTheReplay(t, ctx, handler, req)
	var written struct {
		Deploy model.Deploy `json:"deploy"`
	}
	if answer.Code != http.StatusCreated || json.Unmarshal(answer.Body.Bytes(), &written) != nil {
		t.Fatalf("the replayed deploy answered %d: %s", answer.Code, answer.Body.String())
	}
	deploy := written.Deploy
	if deploy.ID == 0 || deploy.Repo != "example/loadtest" || deploy.Program != "seed-worker" || deploy.Commit != body["commit"] {
		t.Fatalf("the replayed deploy wrote %+v, want the generated seed repository, program and commit", deploy)
	}
	if _, err := delivery.FanOutDeploys(ctx, database.Pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	rows, err = database.Pool.Query(ctx, `select issue_key from events where type = 'deploy.recorded'
		and payload->>'repo' = $1 and payload->>'program' = $2 and payload->>'commit' = $3 order by issue_key`,
		deploy.Repo, deploy.Program, deploy.Commit)
	if err != nil {
		t.Fatal(err)
	}
	recipients, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recipients, issues) {
		t.Errorf("the replayed deploy announced to %v, want the existing open worked issues %v", recipients, issues)
	}
	for _, issue := range issues {
		check := read(issue)
		current := check.PassStands.Deploy
		if current == nil || current.Program != deploy.Program || current.Commit != deploy.Commit || !current.DeployedAt.Equal(deploy.DeployedAt) ||
			len(check.Results) != 1 || check.Results[0].NotCounted == "" {
			t.Errorf("%s's live check did not read the replayed deploy and exclude its old result: %+v", issue, check)
		}
	}
}

func checkCLIOnlySeedRefusesDeploys(t *testing.T, database *store.Store, handler http.Handler, rec copyRecord) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select r.id::text, r.session from check_results r
		where r.check_subject in ('production', 'graph')
			and not exists (select 1 from check_result_retractions x where x.result_id = r.id) order by r.id`)
	if err != nil {
		t.Fatal(err)
	}
	type result struct{ id, session string }
	results, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (result, error) {
		var r result
		err := row.Scan(&r.id, &r.session)
		return r, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("the seed has no live results to retract for the CLI-only control")
	}
	for _, result := range results {
		answer := sendAsTheReplay(t, ctx, handler, mixRequest{method: http.MethodPost, path: "/api/v1/results/" + result.id + "/retract",
			body: map[string]any{"actor": sessionActor(result.session), "reason": "Keep only the seed's CLI results."}})
		if answer.Code != http.StatusCreated {
			t.Fatalf("retract the live result %s: %d %s", result.id, answer.Code, answer.Body.String())
		}
	}
	var cli int
	if err := database.Pool.QueryRow(ctx, `select count(*) from check_results r where r.surface = 'cli'
		and not exists (select 1 from check_result_retractions x where x.result_id = r.id)`).Scan(&cli); err != nil {
		t.Fatal(err)
	}
	if cli == 0 {
		t.Fatal("the CLI-only control retained no CLI result")
	}
	if _, err := prepareKeptDay(t, database, rec); err == nil || !strings.Contains(err.Error(), seedDeploys) {
		t.Errorf("the CLI-only seed's kept-day plan returned %v, want a refusal naming %s", err, seedDeploys)
	}
}
