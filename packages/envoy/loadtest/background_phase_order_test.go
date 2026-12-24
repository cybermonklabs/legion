package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

//nolint:paralleltest // The coverage bound must pass while the compaction read is blocked.
func TestStepOneMarksCoverageBeforeBlockedCompactionReads(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	document := c.documents(t, "CMP", 1)[0]
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1)`, document)
	c.exec(t, `insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'issue', 'm', true, false, 1 from generate_series(1, 3)`)
	var mark int64
	if err := c.database.Pool.QueryRow(ctx, `select max(id) from search_coverage_deltas`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	const coverageBound = 250 * time.Millisecond
	defs := withBound([]backgroundLoopDef{loopDef(t, "compaction sweep"), loopDef(t, "search coverage counts")}, "search coverage counts", coverageBound)
	defs = withBound(defs, "compaction sweep", 5*time.Second)
	var reading atomic.Bool
	var polledWhileReading atomic.Bool
	reader := func(ctx context.Context, id string) (int, error) {
		reading.Store(true)
		defer reading.Store(false)
		if _, err := c.database.Pool.Exec(ctx, `insert into search_coverage_deltas (kind, model, matched, dead, items)
			select 'issue', 'm', true, false, 1 from generate_series(1, 2)`); err != nil {
			return 0, err
		}
		if _, err := c.database.Pool.Exec(ctx, `delete from search_coverage_deltas where id <= $1`, mark); err != nil {
			return 0, err
		}
		if !sleepUntil(ctx, time.Now().Add(2*coverageBound)) {
			return 0, ctx.Err()
		}
		_, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed where artifact_id = $1`, id)
		return http.StatusOK, err
	}
	wait := func(ctx context.Context, d time.Duration) bool {
		if reading.Load() {
			polledWhileReading.Store(true)
		}
		return sleepUntil(ctx, time.Now().Add(d))
	}
	drained, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 10*time.Second, 10*time.Millisecond, reader, seesAllBut(new(atomic.Int64)), wait)
	if err != nil {
		t.Fatalf("step 1 drained its original coverage while compaction reads were blocked: %v", err)
	}
	if !polledWhileReading.Load() {
		t.Error("step 1 did not poll its drains beside the blocked compaction read")
	}
	if len(drained) != 2 {
		t.Fatalf("step 1 recorded %+v, want the compaction and coverage drains", drained)
	}
	if d := drained[1]; d.OwedAtStart != 3 || d.Left != 0 || d.Mark == nil || *d.Mark != mark || d.WrittenDuring == nil || *d.WrittenDuring != 2 {
		t.Errorf("coverage drain = %+v, want 3 original rows, mark %d, 0 left and 2 newer rows kept outside its population", d, mark)
	}
	var newer int64
	if err := c.database.Pool.QueryRow(ctx, `select count(*) from search_coverage_deltas where id > $1`, mark).Scan(&newer); err != nil {
		t.Fatal(err)
	}
	if newer != 2 {
		t.Errorf("the drain left %d newer coverage rows, want both untouched", newer)
	}
}

