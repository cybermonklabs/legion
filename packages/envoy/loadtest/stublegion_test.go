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
	publish := func(_ context.Context, msg *natsgo.Msg) error { _, err := js.PublishMsg(msg); return err }
	r := mathrand.New(mathrand.NewPCG(1, 1))
	const messages = 5
	for range messages {
		stand.publishOne(ctx, publish, nil, state, r.IntN(len(state.phases)), 1, false)
	}
	waitFor("apply each message", func(c cursor) bool {
		return c.applied == messages && c.lastSeq != nil && *c.lastSeq == state.currentSeq()
	})
	stand.publishOne(ctx, publish, nil, state, r.IntN(len(state.phases)), 1, true)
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

func (p *legionPublished) open(context.Context) (stubLegionTransport, error) {
	var mu sync.Mutex
	closed := false
	return stubLegionTransport{
		publish: func(_ context.Context, msg *natsgo.Msg) error {
			mu.Lock()
			defer mu.Unlock()
			if closed {
				return natsgo.ErrConnectionClosed
			}
			return p.publish(msg)
		},
		close: func() {
			mu.Lock()
			defer mu.Unlock()
			closed = true
		},
	}, nil
}

func legionEvidence(t testing.TB, stand *stubLegion, wantLastSent bool) phaseWriterRecord {
	t.Helper()
	response := httptest.NewRecorder()
	stand.handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/loadgen/phase-receipts", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("phase receipts answered %d: %s", response.Code, response.Body.String())
	}
	var evidence phaseWriterRecord
	if err := json.Unmarshal(response.Body.Bytes(), &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.PhaseReceipts == nil || evidence.PhaseReceipts.Domain != "legion" {
		t.Fatalf("phase receipts supplied the wrong domain: %+v", evidence)
	}
	if wantLastSent {
		if evidence.LastSent == nil || evidence.LastSent.IsZero() {
			t.Fatalf("actual NATS transport omitted raw write last_sent: %+v", evidence)
		}
	} else if evidence.LastSent != nil {
		t.Fatalf("phase receipts fabricated last_sent without a raw write trace: %+v", evidence)
	}
	for _, attempt := range evidence.PhaseReceipts.Attempts {
		if attempt.Writer != "legion" || attempt.Transport != "nats" || attempt.Outcome != phaseReceiptUnknown ||
			attempt.Process != "" || attempt.ReceiptAt != nil {
			t.Fatalf("NATS publication supplied receiver evidence: %+v", attempt)
		}
	}
	return evidence
}

func legionFinishedTail(t testing.TB, evidence phaseWriterRecord) phaseReceipt {
	t.Helper()
	attempts := evidence.PhaseReceipts.Attempts
	if len(attempts) < 2 || evidence.Attempts != len(attempts)-1 {
		t.Fatalf("phase evidence did not count its dial/publish attempts separately from its tail: %+v", evidence)
	}
	tail := attempts[0]
	if !evidence.PhaseReceipts.tailClosed() || tail.Correlation != phasePublisherTail ||
		tail.BeginEvent == 0 || tail.EndEvent <= tail.BeginEvent || tail.SendEnd.Before(tail.SendStart) {
		t.Fatalf("publisher lifetime is not closed: %+v", tail)
	}
	for _, attempt := range attempts[1:] {
		if attempt.BeginEvent <= tail.BeginEvent || attempt.EndEvent <= attempt.BeginEvent || attempt.EndEvent >= tail.EndEvent {
			t.Fatalf("publisher tail does not enclose its attempt: tail %+v, attempt %+v", tail, attempt)
		}
	}
	return tail
}

