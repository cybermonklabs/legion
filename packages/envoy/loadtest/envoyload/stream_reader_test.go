package envoyload

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeEventBrackets is a fake of side A's event bracket hook registry: it keeps each hook.
type fakeEventBrackets struct{ hooks []EventBracketHook }

func (f *fakeEventBrackets) RegisterEventBracketHook(hook EventBracketHook) {
	f.hooks = append(f.hooks, hook)
}

// TestTheStreamReaderBracketsEachEvent holds H10's bracket check (COUNTERS.md, "The bracket
// check"): the reader reads the stream's last sequence with $JS.API.STREAM.INFO, a real answer
// of the spike's capture read as the reader reads it; it reads once a second, recording each
// reading's start and end, and once just before and once just after each event the harness
// causes, side A's through side A's event bracket hook registry, whose absence leaves a record of
// a side A event incomplete; and each relay record's reading is judged against the readings
// around it, a record inside the gap a failed read leaves being incomplete.
func TestTheStreamReaderBracketsEachEvent(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	t.Run("it reads the last sequence of a real STREAM.INFO answer and a JSON error as a failed read", func(t *testing.T) {
		t.Parallel()
		success := capturedMessages(t, "server-1", "api-success.wire")
		jsonError := capturedMessages(t, "server-1", "api-json-error.wire")
		if len(success) != 1 || len(jsonError) != 1 {
			t.Fatalf("captures hold %d and %d answers, want one each", len(success), len(jsonError))
		}
		server := testnats.StartWithoutJetStream(t)
		stream, err := nats.Connect(server.URL(), nats.Name("fake stream"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stream.Close)
		answers := [][]byte{success[0].Payload, jsonError[0].Payload}
		if _, err := stream.Subscribe(apiSubjectPrefix+"STREAM.INFO."+bus.Stream, func(m *nats.Msg) {
			answer := answers[0]
			answers = answers[1:]
			if err := m.Respond(answer); err != nil {
				t.Error(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := stream.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		harness, err := nats.Connect(server.URL(), nats.Name("harness"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(harness.Close)
		clock := &eventTestClock{at: t0}
		reader := NewStreamReader(StreamInfoLastSequence(harness, bus.Stream), clock.Now, clock.Sleep)
		if err := reader.Around(testwait.Context(t), "register#1", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		readings := reader.Readings()
		if len(readings) != 2 {
			t.Fatalf("readings %+v, want the one before and the one after the event", readings)
		}
		before, after := readings[0], readings[1]
		if before.Purpose != StreamReadBeforeEvent || before.Event == nil || *before.Event != "register#1" ||
			before.Error != nil || before.LastSeq == nil || *before.LastSeq != 2 || before.CompletedAt == nil {
			t.Fatalf("the reading of the captured answer is %+v, want last_seq 2 before register#1", before)
		}
		if after.Purpose != StreamReadAfterEvent || after.Error == nil || after.LastSeq != nil {
			t.Fatalf("the reading of the captured JSON error is %+v, want a failed read after the event with no last_seq", after)
		}
	})

	t.Run("it reads once a second and records each reading's start and end", func(t *testing.T) {
		t.Parallel()
		clock := &eventTestClock{at: t0}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var seq uint64
		reader := NewStreamReader(func(context.Context) (uint64, error) {
			// Each read takes 200 ms on the reader's clock.
			_ = clock.Sleep(ctx, 200*time.Millisecond)
			seq += 3
			if seq >= 12 {
				cancel()
			}
			return seq, nil
		}, clock.Now, clock.Sleep)
		if err := reader.Run(ctx); err != nil {
			t.Fatal(err)
		}
		readings := reader.Readings()
		if len(readings) != 4 {
			t.Fatalf("%d readings %+v, want 4", len(readings), readings)
		}
		for i, r := range readings {
			wantStart := t0.Add(time.Duration(i) * time.Second)
			if r.Purpose != StreamReadPeriodic || r.Event != nil || !r.StartedAt.Equal(wantStart) || r.CompletedAt == nil ||
				!r.CompletedAt.Equal(wantStart.Add(200*time.Millisecond)) || r.LastSeq == nil || *r.LastSeq != uint64(3*(i+1)) {
				t.Fatalf("reading %d is %+v, want a periodic reading started at %s and ended 200 ms later", i, r, wantStart)
			}
		}
	})

	t.Run("it reads just before and just after each event the harness causes", func(t *testing.T) {
		t.Parallel()
		clock := &eventTestClock{at: t0}
		reader := NewStreamReader(func(context.Context) (uint64, error) { return 7, nil }, clock.Now, clock.Sleep)
		var madeFrom, madeTo time.Time
		if err := reader.Around(context.Background(), "rolling_restart#1", func(ctx context.Context) error {
			madeFrom = clock.Now()
			_ = clock.Sleep(ctx, 3*time.Second)
			madeTo = clock.Now()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		made := errors.New("the event failed")
		if err := reader.Around(context.Background(), "kill#1", func(ctx context.Context) error { _ = clock.Sleep(ctx, time.Second); return made }); !errors.Is(err, made) {
			t.Fatalf("a failed event answered %v, want its own error", err)
		}
		if err := reader.Around(context.Background(), "rolling_restart#1", func(context.Context) error {
			t.Fatal("an event whose label the run already used ran")
			return nil
		}); err == nil {
			t.Fatal("a second event of one label was accepted")
		}
		readings := reader.Readings()
		if len(readings) != 4 {
			t.Fatalf("readings %+v, want two for each event", readings)
		}
		before, after := readings[0], readings[1]
		if before.Purpose != StreamReadBeforeEvent || *before.Event != "rolling_restart#1" || before.StartedAt.After(madeFrom) || before.CompletedAt.After(madeFrom) {
			t.Fatalf("the reading before is %+v, want one ended by the event's start %s", before, madeFrom)
		}
		if after.Purpose != StreamReadAfterEvent || *after.Event != "rolling_restart#1" || after.StartedAt.Before(madeTo) {
			t.Fatalf("the reading after is %+v, want one started at or after the event's end %s", after, madeTo)
		}
		if readings[2].Purpose != StreamReadBeforeEvent || readings[3].Purpose != StreamReadAfterEvent || *readings[3].Event != "kill#1" {
			t.Fatalf("a failed event's readings are %+v, want both", readings[2:])
		}
	})

	// Readings at 0 s (10), 1 s (11), 2 s (12), 3 s (14) and 4 s (15); a record at 3.5 s.
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	ok := func(d time.Duration, seq uint64, purpose, event string) StreamReading {
		r := StreamReading{StartedAt: at(d), CompletedAt: new(at(d + 100*time.Millisecond)), LastSeq: new(seq), Purpose: purpose}
		if event != "" {
			r.Event = new(event)
		}
		return r
	}
	failed := func(d time.Duration, purpose, event string) StreamReading {
		r := StreamReading{StartedAt: at(d), Error: new("nats: timeout"), Purpose: purpose}
		if event != "" {
			r.Event = new(event)
		}
		return r
	}
	periodic := func(extra ...StreamReading) StreamReadings {
		readings := StreamReadings{
			ok(0, 10, StreamReadPeriodic, ""), ok(time.Second, 11, StreamReadPeriodic, ""), ok(2*time.Second, 12, StreamReadPeriodic, ""),
			ok(3*time.Second, 14, StreamReadPeriodic, ""), ok(4*time.Second, 15, StreamReadPeriodic, ""),
		}
		return append(readings, extra...)
	}
	record := func(seq uint64, causedBy string) BracketRecord {
		return BracketRecord{RelayID: "relay-1", Event: "relay_start", At: at(3500 * time.Millisecond), LastSeq: seq, CausedBy: causedBy}
	}

	t.Run("each event RunEvent makes is read around through side A's event bracket hook registry, its record keeping its label and readings", func(t *testing.T) {
		t.Parallel()
		clock := &eventTestClock{at: t0}
		seq := uint64(10)
		reader := NewStreamReader(func(context.Context) (uint64, error) { seq++; return seq, nil }, clock.Now, clock.Sleep)
		registry := &fakeEventBrackets{}
		if err := reader.BracketEvents(registry); err != nil || len(registry.hooks) != 1 {
			t.Fatalf("the reader registered %d hooks (%v), want one", len(registry.hooks), err)
		}
		event := ScheduledEvent{Name: "rolling_restart", Phase: "events", At: 90 * time.Second}
		var records []EventRecord
		for range 2 {
			record, err := registry.hooks[0](context.Background(), &EventContext{}, event, func(ctx context.Context) (EventRecord, error) {
				_ = clock.Sleep(ctx, 3*time.Second)
				return EventRecord{Name: event.Name, Evidence: []EventEvidence{}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			records = append(records, record)
			_ = clock.Sleep(context.Background(), time.Second)
		}
		first, second := StreamBracketLabel(records[0]), StreamBracketLabel(records[1])
		if first == "" || second == "" || first == second || records[0].Name != event.Name {
			t.Fatalf("the two events' records keep the labels %q and %q, want two of their own: %+v", first, second, records)
		}
		readings := reader.Readings()
		if len(readings) != 4 || *readings[0].Event != first || readings[0].Purpose != StreamReadBeforeEvent ||
			*readings[1].Event != first || readings[1].Purpose != StreamReadAfterEvent || !readings[1].StartedAt.Equal(t0.Add(3*time.Second)) ||
			*readings[2].Event != second || *readings[3].Event != second {
			t.Fatalf("readings %+v, want one before and one after each event, by its label", readings)
		}
		got := readings.Bracket(BracketRecord{RelayID: "relay-1", Event: "relay_start", At: t0.Add(time.Second), LastSeq: 11, CausedBy: first, SideAEvent: event.Name})
		if got.Verdict != VerdictPass || got.Lower == nil || got.Lower.Taken != bracketJustBeforeEvent || got.Lower.LastSeq != 11 || got.Upper == nil || got.Upper.LastSeq != 12 {
			t.Fatalf("the bracket of a relay start the first restart caused is %+v, want [11, 12] from the reading just before it", got)
		}
	})

	t.Run("until side A's registry lands, a record a side A event caused is incomplete, naming the missing hook", func(t *testing.T) {
		t.Parallel()
		reader := NewStreamReader(func(context.Context) (uint64, error) { return 1, nil }, time.Now, sleepContext)
		if err := reader.BracketEvents(sideAEventBrackets); !errors.Is(err, ErrNoEventBracketHook) {
			t.Fatalf("registering with no registry answered %v, want ErrNoEventBracketHook", err)
		}
		got := periodic().Bracket(BracketRecord{RelayID: "relay-1", Event: "relay_start", At: at(3500 * time.Millisecond), LastSeq: 13, SideAEvent: "kill_delivering_replica"})
		if got.Verdict != VerdictIncomplete || !strings.Contains(got.Reason, "RegisterEventBracketHook") || !strings.Contains(got.Reason, "kill_delivering_replica") {
			t.Fatalf("bracket %+v, want incomplete naming the event and the missing hook", got)
		}
	})

	for _, row := range []struct {
		name     string
		readings StreamReadings
		record   BracketRecord
		verdict  string
		lower    *uint64
		taken    string
		upper    *uint64
	}{
		{"a reading inside the bracket from 2 s before passes", periodic(), record(13, ""), VerdictPass, new(uint64(11)), "two_seconds_before", new(uint64(15))},
		{"the reading just before the record's event raises the lower end", periodic(ok(2500*time.Millisecond, 13, StreamReadBeforeEvent, "kill#1")), record(12, "kill#1"), VerdictFail, new(uint64(13)), "just_before_event", new(uint64(15))},
		{"a reading above the first reading after the record fails", periodic(), record(16, ""), VerdictFail, new(uint64(11)), "two_seconds_before", new(uint64(15))},
		{"a record inside the gap a failed read leaves is incomplete", StreamReadings{
			ok(0, 10, StreamReadPeriodic, ""), ok(time.Second, 11, StreamReadPeriodic, ""), ok(2*time.Second, 12, StreamReadPeriodic, ""),
			failed(3*time.Second, StreamReadPeriodic, ""), ok(4*time.Second, 15, StreamReadPeriodic, ""),
		}, record(13, ""), VerdictIncomplete, nil, "", nil},
		{"a record with no reading after it is incomplete", StreamReadings{ok(0, 10, StreamReadPeriodic, ""), ok(time.Second, 11, StreamReadPeriodic, "")}, record(11, ""), VerdictIncomplete, nil, "", nil},
		{"a record of an event whose reading before it failed is incomplete", periodic(failed(2500*time.Millisecond, StreamReadBeforeEvent, "kill#1")), record(13, "kill#1"), VerdictIncomplete, nil, "", nil},
		{"a record of an event with no reading before it is incomplete", periodic(), record(13, "kill#1"), VerdictIncomplete, nil, "", nil},
		{"a stream that moved back inside the bracket is incomplete", StreamReadings{
			ok(0, 30, StreamReadPeriodic, ""), ok(time.Second, 31, StreamReadPeriodic, ""), ok(4*time.Second, 5, StreamReadPeriodic, ""),
		}, record(31, ""), VerdictIncomplete, nil, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := row.readings.Bracket(row.record)
			if got.Verdict != row.verdict {
				t.Fatalf("verdict %s (%s), want %s; bracket %+v", got.Verdict, got.Reason, row.verdict, got)
			}
			if got.RelayID != "relay-1" || got.Event != "relay_start" || !got.RecordAt.Equal(row.record.At) || got.ReportedLastSeq != row.record.LastSeq {
				t.Fatalf("the bracket names %+v, want the record's relay, event, time and reading", got)
			}
			if row.verdict == VerdictIncomplete {
				if got.Reason == "" {
					t.Fatal("an incomplete bracket names no reason")
				}
				return
			}
			if got.Lower == nil || got.Lower.LastSeq != *row.lower || got.Lower.Taken != row.taken {
				t.Fatalf("lower %+v, want %d taken %s", got.Lower, *row.lower, row.taken)
			}
			if got.Upper == nil || got.Upper.LastSeq != *row.upper {
				t.Fatalf("upper %+v, want %d", got.Upper, *row.upper)
			}
		})
	}
}
