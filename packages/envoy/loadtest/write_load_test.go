package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func writeLoadTestPlan(seed uint64, rate float64) writeLoadPlan {
	settings := writeLoadSettings{seed: seed, rate: rate, warmup: 30 * time.Second, duration: 10 * time.Minute, probeInterval: 10 * time.Second}
	actors := []string{"seed-session-00001", "seed-session-00002", "seed-session-00003"}
	projects := []string{"SEED1", "SEED10", "SEED2"}
	open := []string{"SEED1-1", "SEED1-2", "SEED10-4", "SEED2-7"}
	issues := make([]string, writeLoadFixtures)
	for i := range issues {
		issues[i] = projects[i%len(projects)] + "-" + strconv.Itoa(100+i)
	}
	probe := writeLoadProbeFixtures{Projects: []string{writeLoadProbeProjectA, writeLoadProbeProjectB}, HostIssue: "WLPA-1", MoveIssue: "WLPA-2",
		MoveIssueNumber: writeLoadMoveNumber, VisibilityComment: writeLoadID(seed, "probe-visibility-comment", 0), VisibilityAuthor: "seed@dispatch.invalid"}
	return buildWriteLoadPlan(settings, actors, projects, open, writeLoadSlots(seed, actors, projects, issues), probe)
}

func TestWriteLoadPlanIsFrozenBySeed(t *testing.T) {
	first, err := encodeWriteLoadPlan(writeLoadTestPlan(7302, writeLoadDefaultRate))
	if err != nil {
		t.Fatal(err)
	}
	second, err := encodeWriteLoadPlan(writeLoadTestPlan(7302, writeLoadDefaultRate))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("two plans of one seed and one snapshot's targets differ")
	}
	other, err := encodeWriteLoadPlan(writeLoadTestPlan(7303, writeLoadDefaultRate))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, other) {
		t.Fatal("two seeds gave one plan")
	}
	var decoded writeLoadPlan
	if err := json.Unmarshal(first, &decoded); err != nil {
		t.Fatal(err)
	}
	again, err := encodeWriteLoadPlan(decoded)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("a plan read back does not encode to its own bytes (%v)", err)
	}
}

