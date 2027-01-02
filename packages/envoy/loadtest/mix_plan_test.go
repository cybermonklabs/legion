package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func serverRoutesMix(routes []dispatchapi.MountedRoute, requestsPerDay float64) mixDocument {
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion}
	doc.Sessions.Day = mixSessionStat{Peak: 4, AnswersPollsPerSecond: 1}
	for _, route := range routes {
		class := classifyRoute(route.Method, route.Pattern)
		doc.Routes = append(doc.Routes, mixRoute{Method: route.Method, Route: route.Pattern, Family: class.Family, Kind: class.Kind,
			RequestsPerDay: requestsPerDay, Basis: mixBasisExact, CallerKinds: map[string]float64{"session": requestsPerDay},
			AnswerBytes: mixBytes{P50: 200, P95: 2000}})
	}
	return doc
}

func planServerMix(t *testing.T, doc mixDocument) *mixSetup {
	t.Helper()
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func leftOutWhy(s *mixSetup, name string) string {
	for _, out := range s.leftOut {
		if out.Name == name {
			return out.Why
		}
	}
	return ""
}

// The reads of the named day whose subject is in their query (the reference targets, a
// repository's deploys, an issue's resolve, the bodies of named handoffs, a document's changes,
// the references of /api/v2) each go out naming that subject, and none is refused.
func TestAReadWhoseSubjectIsInItsQuerySendsIt(t *testing.T) {
	t.Parallel()
	subjects := map[string]string{
		"GET /api/v1/reference-targets":            "ref",
		"GET /api/v1/deploys":                      "repo",
		"GET /api/v1/issues/resolve":               "ref",
		"GET /api/v1/issues/{key}/handoffs/bodies": "ids",
		"GET /api/v1/artifacts/{id}/changes":       "from",
		"GET /api/v2/references":                   "to",
		"GET /api/v1/reference-rows":               "to",
	}
	var routes []dispatchapi.MountedRoute
	for _, mount := range sortedKeys(subjects) {
		method, pattern, _ := strings.Cut(mount, " ")
		routes = append(routes, dispatchapi.MountedRoute{Method: method, Pattern: pattern})
	}
	s := planServerMix(t, serverRoutesMix(routes, 2*mixRefuseAbove))
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 5))
	sent := map[string]int{}
	for range 600 {
		req, _ := d.draw(r)
		mount := req.entry.Method + " " + req.entry.Route
		_, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatalf("%s: %v", req.path, err)
		}
		if query.Get(subjects[mount]) == "" {
			t.Errorf("%s went out with no %s: %s", mount, subjects[mount], req.path)
		}
		sent[mount]++
	}
	for mount := range subjects {
		if sent[mount] == 0 {
			t.Errorf("the replay sent no %s", mount)
		}
	}
}

// The replay reads a project's Legion fence and never raises it. A fence only goes up, so one raise
// of the mix, sent again at the mix's rate, would make every later write of the run that names a
// lower epoch, or none, answer 409 STALE_EPOCH.
func TestTheReplayReadsALegionFenceAndRaisesNone(t *testing.T) {
	t.Parallel()
	var routes []dispatchapi.MountedRoute
	for _, version := range []string{"v1", "v2"} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			routes = append(routes, dispatchapi.MountedRoute{Method: method, Pattern: "/api/" + version + "/projects/{key}/legion/fence"})
		}
	}
	s := planServerMix(t, serverRoutesMix(routes, mixRefuseAbove))
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		sent, why := s.entry(name) != nil, leftOutWhy(s, name)
		if want := route.Method == http.MethodGet; sent != want || (why == "") != want {
			t.Errorf("the replay sends %s: %t, want %t (left out for %q)", name, sent, want, why)
		}
	}
}

func TestAnIDTheCopyKeepsOnceIsSentAsItself(t *testing.T) {
	t.Parallel()
	const broadcast, ask, definition = "6b0c1a1e-1f2a-4c55-9b6d-1a2b3c4d5e6f", "2f6d4a90-77aa-4c1b-8c3e-0a1b2c3d4e5f", "0d1e2f3a-4b5c-4d6e-8f70-1a2b3c4d5e6f"
	spread := func(key string) []mixKeySpread {
		return []mixKeySpread{{Hole: "id", Top: []mixKeyWeight{{Key: key, Weight: 1}}, Distinct: 1}}
	}
	doc := serverRoutesMix([]dispatchapi.MountedRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/broadcasts/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/asks/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/definitions/{id}"},
	}, mixRefuseAbove)
	for i, key := range []string{broadcast, ask, definition} {
		doc.Routes[i].Keys = spread(key)
	}
	s := planServerMix(t, doc)
	if s.copy.Multiple < 2 {
		t.Fatalf("the fixture's copy has multiple %d, which makes no replica", s.copy.Multiple)
	}
	if why := leftOutWhy(s, "GET /api/v1/definitions/{id}"); why == "" {
		t.Errorf("the replay does not leave out GET /api/v1/definitions/{id}, whose rows the copy omits")
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(5, 7))
	broadcasts, replicas := 0, 0
	for range 2000 {
		req, _ := d.draw(r)
		id := req.path[strings.LastIndex(req.path, "/")+1:]
		switch req.entry.Route {
		case "/api/v1/broadcasts/{id}":
			broadcasts++
			if id != broadcast {
				t.Fatalf("GET /api/v1/broadcasts/{id} named %s, and the copy keeps broadcast %s once, under its own id", id, broadcast)
			}
		case "/api/v1/asks/{id}":
			if id != ask {
				replicas++
			}
		case "/api/v1/definitions/{id}":
			t.Fatalf("the replay sent %s, a definition the copy omits", req.path)
		}
	}
	if broadcasts == 0 {
		t.Error("the replay sent no broadcast read")
	}
	if replicas == 0 {
		t.Errorf("GET /api/v1/asks/{id} named ask %s itself every time, and the copy holds it under each replica's id", ask)
	}
}

