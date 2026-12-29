package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func legionReadLine(at, project string, seq, stateID string, size int, took string) string {
	ok := seq != "none"
	line := fmt.Sprintf(`time=%s msg="legion intake: whole read" project=%s stateSeq=%s stateId=%s bytes=%d duration=%s ok=%t`,
		at, project, seq, stateID, size, took, ok)
	if !ok {
		line += ` error="the daemon serves no daemon.stateSeq, so it publishes no state events"`
	}
	return line
}

func legionFailedReadLine(at, project, failure string, size int, took string) string {
	return fmt.Sprintf(`time=%s msg="legion intake: whole read" project=%s stateSeq=none stateId=none bytes=%d duration=%s ok=false error=%q`,
		at, project, size, took, failure)
}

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
	t.Parallel()
	sample := writeLegionSample(t,
		legionReadLine("2026-11-30T06:00:00Z", "LGA", "5", "s0", 150000, "900ms"),
		legionReadLine("2026-11-30T08:00:00Z", "LGA", "1000", "s1", 200000, "1.2s"),
		legionReadLine("2026-11-30T10:00:00Z", "LGA", "8200", "s1", 210000, "2s"),
		legionReadLine("2026-11-30T09:00:00Z", "LGB", "none", "none", 300000, "1.5s"),
		legionReadLine("2026-11-30T12:00:00Z", "LGB", "13", "s9", 100000, "1.1s"))
	opts, err := stubLegionArgs([]string{"-sample", sample, "-describe"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime != (standIn{AnswerTime: standInSample, Day: "2026-11-30", From: "2026-11-30T04:00:00Z", To: "2026-12-01T04:00:00Z",
		Source: "Cloud Logging, Dispatch's whole read lines", Answers: 5, P50Seconds: 1.2, P95Seconds: 2}) {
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
		{`time=2026-11-30T06:00:00Z msg="legion intake: pruned Legion state reads"`, "line 1 says"},
		{legionReadLine("2026-12-01T06:00:00Z", "LGA", "5", "s0", 1, "1s"), "not on the sample's day"},
		{strings.Replace(legionReadLine("2026-11-30T06:00:00Z", "LGA", "5", "s0", 1, "1s"), "duration=1s", "duration=soon", 1), "duration"},
		{legionReadLine("2026-11-30T06:00:00Z", "lga", "5", "s0", 1, "1s"), "project"},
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
// project's answers. A read drawn from a failed read of the day fails as it did, a 503 of its size
// after its time, and one whose record alone failed is answered good; each is the daemon's answer,
// counted so. A bearer the stand-in does not hold is refused 403, as the daemon refuses it, and the
// stand-in counts the answers and the refusal under its stand-ins.json key.
//
//nolint:paralleltest // it sends on http.DefaultTransport (Dispatch's Legion client, legion.New), whose idle connections another test's httptest.Server.Close closes.
func TestStubLegionAnswersEachProjectsWholeReadThroughDispatchsOwnClient(t *testing.T) {
	sample := writeStubSample(t, "2026-11-30", "a test",
		legionReadLine("2026-11-30T06:00:00Z", "LGA", "5", "s0", 150000, "40ms"),
		legionReadLine("2026-11-30T07:00:00Z", "LGB", "9", "s1", 90000, "40ms"),
		legionFailedReadLine("2026-11-30T08:00:00Z", "LGC", "the Legion daemon could not be read: GET /legion/v1/state answered 502", 5000, "40ms"),
		legionFailedReadLine("2026-11-30T09:00:00Z", "LGD", "record: the database is shutting down", 60000, "40ms"))
	tokens := map[string]string{"LGA": "token-a", "LGB": "token-b", "LGC": "token-c", "LGD": "token-d"}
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
		wantSize := map[string]int64{"LGA": 150000, "LGB": 90000, "LGC": 5000, "LGD": 60000}[p.Project]
		if size != wantSize {
			t.Errorf("%s's answer is %d bytes, want its drawn %d", p.Project, size, wantSize)
		}
		if took < 40*time.Millisecond {
			t.Errorf("%s was answered after %s, before its drawn 40ms", p.Project, took)
		}
		if p.Project == "LGC" {
			if err == nil || !strings.Contains(err.Error(), "answered 503") {
				t.Errorf("a read drawn from the day's failed read of LGC gave %v, want it failed as the daemon's 503", err)
			}
			continue
		}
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
	}
	if _, _, err := legion.New(server.URL, legion.WithBearer("another")).State(ctx); err == nil || !strings.Contains(err.Error(), "answered 403") {
		t.Errorf("a bearer the stand-in does not hold gave %v, want the daemon's 403", err)
	}
	if served := standInServedAt(t, server); served[stubLegionKey] != (standInServed{Alive: true, Answered: 4, Refused: 1}) {
		t.Errorf("the stand-in served %+v, want four answers, one of them a failed read, and one refusal under %q", served, stubLegionKey)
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
	t.Parallel()
	sample := writeStubSample(t, "2026-11-30", "a test",
		legionReadLine("2026-11-30T08:00:00Z", "LGA", "1000", "s1", 2000, "1s"),
		legionReadLine("2026-11-30T09:00:00Z", "LGA", "4600", "s1", 2000, "1s"))
	opts, err := stubLegionArgs([]string{"-sample", sample, "-describe", "-multiple", "10"})
	if err != nil {
		t.Fatal(err)
	}
	schedule := stubLegionScheduleOf(opts.projects[0], opts.multiple, mathrand.New(mathrand.NewPCG(1, 1)))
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
	first := state.change(1, at, false)
	second := state.change(1, at, true)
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
// stand-in's sample reader reads back once it holds only the fields the stand-in reads, and refuses
// as logged. No message fails to publish.
//
//nolint:paralleltest // it swaps slog's default logger for the intake's lines (logtest.SetDefault).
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
		legionReadLine(time.Now().UTC().Format(time.RFC3339), "LGA", "5", "s0", 40000, "20ms"))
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
	logtest.SetDefault(t, slog.NewTextHandler(&lines, nil))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the intake's log:\n%s", lines.String())
		}
	})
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
		return testwait.Until(t, "Dispatch's intake to "+what, func() (cursor, bool) {
			c := read()
			return c, done(c)
		})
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
		stand.publishOne(publish, state, r.IntN(len(state.phases)), 1, false)
	}
	waitFor("apply each message", func(c cursor) bool {
		return c.applied == messages && c.lastSeq != nil && *c.lastSeq == state.currentSeq()
	})
	stand.publishOne(publish, state, r.IntN(len(state.phases)), 1, true)
	waitFor("owe a gap read for the gap", func(c cursor) bool { return strings.Contains(strings.Join(c.reasons, ","), legion.ReadReasonGap) })
	if failed := standInServedAt(t, server)[stubLegionKey].FailedPublishes; failed != 0 {
		t.Errorf("the stand-in failed to publish %d of its messages to the copy's NATS", failed)
	}

	var logged, kept []any
	for _, line := range strings.Split(lines.String(), "\n") {
		if strings.Contains(line, `msg="legion intake: whole read"`) {
			logged = append(logged, line)
			kept = append(kept, keepSampleLine(t, line, stubLegionSampleFields))
		}
	}
	if len(logged) == 0 {
		t.Fatalf("the intake logged no whole read line:\n%s", lines.String())
	}
	if _, err := stubLegionArgs([]string{"-sample", writeStubSample(t, time.Now().UTC().Format(time.DateOnly), "the intake's own lines", logged...), "-describe"}); err == nil ||
		!strings.Contains(err.Error(), "which the stand-in does not read") {
		t.Errorf("the stand-in's sample reader gave %v for the intake's whole read lines as logged, want them refused for the fields it does not read", err)
	}
	again, err := stubLegionArgs([]string{"-sample", writeStubSample(t, time.Now().UTC().Format(time.DateOnly), "the intake's own lines", kept...), "-describe"})
	if err != nil {
		t.Fatalf("the stand-in's sample reader refused the intake's own whole read lines, holding only the fields it reads: %v", err)
	}
	if len(again.projects) != 1 || again.projects[0].Project != "LGA" || again.projects[0].Issues < 1 {
		t.Errorf("the intake's own lines read as %+v, want LGA's answer", again.projects)
	}
}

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