func TestWriteLoadRequestsAreTenEqualClassesOnOwnedFixtures(t *testing.T) {
	plan := writeLoadTestPlan(7302, writeLoadDefaultRate*10)
	owner := map[string]writeLoadFixture{}
	for _, fixture := range plan.Fixtures {
		owner[fixture.ID] = fixture
	}
	counts := map[string]int{}
	var last int64
	for i, request := range plan.Requests {
		if request.Sequence != i+1 || request.OffsetNS < last || request.OffsetNS >= (10*time.Minute+30*time.Second).Nanoseconds() {
			t.Fatalf("request %d: sequence %d at offset %d after %d", i, request.Sequence, request.OffsetNS, last)
		}
		last = request.OffsetNS
		counts[request.Class]++
		class := writeLoadClasses[writeLoadClassIndex(request.Class)]
		if request.Method != class.method || request.Route != class.route || strings.Contains(request.Path, "{") {
			t.Fatalf("request %d: %s %s at %s for %s", i, request.Method, request.Route, request.Path, request.Class)
		}
		var body struct {
			Actor map[string]string `json:"actor"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil || body.Actor["kind"] != "session" || body.Actor["id"] != request.Actor {
			t.Fatalf("request %d: body %s does not name its actor %s", i, request.Body, request.Actor)
		}
		if strings.HasSuffix(request.Class, ".edit") {
			id := path.Base(strings.TrimSuffix(request.Path, "/edits"))
			if fixture := owner[id]; fixture.Class != request.Class || fixture.Actor != request.Actor {
				t.Fatalf("request %d is a %s of %s as %s; the fixture is a %s target owned by %q", i, request.Class, id, request.Actor, fixture.Class, fixture.Actor)
			}
		}
	}
	// 10x m1 for 10.5 minutes is about 12,957 arrivals; each class's expected share is a tenth.
	expected := float64(len(plan.Requests)) / float64(len(writeLoadClasses))
	for _, class := range writeLoadClasses {
		if got := float64(counts[class.name]); got < expected*0.9 || got > expected*1.1 {
			t.Errorf("%s has %v of %d requests, want about %v", class.name, got, len(plan.Requests), expected)
		}
	}
	if n := len(plan.Requests); n < 12000 || n > 14000 {
		t.Errorf("%d arrivals at %.4f/s over 630 s", n, plan.Rate)
	}
}

func TestWriteLoadProbeScheduleAlternatesOperationsAtFixedOffsets(t *testing.T) {
	plan := writeLoadTestPlan(7302, writeLoadDefaultRate)
	// 630 s at a 10 s interval: 63 visibility transitions at 0, 10, ... 620 s, each followed by
	// an issue move half an interval later, at 5, 15, ... 625 s.
	if len(plan.Probes) != 126 {
		t.Fatalf("%d probes, want 126", len(plan.Probes))
	}
	for i, probe := range plan.Probes {
		want := writeLoadPlanProbe{Sequence: i + 1, Operation: writeLoadProbeVisibility,
			OffsetNS: (time.Duration(i/2) * 10 * time.Second).Nanoseconds(), Fixture: plan.ProbeFixtures.VisibilityComment}
		if i%2 == 1 {
			want.Operation, want.Fixture = writeLoadProbeIssueMove, plan.ProbeFixtures.MoveIssue
			want.OffsetNS += (5 * time.Second).Nanoseconds()
		}
		if probe != want {
			t.Fatalf("probe %d is %+v, want %+v", i, probe, want)
		}
	}
}

func TestWriteLoadRefusesUnknownProbeOperation(t *testing.T) {
	plan := writeLoadTestPlan(7302, writeLoadDefaultRate)
	plan.Probes[1].Operation = "comment_move"
	encoded, err := encodeWriteLoadPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(file, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := writeLoadConfig{planFile: file, writeLoadSettings: writeLoadSettings{seed: 7302, rate: writeLoadDefaultRate,
		warmup: 30 * time.Second, duration: 10 * time.Minute, probeInterval: 10 * time.Second}}
	// The refusal comes before any connection: the config names no database.
	err = loadWriteLoad(t.Context(), cfg)
	if err == nil || !strings.Contains(err.Error(), `probe 2 names unknown operation "comment_move"`) {
		t.Fatalf("a plan naming an unknown probe operation was answered %v", err)
	}
}

func TestWriteLoadBatchMembersCarryNoTime(t *testing.T) {
	tracer := &writeLoadTracer{}
	ctx := tracer.TraceBatchStart(t.Context(), nil, pgx.TraceBatchStartData{})
	tracer.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "update a", CommandTag: pgconn.NewCommandTag("UPDATE 1")})
	tracer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
	ctx = tracer.TraceQueryStart(t.Context(), nil, pgx.TraceQueryStartData{SQL: "select 1"})
	tracer.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("SELECT 1")})
	encoded, err := json.Marshal(tracer.statements)
	if err != nil {
		t.Fatal(err)
	}
	var statements []struct {
		SQL  string   `json:"sql"`
		MS   *float64 `json:"ms"`
		Rows int64    `json:"rows"`
	}
	if err := json.Unmarshal(encoded, &statements); err != nil || len(statements) != 3 {
		t.Fatalf("statements %s (%v)", encoded, err)
	}
	if statements[0].SQL != "update a" || statements[0].MS != nil || statements[0].Rows != 1 || !bytes.Contains(encoded, []byte(`"ms":null`)) {
		t.Fatalf("a batch member was recorded as %s, want its SQL and rows with ms null", encoded)
	}
	for _, timed := range statements[1:] {
		if timed.MS == nil || *timed.MS < 0 {
			t.Fatalf("a timed entry was recorded as %s, want a non-negative ms", encoded)
		}
	}
}

func TestWriteLoadFixtureIDsAreSeeded(t *testing.T) {
	if writeLoadID(7302, "comment", 3) != writeLoadID(7302, "comment", 3) {
		t.Fatal("one name gave two ids")
	}
	seen := map[string]bool{}
	for _, seed := range []uint64{7302, 7303} {
		for _, kind := range []string{"document", "comment", "ask", "message"} {
			for slot := range writeLoadFixtures {
				id := writeLoadID(seed, kind, slot)
				if seen[id] {
					t.Fatalf("id %s repeats", id)
				}
				seen[id] = true
			}
		}
	}
}

func TestWriteLoadDocumentFixtureHasLiveState(t *testing.T) {
	markdown := writeLoadTexts(7302, 0).document
	rendered, blocks, update, err := writeLoadRender(markdown, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, _, again, err := writeLoadRender(markdown, 1)
	if err != nil || !bytes.Equal(update, again) {
		t.Fatalf("the same fixture produced different durable state: %v", err)
	}
	document := crdt.New()
	if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.Read(document.GetXmlFragment(proofFragment))
	if err != nil {
		t.Fatalf("read the fixture's live document: %v", err)
	}
	live, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil || live != rendered || len(offsets) != len(blocks) {
		t.Fatalf("live state and the indexed version differ: %v", err)
	}
}

func TestWriteLoadCountsTransportFailuresAsCompletedCalls(t *testing.T) {
	counts := writeLoadCounts{Statuses: map[string]int64{}}
	counts.record(callResult{status: 201}, 1)
	counts.record(callResult{status: 500}, 2)
	counts.record(callResult{err: errors.New("connection refused")}, 3)
	// A 200 whose body could not be read is answered, and still no successful call.
	counts.record(callResult{status: 200, err: errors.New("unexpected EOF")}, 4)
	if counts.Completed != 4 || counts.Answered != 3 || counts.Successful != 1 || counts.Errors != 3 || counts.TransportErrors != 2 {
		t.Fatalf("wrong client lifecycle counts: %+v", counts)
	}
	if counts.Statuses["201"] != 1 || counts.Statuses["500"] != 1 || counts.Statuses["200"] != 1 || len(counts.Statuses) != 3 {
		t.Fatalf("wrong HTTP status counts: %v", counts.Statuses)
	}
}