//nolint:paralleltest // The last sleep deliberately crosses the drain's bound.
func TestStepOneReadsFinalOwedCountsAfterAPollCrossesItsBound(t *testing.T) {
	for _, left := range []int{0, 1} {
		t.Run(strconv.Itoa(left)+" left", func(t *testing.T) {
			c := openBackgroundCopy(t)
			ctx := context.Background()
			c.exec(t, `update events set published_at = now()`)
			c.exec(t, `insert into events (seq, type, actor, payload, notify)
				select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
			defs := withBound([]backgroundLoopDef{loopDef(t, "outbox publisher")}, "outbox publisher", 100*time.Millisecond)
			wait := func(ctx context.Context, _ time.Duration) bool {
				if _, err := c.database.Pool.Exec(ctx, `update events set published_at = now()
					where id in (select id from events where published_at is null order by id limit $1)`, 2-left); err != nil {
					t.Error(err)
				}
				return sleepUntil(ctx, time.Now().Add(200*time.Millisecond))
			}
			drained, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 5*time.Second, 10*time.Millisecond,
				func(context.Context, string) (int, error) { return http.StatusOK, nil }, seesAllBut(new(atomic.Int64)), wait)
			if len(drained) != 1 || drained[0].OwedAtStart != 2 || drained[0].Left != int64(left) {
				t.Fatalf("drain = %+v, %v, want 2 owed at its start and %d at its final read", drained, err, left)
			}
			if left == 0 && err != nil {
				t.Errorf("a drained original population was refused: %v", err)
			}
			if left == 1 && (err == nil || !strings.Contains(err.Error(), "outbox publisher (1 events left after 100ms")) {
				t.Errorf("a genuinely owed event answered %v, want a refusal reporting the final count of 1", err)
			}
		})
	}
}

//nolint:paralleltest // The reader must reach its own deadline before the final owed read.
func TestStepOneReadsFinalOwedCountWhenCompactionReadsReachTheirBound(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	document := c.documents(t, "CMP", 1)[0]
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1)`, document)
	defs := withBound([]backgroundLoopDef{loopDef(t, "compaction sweep")}, "compaction sweep", 300*time.Millisecond)
	reader := func(ctx context.Context, id string) (int, error) {
		if _, err := c.database.Pool.Exec(ctx, `delete from doc_compaction_owed where artifact_id = $1`, id); err != nil {
			return 0, err
		}
		<-ctx.Done()
		return 0, ctx.Err()
	}
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	drained, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 5*time.Second, 10*time.Millisecond, reader, seesAllBut(new(atomic.Int64)), wait)
	if err != nil || len(drained) != 1 || drained[0].OwedAtStart != 1 || drained[0].Left != 0 || drained[0].ReadFailed != 1 {
		t.Errorf("compacted document whose HTTP read reached its bound: %+v, %v; want its final count of 0, with the failed read recorded", drained, err)
	}
}

//nolint:paralleltest // The project probe shares the compaction read's deadline.
func TestStepOneBoundsProjectProbesBesideDrainPolling(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	document := c.documents(t, "CMP", 1)[0]
	c.exec(t, `insert into doc_compaction_owed (artifact_id) values ($1)`, document)
	defs := withBound([]backgroundLoopDef{loopDef(t, "compaction sweep")}, "compaction sweep", 100*time.Millisecond)
	var reads atomic.Int64
	seen := func(ctx context.Context, _ []string) (map[string]bool, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
			return map[string]bool{"CMP": true}, nil
		}
	}
	reader := func(context.Context, string) (int, error) { reads.Add(1); return http.StatusOK, nil }
	wait := func(ctx context.Context, d time.Duration) bool { return sleepUntil(ctx, time.Now().Add(d)) }
	_, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 5*time.Second, 10*time.Millisecond, reader, seen, wait)
	if err == nil || !strings.Contains(err.Error(), "read which projects the reader sees: context deadline exceeded") || reads.Load() != 0 {
		t.Errorf("a stalled project probe answered %v after %d document reads, want the compaction deadline to refuse the unknown projects before reading", err, reads.Load())
	}
}

func TestBackgroundPhaseFlagValidationKeepsItsRefusals(t *testing.T) {
	t.Parallel()
	pgFile := credentialFileAt(t, "pg-url", "postgres://loadgen@127.0.0.1:1/dispatch\n")
	tokenFile := credentialFileAt(t, "token", "reader\n")
	for _, tc := range []struct {
		name, phase string
		args        []string
		want        string
	}{
		{"start counts accepted", backgroundPhaseStart, []string{"-before", "b", "-held", "r", "-phase-record", "p"}, "-out is required"},
		{"count phase precedes pairing", backgroundPhaseHeld, []string{"-before", "b"}, "-before, -held and -phase-record belong to -phase start"},
		{"copy accepted", backgroundPhaseBefore, []string{"-copy", "copy.json"}, "-out is required"},
		{"copy phase", backgroundPhaseDrain, []string{"-copy", "copy.json"}, "-copy belongs to -phase before"},
		{"embedding accepted", backgroundPhaseBefore, []string{"-embed-pending", "2000"}, "-out is required"},
		{"embedding phase", backgroundPhaseHeld, []string{"-embed-pending", "-1"}, "-embed-pending belongs to -phase before"},
		{"embedding range", backgroundPhaseBefore, []string{"-embed-pending", "1000"}, "-embed-pending 1000 is not above -embed-floor 1000"},
		{"setup reader accepted", backgroundPhaseBefore, []string{"-url", "http://dispatch", "-token-file", tokenFile}, "-out is required"},
		{"drain reader accepted", backgroundPhaseDrain, []string{"-url", "http://dispatch", "-token-file", tokenFile}, "-out is required"},
		{"reader phase precedes pairing", backgroundPhaseEnd, []string{"-url", "http://dispatch"}, "-url and -token-file belong to -phase drain and -phase before"},
		{"reader pairing", backgroundPhaseBefore, []string{"-token-file", tokenFile}, "-url and -token-file come together"},
		{"drain needs reader", backgroundPhaseDrain, nil, "-phase drain needs -url and -token-file"},
		{"pod count accepted", backgroundPhaseBefore, []string{"-url", "http://dispatch", "-token-file", tokenFile, "-api-pods", "2"}, "-out is required"},
		{"pod count needs setup reader", backgroundPhaseBefore, []string{"-api-pods", "2"}, "-api-pods belongs to -phase before -url"},
		{"pod count phase precedes range", backgroundPhaseHeld, []string{"-api-pods", "-1"}, "-api-pods belongs to -phase before -url"},
		{"pod count range", backgroundPhaseBefore, []string{"-url", "http://dispatch", "-token-file", tokenFile, "-api-pods", "-1"}, "-api-pods must be at least 0, not -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runBackground(append([]string{"-pg-file", pgFile, "-phase", tc.phase}, tc.args...))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("phase %s %v answered %v, want %q", tc.phase, tc.args, err, tc.want)
			}
		})
	}
	if err := runBackground([]string{"-pg-file", pgFile, "-phase", backgroundPhaseStart, "-out", filepath.Join(t.TempDir(), "background.json"), "extra"}); err == nil || !strings.Contains(err.Error(), `unexpected argument "extra"`) {
		t.Errorf("an extra positional argument answered %v, want the positional-argument refusal", err)
	}
}