func legionPhaseSample(t *testing.T) string {
	return writeStubSample(t, "2026-11-30", "a test",
		legionReadLine("2026-11-30T08:00:00Z", "LGA", "1000", "s1", 200000, "1ms"),
		legionReadLine("2026-11-30T09:00:00Z", "LGA", "3601000", "s1", 200000, "1ms"))
}

type legionPublished struct {
	mu       sync.Mutex
	messages []stubLegionMessage
	ids      []string
}

func (p *legionPublished) publish(msg *natsgo.Msg) error {
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return err
	}
	var message stubLegionMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, message)
	p.ids = append(p.ids, msg.Header.Get(natsgo.MsgIdHdr))
	return nil
}

func (p *legionPublished) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.messages)
}

func (p *legionPublished) since(n int) ([]stubLegionMessage, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.messages[n:]), slices.Clone(p.ids[n:])
}

func legionPublishing(t testing.TB, stand *stubLegion, published *legionPublished) func(query string) int {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		stand.publish(ctx, published.publish)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	handler := stand.handler()
	return func(query string) int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, stubLegionPublishingRoute+"?"+query, nil))
		return response.Code
	}
}

// TestStubLegionCountsAMessageItFailedToPublish: a message the stand-in could not publish is counted
// on its served route as a failed publish, beside a message it published.
func TestStubLegionCountsAMessageItFailedToPublish(t *testing.T) {
	t.Parallel()
	opts, err := stubLegionArgs([]string{"-sample", legionPhaseSample(t), "-token-file", writeLegionTokens(t, map[string]string{"LGA": "token-a"}), "-nats", "nats://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	stand := newStubLegion(opts, log.New(io.Discard, "", 0))
	server := httptest.NewServer(stand.handler())
	t.Cleanup(server.Close)
	refused := errors.New("nats: no responders available for request")
	stand.publishOne(func(*natsgo.Msg) error { return refused }, stand.states["LGA"], 0, 3, false)
	stand.publishOne(func(*natsgo.Msg) error { return nil }, stand.states["LGA"], 0, 1, false)
	if served := standInServedAt(t, server)[stubLegionKey]; served != (standInServed{Alive: true, FailedPublishes: 3, Published: 1}) {
		t.Errorf("after 3 messages failed to publish and 1 published, the stand-in served %+v, want 3 failed publishes and 1 published", served)
	}
}

// TestStubLegionPublishesNothingFromStep2AndThePhasesMessagesMTimesInStep3: from the pre-window
// phase's step 2 the stand-in publishes nothing; in step 3 it publishes each project's day at
// multiple 1 for the phase's time, each message M times, each copy a transaction of its own changing
// the same issue, under a message id of its own, then nothing until step 7 sets the window's
// multiple again; and a phase at multiple 3, after a longer window, draws the same messages as one
// at multiple 1: the phase draws afresh, whatever the window published. A setting the route cannot
// read is refused 400.
func TestStubLegionPublishesNothingFromStep2AndThePhasesMessagesMTimesInStep3(t *testing.T) {
	t.Parallel()
	sample, tokens := legionPhaseSample(t), writeLegionTokens(t, map[string]string{"LGA": "token-a"})
	testwait.Bubble(t, func(t testing.TB) {
		start := func() (*stubLegion, *legionPublished, func(string) int) {
			opts, err := stubLegionArgs([]string{"-sample", sample, "-token-file", tokens, "-nats", "nats://127.0.0.1:1"})
			if err != nil {
				t.Fatal(err)
			}
			stand, published := newStubLegion(opts, log.New(io.Discard, "", 0)), &legionPublished{}
			return stand, published, legionPublishing(t, stand, published)
		}
		waitFor := func(what string, done func() bool) {
			t.Helper()
			testwait.Eventually(t, "the stand-in to "+what, done)
		}
		heldStill := func(published *legionPublished, when string) int {
			t.Helper()
			synctest.Wait()
			held := published.count()
			testwait.Idle(t, time.Second, "the schedule's waits between a project's messages, 24 ms on average at the sample's 3.6 million events a day, and the phase's 300 ms: a loop left publishing would publish inside the second")
			if got := published.count(); got != held {
				t.Errorf("%s the stand-in published %d messages, want none", when, got-held)
			}
			return held
		}
		phase := func(copies, window int) []stubLegionMessage {
			t.Helper()
			stand, published, set := start()
			waitFor("publish at the window's multiple", func() bool { return published.count() >= window })
			if status := set("mode=hold"); status != http.StatusOK {
				t.Fatalf("mode=hold answered %d", status)
			}
			stopped := published.count()
			held := heldStill(published, "held from step 2,")
			if held != stopped {
				t.Errorf("mode=hold returned before publishing stopped: %d messages followed its answer", held-stopped)
			}
			if status := set("mode=phase&copies=" + strconv.Itoa(copies) + "&for=300ms"); status != http.StatusOK {
				t.Fatalf("mode=phase answered %d", status)
			}
			waitFor("hold once the phase's 300ms are up", func() bool {
				stand.mu.Lock()
				defer stand.mu.Unlock()
				return stand.publishing.Mode == stubLegionHold
			})
			after := heldStill(published, "after the phase's time, before step 7,")
			messages, ids := published.since(held)
			messages, ids = messages[:after-held], ids[:after-held]
			if len(messages) == 0 || len(messages)%copies != 0 {
				t.Fatalf("the phase published %d messages, want a whole number of %d copies of each, at least one", len(messages), copies)
			}
			if distinct := len(slices.Compact(slices.Sorted(slices.Values(ids)))); distinct != len(ids) {
				t.Errorf("the phase's %d messages carry %d message ids, want each its own", len(ids), distinct)
			}
			var groups []stubLegionMessage
			for i := 0; i < len(messages); i += copies {
				group := messages[i : i+copies]
				for k := 1; k < len(group); k++ {
					step := group[k].FirstSeq - group[k-1].Seq
					if group[k].Events[0].Issue != group[0].Events[0].Issue || step < 1 || step > 2 || step != group[1].FirstSeq-group[0].Seq {
						t.Fatalf("copy %d of message %d is %+v, want the same issue as copy 0 (%+v), a transaction of its own at the next sequence", k, i/copies, group[k], group[0])
					}
				}
				groups = append(groups, group[0])
			}
			if status := set("mode=window"); status != http.StatusOK {
				t.Fatalf("mode=window answered %d", status)
			}
			waitFor("publish again at step 7", func() bool { return published.count() > after })
			for _, bad := range []string{"mode=phase&copies=0&for=1s", "mode=phase&copies=2&for=0s", "mode=phase&copies=2", "mode=fly", "mode=hold&copies=2"} {
				if status := set(bad); status != http.StatusBadRequest {
					t.Errorf("%s answered %d, want 400", bad, status)
				}
			}
			return groups
		}
		once, thrice := phase(1, 1), phase(3, 40)
		n := min(len(once), len(thrice))
		for i := range n {
			if once[i].Events[0].Issue != thrice[i].Events[0].Issue {
				t.Fatalf("message %d of the phase at multiple 3 changes %s, and the phase at multiple 1 %s: the two do not draw the same messages", i, thrice[i].Events[0].Issue, once[i].Events[0].Issue)
			}
		}
	})
}

// TestStubLegionStartedHeldPublishesNothingUntilAMode: a stand-in started with -hold, as item 2's
// restart starts it beside servers that take no load, publishes no message until POST
// /loadgen/publishing sets a mode, and then publishes at its multiple; one started without it
// publishes at once.
func TestStubLegionStartedHeldPublishesNothingUntilAMode(t *testing.T) {
	t.Parallel()
	sample, tokens := legionPhaseSample(t), writeLegionTokens(t, map[string]string{"LGA": "token-a"})
	testwait.Bubble(t, func(t testing.TB) {
		start := func(extra ...string) (*legionPublished, func(string) int) {
			opts, err := stubLegionArgs(append([]string{"-sample", sample, "-token-file", tokens, "-nats", "nats://127.0.0.1:1"}, extra...))
			if err != nil {
				t.Fatal(err)
			}
			stand, published := newStubLegion(opts, log.New(io.Discard, "", 0)), &legionPublished{}
			return published, legionPublishing(t, stand, published)
		}
		held, set := start("-hold")
		synctest.Wait()
		testwait.Idle(t, time.Second, "the schedule's waits between a project's messages, 24 ms on average at the sample's 3.6 million events a day: a stand-in not held would publish inside the second")
		if n := held.count(); n != 0 {
			t.Fatalf("a stand-in started with -hold published %d messages before any mode was set, want none", n)
		}
		if status := set("mode=window"); status != http.StatusOK {
			t.Fatalf("mode=window answered %d", status)
		}
		testwait.Eventually(t, "the held stand-in to publish once mode=window is set", func() bool { return held.count() > 0 })
		free, _ := start()
		testwait.Eventually(t, "a stand-in started without -hold to publish at once", func() bool { return free.count() > 0 })
	})
}
