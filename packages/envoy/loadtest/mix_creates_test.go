package main

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const createSourceSpec = "# Spec\n\nThe queue's other end is ED-1.\n\n" + editAskBlock + "\n\nThe service reads the queue.\n"

type createDebt struct {
	name, query string
	deferred    bool
}

var createDebts = []createDebt{
	{name: "references it holds", query: `select count(*) from refs where from_kind = 'artifact' and from_id = $1::text`},
	{name: "refs_forms_owed rows", deferred: true, query: `select count(*) from refs_forms_owed where id = $1::uuid
		or id in (select id from asks where block_artifact_id = $1::uuid or issue_key = $2)`},
	{name: "documents owed their excerpts", deferred: true, query: `select count(*) from (` + referenceExcerptsOwing + `) o where o.from_id = $1::text`},
}

func (c targetCopy) newestIssue(t *testing.T) (key, doc string) {
	t.Helper()
	if err := c.database.Pool.QueryRow(context.Background(), `select i.key, a.id::text from issues i join artifacts a on a.issue_key = i.key and a.is_primary
		order by i.number desc limit 1`).Scan(&key, &doc); err != nil {
		t.Fatal(err)
	}
	return key, doc
}

func (c targetCopy) debts(t *testing.T, doc, key string) []int64 {
	t.Helper()
	out := make([]int64, len(createDebts))
	for i, debt := range createDebts {
		args := []any{doc}
		if strings.Contains(debt.query, "$2") {
			args = append(args, key)
		}
		if err := c.database.Pool.QueryRow(context.Background(), debt.query, args...).Scan(&out[i]); err != nil {
			t.Fatalf("count %s: %v", debt.name, err)
		}
	}
	return out
}

// TestAReplayedSpecCarriesACopiedSpecsText: the replay's issue create draws its spec from the
// copy's closed issues' specs as their creates wrote them (loadMixSpecs, each spec's first
// version; an open issue's would be refused 409 POSSIBLE_DUPLICATE of its source) and sends it
// through mixRun.send, so the issue it makes holds that text byte for byte. For a source with an
// ask block and a mention of another issue, the new spec holds its mention; under production's
// bound of 2,000 blocks the create indexes its blocks and excerpts in its own request and owes
// the reconciliations nothing, and above it (DeferBlockIndexBlocks 1) it owes refs_forms_owed the
// document and the reference excerpt reconciliation its excerpts. The control, the one-paragraph
// spec the replay sent before, holds no mention and owes neither.
func TestAReplayedSpecCarriesACopiedSpecsText(t *testing.T) {
	t.Parallel()
	for _, deferBlocks := range []int{0, 1} {
		t.Run("bound "+strconv.Itoa(deferBlocks), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			c := targetCopy{handler: newEditTestServer(t, database, deferBlocks), database: database}
			c.server = httptest.NewServer(c.handler)
			t.Cleanup(c.server.Close)
			c.url = isolatedTestDatabaseURL(t, ctx, database)
			editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
			editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "The queue's other side", "spec": "# Other\n\nThe queue's other end.\n"})
			editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "Drain the queue", "spec": createSourceSpec})
			sourceKey, sourceDoc := c.newestIssue(t)
			source := c.value(t, `select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid and v.number = 1`, sourceDoc)
			editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/"+sourceKey, "alice", map[string]any{"status": "done"})
			if closed := c.value(t, `select (closed_at is not null)::text from issues where key = $1`, sourceKey); closed != "true" {
				t.Fatalf("UNKNOWN: %s is not closed after its status was set to done", sourceKey)
			}

			r := mixRoute{Method: http.MethodPost, Route: "/api/v1/issues", Family: classifyRoute(http.MethodPost, "/api/v1/issues").Family, Kind: kindWrite,
				RequestsPerDay: 1000, Basis: mixBasisExact, Statuses: landing, CallerKinds: map[string]float64{accesslog.KindSession: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}}
			doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{r}}
			rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 2}},
				WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 1}}},
				Census:       copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
			o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}
			s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
			if err != nil {
				t.Fatal(err)
			}
			pools, err := loadMixPools(ctx, c.url, s)
			if err != nil {
				t.Fatal(err)
			}
			if len(pools.specs) != 1 {
				t.Fatalf("the copy's spec pool holds %d texts, want the closed issue's spec", len(pools.specs))
			}
			if s, err = planMixSetup(o, doc, "", rec, "", pools); err != nil {
				t.Fatal(err)
			}
			mr := newMixRun(s, newLogger("test", io.Discard))
			d := newMixDrawer(s, []string{traceSession}, 7159, func() int64 { return 1 })
			rng := rand.New(rand.NewPCG(3, 9))
			var req mixRequest
			for range 64 {
				if req, _ = d.draw(rng); req.body.(map[string]any)["spec"] == source {
					break
				}
			}
			if req.body.(map[string]any)["spec"] != source {
				t.Fatal("64 replayed creates never carried the copied spec's text")
			}
			for _, table := range []string{"refs_forms_owed", "reference_excerpt_owed"} {
				if _, err := database.Pool.Exec(ctx, `delete from `+table); err != nil {
					t.Fatal(err)
				}
			}
			if status := c.send(t, mr, req); status != http.StatusCreated {
				t.Fatalf("the replayed create was answered %d, want 201", status)
			}
			key, created := c.newestIssue(t)
			if _, text := newestVersion(t, database.Pool, created); !sameText(text, source) {
				t.Fatalf("the replayed create made a spec of\n%q\nwant the source's\n%q", text, source)
			}
			copied := c.debts(t, created, key)

			control := req
			control.body = map[string]any{"project": "ED", "title": "One paragraph", "spec": s.text(rng, markerTag(7159, 2), 120), "actor": sessionActor(traceSession)}
			if status := c.send(t, mr, control); status != http.StatusCreated {
				t.Fatalf("the control create was answered %d, want 201", status)
			}
			controlKey, controlDoc := c.newestIssue(t)
			old := c.debts(t, controlDoc, controlKey)

			for i, debt := range createDebts {
				t.Logf("%s: the copied spec's create leaves %d, the one-paragraph control %d", debt.name, copied[i], old[i])
				if want := !debt.deferred || deferBlocks > 0; (copied[i] > 0) != want {
					t.Errorf("the copied spec's create leaves %d %s, want some %t", copied[i], debt.name, want)
				}
				if old[i] != 0 {
					t.Errorf("the one-paragraph control leaves %d %s, want none", old[i], debt.name)
				}
			}
		})
	}
}

