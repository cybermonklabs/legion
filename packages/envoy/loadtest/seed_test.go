package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// keptMixRoutesFile holds the routes and counts of the kept day, version 1 of mix-2026-11-30.json
// (sha256 8485deec870d17a5e245ca83d73994fb1b26a09f832af375ef2f5246281e50d9), and nothing else: each
// route's method, template, family, kind, counts by hour, status and caller kind, answer sizes,
// forms and search shapes, and its holes' spreads with every issue key's project and every id
// replaced by a stand-in of the same shape; the sockets' and sessions' counts.
const keptMixRoutesFile = "testdata/mix/mix-2026-11-30-routes.json"

// seedAsTheFlowDoes makes the seed as tenfold --seed does: loadgen seed through Dispatch's API,
// seed-refs from the seed it wrote, seed-finish's writes, the copy at multiple 1 from the seed's
// start with the seed's own events its write targets, and seed-finish's writes on the copy.
// seedTestProjects and a reference plan of six targets stand in for the harness's 1,000 issues and
// 1,000 targets.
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

// prepareKeptDay plans the kept day over the copy as the step of a tenfold --seed run does:
// -mix-hour peak, -rate-multiple 1 and -session-multiple 1.
func prepareKeptDay(t *testing.T, database *store.Store, rec copyRecord) (*mixSetup, error) {
	t.Helper()
	ctx := context.Background()
	doc, _, err := readMixFile(keptMixRoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourPeak, rngSeed: 7}
	first, err := planMixSetup(o, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the run's first plan, made before the copy's pools are read, refuses: %v", err)
	}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		return nil, err
	}
	return st.mix.setup, nil
}

// closedSpecs answers the first version of each closed issue's spec, and checks that each closed
// issue reads as done, the status Dispatch's close writes.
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
// which its creates copy. A plan review, a retraction and a create drawn on the copy each land.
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
		req := newMixDrawer(&one, one.sessionIDs(), 7159, func() int64 { return 1 }).draw(rand.New(rand.NewPCG(5, 11)))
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
	var outcome, candidates string
	if err := database.Pool.QueryRow(ctx, `select outcome, candidates::text from near_copy_checks where title = $1`, created).Scan(&outcome, &candidates); err != nil {
		t.Fatalf("read the near-copy check of the replayed create %q: %v", created, err)
	}
	if outcome != "passed" {
		t.Errorf("the near-copy check of a create carrying a closed issue's spec %s, want passed: no open issue of the seed is near its text (candidates %s)", outcome, candidates)
	}
}
