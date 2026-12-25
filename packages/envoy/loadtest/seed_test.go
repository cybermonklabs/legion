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
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	finisher := seedFinisher{lg: log.New(io.Discard, "", 0)}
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
	ctx := context.Background()
	dir := t.TempDir()
	minted := filepath.Join(dir, "credentials")
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, database), rec, minted, time.Hour); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "copy.json")
	writeTestFile(t, copyPath, b)
	o := mixReplayOptions{mixPath: keptMixRoutesFile, copyPath: copyPath, rate: 1, sessions: 1, hour: mixHourPeak, rngSeed: 7,
		credentialFiles: map[string]string{accesslog.KindToken: filepath.Join(minted, "personal-token"),
			accesslog.KindBrokerToken: filepath.Join(minted, "broker-token")},
		brokerKeyFile: filepath.Join(minted, "broker-key.pem"), daemonBrokerTokensFile: filepath.Join(minted, "daemon-broker-tokens.json")}
	first, err := newMixSetup(o, mixPools{})
	if err != nil {
		return nil, err
	}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		return nil, err
	}
	return st.mix.setup, nil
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
)

// The kept day plans over a copy of the seed with no refusal: the seed holds an item for each of
// its writes that writes to one, among them plan documents of open issues for its plan reviews,
// results a session recorded against a check of its issue for its retractions, open questions,
// a person's threads and files of the seed's window for its uploads, and closed issues' specs,
// which its creates copy, and documents of its projects for its project-document reads. A plan
// review, a retraction and a create drawn on the copy each land, and each read of the day that
// names a document by its slug is planned and answers 2xx ten draws in ten.
func TestTheKeptDayPlansOverACopyOfTheSeedWithNoRefusal(t *testing.T) {
	t.Parallel()
	database, handler, rec := seedAsTheFlowDoes(t)
	ctx := context.Background()
	s, err := prepareKeptDay(t, database, rec)
	if err != nil {
		t.Fatalf("the step's plan of the kept day over a copy of the seed refuses: %v", err)
	}
	for _, name := range []string{seedPlanReviews, seedRetracts, "POST /api/v1/asks/{id}/answer", "PUT /api/v1/me/threads/{id}/read",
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
		one := *s
		one.entries = []*mixEntry{e}
		d := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 })
		r := rand.New(rand.NewPCG(7, uint64(i)))
		for range 10 {
			req, drawn := d.draw(r)
			if !drawn {
				t.Fatalf("the replay drew no document for %s", name)
			}
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Errorf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
				break
			}
			slugReads++
		}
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
}

// TestTheSeedClosesOneIssueInFiveAndWorksOneOpenIssueInFour: of each project's issues the seed
// closes one in five, and of its open ones it works one in four: each worked issue holds a plan
// document, a session's result of its check, a question and a person's comment, and no other
// issue holds any of them. seedTestProjects seeds 8 open issues of LGA and 4 of LGB.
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