// TestTheReplaysCreatesTakeEachCopiedSpecOnceBeforeAnyTwice: every drawer of a run's copies draws
// the copy's closed specs from one cursor in their loaded order, whatever the drawers' random
// states: two drawers that each draw five arrivals of two phase copies at once (the copies of one
// arrival share its random state) carry each of a pool of 20 specs once in 20 creates, and the
// next create carries one again. Two open issues of one spec would refuse each other's create 409
// POSSIBLE_DUPLICATE.
func TestTheReplaysCreatesTakeEachCopiedSpecOnceBeforeAnyTwice(t *testing.T) {
	t.Parallel()
	r := mixRoute{Method: http.MethodPost, Route: "/api/v1/issues", Family: classifyRoute(http.MethodPost, "/api/v1/issues").Family, Kind: kindWrite,
		RequestsPerDay: 1000, Basis: mixBasisExact, Statuses: landing, CallerKinds: map[string]float64{accesslog.KindSession: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{r}}
	rec := copyRecord{Multiple: 2, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 2}},
		WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 1}}}}
	pools := dryMixPools(16)
	for i := range 20 {
		pools.specs = append(pools.specs, "# Spec "+strconv.Itoa(i)+"\n\nThe queue's side "+strconv.Itoa(i)+".\n")
	}
	pools.specNext = new(atomic.Uint64)
	const drawers, arrivals, copies = 2, 5, 2
	drawn := make(chan string, len(pools.specs))
	var wg sync.WaitGroup
	var last *mixDrawer
	for k := range drawers {
		s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, phaseCopies: copies}, doc, "", rec, "", pools)
		if err != nil {
			t.Fatal(err)
		}
		d := newMixDrawer(s, []string{traceSession}, int64(7159+k), func() int64 { return 1 })
		last = d
		wg.Go(func() {
			for seed := range uint64(arrivals) {
				reqs, _ := d.drawCopies(seed)
				for _, req := range reqs {
					spec, _ := req.body.(map[string]any)["spec"].(string)
					drawn <- spec
				}
			}
		})
	}
	wg.Wait()
	close(drawn)
	seen := map[string]int{}
	for spec := range drawn {
		if seen[spec]++; seen[spec] > 1 {
			t.Errorf("the copies' %d creates carried %q twice before each of the %d specs had gone once", drawers*arrivals*copies, spec, len(pools.specs))
		}
	}
	if len(seen) != len(pools.specs) {
		t.Fatalf("%d creates carried %d distinct specs, want the pool's %d", drawers*arrivals*copies, len(seen), len(pools.specs))
	}
	lastCopies, _ := last.drawCopies(arrivals)
	if spec, _ := lastCopies[0].body.(map[string]any)["spec"].(string); seen[spec] == 0 {
		t.Errorf("the create after the pool's 20 carried %q, a spec of none of them", spec)
	}
}