func legionPublishing(t testing.TB, stand *stubLegion, open func(context.Context) (stubLegionTransport, error)) func(query string) int {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		stand.publish(ctx, open)
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	<-stand.ready
	handler := stand.handler()
	return func(query string) int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, stubLegionPublishingRoute+"?"+query, nil))
		return response.Code
	}
}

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
	stand.publishOne(context.Background(), func(context.Context, *natsgo.Msg) error { return refused }, nil, stand.states["LGA"], 0, 3, false)
	stand.publishOne(context.Background(), func(context.Context, *natsgo.Msg) error { return nil }, nil, stand.states["LGA"], 0, 1, false)
	if served := standInServedAt(t, server)[stubLegionKey]; served != (standInServed{Alive: true, FailedPublishes: 3, Published: 1}) {
		t.Errorf("after 3 messages failed to publish and 1 published, the stand-in served %+v, want 3 failed publishes and 1 published", served)
	}
}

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
			return stand, published, legionPublishing(t, stand, published.open)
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
			evidence := legionEvidence(t, stand, false)
			tail := legionFinishedTail(t, evidence)
			if evidence.Attempts != len(messages)+1 {
				t.Errorf("phase counted %d attempts for %d messages and its dial", evidence.Attempts, len(messages))
			}
			before := phaseEvents.Load()
			probe := httptest.NewRecorder()
			stand.handler().ServeHTTP(probe, httptest.NewRequest(http.MethodGet, "/loadgen/phase-events", nil))
			event, err := strconv.ParseUint(strings.TrimSuffix(probe.Body.String(), "\n"), 10, 64)
			if err != nil || !strings.HasSuffix(probe.Body.String(), "\n") || event < before || event > phaseEvents.Load() || event < tail.EndEvent {
				t.Fatalf("phase-events is not the receipt event clock: %q (%v), tail %+v", probe.Body.String(), err, tail)
			}
			if status := set("mode=hold"); status != http.StatusOK {
				t.Fatalf("verification hold answered %d", status)
			}
			if got := legionEvidence(t, stand, false); !slices.Equal(got.PhaseReceipts.Attempts, evidence.PhaseReceipts.Attempts) || got.Attempts != evidence.Attempts {
				t.Fatalf("verification hold extended the completed publisher lifetime: before %+v, after %+v", evidence, got)
			}
			if status := set("mode=window"); status != http.StatusOK {
				t.Fatalf("mode=window answered %d", status)
			}
			waitFor("publish again at step 7", func() bool { return published.count() > after })
			if got := legionEvidence(t, stand, false); !slices.Equal(got.PhaseReceipts.Attempts, evidence.PhaseReceipts.Attempts) || got.Attempts != evidence.Attempts {
				t.Fatalf("window publishing replaced completed phase evidence: before %+v, after %+v", evidence, got)
			}
			if status := set("mode=phase&copies=1&for=300ms"); status != http.StatusOK {
				t.Fatalf("second phase answered %d", status)
			}
			waitFor("hold after the second phase", func() bool {
				stand.mu.Lock()
				defer stand.mu.Unlock()
				return stand.publishing.Mode == stubLegionHold
			})
			later := legionEvidence(t, stand, false)
			laterTail := legionFinishedTail(t, later)
			if laterTail.BeginEvent <= tail.EndEvent || evidence.PhaseReceipts.Attempts[0] != tail {
				t.Fatalf("new phase did not reset evidence after closing the old phase: old %+v, new %+v", evidence, later)
			}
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

// TestStubLegionStartedHeldPublishesNothingUntilAMode: a stand-in started with -hold publishes
// no message until POST /loadgen/publishing sets a mode, and then publishes at its multiple; one
// started without it publishes at once.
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
			return published, legionPublishing(t, stand, published.open)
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

