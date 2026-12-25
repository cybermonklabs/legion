package main

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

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
				if req = d.draw(rng); req.body.(map[string]any)["spec"] == source {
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

// TestTheReplaysCreatesTakeEachCopiedSpecOnceBeforeAnyTwice: the replay's issue creates draw the
// copy's closed specs in their loaded order, whatever the drawer's random state, so 20 creates
// over a pool of 20 specs carry each spec once and the 21st carries the first again. Two open
// issues of one spec would refuse each other's create 409 POSSIBLE_DUPLICATE.
func TestTheReplaysCreatesTakeEachCopiedSpecOnceBeforeAnyTwice(t *testing.T) {
	t.Parallel()
	r := mixRoute{Method: http.MethodPost, Route: "/api/v1/issues", Family: classifyRoute(http.MethodPost, "/api/v1/issues").Family, Kind: kindWrite,
		RequestsPerDay: 1000, Basis: mixBasisExact, Statuses: landing, CallerKinds: map[string]float64{accesslog.KindSession: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{r}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 2}},
		WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ED", Count: 1}}}}
	pools := dryMixPools(16)
	for i := range 20 {
		pools.specs = append(pools.specs, "# Spec "+strconv.Itoa(i)+"\n\nThe queue's side "+strconv.Itoa(i)+".\n")
	}
	pools.specNext = new(atomic.Uint64)
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", pools)
	if err != nil {
		t.Fatal(err)
	}
	d := newMixDrawer(s, []string{traceSession}, 7159, func() int64 { return 1 })
	rng := rand.New(rand.NewPCG(3, 9))
	seen := map[string]int{}
	for i := range len(pools.specs) + 1 {
		spec, _ := d.draw(rng).body.(map[string]any)["spec"].(string)
		if first, again := seen[spec]; again && i < len(pools.specs) {
			t.Fatalf("create %d carried the spec of create %d before each of the %d specs had gone once: %q", i+1, first+1, len(pools.specs), spec)
		}
		seen[spec] = i
	}
	if len(seen) != len(pools.specs) {
		t.Fatalf("%d creates carried %d distinct specs, want the pool's %d", len(pools.specs)+1, len(seen), len(pools.specs))
	}
}
