package envoyload

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheStreamReaderBracketsEachEvent holds H10's bracket check (COUNTERS.md, "The bracket
// check"): the reader reads the stream's last sequence with $JS.API.STREAM.INFO, a real answer
// of the spike's capture read as the reader reads it; it reads once a second, recording each
// reading's start and end, and once just before and once just after each event the harness
// causes; a record a side A event caused whose event record keeps no readings around it is
// incomplete; and each relay record's reading is judged against the readings around it, a record
// inside the gap a failed read leaves being incomplete.
func TestTheStreamReaderBracketsEachEvent(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	t.Run("it reads the state of a real STREAM.INFO answer and a JSON error as a failed read", func(t *testing.T) {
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
		reader := NewStreamReader(StreamInfoOf(harness, bus.Stream), clock.Now, clock.Sleep)
		if err := reader.Around(testwait.Context(t), "register#1", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
		readings := reader.Readings()
		if len(readings) != 2 {
			t.Fatalf("readings %+v, want the one before and the one after the event", readings)
		}
		before, after := readings[0], readings[1]
		if before.Purpose != StreamReadBeforeEvent || before.Event == nil || *before.Event != "register#1" ||
			before.Error != nil || before.LastSeq == nil || *before.LastSeq != 2 || before.CompletedAt == nil ||
			before.FirstSeq == nil || *before.FirstSeq != 1 || before.NumDeleted == nil || *before.NumDeleted != 0 {
			t.Fatalf("the reading of the captured answer is %+v, want last_seq 2, first_seq 1 and none deleted before register#1", before)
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
		reader := NewStreamReader(func(context.Context) (StreamInfo, error) {
			// Each read takes 200 ms on the reader's clock.
			_ = clock.Sleep(ctx, 200*time.Millisecond)
			seq += 3
			if seq >= 12 {
				cancel()
			}
			return StreamInfo{FirstSeq: 1, LastSeq: seq}, nil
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
		reader := NewStreamReader(func(context.Context) (StreamInfo, error) { return StreamInfo{LastSeq: 7}, nil }, clock.Now, clock.Sleep)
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

	t.Run("a record a side A event caused, whose event record keeps no readings around it, is incomplete, naming the event", func(t *testing.T) {
		t.Parallel()
		got := periodic().Bracket(BracketRecord{RelayID: "relay-1", Event: "relay_start", At: at(3500 * time.Millisecond), LastSeq: 13, SideAEvent: "kill_delivering_replica"})
		if got.Verdict != VerdictIncomplete || !strings.Contains(got.Reason, streamBracketEvidence) || !strings.Contains(got.Reason, "kill_delivering_replica") {
			t.Fatalf("bracket %+v, want incomplete naming the event and its missing readings", got)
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

// TestTheStreamReadersBracketHookReadsOnlyInItsCountersRun holds the event bracket hook the stream
// reader registers with events.go, which RunEvent runs around every event of every run, side A's
// kill_nats_server here. In a run of the counters observer whose stream reader reads (RunFor), it
// reads just before and just after each event, and keeps the event's own label and both readings
// in the record the maker answered, after the maker's own evidence; a relay record the event
// caused is judged from those readings. In a run without the counters observer, and in a counters
// run whose stream reader does not read, the maker runs alone and its record holds its own
// evidence alone.
func TestTheStreamReadersBracketHookReadsOnlyInItsCountersRun(t *testing.T) {
	t.Parallel()
	kill := ScheduledEvent{Name: "kill_nats_server", Phase: "events", At: 90 * time.Second, Params: map[string]any{"server": "nats-0", "down_for": "1s"}}
	makerKinds := []string{"nats_kill", "nats_start", "stream_publish_accepted", "registration_transcripts", "recipient_transcripts"}
	// bracketed is an event context of a run of observers, and a stream reader of that run on the
	// context's clock, reading where reads holds: its reads answer 10, 11, 12 and on, and its
	// periodic reads wait for the end of the run after its first.
	bracketed := func(t *testing.T, observers []string, reads bool) (*EventContext, *StreamReader) {
		t.Helper()
		e, s, _ := newEventTestContext(t, 0)
		e.NATSController = eventTestNATS{calls: &s.calls}
		run := &EffectiveRun{Observers: observers}
		e.Sessions = runNamedSessions{Sessions: s, run: run}
		var seq atomic.Uint64
		seq.Store(9)
		reader := NewStreamReader(func(context.Context) (StreamInfo, error) { return StreamInfo{LastSeq: seq.Add(1)}, nil }, e.Now, func(ctx context.Context, _ time.Duration) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if reads {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- reader.RunFor(ctx, run) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("the run's stream reader ended with %v", err)
				}
			})
			testwait.Until(t, "the run's stream reader's first reading", func() (int, bool) {
				n := len(reader.Readings())
				return n, n == 1
			})
		}
		return e, reader
	}

	t.Run("in a counters run whose stream reader reads, each event's record keeps its own label and its readings", func(t *testing.T) {
		t.Parallel()
		e, reader := bracketed(t, []string{ObserverCore, countersObserverName}, true)
		var records []EventRecord
		for range 2 {
			record, err := RunEvent(context.Background(), e, kill)
			if err != nil || record.Outcome != "made" || record.EndedAt == nil {
				t.Fatalf("the bracketed kill was %s (%v), want it made", record.Outcome, err)
			}
			if want := append(slices.Clone(makerKinds), streamBracketEvidence); !slices.Equal(evidenceKinds(record), want) {
				t.Fatalf("evidence %v, want the maker's and then the readings around it: %v", evidenceKinds(record), want)
			}
			records = append(records, record)
		}
		first, second := StreamBracketLabel(records[0]), StreamBracketLabel(records[1])
		if first == "" || second == "" || first == second {
			t.Fatalf("the two kills' records keep the labels %q and %q, want one of each's own", first, second)
		}
		readings := reader.Readings()
		if len(readings) != 5 || readings[1].Purpose != StreamReadBeforeEvent || *readings[1].Event != first || readings[1].StartedAt.After(records[0].StartedAt) ||
			readings[2].Purpose != StreamReadAfterEvent || *readings[2].Event != first || readings[2].StartedAt.Before(*records[0].EndedAt) ||
			*readings[3].Event != second || *readings[4].Event != second {
			t.Fatalf("readings %+v, want the periodic one and then one before and one after each kill, by its label", readings)
		}
		got := readings.Bracket(BracketRecord{RelayID: "relay-1", Event: "relay_start", At: records[0].StartedAt.Add(500 * time.Millisecond), LastSeq: 11, CausedBy: first, SideAEvent: kill.Name})
		if got.Verdict != VerdictPass || got.Lower == nil || got.Lower.Taken != bracketJustBeforeEvent || got.Lower.LastSeq != 11 || got.Upper == nil || got.Upper.LastSeq != 12 {
			t.Fatalf("the bracket of a relay start the first kill caused is %+v, want [11, 12] from the reading just before it", got)
		}
	})
	for _, row := range []struct {
		name      string
		observers []string
		reads     bool
	}{
		{"a run without the counters observer", []string{ObserverCore}, true},
		{"a counters run whose stream reader does not read", []string{ObserverCore, countersObserverName}, false},
	} {
		t.Run("in "+row.name+", the maker runs alone", func(t *testing.T) {
			t.Parallel()
			e, reader := bracketed(t, row.observers, row.reads)
			record, err := RunEvent(context.Background(), e, kill)
			if err != nil || record.Outcome != "made" || !slices.Equal(evidenceKinds(record), makerKinds) {
				t.Fatalf("the kill was %s (%v) with evidence %v, want it made with the maker's alone: %v", record.Outcome, err, evidenceKinds(record), makerKinds)
			}
			periodic := 0
			if row.reads {
				periodic = 1
			}
			if readings := reader.Readings(); len(readings) != periodic {
				t.Fatalf("readings %+v, want none around the kill", readings)
			}
		})
	}
}

// The readings name each removal of a stored message the oldest owed age reads: between two
// readings of one stream identity, each sequence below the later first sequence and each newly
// deleted one the earlier reading had not passed, at the earlier reading's start; a sequence the
// earlier reading already listed deleted is no new removal. What they cannot name is a gap: a
// reading that lists fewer deleted sequences than it counts, and a new stream identity, after
// which every message the old stream held is removed.
func TestTheStreamReadingsNameEachRemovalOfAStoredMessage(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	reading := func(s time.Duration, id string, first, last uint64, deleted ...uint64) StreamReading {
		return StreamReading{StartedAt: t0.Add(s * time.Second), CompletedAt: new(t0.Add(s*time.Second + 100*time.Millisecond)), Purpose: StreamReadPeriodic,
			StreamID: new(id), FirstSeq: new(first), LastSeq: new(last), NumDeleted: new(uint64(len(deleted))), deleted: deleted}
	}
	type key struct {
		id  string
		seq uint64
		at  time.Duration
	}
	keys := func(removals []OwedRemoval) []key {
		var out []key
		for _, r := range removals {
			out = append(out, key{r.StreamID, r.StreamSeq, r.At.Sub(t0) / time.Second})
		}
		return out
	}

	failed := StreamReading{StartedAt: t0.Add(2 * time.Second), Error: new("nats: timeout"), Purpose: StreamReadPeriodic}
	removals, gaps := StreamReadings{
		reading(0, "s-1", 1, 10, 4),
		reading(1, "s-1", 3, 12, 4, 7),
		failed,
		reading(3, "s-1", 5, 14, 7, 9),
	}.Removals()
	if want := []key{{"s-1", 1, 0}, {"s-1", 2, 0}, {"s-1", 7, 0}, {"s-1", 3, 1}, {"s-1", 9, 1}}; !slices.Equal(keys(removals), want) || len(gaps) != 0 {
		t.Errorf("removals %v and gaps %+v, want %v and no gap", keys(removals), gaps, want)
	}

	short := reading(1, "s-1", 1, 12, 4)
	short.NumDeleted = new(uint64(2))
	if _, gaps := (StreamReadings{reading(0, "s-1", 1, 10, 4), short}).Removals(); len(gaps) != 1 || !strings.Contains(gaps[0].Cause, "counts 2 deleted messages and lists 1") {
		t.Errorf("a reading that lists fewer deleted sequences than it counts leaves the gaps %+v", gaps)
	}

	removals, gaps = StreamReadings{reading(0, "s-1", 3, 5, 4), reading(1, "s-2", 1, 2)}.Removals()
	if want := []key{{"s-1", 3, 0}, {"s-1", 5, 0}}; !slices.Equal(keys(removals), want) || len(gaps) != 1 || !strings.Contains(gaps[0].Cause, `from "s-1" to "s-2"`) ||
		!gaps[0].From.Equal(t0) || !gaps[0].To.Equal(t0.Add(1100*time.Millisecond)) {
		t.Errorf("a new stream identity: removals %v and gaps %+v, want %v and one gap across the change", keys(removals), gaps, want)
	}
}