func TestStubLegionJoinsBlockedPublisherBeforeEndingItsTail(t *testing.T) {
	t.Parallel()
	sample, tokens := legionPhaseSample(t), writeLegionTokens(t, map[string]string{"LGA": "token-a"})
	for _, mode := range []string{"hold", "window", "phase", "timeout", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				opts, err := stubLegionArgs([]string{"-sample", sample, "-token-file", tokens, "-nats", "nats://127.0.0.1:1"})
				if err != nil {
					t.Fatal(err)
				}
				stand := newStubLegion(opts, log.New(io.Discard, "", 0))
				stand.setPublishing(stubLegionPublishing{Mode: stubLegionHold})
				entered, closing := make(chan struct{}), make(chan struct{})
				releaseClose, releasePublish := make(chan struct{}), make(chan struct{})
				var unblockClose, unblockPublish sync.Once
				release := func() {
					unblockClose.Do(func() { close(releaseClose) })
					unblockPublish.Do(func() { close(releasePublish) })
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				var closedEvent, joinedEvent uint64
				opens := 0
				published := &legionPublished{}
				open := func(ctx context.Context) (stubLegionTransport, error) {
					opens++
					if opens > 1 {
						return published.open(ctx)
					}
					return stubLegionTransport{
						publish: func(context.Context, *natsgo.Msg) error {
							close(entered)
							<-closing
							<-releasePublish
							joinedEvent = phaseEvent()
							return natsgo.ErrConnectionClosed
						},
						close: func() {
							close(closing)
							<-releaseClose
							closedEvent = phaseEvent()
						},
					}, nil
				}
				go func() { stand.publish(ctx, open); close(done) }()
				t.Cleanup(func() { release(); cancel(); <-done })
				<-stand.ready
				set := func(query string) int {
					response := httptest.NewRecorder()
					stand.handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, stubLegionPublishingRoute+"?"+query, nil))
					return response.Code
				}
				if status := set("mode=phase&copies=3&for=1h"); status != http.StatusOK {
					t.Fatalf("phase answered %d", status)
				}
				<-entered
				before := legionEvidence(t, stand, false)
				stand.mu.Lock()
				prior := stand.receipts
				stand.mu.Unlock()
				returned := make(chan int, 1)
				go func() {
					switch mode {
					case "shutdown":
						cancel()
						<-done
						returned <- http.StatusOK
					case "timeout":
						stand.mu.Lock()
						changed := stand.changed
						stand.mu.Unlock()
						<-changed
						returned <- http.StatusOK
					case "phase":
						returned <- set("mode=phase&copies=1&for=1h")
					default:
						returned <- set("mode=" + mode)
					}
				}()
				<-closing
				assertPending := func(what string) {
					t.Helper()
					synctest.Wait()
					select {
					case status := <-returned:
						t.Fatalf("%s returned %d before %s", mode, status, what)
					default:
					}
					if tail := prior.snapshot().Attempts[0]; tail.EndEvent != 0 || !tail.SendEnd.IsZero() {
						t.Fatalf("tail ended before %s: %+v", what, tail)
					}
				}
				assertPending("transport close")
				unblockClose.Do(func() { close(releaseClose) })
				assertPending("blocked publish joined")
				unblockPublish.Do(func() { close(releasePublish) })
				if status := <-returned; status != http.StatusOK {
					t.Fatalf("%s answered %d", mode, status)
				}
				completed := prior.snapshot()
				tail := legionFinishedTail(t, phaseWriterRecord{PhaseReceipts: &completed, Attempts: len(completed.Attempts) - 1})
				if tail.EndEvent <= closedEvent || tail.EndEvent <= joinedEvent || closedEvent == 0 || joinedEvent == 0 {
					t.Fatalf("tail ended before close/join: tail %+v, close %d, join %d", tail, closedEvent, joinedEvent)
				}
				if len(completed.Attempts) != 3 {
					t.Fatalf("stopped publisher attempted later copies after cancellation: %+v", completed)
				}
				if before.PhaseReceipts.Attempts[0].EndEvent != 0 {
					t.Fatal("completed tail rewrote a previously read snapshot")
				}
				if mode == "phase" {
					later := legionEvidence(t, stand, false)
					if later.PhaseReceipts.Attempts[0].BeginEvent <= tail.EndEvent {
						t.Fatalf("new phase began before prior transport joined: old %+v, new %+v", tail, later)
					}
				}
			})
		})
	}
}

func TestStubLegionKeepsFailedDialAttemptsAndControlMethods(t *testing.T) {
	t.Parallel()
	opts, err := stubLegionArgs([]string{"-sample", legionPhaseSample(t), "-token-file", writeLegionTokens(t, map[string]string{"LGA": "token-a"}), "-nats", "nats://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Bubble(t, func(t testing.TB) {
		stand := newStubLegion(opts, log.New(io.Discard, "", 0))
		stand.setPublishing(stubLegionPublishing{Mode: stubLegionHold})
		refused := errors.New("dial refused")
		set := legionPublishing(t, stand, func(context.Context) (stubLegionTransport, error) {
			return stubLegionTransport{}, refused
		})
		for _, route := range []string{"/loadgen/phase-events", "/loadgen/phase-receipts"} {
			response := httptest.NewRecorder()
			stand.handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, route, nil))
			if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
				t.Fatalf("POST %s answered %d with Allow %q", route, response.Code, response.Header().Get("Allow"))
			}
		}
		response := httptest.NewRecorder()
		stand.handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, stubLegionPublishingRoute, nil))
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("GET publishing answered %d with Allow %q", response.Code, response.Header().Get("Allow"))
		}
		if status := set("mode=phase&copies=1&for=300ms"); status != http.StatusOK {
			t.Fatalf("phase answered %d", status)
		}
		testwait.Eventually(t, "the failed-dial phase to finish", func() bool {
			stand.mu.Lock()
			defer stand.mu.Unlock()
			return stand.publishing.Mode == stubLegionHold
		})
		evidence := legionEvidence(t, stand, false)
		legionFinishedTail(t, evidence)
		if evidence.Attempts < 2 || evidence.PhaseReceipts.Attempts[1].Correlation != "publisher-open" {
			t.Fatalf("failed dial disappeared from phase evidence: %+v", evidence)
		}
		for _, attempt := range evidence.PhaseReceipts.Attempts[1:] {
			if attempt.Error != refused.Error() {
				t.Errorf("failed-dial attempt lost its error: %+v", attempt)
			}
		}
		if failed := stand.counts.of(stubLegionKey).failedPublishes.Load(); failed != int64(evidence.Attempts-1) {
			t.Errorf("served %d failed publishes for %d failed message attempts", failed, evidence.Attempts-1)
		}
	})
}