//nolint:paralleltest // The total deadline must cancel polling before a final count can run.
func TestStepOneLeavesCountsUnconfirmedAtItsTotalBound(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `update events set published_at = now()`)
	c.exec(t, `insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 2) g`)
	wait := func(ctx context.Context, _ time.Duration) bool {
		if _, err := c.database.Pool.Exec(ctx, `update events set published_at = now()
			where id = (select min(id) from events where published_at is null)`); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return false
	}
	defs := withBound([]backgroundLoopDef{loopDef(t, "outbox publisher")}, "outbox publisher", 5*time.Second)
	drained, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 300*time.Millisecond, 10*time.Millisecond,
		func(context.Context, string) (int, error) { return http.StatusOK, nil }, seesAllBut(new(atomic.Int64)), wait)
	if err == nil || !strings.Contains(err.Error(), "step 1 passed its bound of 300ms") ||
		!strings.Contains(err.Error(), "outbox publisher (final count unconfirmed: step 1's total bound left no final read") ||
		strings.Contains(err.Error(), "events left") {
		t.Errorf("step 1's total bound answered %v, want an unconfirmed final count, not the stale count as work left", err)
	}
	if len(drained) != 1 || drained[0].OwedAtStart != 2 || drained[0].Left != 2 {
		t.Fatalf("drains = %+v, want the last observed count of 2 retained", drained)
	}
	b, err := json.Marshal(drained[0])
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if record["final_unconfirmed"] != true {
		t.Errorf("drain JSON = %s, want final_unconfirmed true", b)
	}
	if line := drained[0].logLine(); !strings.Contains(line, "final count unconfirmed") || !strings.Contains(line, "total bound left no final read") || strings.Contains(line, "2 left") {
		t.Errorf("drain log = %q, want its last count distinguished from a confirmed final count", line)
	}
}

func TestTheReportDistinguishesAnUnconfirmedDrainCount(t *testing.T) {
	t.Parallel()
	var drain backgroundFile
	if err := json.Unmarshal([]byte(`{"phase":"drain","drained":[{"loop":"outbox publisher","how":"publishes","owed_at_start":3,"left":2,"waited_seconds":8,"bound_seconds":60,"final_unconfirmed":true}]}`), &drain); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	renderPrewindowMarkdown(&b, reportBackground{Prewindow: &reportPrewindow{Multiple: 1, Drain: &drain}})
	if !strings.Contains(b.String(), "| outbox publisher | 3 | unconfirmed (last read 2 at 8 s) |") ||
		!strings.Contains(b.String(), "total bound left no final read") {
		t.Errorf("report presents an unconfirmed drain as a final count:\n%s", b.String())
	}
}

//nolint:paralleltest // The settler's second count is cut by the whole step's deadline.
func TestStepOneLeavesTheLastDrainsCountUnconfirmedAtItsTotalBound(t *testing.T) {
	c := openBackgroundCopy(t)
	ctx := context.Background()
	c.exec(t, `delete from check_states_owed`)
	c.exec(t, `select check_states_owe('BGW-1'), check_states_owe('BGW-2')`)
	wait := func(ctx context.Context, _ time.Duration) bool {
		if _, err := c.database.Pool.Exec(ctx, `delete from check_states_owed where issue_key = 'BGW-1'`); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return false
	}
	defs := withBound([]backgroundLoopDef{loopDef(t, "check states settler")}, "check states settler", 5*time.Second)
	drained, err := drainPhaseLoops(ctx, openBackgroundConn(t, c), c.js, defs, 300*time.Millisecond, 10*time.Millisecond,
		func(context.Context, string) (int, error) { return http.StatusOK, nil }, seesAllBut(new(atomic.Int64)), wait)
	if err == nil || !strings.Contains(err.Error(), "check states settler (final count unconfirmed: step 1's total bound left no final read") ||
		strings.Contains(err.Error(), "issues left") {
		t.Errorf("settler at the total bound answered %v, want an unconfirmed count rather than stale work left", err)
	}
	if len(drained) != 1 {
		t.Fatalf("drains = %+v, want the settler's last observation", drained)
	}
	b, err := json.Marshal(drained[0])
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if record["final_unconfirmed"] != true || drained[0].Left != 2 {
		t.Errorf("settler JSON = %s, want its last count of 2 marked unconfirmed", b)
	}
}
