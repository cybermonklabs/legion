//go:build testhooks

package legion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type projectionFixture struct {
	Initial struct {
		At    time.Time       `json:"at"`
		State json.RawMessage `json:"state"`
	} `json:"initial"`
	Commits []projectionCommit    `json:"commits"`
	Final   json.RawMessage       `json:"final"`
	History []projectionOracleRow `json:"history"`
}

type projectionCommit struct {
	Name     string               `json:"name"`
	At       time.Time            `json:"at"`
	Messages []contracts.Envelope `json:"messages"`
	State    json.RawMessage      `json:"state"`
}

type projectionOracleRow struct {
	Commit int             `json:"commit"`
	Issue  string          `json:"issue"`
	Field  string          `json:"field"`
	Value  json.RawMessage `json:"value"`
	At     time.Time       `json:"at"`
}

type projectionHistoryRow struct {
	Issue, Field, Value   string
	ObservedAt, ChangedAt time.Time
}

func projectionJSON(t testing.TB, raw []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode projection value %s: %v", raw, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func projectionField(field string) string {
	switch field {
	case "stepRole":
		return FieldStepRole
	case "waitingOn":
		return FieldWaitingOn
	default:
		return field
	}
}

func readProjectionFixture(t testing.TB) projectionFixture {
	t.Helper()
	raw, err := os.ReadFile(daemonAPIFixture("state-projection.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture projectionFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Commits) == 0 || len(fixture.History) == 0 {
		t.Fatal("the producer projection fixture has no committed history")
	}
	return fixture
}

func projectionHistory(t testing.TB, database *store.Store, project string) []projectionHistoryRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select issue_key, field, value::text, observed_at, changed_at
		from legion_observations where project = $1 order by issue_key, field, observed_at`, project)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectionHistoryRow, error) {
		var value projectionHistoryRow
		err := row.Scan(&value.Issue, &value.Field, &value.Value, &value.ObservedAt, &value.ChangedAt)
		if err == nil {
			value.Value = projectionJSON(t, []byte(value.Value))
			value.ObservedAt, value.ChangedAt = value.ObservedAt.UTC(), value.ChangedAt.UTC()
		}
		return value, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return listed
}

func projectionExpectedHistory(t testing.TB, fixture projectionFixture, through int, omitGeneration bool) []projectionHistoryRow {
	t.Helper()
	var rows []projectionHistoryRow
	for _, row := range fixture.History {
		if row.Commit > through || row.Issue == "" || omitGeneration && row.Field == FieldGeneration && string(row.Value) == "2" {
			continue
		}
		rows = append(rows, projectionHistoryRow{Issue: row.Issue, Field: projectionField(row.Field), Value: projectionJSON(t, row.Value), ObservedAt: row.At, ChangedAt: row.At})
	}
	slices.SortFunc(rows, func(a, b projectionHistoryRow) int {
		if order := strings.Compare(a.Issue, b.Issue); order != 0 {
			return order
		}
		if order := strings.Compare(a.Field, b.Field); order != 0 {
			return order
		}
		return a.ObservedAt.Compare(b.ObservedAt)
	})
	return rows
}

func projectionMessage(t testing.TB, envelope contracts.Envelope) (StateMessageWire, []json.RawMessage) {
	t.Helper()
	var message StateMessageWire
	if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
		t.Fatal(err)
	}
	var events []json.RawMessage
	if err := json.Unmarshal(message.RawEvents, &events); err != nil {
		t.Fatal(err)
	}
	return message, events
}

func projectionEnvelope(t testing.TB, original contracts.Envelope, message StateMessageWire, events []json.RawMessage, identity string) contracts.Envelope {
	t.Helper()
	var err error
	message.RawEvents, err = json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	original.Payload = string(payload)
	original.EventID, original.SourceEventID, original.TraceID = identity, identity, identity
	original.DedupeKey = "legion-outbox:" + identity
	return original
}

func requireProjectionHistory(t *testing.T, database *store.Store, fixture projectionFixture, through int, compatibility bool) {
	t.Helper()
	var got []projectionHistoryRow
	for _, row := range projectionHistory(t, database, "LEGION") {
		if row.Issue != "" {
			got = append(got, row)
		}
	}
	want := projectionExpectedHistory(t, fixture, through, compatibility)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("committed history through %d differs\n got: %+v\nwant: %+v", through, got, want)
	}
	values := map[string]string{}
	for _, row := range want {
		values[row.Issue+"/"+row.Field] = row.Value
	}
	current := currentValues(t, database, "LEGION")
	for key, value := range current {
		if strings.HasPrefix(key, "/") {
			continue
		}
		if projectionJSON(t, []byte(value)) != values[key] {
			t.Fatalf("current %s = %s, want committed %s", key, value, values[key])
		}
		delete(values, key)
	}
	if len(values) != 0 {
		t.Fatalf("current state lacks committed fields %v", values)
	}
}

func TestProjectionEventsPreserveCommittedHistoryWithoutAnotherRead(t *testing.T) {
	t.Parallel()
	fixture := readProjectionFixture(t)
	for _, compatibility := range []bool{false, true} {
		name := "producer transactions"
		if compatibility {
			name = "transport compatibility split overlap and omitted generation intermediate"
		}
		t.Run(name, func(t *testing.T) {
			rig := newIntakeRig(t)
			var now atomic.Pointer[time.Time]
			now.Store(&fixture.Initial.At)
			daemon := newFakeDaemon(t, string(fixture.Initial.State))
			seedLegionProject(t, rig.database, "LEGION", daemon.URL)
			rig.startOn(func() time.Time { return *now.Load() })
			rig.awaitStartingRead("LEGION")
			rig.drained("LEGION")
			requireProjectionHistory(t, rig.database, fixture, 0, false)
			requireOneRead := func() {
				t.Helper()
				reads := rig.logRecords(wholeReadLine)
				if daemon.served() != 1 || len(reads) != 1 || reads[0]["ok"] != true {
					t.Fatalf("HTTP reads=%d, whole-read log=%v; want exactly the one successful initial read", daemon.served(), reads)
				}
			}
			requireOneRead()
			var previous []json.RawMessage
			var initialSeq int64
			if at := cursorOf(t, rig.database, "LEGION").lastSeq; at != nil {
				initialSeq = *at
			}
			for index, commit := range fixture.Commits {
				now.Store(&commit.At)
				daemon.serves(string(commit.State))
				for messageIndex, envelope := range commit.Messages {
					message, events := projectionMessage(t, envelope)
					if !message.At.Equal(commit.At) {
						t.Fatalf("%s timestamp %s differs from source commit %s", commit.Name, message.At, commit.At)
					}
					originalEvents := slices.Clone(events)
					if compatibility && commit.Name == "generation two" {
						var event map[string]json.RawMessage
						if err := json.Unmarshal(events[0], &event); err != nil {
							t.Fatal(err)
						}
						var changes []map[string]json.RawMessage
						if err := json.Unmarshal(event["changes"], &changes); err != nil {
							t.Fatal(err)
						}
						changes = slices.DeleteFunc(changes, func(change map[string]json.RawMessage) bool { return string(change["field"]) == `"generation"` })
						event["changes"], _ = json.Marshal(changes)
						events[0], _ = json.Marshal(event)
						envelope = projectionEnvelope(t, envelope, message, events, fmt.Sprintf("%s-generation-%d", t.Name(), index))
					}
					if compatibility && commit.Name == "one transaction keeps only its committed phase and slot" {
						beforeRows := projectionHistory(t, rig.database, "LEGION")
						beforeCurrent := currentValues(t, rig.database, "LEGION")
						beforeCursor := cursorOf(t, rig.database, "LEGION")
						beforeReads, beforeHTTP := len(rig.logRecords(wholeReadLine)), daemon.served()
						first := message
						first.More, first.Seq = true, first.FirstSeq+1
						for duplicate := range 2 {
							part := projectionEnvelope(t, envelope, first, events[:2], fmt.Sprintf("%s-split-%d", t.Name(), duplicate))
							if err := rig.publishEnvelope(part); err != nil {
								t.Fatal(err)
							}
							rig.settled()
							rig.drained("LEGION")
						}
						if !reflect.DeepEqual(beforeRows, projectionHistory(t, rig.database, "LEGION")) || !reflect.DeepEqual(beforeCurrent, currentValues(t, rig.database, "LEGION")) ||
							!reflect.DeepEqual(beforeCursor, cursorOf(t, rig.database, "LEGION")) ||
							beforeReads != len(rig.logRecords(wholeReadLine)) || beforeHTTP != daemon.served() {
							t.Fatal("a nonfinal transaction part changed visible state, history, cursor or whole-read count")
						}
						var recorded int
						if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_reads
							where project = 'LEGION' and read_at = $1`, commit.At).Scan(&recorded); err != nil {
							t.Fatal(err)
						}
						if recorded != 0 {
							t.Fatalf("nonfinal parts recorded %d transaction reads, want none", recorded)
						}
						if held := heldPartCount(t, rig.database, "LEGION"); held != 1 {
							t.Fatalf("held %d split parts, want one despite fresh-identity replay", held)
						}
						message.FirstSeq += 2
						envelope = projectionEnvelope(t, envelope, message, events[2:], t.Name()+"-split-final")
					} else if compatibility && commit.Name == "claim idle" {
						message.FirstSeq = initialSeq + 1
						overlapped := append(slices.Clone(previous), events...)
						envelope = projectionEnvelope(t, envelope, message, overlapped, t.Name()+"-partial-overlap")
					}
					if err := rig.publishEnvelope(envelope); err != nil {
						t.Fatalf("%s message %d: %v", commit.Name, messageIndex, err)
					}
					rig.settled()
					rig.drained("LEGION")
					previous = append(previous, originalEvents...)
					if held := heldPartCount(t, rig.database, "LEGION"); held != 0 {
						t.Fatalf("%s left %d held parts after commit", commit.Name, held)
					}
					requireLastSeq(t, rig.database, "LEGION", message.Seq)
				}
				requireOneRead()
				var recorded int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_reads
					where project = 'LEGION' and kind = 'events' and read_at = $1`, commit.At).Scan(&recorded); err != nil {
					t.Fatal(err)
				}
				if recorded != 1 {
					t.Fatalf("%s recorded %d transaction reads, want one complete commit", commit.Name, recorded)
				}
				requireProjectionHistory(t, rig.database, fixture, index+1, compatibility)
				if position := cursorOf(t, rig.database, "LEGION"); position.readOwed {
					t.Fatalf("%s owes a whole-state read: %s", commit.Name, position)
				}
			}
			var final State
			if err := json.Unmarshal(fixture.Final, &final); err != nil {
				t.Fatal(err)
			}
			got := currentValues(t, rig.database, "LEGION")
			for _, observation := range final.Observations() {
				key := observation.IssueKey + "/" + observation.Field
				want := projectionJSON(t, observation.Value)
				value, present := got[key]
				if !present && want == "null" {
					continue
				}
				if !present || projectionJSON(t, []byte(value)) != want {
					t.Fatalf("final current %s = %s, want producer snapshot %s", key, value, want)
				}
				delete(got, key)
			}
			for key, value := range got {
				if projectionJSON(t, []byte(value)) != "null" {
					t.Fatalf("final state retains extra nonnull %s=%s", key, value)
				}
			}
			beforeHistory, beforeCurrent := projectionHistory(t, rig.database, "LEGION"), currentValues(t, rig.database, "LEGION")
			beforeCursor := cursorOf(t, rig.database, "LEGION")
			beforeReads, beforeHTTP := len(rig.logRecords(wholeReadLine)), daemon.served()
			stale := fixture.Commits[0].Messages[0]
			message, events := projectionMessage(t, stale)
			if !bytes.Contains(events[0], []byte(`"planning"`)) {
				t.Fatal("stale replay no longer conflicts with the producer's final phase")
			}
			stale = projectionEnvelope(t, stale, message, events, t.Name()+"-stale-fresh-identity")
			if err := rig.publishEnvelope(stale); err != nil {
				t.Fatal(err)
			}
			rig.settled()
			rig.drained("LEGION")
			if !reflect.DeepEqual(beforeHistory, projectionHistory(t, rig.database, "LEGION")) || !reflect.DeepEqual(beforeCurrent, currentValues(t, rig.database, "LEGION")) ||
				!reflect.DeepEqual(beforeCursor, cursorOf(t, rig.database, "LEGION")) ||
				beforeReads != len(rig.logRecords(wholeReadLine)) || beforeHTTP != daemon.served() {
				t.Fatal("fresh-identity stale replay changed state, history, cursor or whole-read count")
			}
			requireOneRead()
			t.Logf("%d producer commits preserve committed values and both source clocks; exactly one initial HTTP read", len(fixture.Commits))
		})
	}
}
