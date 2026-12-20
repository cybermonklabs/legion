package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	mathrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

// legionReadLine is one of Dispatch's whole read lines as slog's text handler writes it, the
// textPayload production's log keeps: ok with stateSeq and stateId, or a failed read naming none.
func legionReadLine(at, project, reason string, seq, stateID string, size int, took string) string {
	ok := seq != "none"
	line := fmt.Sprintf(`time=%s level=INFO msg="legion intake: whole read" project=%s reason=%s reasons=%s stateSeq=%s stateId=%s stateRun=none bytes=%d duration=%s started=%s ok=%t rows=3`,
		at, project, reason, reason, seq, stateID, size, took, at, ok)
	if !ok {
		line += ` error="the daemon serves no daemon.stateSeq, so it publishes no state events"`
	}
	return line
}

// writeLegionTokens writes the run's tokens file, project key to bearer, and returns its path.
func writeLegionTokens(t *testing.T, tokens map[string]string) string {
	t.Helper()
	b, err := json.Marshal(tokens)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeLegionSample writes a sample of the named day 2026-11-30, its window from 04:00Z to 04:00Z
// the next day, holding lines, and returns its path.
func writeLegionSample(t *testing.T, lines ...any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z",
		"source": "Cloud Logging, Dispatch's whole read lines", "lines": mustRaw(t, lines...)})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sample.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestStubLegionReadsEachProjectsDayFromItsWholeReads: the sample's whole read lines give each