func TestStubLegionClosesActualNATSPublisherAndKeepsPubAckUnknown(t *testing.T) {
	t.Parallel()
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	relay := testnats.StartReplyHold(t, natsURL)
	opts, err := stubLegionArgs([]string{"-sample", legionPhaseSample(t), "-token-file", writeLegionTokens(t, map[string]string{"LGA": "token-a"}), "-nats", relay.URL()})
	if err != nil {
		t.Fatal(err)
	}
	stand := newStubLegion(opts, log.New(io.Discard, "", 0))
	stand.setPublishing(stubLegionPublishing{Mode: stubLegionHold})
	transports := make(chan stubLegionTransport, 2)
	disconnected := make(chan struct{}, 1)
	connected := make(chan *natsgo.Conn, 2)
	set := legionPublishing(t, stand, func(ctx context.Context) (stubLegionTransport, error) {
		transport, err := openStubLegionPublisher(ctx, relay.URL(), natsgo.DisconnectErrHandler(func(nc *natsgo.Conn, _ error) {
			if nc.IsReconnecting() {
				select {
				case disconnected <- struct{}{}:
				default:
				}
			}
		}), natsgo.ConnectHandler(func(nc *natsgo.Conn) {
			connected <- nc
		}))
		if err == nil {
			transports <- transport
		}
		return transport, err
	})
	if status := set("mode=phase&copies=1&for=1h"); status != http.StatusOK {
		t.Fatalf("phase answered %d", status)
	}
	first := testwait.Receive(t, "the phase's NATS connection", transports)
	testwait.Receive(t, "the first phase's connected NATS transport", connected)
	testwait.Eventually(t, "a real PubAck", func() bool { return stand.counts.of(stubLegionKey).published.Load() > 0 })
	if status := set("mode=hold"); status != http.StatusOK {
		t.Fatalf("hold answered %d", status)
	}
	completed := legionEvidence(t, stand, true)
	tail := legionFinishedTail(t, completed)
	msg, err := stand.states["LGA"].change(0, time.Now(), false).natsMsg()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.publish(context.Background(), msg); !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("the joined transport can publish again: %v", err)
	}
	held := relay.Hold(contracts.LegionStateSubject(stubLegionToken("LGA")))
	if status := set("mode=phase&copies=1&for=1h"); status != http.StatusOK {
		t.Fatalf("second phase answered %d", status)
	}
	second := testwait.Receive(t, "the second phase's NATS connection", transports)
	secondConnection := testwait.Receive(t, "the second phase's connected NATS transport", connected)
	testwait.Receive(t, "the second phase's withheld PubAck", held.Withheld())
	relay.Cut()
	testwait.Receive(t, "the phase publisher to enter reconnect", disconnected)
	if !secondConnection.IsReconnecting() {
		t.Fatal("the blocked phase did not retain its reconnecting NATS transport")
	}
	if status := set("mode=hold"); status != http.StatusOK {
		t.Fatalf("hold while reconnecting answered %d", status)
	}
	later := legionEvidence(t, stand, true)
	if next := legionFinishedTail(t, later); next.BeginEvent <= tail.EndEvent {
		t.Fatalf("second phase reused the first transport lifetime: first %+v, second %+v", tail, next)
	}
	if err := second.publish(context.Background(), msg); !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("the blocked publisher's transport stayed usable after hold: %v", err)
	}
	relay.Restore()
	if !secondConnection.IsClosed() {
		t.Fatal("hold left the reconnecting NATS connection open")
	}
	if completed.PhaseReceipts.Attempts[0] != tail {
		t.Fatal("later phase changed the completed prior read")
	}
}