// A run that adds a route through -mix-change is judged on that route, and a run that moves all of
// a route's requests to another is not judged on the route it emptied: judge-input reads the
// families and the routes over 1,000 a day from the run's planned entries, not from the saved mix.
func TestTheJudgeJudgesTheRoutesTheRunPlanned(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{changes: []string{
		"add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} share=0.1",
		"move 1.0 GET /api/v1/issues/{key}/references -> GET /api/v1/issues/{key}",
	}})
	plan := newMixRun(s, log.New(io.Discard, "", 0)).record(nil, nil, nil, mixSocketCounts{})
	dir := judgeInputFixture(t)
	b, err := json.Marshal(summary{Mix: plan})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, summaryFileName), b)
	saved, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "mix-2026-11-30.json"), b)

	j := readAssembledInput(t, dir)
	if got := j.RouteDaily["GET /api/v2/issues/{key}"]; got != 25000 {
		t.Errorf("route_daily holds GET /api/v2/issues/{key} at %d, want the 25,000 a day the change adds (a tenth of the issue read's 250,000)", got)
	}
	if got, ok := j.RouteDaily["GET /api/v1/issues/{key}/references"]; ok {
		t.Errorf("route_daily holds GET /api/v1/issues/{key}/references at %d, a route the run moved all of", got)
	}
	if slices.Contains(j.Families, routeClass{familyReferences, kindRead}) {
		t.Errorf("families = %+v, and the run sent no read of the references family", j.Families)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := runJudgeMeasures(in)
	if !hasMeasure(measures, fmt.Sprintf(measureRouteIDFormat, "GET", "/api/v2/issues/{key}", "p95")) {
		t.Errorf("the judge has no p95 line for GET /api/v2/issues/{key}, a route of 25,000 a day the run sent")
	}
	for _, m := range measures {
		if strings.HasPrefix(m.ID, "route.GET /api/v1/issues/{key}/references.") || strings.HasPrefix(m.ID, "family."+string(familyReferences)+".") {
			t.Errorf("the judge judges %s (%s), which the run sent nothing of", m.ID, m.State)
		}
	}
}

func copyWithIssues(t *testing.T, n int) (*store.Store, http.Handler, []string) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{Key: fmt.Sprintf("loadtest-copy-with-%d-issues", n), Fill: func(_ context.Context, database *store.Store) error {
		handler, stop := newStoppableAgentTestServer(t, database, func(*dispatchapi.DepsInput) {})
		defer stop()
		populateIssueCopy(t, handler, n)
		return nil
	}})
	rows, err := database.Pool.Query(context.Background(), `select key from issues where project_key = 'ACME' order by number`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != n {
		t.Fatalf("the issue fixture holds %d issues, want %d", len(keys), n)
	}
	return database, newAgentTestServer(t, database), keys
}