// TestTheReplaysSpecPoolHoldsEachCopiedTextOnce: two closed issues of one spec text and a third of
// another leave the create's spec pool two texts, so no create repeats a text before each copied
// text has gone once. The control is the pool read with one text for each closed issue: three.
func TestTheReplaysSpecPoolHoldsEachCopiedTextOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newEditTestServer(t, database, 0)
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	for i, spec := range []string{"# Spec\n\nThe queue drains.\n", "# Spec\n\nThe queue drains.\n", "# Spec\n\nThe pool grows.\n"} {
		var created struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice",
			map[string]any{"project": "ED", "title": "Issue " + strconv.Itoa(i), "spec": spec}), &created); err != nil {
			t.Fatal(err)
		}
		editTestOK(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, "alice", map[string]any{"status": "done"})
	}
	r := mixRoute{Method: http.MethodPost, Route: "/api/v1/issues", Family: classifyRoute(http.MethodPost, "/api/v1/issues").Family, Kind: kindWrite,
		RequestsPerDay: 1000, Basis: mixBasisExact, Statuses: landing, CallerKinds: map[string]float64{accesslog.KindSession: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{r}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 1}}}}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	pools, err := loadMixPools(ctx, isolatedTestDatabaseURL(t, ctx, database), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(pools.specs) != 2 || pools.specs[0] == pools.specs[1] {
		t.Errorf("the copy's three closed specs of two texts leave the pool %d texts %q, want the two texts once each", len(pools.specs), pools.specs)
	}
}