// project its answers (their time and size), its whole reads of the day, its events of the day from
// the stateSeq of its first and last good read of the store its last good read names, and the
// issues its smallest answer holds; a project with fewer than two good reads of one store has no
// events. The answer time is every line's. A line of another message, another day or no time is
// refused by its number.
func TestStubLegionReadsEachProjectsDayFromItsWholeReads(t *testing.T) {
	sample := writeLegionSample(t,
		legionReadLine("2026-11-30T06:00:00Z", "LGA", "start", "5", "s0", 150000, "900ms"),
		legionReadLine("2026-11-30T08:00:00Z", "LGA", "schema", "1000", "s1", 200000, "1.2s"),
		legionReadLine("2026-11-30T10:00:00Z", "LGA", "gap", "8200", "s1", 210000, "2s"),
		legionReadLine("2026-11-30T09:00:00Z", "LGB", "retry", "none", "none", 300000, "1.5s"),
		legionReadLine("2026-11-30T12:00:00Z", "LGB", "retry", "13", "s9", 100000, "1.1s"))
	opts, err := stubLegionArgs([]string{"-sample", sample, "-describe"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime != (standIn{AnswerTime: standInSample, Day: "2026-11-30", Source: "Cloud Logging, Dispatch's whole read lines", Answers: 5, P50Seconds: 1.2, P95Seconds: 2}) {
		t.Errorf("the answer time is %+v, want the five answers' p50 1.2 s and p95 2 s", opts.answerTime)
	}
	issue := stubLegionIssueBytes()
	want := []stubLegionProject{
		{Project: "LGA", EventsPerDay: 86400, WholeReadsPerDay: 3, Issues: 150000 / issue},
		{Project: "LGB", EventsPerDay: 0, WholeReadsPerDay: 2, Issues: 100000 / issue},
	}
	if len(opts.projects) != len(want) {
		t.Fatalf("the sample gives %d projects, want %d: %+v", len(opts.projects), len(want), opts.projects)
	}
	for i, p := range want {
		if opts.projects[i] != p {
			t.Errorf("project %d reads as %+v, want %+v", i, opts.projects[i], p)
		}
	}
	for _, bad := range []struct{ line, want string }{
		{`time=2026-11-30T06:00:00Z level=INFO msg="legion intake: pruned Legion state reads" rows=4`, "line 1 says"},
		{legionReadLine("2026-12-01T06:00:00Z", "LGA", "gap", "5", "s0", 1, "1s"), "not on the sample's day"},
		{strings.Replace(legionReadLine("2026-11-30T06:00:00Z", "LGA", "gap", "5", "s0", 1, "1s"), "duration=1s", "duration=soon", 1), "duration"},
		{legionReadLine("2026-11-30T06:00:00Z", "lga", "gap", "5", "s0", 1, "1s"), "project"},
	} {
		if _, err := stubLegionArgs([]string{"-sample", writeStubSample(t, "2026-11-30", "a test", bad.line), "-describe"}); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("the line %q gave %v, want a refusal naming %q", bad.line, err, bad.want)
		}
	}
	if _, err := stubLegionArgs([]string{"-describe"}); err == nil || !strings.Contains(err.Error(), "-sample") {
		t.Errorf("a stand-in given no sample gave %v, want -sample required: the record holds the day", err)
	}
}

// TestStubLegionAnswersEachProjectsWholeReadThroughDispatchsOwnClient: Dispatch's own client
// (legion.Client.State), presenting a project's bearer, reads a state of that project the intake's
// whole read takes as a good one (its daemon block's project, stateSeq, stateId and stateRun, and a
// dispatch_url), holding the project's issues, at the size and after the time drawn from the
// project's answers; a bearer the stand-in does not hold is refused 403, as the daemon refuses it,
// and the stand-in counts the answer and the refusal under its stand-ins.json key.
func TestStubLegionAnswersEachProjectsWholeReadThroughDispatchsOwnClient(t *testing.T) {
	sample := writeStubSample(t, "2026-11-30", "a test",
		legionReadLine("2026-11-30T06:00:00Z", "LGA", "gap", "5", "s0", 150000, "40ms"),
		legionReadLine("2026-11-30T07:00:00Z", "LGB", "gap", "9", "s1", 90000, "40ms"))
	tokens := map[string]string{"LGA": "token-a", "LGB": "token-b"}
	opts, err := stubLegionArgs([]string{"-sample", sample, "-token-file", writeLegionTokens(t, tokens), "-nats", "nats://127.0.0.1:1", "-dispatch-url", "http://dispatch.example:8766"})
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	stand := newStubLegion(opts, log.New(&logged, "", 0))
	server := httptest.NewServer(stand.handler())
	t.Cleanup(server.Close)
	ctx := context.Background()
	for _, p := range opts.projects {
		started := time.Now()
		state, size, err := legion.New(server.URL, legion.WithBearer(tokens[p.Project])).State(ctx)
		took := time.Since(started)
		if err != nil {
			t.Fatalf("Dispatch's client read %s: %v", p.Project, err)
		}
		d := state.Daemon
		if d == nil || d.Project != p.Project || d.StateSeq == nil || *d.StateSeq < 1 || d.StateID == "" || d.StateRun == "" {
			t.Errorf("%s's daemon block is %+v, want its project, a stateSeq of at least 1, a stateId and a stateRun", p.Project, d)
		}
		if got := legion.JSONString(state.Settings["dispatch_url"]); got != "http://dispatch.example:8766" {
			t.Errorf("%s's settings carry dispatch_url %q, want the run's", p.Project, got)
		}
		if len(state.Issues) != p.Issues {
			t.Errorf("%s's state holds %d issues, want %d", p.Project, len(state.Issues), p.Issues)
		}
		wantSize := map[string]int64{"LGA": 150000, "LGB": 90000}[p.Project]
		if size != wantSize {
			t.Errorf("%s's answer is %d bytes, want its drawn %d", p.Project, size, wantSize)
		}
		if took < 40*time.Millisecond {
			t.Errorf("%s was answered after %s, before its drawn 40ms", p.Project, took)
		}
	}
	if _, _, err := legion.New(server.URL, legion.WithBearer("another")).State(ctx); err == nil || !strings.Contains(err.Error(), "answered 403") {
		t.Errorf("a bearer the stand-in does not hold gave %v, want the daemon's 403", err)
	}
	response, err := http.Get(server.URL + standInServedRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var served map[string]standInServed
	if err := json.NewDecoder(response.Body).Decode(&served); err != nil {
		t.Fatal(err)
	}
	if served[stubLegionKey] != (standInServed{Alive: true, Answered: 2, Refused: 1}) {
		t.Errorf("the stand-in served %+v, want two answers and one refusal under %q", served, stubLegionKey)
	}
	if !strings.Contains(logged.String(), "refused GET /legion/v1/state (legion): HTTP 403") {
		t.Errorf("the refusal left no line in the stand-in's log:\n%s", logged.String())
	}
}

// TestStubLegionPublishesAtTheDaysRatesTimesTheMultiple: each project's schedule sends its events
// of the day and a gap for each of its whole reads of the day, both times the multiple, as one
// Poisson process; each message carries one event at the sequence after the last, but a gap's,
// which skips one, so the stream lacks an event the state holds and Dispatch reads it whole.
func TestStubLegionPublishesAtTheDaysRatesTimesTheMultiple(t *testing.T) {
	sample := writeStubSample(t, "2026-11-30", "a test",
		legionReadLine("2026-11-30T08:00:00Z", "LGA", "gap", "1000", "s1", 2000, "1s"),
		legionReadLine("2026-11-30T09:00:00Z", "LGA", "gap", "4600", "s1", 2000, "1s"))
	opts, err := stubLegionArgs([]string{"-sample", sample, "-describe", "-multiple", "10"})
	if err != nil {
		t.Fatal(err)
	}
	schedule := opts.schedule(opts.projects[0], mathrand.New(mathrand.NewPCG(1, 1)))
	if want := 3600.0 * 24 * 10 / 86400; math.Abs(schedule.events-want) > 1e-9 {
		t.Errorf("the schedule sends %g events a second, want the day's 1 a second times 10, %g", schedule.events, want)
	}
	if want := 2.0 * 10 / 86400; math.Abs(schedule.gaps-want) > 1e-12 {
		t.Errorf("the schedule sends %g gaps a second, want the day's two whole reads times 10, %g", schedule.gaps, want)
	}
	draw := stubLegionSchedule{r: mathrand.New(mathrand.NewPCG(1, 1)), events: 9, gaps: 1}
	var waited time.Duration
	gaps := 0
	const arrivals = 200000
	for range arrivals {
		wait, gap := draw.next()
		waited += wait
		if gap {
			gaps++
		}
	}
	if mean := waited.Seconds() / arrivals; math.Abs(mean-0.1) > 0.002 {
		t.Errorf("the mean wait is %g s, want 0.1 s at 10 messages a second", mean)
	}
	if share := float64(gaps) / arrivals; math.Abs(share-0.1) > 0.005 {
		t.Errorf("%g of the messages are gaps, want 0.1", share)
	}
	state := newStubLegionState("LGA", 4)
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	first := state.change(mathrand.New(mathrand.NewPCG(1, 1)), at, false)
	second := state.change(mathrand.New(mathrand.NewPCG(1, 1)), at, true)
	if first.FirstSeq != 2 || first.Seq != 2 || second.FirstSeq != 4 || second.Seq != 4 || state.currentSeq() != 4 {
		t.Errorf("the messages run %d-%d then %d-%d with the state at %d, want 2-2, then 4-4 past one skipped, the state at 4",
			first.FirstSeq, first.Seq, second.FirstSeq, second.Seq, state.currentSeq())
	}
	if _, err := stubLegionArgs([]string{"-sample", sample, "-describe", "-multiple", "0"}); err == nil {
		t.Error("-multiple 0 was taken: a stand-in that publishes nothing stands for no daemon")
	}
}

// TestStubLegionFeedsDispatchsOwnLegionIntake: Dispatch's own Legion state intake, on a copy's
// database and NATS, with the run's bearer bound to the stand-in's URL, reads each project whole
// from the stand-in and takes it as a good read (the cursor at the stand-in's store and sequence),
// applies each message the stand-in publishes (one legion_reads row of kind events each, the
// cursor at the last), and owes a gap read for a gap; the whole read line it logs is one the
// stand-in's sample reader reads back.
func TestStubLegionFeedsDispatchsOwnLegionIntake(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('LGA', 'Legion fixture', 1, 'alice')`)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})

	sample := writeStubSample(t, time.Now().UTC().Format(time.DateOnly), "a test",
		legionReadLine(time.Now().UTC().Format(time.RFC3339), "LGA", "gap", "5", "s0", 40000, "20ms"))
	tokens := map[string]string{"LGA": "token-a"}
	opts, err := stubLegionArgs([]string{"-sample", sample, "-token-file", writeLegionTokens(t, tokens), "-nats", natsURL})
	if err != nil {
		t.Fatal(err)
	}
	stand := newStubLegion(opts, log.New(io.Discard, "", 0))
	server := httptest.NewServer(stand.handler())
	t.Cleanup(server.Close)
	if _, err := legion.PutSettings(ctx, database.Pool, "LGA", server.URL, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	tokenDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tokenDir, "LGA"), []byte(tokens["LGA"]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var lines syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := legion.ReserveLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := legion.StartIntake(runCtx, func(string) (*bus.Client, error) { return bus.Connect([]string{natsURL}) },
		database.Pool, leases, nil, legion.StateReaders{TokenDir: tokenDir, URLs: map[string]string{"LGA": server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })

	type cursor struct {
		lastSeq  *int64
		stateID  *string
		reasons  []string
		reads    int
		applied  int
		goodRead bool
	}
	read := func() cursor {
		var c cursor
		_ = database.Pool.QueryRow(ctx, `select last_seq, state_id, read_reasons from legion_event_cursors where project = 'LGA'`).Scan(&c.lastSeq, &c.stateID, &c.reasons)
		_ = database.Pool.QueryRow(ctx, `select count(*) filter (where kind = 'read'), count(*) filter (where kind = 'events'), coalesce(bool_or(kind = 'read' and ok), false) from legion_reads where project = 'LGA'`).Scan(&c.reads, &c.applied, &c.goodRead)
		return c
	}
	waitFor := func(what string, done func(cursor) bool) cursor {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			c := read()
			if done(c) {
				return c
			}
			if time.Now().After(deadline) {
				t.Fatalf("Dispatch's intake did not %s within 30 s: cursor %+v, log:\n%s", what, c, lines.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	state := stand.states["LGA"]
	c := waitFor("read the stand-in whole", func(c cursor) bool { return c.goodRead && c.stateID != nil })
	if *c.stateID != state.stateID || c.lastSeq == nil || *c.lastSeq != state.currentSeq() {
		t.Fatalf("the start read left the cursor at store %q and sequence %v, want the stand-in's %s at %d", *c.stateID, c.lastSeq, state.stateID, state.currentSeq())
	}

	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	publish := func(msg *natsgo.Msg) error { _, err := js.PublishMsg(msg); return err }
	r := mathrand.New(mathrand.NewPCG(1, 1))
	const messages = 5
	for range messages {
		if err := stand.publishOne(publish, state, r, false); err != nil {
			t.Fatal(err)
		}
	}
	waitFor("apply each message", func(c cursor) bool {
		return c.applied == messages && c.lastSeq != nil && *c.lastSeq == state.currentSeq()
	})
	if err := stand.publishOne(publish, state, r, true); err != nil {
		t.Fatal(err)
	}
	waitFor("owe a gap read for the gap", func(c cursor) bool { return strings.Contains(strings.Join(c.reasons, ","), legion.ReadReasonGap) })

	var logged []any
	for _, line := range strings.Split(lines.String(), "\n") {
		if strings.Contains(line, `msg="legion intake: whole read"`) {
			logged = append(logged, line)
		}
	}
	if len(logged) == 0 {
		t.Fatalf("the intake logged no whole read line:\n%s", lines.String())
	}
	again, err := stubLegionArgs([]string{"-sample", writeStubSample(t, time.Now().UTC().Format(time.DateOnly), "the intake's own lines", logged...), "-describe"})
	if err != nil {
		t.Fatalf("the stand-in's sample reader refused the intake's own whole read lines: %v", err)
	}
	if len(again.projects) != 1 || again.projects[0].Project != "LGA" || again.projects[0].Issues < 1 {
		t.Errorf("the intake's own lines read as %+v, want LGA's answer", again.projects)
	}
}

// syncBuffer is a buffer the intake's goroutines write to while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