func populateIssueCopy(t *testing.T, handler http.Handler, n int) {
	t.Helper()
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme"}`)
	for i := range n {
		created := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"ACME","title":"Issue %d","spec":"# Spec %d\n\nText.\n"}`, i, i))
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created, &issue); err != nil {
			t.Fatal(err)
		}
	}
	for _, content := range []string{"# Charter\n\nOne.\n", "# Charter\n\nTwo.\n"} {
		copyTestPost(t, handler, "/api/v1/projects/ACME/artifacts", fmt.Sprintf(`{"name":"charter.md","content":%q}`, content))
	}
}

func spreadOf(hole string, values []string) mixKeySpread {
	top := make([]mixKeyWeight, len(values))
	for i, v := range values {
		top[i] = mixKeyWeight{Key: v, Weight: 1 / float64(len(values))}
	}
	return mixKeySpread{Hole: hole, Top: top, Distinct: len(values)}
}

func planAsTheRunDoes(t *testing.T, database *store.Store, doc mixDocument, rec copyRecord) *mixSetup {
	t.Helper()
	s, err := prepareAsTheRunDoes(t, database, doc, rec)
	if err != nil {
		t.Fatalf("the step's plan over the copy's pools refuses: %v", err)
	}
	return s
}

func prepareAsTheRunDoes(t *testing.T, database *store.Store, doc mixDocument, rec copyRecord) (*mixSetup, error) {
	t.Helper()
	ctx := context.Background()
	doc.Routes = slices.Clone(doc.Routes)
	for i := range doc.Routes {
		route := &doc.Routes[i]
		if route.CallerKinds[accesslog.KindSession] > 0 && len(route.Peers.Credentials) == 0 {
			route.Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: route.CallerKinds[accesslog.KindSession]}}
		}
	}
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the run's first plan, made before the copy's pools are read, refuses: %v", err)
	}
	first.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err != nil {
		return nil, err
	}
	return st.mix.setup, nil
}

func readRoute(method, route string, perDay float64, keys ...mixKeySpread) mixRoute {
	class := classifyRoute(method, route)
	return mixRoute{Method: method, Route: route, Family: class.Family, Kind: class.Kind, RequestsPerDay: perDay, Basis: mixBasisExact,
		CallerKinds: map[string]float64{"session": perDay}, AnswerBytes: mixBytes{P50: 100, P95: 1000}, Keys: keys}
}

// The run's first plan, made before the copy's pools are read, keeps the reads whose pools decide
// whether they can go out, the bodies of named handoffs and a document's changes, each above
// mixRefuseAbove a day; the step reads their pools from the copy and sends each, naming the
// handoffs the copy holds of the issue the path names and the two newest versions of a document
// of two. A copy of the seed holds none of the issues the mix names, which are production's: there
// the handoffs a read names are those of the seed's own issues, and a copy of production refuses
// the read.
func TestTheRunSendsTheReadsWhoseQueryNamesTheCopysItems(t *testing.T) {
	t.Parallel()
	database, _, keys := copyWithIssues(t, 3)
	ctx := context.Background()
	handoffs := map[string][]string{}
	for _, key := range keys[:2] {
		rows, err := database.Pool.Query(ctx, `insert into handoffs (issue_key, phase, version, body, author)
			values ($1, 'planner', 1, '{}', '{}'), ($1, 'implementer', 1, '{}', '{}') returning id::text`, key)
		if err != nil {
			t.Fatal(err)
		}
		if handoffs[key], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	newest := map[string]int{}
	rows, err := database.Pool.Query(ctx, `select artifact_id::text, max(number) from artifact_versions group by artifact_id having max(number) >= 2`)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&id, &number}, func() error { newest[id] = number; return nil }); err != nil {
		t.Fatal(err)
	}
	if len(newest) == 0 {
		t.Fatal("UNKNOWN: the copy holds no document of two versions")
	}
	const bodies, changes = "GET /api/v1/issues/{key}/handoffs/bodies", "GET /api/v1/artifacts/{id}/changes"
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		readRoute(http.MethodGet, "/api/v1/issues/{key}/handoffs/bodies", 2*mixRefuseAbove, spreadOf("key", keys)),
		readRoute(http.MethodGet, "/api/v1/artifacts/{id}/changes", 2*mixRefuseAbove),
	}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(keys)}}}
	s := planAsTheRunDoes(t, database, doc, rec)
	for _, name := range []string{bodies, changes} {
		if s.entry(name) == nil {
			t.Fatalf("the step's plan sends no %s (left out: %q)", name, leftOutWhy(s, name))
		}
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 9))
	sent := map[string]int{}
	for range 400 {
		req, _ := d.draw(r)
		path, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatal(err)
		}
		segments := strings.Split(path, "/")
		switch req.entry.Name {
		case bodies:
			key := segments[4]
			for _, id := range strings.Split(query.Get("ids"), ",") {
				if !slices.Contains(handoffs[key], id) {
					t.Fatalf("%s names handoff %s, which the copy holds of no issue %s", req.path, id, key)
				}
			}
		case changes:
			to, ok := newest[segments[4]]
			if !ok || query.Get("to") != fmt.Sprint(to) || query.Get("from") != fmt.Sprint(to-1) {
				t.Fatalf("%s names no document of the copy and its two newest versions", req.path)
			}
		}
		sent[req.entry.Name]++
	}
	for _, name := range []string{bodies, changes} {
		if sent[name] == 0 {
			t.Errorf("the replay sent no %s", name)
		}
	}

	doc.Routes[0] = readRoute(http.MethodGet, "/api/v1/issues/{key}/handoffs/bodies", 2*mixRefuseAbove, spreadOf("key", []string{"INFRA-101", "INFRA-202"}))
	rec.Source.Kind = copySourceSeed
	seeded := planAsTheRunDoes(t, database, doc, rec)
	d = newMixDrawer(seeded, seeded.sessionIDs(), 1, func() int64 { return 1 })
	named := 0
	for range 400 {
		req, _ := d.draw(r)
		if req.entry.Name != bodies {
			continue
		}
		path, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatal(err)
		}
		key := strings.Split(path, "/")[4]
		for _, id := range strings.Split(query.Get("ids"), ",") {
			if !slices.Contains(handoffs[key], id) {
				t.Fatalf("on a copy of the seed %s names handoff %s, which the copy holds of no issue %s", req.path, id, key)
			}
		}
		named++
	}
	if named == 0 {
		t.Errorf("on a copy of the seed the replay sent no %s", bodies)
	}
	rec.Source.Kind = copySourceDump
	if _, err := prepareAsTheRunDoes(t, database, doc, rec); err == nil || !strings.Contains(err.Error(), bodies+" (") {
		t.Errorf("a copy of production that holds no handoff of the mix's issues planned %s with %v, want a refusal naming it", bodies, err)
	}
}

func workflowIssues(t *testing.T, ctx context.Context, database *store.Store, runs int, rec copyRecord) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `select n.id::text, i.project_key, i.number
		from workflow_nodes n join issues i on i.key = n.attributes->>'issue' where n.kind in ('plan', 'step')`)
	if err != nil {
		t.Fatal(err)
	}
	issueOf := map[string]string{}
	spans := rec.projectSpans()
	var id, project string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&id, &project, &number}, func() error {
		span := spans[project]
		if number > span {
			return nil
		}
		for replica := range rec.Multiple {
			issue := fmt.Sprintf("%s-%d", project, number+replica*span)
			issueOf[copyReplicaID(id, replica)] = issue
			for run := range runs {
				issueOf[copyReplicaID(mixRunID(id, 1, run), replica)] = issue
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return issueOf
}

func checkWorkflowIssue(t *testing.T, ctx context.Context, database *store.Store, req mixRequest) {
	t.Helper()
	parts := strings.Split(req.path, "/")
	kind := workflowstore.KindStep
	if parts[5] == "plans" {
		kind = workflowstore.KindPlan
	}
	var issue string
	var partOf bool
	if err := database.Pool.QueryRow(ctx, `select n.attributes->>'issue', exists (
		select 1 from workflow_tuples owner where owner.from_kind = n.kind and owner.from_id = n.id
			and owner.kind = 'part_of' and owner.to_kind = 'issue' and owner.to_id = $3 and owner.asserted)
		from workflow_nodes n where n.kind = $1 and n.id = $2`, kind, parts[6], parts[4]).Scan(&issue, &partOf); err != nil {
		t.Fatal(err)
	}
	if issue != parts[4] || !partOf {
		t.Fatalf("%s stored its workflow record under %q with an asserted relation to its issue: %t", req.path, issue, partOf)
	}
}

func TestAPlanOrAStepIsWrittenUnderItsOwnIssue(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 3)
	ctx := context.Background()
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:ACME"}
	project, source, task, role := "ACME", "default", "task", "planner"
	generation := int64(1)
	var plans, steps, retros []string
	for i, key := range keys {
		plan := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		step, retro := fmt.Sprintf("00000000-0000-4000-9000-%012d", i+1), fmt.Sprintf("00000000-0000-4000-a000-%012d", i+1)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{ID: plan, Issue: key, Project: &project, Source: &source, Generation: &generation,
			Tasks: []workflowstore.PlanTask{{ID: task, Steps: []string{role}}}}, daemon, time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, run := range []struct {
			id, kind string
			place    int
		}{{step, workflowstore.StepKindStep, 1}, {retro, workflowstore.StepKindRetro, 0}} {
			if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{ID: run.id, Issue: key, Project: &project, Task: &task, Kind: &run.kind,
				Role: &role, Place: &run.place, Generation: &generation}, daemon, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		plans, steps, retros = append(plans, plan), append(steps, step), append(retros, retro)
	}
	const copies = 3
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copies, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from workflow_nodes where kind in ('plan', 'step')`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != copies*len(keys)*3 {
		t.Fatalf("the copy holds %d workflow records, want %d plans, steps and retros across all replicas", held, copies*len(keys)*3)
	}
	rec := copyRecord{Multiple: copies, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(keys)}}}
	issueOf := workflowIssues(t, ctx, database, 600, rec)
	others := slices.Clone(keys)
	slices.Reverse(others)
	write := func(method, route string, ids []string) mixRoute {
		r := readRoute(method, route, mixRefuseAbove, spreadOf("key", others), spreadOf("id", ids))
		r.Kind = kindWrite
		return r
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		write(http.MethodPut, "/api/v1/issues/{key}/plans/{id}", plans),
		write(http.MethodPut, "/api/v1/issues/{key}/steps/{id}", steps),
		write(http.MethodPut, "/api/v1/issues/{key}/steps/{id}/rating", append(slices.Clone(retros), steps[0], "ffffffff-ffff-4fff-8fff-ffffffffffff")),
	}}
	s := planAsTheRunDoes(t, database, doc, rec)
	s.opt.phaseCopies = copies
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	sent := map[string]int{}
	replicas := map[string]bool{}
	var last mixRequest
	for seed := uint64(1); seed <= 200; seed++ {
		reqs, held := d.drawCopies(seed)
		if len(reqs) != copies {
			t.Fatalf("%s sent %d requests, want one to each of %d replicas", reqs[0].entry.Name, len(reqs), copies)
		}
		for k, req := range reqs {
			if !held[k] {
				continue
			}
			segments := strings.Split(req.path, "/")
			key, id := segments[4], segments[6]
			if issueOf[id] != key {
				t.Fatalf("%s %s names %s under %s, and the copy holds it, or the record it is a run of, under %q", req.method, req.path, id, key, issueOf[id])
			}
			if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
				t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
			}
			checkWorkflowIssue(t, ctx, database, req)
			sent[req.entry.Name]++
			replicas[key] = true
			last = req
		}
	}
	if len(replicas) != copies*len(keys) {
		t.Errorf("workflow writes reached %d issues, want all %d source and replica issues", len(replicas), copies*len(keys))
	}
	parts := strings.Split(last.path, "/")
	wrong := "ACME-1"
	if parts[4] == wrong {
		wrong = "ACME-2"
	}
	parts[4] = wrong
	last.path = strings.Join(parts, "/")
	if answer := sendAsTheReplay(t, ctx, handler, last); answer.Code/100 == 2 {
		t.Fatalf("a workflow write under another issue was accepted: %s", last.path)
	}
	for _, route := range doc.Routes {
		if name := mixEntryName(route.Method, route.Route, ""); sent[name] == 0 {
			t.Errorf("the replay sent no %s (left out: %q)", name, leftOutWhy(s, name))
		}
	}
}