// TestTheReplaysCreatesPassTheNearCopyGateAsTheDaysDid: the near-copy gate refuses a create 409
// POSSIBLE_DUPLICATE whose rarest words an open issue of its project holds, unless it asks for
// force (internal/dispatch/api/duplicates.go, issue_create.go), and near_copy_checks records
// whether each create of the day asked. The seed's creates ask for it each time, so on a copy of
// the seed, with a third of its open issues closed here so that their specs near-copy the open
// issues of the same words, the replay asks at the seed's share and none of 30 creates is
// refused. The control is each create without force, as the replay sent it before: some are
// refused 409. The log splits those refusals between the specs closed here and the closed specs
// the seed wrote itself.
func TestTheReplaysCreatesPassTheNearCopyGateAsTheDaysDid(t *testing.T) {
	t.Parallel()
	database, handler, start, _ := seedTestDatabase(t)
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select key from issues where closed_at is null order by key`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var closed []string
	for i, key := range keys {
		if i%3 == 0 {
			editTestOK(t, handler, http.MethodPatch, "/api/v1/issues/"+key, "alice", map[string]any{"status": "done"})
			closed = append(closed, key)
		}
	}
	rows, err = database.Pool.Query(ctx, `select `+versions.TextOf("v")+` from artifacts a join artifact_versions v on v.artifact_id = a.id and v.number = 1
		where a.is_primary and a.issue_key = any($1)`, closed)
	if err != nil {
		t.Fatal(err)
	}
	closedHere := map[string]bool{}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range texts {
		closedHere[text] = true
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true,
		RecoveryPoint: start, WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: time.Now().UTC().Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	route := readRoute(http.MethodPost, "/api/v1/issues", 2*mixRefuseAbove)
	route.Kind = kindWrite
	s := planAsTheRunDoes(t, database, mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{route}}, *rec)
	if len(s.pools.specs) == 0 {
		t.Fatal("UNKNOWN: the copy's spec pool holds none of the closed issues' specs")
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(5, 11))
	refused, controls := 0, 0
	var seeds, seedRefusals int
	for range 30 {
		req, _ := d.draw(r)
		control := req
		control.body = maps.Clone(req.body.(map[string]any))
		delete(control.body.(map[string]any), "force")
		ownSpec := !closedHere[req.body.(map[string]any)["spec"].(string)]
		if ownSpec {
			seeds++
		}
		if answer := sendAsTheReplay(t, ctx, handler, control); answer.Code == http.StatusConflict {
			controls++
			if ownSpec {
				seedRefusals++
			}
		}
		if answer := sendAsTheReplay(t, ctx, handler, req); answer.Code/100 != 2 {
			refused++
			t.Errorf("the replayed create %v was answered %d: %.300s", req.body.(map[string]any)["force"], answer.Code, answer.Body.String())
		}
	}
	t.Logf("the seed's creates asked for force at %.2f; of 30 replayed creates %d were refused, and without force %d were refused 409, %d of the %d that carried a closed spec the seed wrote itself",
		s.pools.forcedCreates, refused, controls, seedRefusals, seeds)
	if controls == 0 {
		t.Errorf("UNKNOWN: no create without force was refused 409, so the test shows nothing of the gate")
	}
}

const forceSpec = "# Spec\n\nThe harbor telemetry quartz lantern ledger reconciles velvet turbine almanac readings against cobalt meadow beacons nightly.\n"

// TestTheReplaysCreatesAskForForceAtTheDaysShare: the replay's creates ask for force at the share
// of the day's creates near_copy_checks records as asking for it, and no more, so a create the
// day did not force still meets the near-copy gate as the day's refused creates did. With one of
// the day's four creates forced and a closed spec that near-copies an open issue, a quarter of 400
// drawn creates ask for force; of 40 sent, each forced one lands and some unforced one is refused
// 409. The controls are force on every create and on none, each off the day's share.
func TestTheReplaysCreatesAskForForceAtTheDaysShare(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	const title = "Drain the queue, size the pool, name the lane: harbor telemetry"
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": title, "spec": forceSpec})
	var donor struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice",
		map[string]any{"project": "ED", "title": title, "spec": forceSpec, "force": true}), &donor); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/"+donor.Key, "alice", map[string]any{"status": "done"})
	if _, err := c.database.Pool.Exec(ctx, `delete from near_copy_checks`); err != nil {
		t.Fatal(err)
	}
	for _, force := range []bool{true, false, false, false} {
		if _, err := c.database.Pool.Exec(ctx, `insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256,
			issue_key, refuse_score, nudge_score) values ('ED', 'session', 'ses-writer', 'passed', $1, 'A create', '', 'ED-1', 0.8, 0.6)`, force); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	doc := mixDocument{Schema: mixSchema, Source: mixSource{From: now.Add(-time.Hour), To: now.Add(time.Hour)},
		Routes: []mixRoute{targetRoute("POST /api/v1/issues", accesslog.KindSession, landing)}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 5}},
		WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 1}}}}
	mr, d := c.drawerOn(t, doc, rec)
	if len(mr.setup.pools.specs) != 1 {
		t.Fatalf("UNKNOWN: the spec pool holds %q, want the closed donor's spec alone", mr.setup.pools.specs)
	}
	r := rand.New(rand.NewPCG(5, 11))
	forced := 0
	const draws = 400
	for range draws {
		if req, _ := d.draw(r); req.body.(map[string]any)["force"] == true {
			forced++
		}
	}
	if share := float64(forced) / draws; share < 0.25-0.07 || share > 0.25+0.07 {
		t.Errorf("%d of %d drawn creates asked for force, a share of %.3f; the day's is 0.25", forced, draws, share)
	}
	refused := 0
	for range 40 {
		req, _ := d.draw(r)
		status := c.send(t, mr, req)
		switch {
		case req.body.(map[string]any)["force"] == true && status/100 != 2:
			t.Errorf("a forced create was answered %d", status)
		case req.body.(map[string]any)["force"] != true && status == http.StatusConflict:
			refused++
		}
	}
	if refused == 0 {
		t.Errorf("no create the replay did not force was refused 409: the day's refusals are gone")
	}
	t.Logf("%d of %d drawn creates asked for force; of 40 sent, %d unforced were refused 409", forced, draws, refused)
}