// An upload of the mix goes out as the multipart form Dispatch's upload route takes, its file of a
// size the copy's uploads of the mix's day took (the file versions made in the day), and the
// server stores it at that size; a copy with no upload of the day refuses a mix of more than
// mixRefuseAbove uploads a day, naming the route. A version of a document whose row records its
// size and is stored as a delta, its markdown null as a file version's is, is no upload. A copy of
// the seed holds no upload of that day: its uploads are the seed's own, those of copy.json's
// write-target window, moved forward by the copy's time shift as the copy moved every time, and
// the run's record says so.
func TestAnUploadOfTheMixIsStoredAtASizeOfTheDaysUploads(t *testing.T) {
	t.Parallel()
	database, handler, keys := copyWithIssues(t, 1)
	ctx := context.Background()
	const route, daySize = "/api/v1/issues/{key}/artifacts", 4321
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("name", "diagram.bin")
	part, err := mw.CreateFormFile("file", "diagram.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(bytes.Repeat([]byte{0xa5}, daySize))
	_ = mw.Close()
	dayUpload := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+keys[0]+"/artifacts", &form)
	dayUpload.Header.Set("Content-Type", mw.FormDataContentType())
	dayUpload.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	if handler.ServeHTTP(answer, dayUpload); answer.Code/100 != 2 {
		t.Fatalf("the day's upload answered %d: %s", answer.Code, answer.Body.String())
	}
	var charter string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where project_key = 'ACME' and name = 'charter.md'`).Scan(&charter); err != nil {
		t.Fatalf("read the charter: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set size = octet_length(markdown) where artifact_id = $1::uuid and number = 1`, charter); err != nil {
		t.Fatalf("record the size of the charter's version 1: %v", err)
	}
	storeVersionAsDelta(t, ctx, database.Pool, charter, 1)
	upload := readRoute(http.MethodPost, route, mixRefuseAbove, spreadOf("key", keys))
	upload.Kind = kindWrite
	day := mixSource{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: day, Routes: []mixRoute{upload}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(keys)}}}
	s := planAsTheRunDoes(t, database, doc, rec)
	if !slices.Equal(s.pools.uploadSizes, []int{daySize}) {
		t.Fatalf("the step read the day's upload sizes %v, want the one file of %d bytes uploaded in it", s.pools.uploadSizes, daySize)
	}
	req, _ := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 }).draw(rand.New(rand.NewPCG(2, 3)))
	if up, ok := req.body.(mixUpload); !ok || up.Size != daySize {
		t.Fatalf("the replay drew %#v for %s, want a file upload of %d bytes", req.body, route, daySize)
	}
	if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
		t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions where size = $1 and markdown is null`, daySize).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 2 {
		t.Errorf("the copy holds %d file versions of %d bytes, want the day's upload and the replay's", stored, daySize)
	}

	doc.Source = mixSource{From: day.From.Add(-48 * time.Hour), To: day.From.Add(-24 * time.Hour)}
	doc.Routes[0] = readRoute(http.MethodPost, route, 2*mixRefuseAbove, spreadOf("key", keys))
	doc.Routes[0].Kind = kindWrite
	doc.Routes[0].Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: doc.Routes[0].RequestsPerDay}}
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the run's first plan refuses: %v", err)
	}
	first.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	st := &step{cfg: runConfig{mixReplay: first}, lg: log.New(io.Discard, "", 0)}
	st.cfg.ep.pg = isolatedTestDatabaseURL(t, ctx, database)
	if err := st.prepareMix(ctx); err == nil || !strings.Contains(err.Error(), "POST "+route) {
		t.Errorf("a copy with no upload of the mix's day planned %d uploads a day with %v, want a refusal naming POST %s", 2*mixRefuseAbove, err, route)
	}

	const shift = time.Hour
	rec.Source.Kind = copySourceSeed
	rec.TimeShiftSeconds = shift.Seconds()
	rec.WriteTargets.From, rec.WriteTargets.To = day.From.Add(-shift), day.To.Add(-shift)
	seeded := planAsTheRunDoes(t, database, doc, rec)
	if !slices.Equal(seeded.pools.uploadSizes, []int{daySize, daySize}) {
		t.Fatalf("on a copy of the seed the step read the upload sizes %v, want the two files of %d bytes made in its write-target window as the copy shifted it",
			seeded.pools.uploadSizes, daySize)
	}
	uploads := newMixRun(seeded, log.New(io.Discard, "", 0)).record(nil, nil, nil, mixSocketCounts{}).Uploads
	if uploads.Of != mixUploadsOfSeed || !uploads.DayFrom.Equal(day.From) || !uploads.DayTo.Equal(day.To) || uploads.DayFiles != 2 {
		t.Errorf("the record of a copy of the seed says its %d uploads are of %q from %s to %s, want 2 of %q from %s to %s",
			uploads.DayFiles, uploads.Of, uploads.DayFrom, uploads.DayTo, mixUploadsOfSeed, day.From, day.To)
	}
}

// A plan reads no copy, so it says which values it made up that the run reads from the copy, by the
// entries that carry them: the sizes of the mix's uploads, with the window the run reads them in,
// which is the copy's last full day for a mix of a day after its recovery point, and what the
// created issues hold. A read whose path holds no drawn value is named by none of them but the
// callers'.
func TestAPlanNamesTheValuesItMadeUp(t *testing.T) {
	t.Parallel()
	const issueUploads, projectUploads = "POST /api/v1/issues/{key}/artifacts", "POST /api/v1/projects/{key}/artifacts"
	liveSizes := func(p mixPlanCounts) string {
		t.Helper()
		for _, made := range p.MadeUp {
			if slices.Equal(slices.Sorted(slices.Values(made.Entries)), []string{issueUploads, projectUploads}) {
				return made.Live
			}
		}
		t.Fatalf("the plan names no value made up for its uploads alone: %+v", p.MadeUp)
		return ""
	}
	p, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-rate-multiple", "0.01", "-session-multiple", "0.01"})
	if err != nil {
		t.Fatal(err)
	}
	if live := liveSizes(p); !strings.Contains(live, "2026-11-30T05:00:00Z") || !strings.Contains(live, "2026-12-01T05:00:00Z") {
		t.Errorf("the plan says the run reads its upload sizes from %q, want the mix's day moved by the copy's hour of shift", live)
	}
	const creates, inbox = "POST /api/v1/issues", "GET /api/v1/inbox"
	created := slices.ContainsFunc(p.MadeUp, func(made mixPlanMadeUp) bool { return slices.Equal(made.Entries, []string{creates}) })
	if !created {
		t.Errorf("the plan names no value made up for its creates alone: %+v", p.MadeUp)
	}

	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	doc.Source.From, doc.Source.To = doc.Source.From.Add(5*24*time.Hour), doc.Source.To.Add(5*24*time.Hour)
	doc.Routes = append(doc.Routes, readRoute(http.MethodGet, "/api/v1/inbox", 2*mixRefuseAbove))
	later := planMix(planServerMix(t, doc), time.Minute, requestStream)
	if live := liveSizes(later); !strings.Contains(live, "2026-11-30T01:00:00Z") || !strings.Contains(live, "2026-12-01T01:00:00Z") {
		t.Errorf("for a mix of a later day the plan says the run reads its upload sizes from %q, want the copy's last full day moved by its hour of shift", live)
	}
	var named int
	for _, made := range later.MadeUp {
		if slices.Contains(made.Entries, inbox) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("the plan names %d values made up for %s, want its callers alone: %+v", named, inbox, later.MadeUp)
	}
}

var seedTestProjects = []seedProject{{"LGA", 8}, {"LGB", 4}}

func seedTestDatabase(t *testing.T) (*store.Store, http.Handler, time.Time, time.Time) {
	t.Helper()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	start := time.Now().UTC()
	if _, err := seed(context.Background(), newAPI(srv.URL, mixAgentToken, 4), seedTestProjects, 2, 2); err != nil {
		t.Fatal(err)
	}
	return database, handler, start, time.Now().UTC()
}

// The seed holds the items the mix's Legion, handoff and upload routes name, each written through
// the route its writer uses: each issue that holds a plan of its project's Legion daemon, one in
// seedWorkEvery, holds two phases' handoffs, a step run and a retro run of the daemon, each a
// record of the issue as the replay's pools read one (mixUUIDTables), and an uploaded file.
func TestTheSeedHoldsWhatTheMixsLegionHandoffAndUploadRoutesName(t *testing.T) {
	t.Parallel()
	database, _, _, _ := seedTestDatabase(t)
	ctx := context.Background()
	issuesOf := func(q string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(keys)
		return keys
	}
	records := func(table mixIDTable) string {
		return `select attributes->>'issue' from public.workflow_nodes where ` + table.Where
	}
	_, retros := holeResolver("/api/v1/issues/{key}/steps/{id}/rating", "id")
	worked := issuesOf(records(workflowNode(workflowstore.KindPlan)))
	if len(worked) != 3 || len(slices.Compact(slices.Clone(worked))) != 3 {
		t.Fatalf("the seed holds plans of %v, want one plan of each of 3 issues", worked)
	}
	for _, c := range []struct {
		what, query string
		each        int
	}{
		{"handoffs", `select issue_key from public.handoffs`, 2},
		{"runs", records(workflowNode(workflowstore.KindStep)), 2},
		{"retro runs", records(retros), 1},
		{"uploaded files", `select a.issue_key from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id
			where v.size is not null and v.markdown is null`, 1},
	} {
		var want []string
		for _, key := range worked {
			for range c.each {
				want = append(want, key)
			}
		}
		if got := issuesOf(c.query); !slices.Equal(got, want) {
			t.Errorf("the seed holds %s of %v, want %d of each issue that holds a plan, %v", c.what, got, c.each, worked)
		}
	}
}

// A copy of the seed, which holds none of production's issues and nothing of the mix's day, sends
// each route of the mix whose items the seed holds: the Legion daemon's plan, step and rating
// writes, each landing on a record of the issue its path names (a record the copy held or a new
// run of one), the two uploads and the read of named handoffs, each naming an item the copy holds,
// and each answered 2xx; an issue's upload, which a closed issue refuses 409 ISSUE_CLOSED, lands on
// an open issue though the seed closed some issues and the test closes half the open ones it did
// not work. Taken for a copy of production, the same database holds the mix to its day and its
// issues, and refuses the uploads and the handoffs read.
func TestACopyOfTheSeedSendsTheMixsLegionHandoffAndUploadRoutes(t *testing.T) {
	t.Parallel()
	database, handler, start, end := seedTestDatabase(t)
	ctx := context.Background()
	idle, err := database.Pool.Query(ctx, `select i.key from issues i where i.closed_at is null
		and not exists (select 1 from workflow_nodes n where n.attributes->>'issue' = i.key) order by i.key`)
	if err != nil {
		t.Fatal(err)
	}
	unworked, err := pgx.CollectRows(idle, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for i, key := range unworked {
		if i%2 == 0 {
			editTestOK(t, handler, http.MethodPatch, "/api/v1/issues/"+key, "alice", map[string]any{"status": "done"})
		}
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: end.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Source.Kind != copySourceSeed {
		t.Fatalf("the copy's source is %q, want %q", rec.Source.Kind, copySourceSeed)
	}
	const (
		plans          = "PUT /api/v1/issues/{key}/plans/{id}"
		steps          = "PUT /api/v1/issues/{key}/steps/{id}"
		ratings        = "PUT /api/v1/issues/{key}/steps/{id}/rating"
		issueUploads   = "POST /api/v1/issues/{key}/artifacts"
		projectUploads = "POST /api/v1/projects/{key}/artifacts"
		bodies         = "GET /api/v1/issues/{key}/handoffs/bodies"
	)
	issues := spreadOf("key", []string{"INFRA-101", "INFRA-202"})
	ids := spreadOf("id", []string{"5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"})
	route := func(name string, keys ...mixKeySpread) mixRoute {
		method, pattern, _ := strings.Cut(name, " ")
		r := readRoute(method, pattern, 2*mixRefuseAbove, keys...)
		if method != http.MethodGet {
			r.Kind = kindWrite
		}
		return r
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion,
		Source: mixSource{From: time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)},
		Routes: []mixRoute{route(plans, issues, ids), route(steps, issues, ids), route(ratings, issues, ids), route(issueUploads, issues),
			route(projectUploads, spreadOf("key", []string{"INFRA"})), route(bodies, issues)}}
	held := func(q string) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	sizes := held(`select size::text from artifact_versions where size is not null and markdown is null`)
	s := planAsTheRunDoes(t, database, doc, *rec)
	t.Cleanup(s.edits.close)
	asProduction := *rec
	asProduction.Source.Kind = copySourceDump
	_, production := prepareAsTheRunDoes(t, database, doc, asProduction)
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(5, 11))
	sent := map[string]int{}
	issueOf := workflowIssues(t, ctx, database, 300, *rec)
	var lastWorkflow mixRequest
	for range 240 {
		req, ok := d.draw(r)
		if !ok {
			continue
		}
		path, rawQuery, _ := strings.Cut(req.path, "?")
		segments := strings.Split(path, "/")
		switch req.entry.Name {
		case plans, steps, ratings:
			if issueOf[segments[6]] != segments[4] {
				t.Fatalf("%s names %s, which the copy holds, or holds the record it is a run of, under %q", req.path, segments[6], issueOf[segments[6]])
			}
		case issueUploads, projectUploads:
			if version, ok := req.body.(*mixNewVersion); ok {
				var named string
				if err := database.Pool.QueryRow(ctx, `select coalesce(issue_key, project_key) from artifacts where id = $1::uuid`, version.id).Scan(&named); err != nil || named != segments[4] {
					t.Fatalf("%s names the document %s of %s, want a document of the owner the path names", req.path, version.id, named)
				}
				break
			}
			up, ok := req.body.(mixUpload)
			if !ok || (up.Text == "" && !slices.Contains(sizes, strconv.Itoa(up.Size))) || (up.Text != "" && up.Size != len(up.Text)) {
				t.Fatalf("%s drew %#v, want a file of a size the seed uploaded, one of %v, or a document", req.path, req.body, sizes)
			}
		case bodies:
			query, err := url.ParseQuery(rawQuery)
			if err != nil {
				t.Fatal(err)
			}
			named := strings.Split(query.Get("ids"), ",")
			var of int
			if err := database.Pool.QueryRow(ctx, `select count(*) from handoffs where issue_key = $1 and id::text = any($2)`, segments[4], named).Scan(&of); err != nil {
				t.Fatal(err)
			}
			if of != len(named) {
				t.Fatalf("%s names %d handoffs, of which the copy holds %d of %s", req.path, len(named), of, segments[4])
			}
		}
		answer := sendAsTheReplay(t, ctx, handler, req)
		if _, version := req.body.(*mixNewVersion); version && answer.Code == 0 {
			continue
		}
		if answer.Code/100 != 2 {
			t.Fatalf("%s %s as the replay sends it answered %d: %.300s", req.method, req.path, answer.Code, answer.Body.String())
		}
		switch req.entry.Name {
		case plans, steps, ratings:
			checkWorkflowIssue(t, ctx, database, req)
			lastWorkflow = req
		}
		sent[req.entry.Name]++
	}
	for _, name := range []string{plans, steps, ratings, issueUploads, projectUploads, bodies} {
		if sent[name] == 0 {
			t.Errorf("the replay of a copy of the seed sent no %s (left out: %q)", name, leftOutWhy(s, name))
		}
	}
	if lastWorkflow.path != "" {
		parts := strings.Split(lastWorkflow.path, "/")
		project, number, err := splitIssueKey(parts[4])
		if err != nil {
			t.Fatal(err)
		}
		span := rec.projectSpans()[project]
		if number > span {
			number -= span
		} else {
			number += span
		}
		parts[4] = fmt.Sprintf("%s-%d", project, number)
		lastWorkflow.path = strings.Join(parts, "/")
		if answer := sendAsTheReplay(t, ctx, handler, lastWorkflow); answer.Code != http.StatusConflict {
			t.Fatalf("a workflow write under another replica's issue answered %d: %s: %.300s", answer.Code, lastWorkflow.path, answer.Body.String())
		}
	}

	refused := func(name string) bool {
		return production != nil && strings.Contains(production.Error(), "\n  "+name+" (")
	}
	for _, name := range []string{issueUploads, projectUploads, bodies} {
		if !refused(name) {
			t.Errorf("taken for a copy of production, the seed's copy planned %s, which names the mix's day or its issues, with %v; want it refused", name, production)
		}
	}
	for _, name := range []string{plans, steps, ratings} {
		if refused(name) {
			t.Errorf("taken for a copy of production, the seed's copy refused %s, whose records it holds: %v", name, production)
		}
	}
}

// A block route whose {id} and {block_id} correlate fills with a block of the copy goes out
// whatever the mix kept of those holes: the placeholders the redactor wrote for its block ids,
// which the route never sends, do not leave it out.
func TestABlockRouteGoesOutWhateverTheMixRedactedOfItsHoles(t *testing.T) {
	t.Parallel()
	placeholder := newRedactor(false).hole("block_id", "intro paragraph")
	const name = "GET /api/v1/artifacts/{id}/blocks/{block_id}"
	doc := serverRoutesMix([]dispatchapi.MountedRoute{{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/blocks/{block_id}"}}, 2*mixRefuseAbove)
	doc.Routes[0].Keys = []mixKeySpread{spreadOf("block_id", []string{placeholder})}
	s := planServerMix(t, doc)
	if s.entry(name) == nil {
		t.Fatalf("the replay sends no %s (left out: %q)", name, leftOutWhy(s, name))
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		if req, _ := d.draw(r); strings.HasSuffix(req.path, "/"+placeholder) {
			t.Fatalf("the replay sent %s, the redactor's placeholder", req.path)
		}
	}
}

// The step reads the id pools a draw takes an id from and no other: an id hole drawn by its
// spread's rest reads its table's ids, and a hole correlate fills with an item of the copy (a
// block and its document) or whose spread has no rest reads none.
func TestTheStepReadsOnlyTheIDPoolsADrawUses(t *testing.T) {
	t.Parallel()
	doc := serverRoutesMix([]dispatchapi.MountedRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}/blocks/{block_id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/asks/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/comments/{id}"},
	}, mixRefuseAbove)
	withRest := func(hole string) mixKeySpread {
		spread := spreadOf(hole, []string{"0d1e2f3a-4b5c-4d6e-8f70-1a2b3c4d5e6f"})
		spread.Distinct, spread.RestWeight = 40, 0.5
		return spread
	}
	doc.Routes[0].Keys = []mixKeySpread{withRest("id"), withRest("block_id")}
	doc.Routes[1].Keys = []mixKeySpread{withRest("id")}
	doc.Routes[2].Keys = []mixKeySpread{spreadOf("id", []string{"2f6d4a90-77aa-4c1b-8c3e-0a1b2c3d4e5f"})}
	var got []string
	for _, table := range mixPlannedIDPools(planServerMix(t, doc)) {
		got = append(got, table.pool())
	}
	if want := []string{"asks"}; !slices.Equal(got, want) {
		t.Errorf("the step reads the id pools %q, want %q: the asks' rest alone draws from one", got, want)
	}
}

// The replay finds again each placeholder the redactor writes for a wildcard's value that is no
// key, id or number, and takes for one no key the redactor keeps.
func TestTheReplayKnowsEachPlaceholderTheRedactorWrites(t *testing.T) {
	t.Parallel()
	red := newRedactor(false)
	const route = "/api/v1/issues/{key}/artifacts/{slug}"
	for _, slug := range []string{"design notes", "spec", "a-b-7"} {
		holes := pathHoles(route, red.path(route, "/api/v1/issues/ACME-7/artifacts/"+slug))
		r := &mixRoute{}
		for _, h := range holes {
			r.Keys = append(r.Keys, spreadOf(h.Key, []string{h.Value}))
		}
		if !redactedHole(r, "slug") {
			t.Errorf("the redactor wrote %+v for slug %q, and the replay does not take it for its placeholder", holes, slug)
		}
		if redactedHole(r, "key") {
			t.Errorf("the replay takes the key the redactor kept, %+v, for a placeholder", holes)
		}
	}
}

// Every placeholder of each read's query template is a draw the replay fills (mixQueryDraws), and
// a replay of every read of a template sends none of them unfilled.
func TestEveryPlaceholderOfAReadsQueryIsADrawTheReplayFills(t *testing.T) {
	t.Parallel()
	placeholder := regexp.MustCompile(`\{[^{}]*\}`)
	var routes []dispatchapi.MountedRoute
	for _, mount := range sortedKeys(mixReadQueries) {
		q := mixReadQueries[mount]
		for _, p := range placeholder.FindAllString(q.Query, -1) {
			if !slices.Contains(mixQueryDraws, mixQueryDraw(p)) {
				t.Errorf("%s's query %q holds %s, which is no draw the replay fills", mount, q.Query, p)
			}
		}
		if q.Query != "" {
			method, pattern, _ := strings.Cut(mount, " ")
			routes = append(routes, dispatchapi.MountedRoute{Method: method, Pattern: pattern})
		}
	}
	s := planServerMix(t, serverRoutesMix(routes, mixRefuseAbove))
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(9, 9))
	for range 2000 {
		req, _ := d.draw(r)
		if _, query, _ := strings.Cut(req.path, "?"); strings.ContainsAny(query, "{}") {
			t.Fatalf("%s went out with a draw unfilled: %s", req.entry.Name, req.path)
		}
	}
}

// TestMixOnlyPlansOnItsOwnEntrysPools: the step reads the pools of -mix-only's one entry alone,
// and its plan judges that entry alone, so another write of the mix above mixRefuseAbove a day,
// whose pool the step did not read, refuses nothing. The control is the same pools planned for
// the whole mix, which refuses that other write.
func TestMixOnlyPlansOnItsOwnEntrysPools(t *testing.T) {
	t.Parallel()
	const claims, answers = "POST /api/v1/issues/{key}/claim", "POST /api/v1/asks/{id}/answer"
	var routes []mixRoute
	for _, mount := range []string{claims, answers} {
		method, pattern, _ := strings.Cut(mount, " ")
		r := readRoute(method, pattern, 2*mixRefuseAbove)
		r.Kind = kindWrite
		routes = append(routes, r)
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: routes}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	pool := newMixTargetPool(true, nil)
	pool.hold(mixTarget{id: "ED-1", source: "ED-1"})
	pools := mixPools{read: true, targets: map[string]*mixTargetPool{claims: pool}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, only: claims}
	if s, err := planMixSetup(o, doc, "", rec, "", pools); err != nil || len(s.entries) != 1 || s.entries[0].Name != claims {
		t.Errorf("-mix-only %s on the pools of that entry alone planned %v: %v", claims, s, err)
	}
	o.only = ""
	if _, err := planMixSetup(o, doc, "", rec, "", pools); err == nil || !strings.Contains(err.Error(), answers) {
		t.Errorf("the whole mix on the pools of %s alone was planned (%v); want %s refused", claims, err, answers)
	}
}

func writeTestFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := writeFileAtomic(path, b); err != nil {
		t.Fatal(err)
	}
}
