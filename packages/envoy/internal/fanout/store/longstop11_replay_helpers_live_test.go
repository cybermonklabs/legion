//go:build natslive

package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestLongStop11FrontierSplicePreservesOtherBytes(t *testing.T) {
	for _, row := range []struct{ raw, want string }{
		{`{"ends_frontier_at":"t", "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`, `{ "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`},
		{`{"seq":7, "ends_frontier_at" : "t", "future" : {"x":true}}`, `{"seq":7,  "future" : {"x":true}}`},
		{`{"seq":7 , "ends_frontier_at":"t" }`, `{"seq":7  }`},
		{`{ "ends_frontier_at":"t" }`, `{  }`},
	} {
		got, err := ls11ReplayRemoveFrontier([]byte(row.raw))
		if err != nil || !bytes.Equal(got, []byte(row.want)) {
			t.Errorf("splice %s = %s, %v; want %s", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{`{}`, `{"nested":{"ends_frontier_at":1}}`, `{"ends_frontier_at":1,"ends_frontier_at":2}`, `{"ends_frontier_at":`, `[]`} {
		if _, err := ls11ReplayRemoveFrontier([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestLongStop11RoomSplicePreservesConfigurationBytes(t *testing.T) {
	got, err := ls11ReplayReplaceTopLevel([]byte(" {\n\"max_bytes\" : 42, \"future\" : [ 1, 2 ] } "), "max_bytes", []byte("105"))
	want := " {\n\"max_bytes\" : 105, \"future\" : [ 1, 2 ] } "
	if err != nil || string(got) != want {
		t.Fatalf("room splice = %q, %v; want %q", got, err, want)
	}
}

func TestLongStop11AdmissionClassificationRequiresActualCapacityRefusal(t *testing.T) {
	old := "01234567890123456789012345678901"
	fresh := "11234567890123456789012345678901"
	raw := []testnats.Publish{{Header: []byte("NATS/1.0\r\nNats-Batch-Id: " + fresh + "\r\n\r\n")}}
	for _, row := range []struct {
		code              int
		description, want string
	}{
		{10077, "maximum bytes exceeded", "maximum-bytes refusal"},
		{10077, "storage unavailable", "other storage refusal"},
		{10071, "wrong last sequence", "wrong revision"},
		{10164, "wrong last sequence", "wrong revision"},
		{10176, "incomplete batch", "incomplete batch"},
		{10008, "unavailable", "other server refusal"},
	} {
		api := &jetstream.APIError{Code: 400, ErrorCode: jetstream.ErrorCode(row.code), Description: row.description}
		body := []byte(`{"error":{"code":400,"err_code":` + strconv.Itoa(row.code) + `,"description":"` + row.description + `"}}`)
		got := ls11ReplayOutcome(api, 0, []testnats.Answer{{Data: body}}, old, 1, raw)
		if got != row.want {
			t.Errorf("code %d %q = %s; want %s", row.code, row.description, got, row.want)
		}
	}
	if got := ls11ReplayOutcome(errors.New("no response"), 0, nil, old, 1, raw); got != "unanswered or ambiguous terminal response" {
		t.Fatalf("unanswered outcome = %s", got)
	}
}

func TestLongStop11ReplayRequiresExactCapturedExchanges(t *testing.T) {
	for _, name := range []string{"exact", "missing request", "duplicate reply", "header mismatch", "body mismatch", "reply summary mismatch", "replyless request", "commit before opening reply", "transport status", "nonempty opening"} {
		t.Run(name, func(t *testing.T) {
			terminal := testnats.Answer{Data: []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)}
			entries := []ls11ReplayEntry{
				{Subject: stateSubject("context.0.a"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 1\r\n\r\n"), Data: []byte("context")},
				{Subject: stateSubject("authority.0.a"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 2\r\n\r\n"), Data: []byte("authority")},
				{Subject: stateSubject("checkpoint.0"), Header: []byte("NATS/1.0\r\nNats-Batch-Sequence: 3\r\nNats-Batch-Commit: 1\r\n\r\n"), Data: []byte("checkpoint")},
			}
			entries[0].Exchange = &ls11ReplayExchange{Subject: entries[0].Subject, Header: entries[0].Header, Data: entries[0].Data, Wrote: 0, Replies: []ls11ReplayReply{{Read: 1}}}
			entries[2].Exchange = &ls11ReplayExchange{Subject: entries[2].Subject, Header: entries[2].Header, Data: entries[2].Data, Wrote: 2, Replies: []ls11ReplayReply{{Data: terminal.Data, Read: 3}}}
			opening, commits := []testnats.Answer{{}}, []testnats.Answer{terminal}
			switch name {
			case "missing request":
				entries[2].Exchange = nil
			case "duplicate reply":
				entries[2].Exchange.Replies = append(entries[2].Exchange.Replies, entries[2].Exchange.Replies[0])
			case "header mismatch":
				entries[2].Exchange.Header = []byte("another raw header")
			case "body mismatch":
				entries[2].Exchange.Data = []byte("another checkpoint")
			case "reply summary mismatch":
				commits[0].Data = []byte("another response")
			case "replyless request":
				entries[1].Exchange = entries[0].Exchange
			case "commit before opening reply":
				entries[2].Exchange.Wrote = 1
			case "transport status":
				entries[2].Exchange.Replies[0].Status = "NATS/1.0 503"
			case "nonempty opening":
				entries[0].Exchange.Replies[0].Data = []byte("not an empty acknowledgement")
				opening[0].Data = entries[0].Exchange.Replies[0].Data
			}
			err := ls11ReplayCapturedExchanges(ls11ReplayBatch{Entries: entries, FirstAnswers: opening, CommitAnswers: commits})
			if (err == nil) != (name == "exact") {
				t.Fatalf("captured exchange validation = %v", err)
			}
		})
	}
}

func TestLongStop11ReplayBaselineRoundTripsManifestJSON(t *testing.T) {
	for _, rawState := range []string{
		`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1}`,
		`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1,"deleted":null,"lost":null}`,
		`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1,"deleted":[],"lost":{}}`,
		`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1,"deleted":[1,2],"num_deleted":2,"lost":{ "msgs":[1,2], "bytes":9007199254740993, "future":{"label":"<loss> & retained","items":[true,null,3]} }}`,
	} {
		live := ls11ReplayManifestLiveBaseline(t, json.RawMessage(rawState))
		raw, err := json.MarshalIndent(ls11ReplayManifest{Version: 1, Before: live, After: live}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		var decoded ls11ReplayManifest
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		ls11ReplayCheckManifestBaseline(t, decoded, live)
	}
}

func TestLongStop11ReplayImportsCaptureManifestFixtures(t *testing.T) {
	dir, explicit := os.LookupEnv("LONGSTOP11_MANIFEST_FIXTURE_DIR")
	if !explicit {
		t.Skip("requires capture fixture export through LONGSTOP11_MANIFEST_FIXTURE_DIR")
	}
	if dir == "" || !filepath.IsAbs(dir) {
		t.Fatal("LONGSTOP11_MANIFEST_FIXTURE_DIR must name an absolute directory")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "capture-manifests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name      string
		Manifest  json.RawMessage
		LiveState json.RawMessage
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != 16 {
		t.Fatalf("capture fixture import has %d cases, want all 16 deleted/lost cases", len(fixtures))
	}
	want := map[string]bool{}
	for _, deleted := range []string{"absent", "null", "empty", "populated"} {
		for _, lost := range []string{"absent", "null", "empty", "populated"} {
			want[deleted+"-"+lost] = true
		}
	}
	imported := 0
	for _, fixture := range fixtures {
		if !want[fixture.Name] {
			t.Fatalf("duplicate or unknown capture fixture %q", fixture.Name)
		}
		delete(want, fixture.Name)
		t.Run(fixture.Name, func(t *testing.T) {
			imported++
			var decoded ls11ReplayManifest
			if err := json.Unmarshal(fixture.Manifest, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Version != 1 || decoded.Source != "deterministic-manifest-fixture" || !decoded.Resolved || decoded.Room != 99 || decoded.SnapshotFile != "fanout.snapshot.json" {
				t.Fatal("capture fixture manifest is incomplete")
			}
			live := ls11ReplayManifestLiveBaseline(t, fixture.LiveState)
			deleted, lost, _ := strings.Cut(fixture.Name, "-")
			var wantDeleted []uint64
			switch deleted {
			case "empty":
				wantDeleted = []uint64{}
			case "populated":
				wantDeleted = []uint64{1, 2}
			}
			var wantLost json.RawMessage
			switch lost {
			case "empty":
				wantLost = json.RawMessage(`{}`)
			case "populated":
				wantLost = json.RawMessage(`{"msgs":[1,2],"bytes":9007199254740993,"future":{"label":"\u003closs\u003e \u0026 retained","items":[true,null,3]}}`)
			}
			at := time.Date(2026, 12, 26, 7, 0, 0, 123456789, time.UTC)
			wantState := ls11ReplayState{Messages: 1, Bytes: 40, First: 3, Last: 3, FirstTime: at, LastTime: at, Deleted: wantDeleted, NumDeleted: 2, NumSubjects: 1, Lost: wantLost}
			if !reflect.DeepEqual(live.State, wantState) || !reflect.DeepEqual(decoded.Before.State, wantState) || !reflect.DeepEqual(decoded.After.State, wantState) {
				t.Fatalf("capture/replay state differs from fixture values: before=%+v after=%+v live=%+v want=%+v", decoded.Before.State, decoded.After.State, live.State, wantState)
			}
			ls11ReplayCheckManifestBaseline(t, decoded, live)
		})
	}
	if imported != 16 {
		t.Fatal("fixture import requires all 16 cases; run the complete TestLongStop11ReplayImportsCaptureManifestFixtures selector")
	}
}

func ls11ReplayManifestLiveBaseline(t *testing.T, rawState json.RawMessage) ls11ReplayBaseline {
	t.Helper()
	at := time.Date(2026, 12, 26, 7, 0, 0, 123456789, time.UTC)
	live := ls11ReplayBaseline{
		At: at, ServerTime: at, Leader: "server-0", Created: at,
		Config:   []byte(`{"name":"KV_envoy_fanout","max_bytes":1024}`),
		RawInfo:  []byte(`{"state":` + string(rawState) + `}`),
		Subjects: map[string]uint64{"$KV.envoy_fanout.owner.0": 1},
		Messages: []ls11ReplayStored{{Subject: "$KV.envoy_fanout.owner.0", Sequence: 3, Header: []byte("NATS/1.0\r\nFuture: retained\r\n\r\n"), Data: []byte{0, 1, 255}, Time: at}},
	}
	if len(rawState) == 0 {
		t.Fatal("capture fixture has no live state")
	}
	if err := json.Unmarshal(rawState, &live.State); err != nil {
		t.Fatal(err)
	}
	return live
}

func ls11ReplayCheckManifestBaseline(t *testing.T, decoded ls11ReplayManifest, live ls11ReplayBaseline) {
	t.Helper()
	if !ls11ReplaySameBaseline(decoded.Before, live, true) || !ls11ReplaySameBaseline(decoded.After, live, true) {
		t.Fatalf("indented manifest differs from live baseline: decoded=%+v live=%+v", decoded.Before.State, live.State)
	}
	for _, name := range []string{"messages", "bytes", "first", "last", "first time", "last time", "deleted", "deleted shape", "num deleted", "num subjects", "lost messages", "lost bytes", "lost future", "created", "config", "leader", "subjects", "stored subject", "stored sequence", "stored header", "stored data", "stored time"} {
		changed := decoded.Before
		switch name {
		case "messages":
			changed.State.Messages++
		case "bytes":
			changed.State.Bytes++
		case "first":
			changed.State.First++
		case "last":
			changed.State.Last++
		case "first time":
			changed.State.FirstTime = changed.State.FirstTime.Add(time.Nanosecond)
		case "last time":
			changed.State.LastTime = changed.State.LastTime.Add(time.Nanosecond)
		case "deleted":
			changed.State.Deleted = []uint64{99}
		case "deleted shape":
			if changed.State.Deleted == nil {
				changed.State.Deleted = []uint64{}
			} else {
				changed.State.Deleted = nil
			}
		case "num deleted":
			changed.State.NumDeleted++
		case "num subjects":
			changed.State.NumSubjects++
		case "lost messages", "lost bytes", "lost future":
			changed.State.Lost = json.RawMessage(`{"msgs":[1,2],"bytes":9007199254740993,"future":{"label":"\u003closs\u003e \u0026 retained","items":[true,null,3]}}`)
			switch name {
			case "lost messages":
				changed.State.Lost = bytes.Replace(changed.State.Lost, []byte(`"msgs":[1,2]`), []byte(`"msgs":[1,3]`), 1)
			case "lost bytes":
				changed.State.Lost = bytes.Replace(changed.State.Lost, []byte("9007199254740993"), []byte("9007199254740994"), 1)
			case "lost future":
				changed.State.Lost = bytes.Replace(changed.State.Lost, []byte("retained"), []byte("changed"), 1)
			}
		case "created":
			changed.Created = changed.Created.Add(time.Nanosecond)
		case "config":
			changed.Config = []byte(`{"name":"KV_envoy_fanout","max_bytes":1025}`)
		case "leader":
			changed.Leader = "another-server"
		case "subjects":
			changed.Subjects = map[string]uint64{"$KV.envoy_fanout.owner.0": 2}
		default:
			changed.Messages = append([]ls11ReplayStored(nil), changed.Messages...)
			switch name {
			case "stored subject":
				changed.Messages[0].Subject += ".changed"
			case "stored sequence":
				changed.Messages[0].Sequence++
			case "stored header":
				changed.Messages[0].Header = []byte("NATS/1.0\r\nFuture: changed\r\n\r\n")
			case "stored data":
				changed.Messages[0].Data = []byte{0, 1, 254}
			case "stored time":
				changed.Messages[0].Time = changed.Messages[0].Time.Add(time.Nanosecond)
			}
		}
		if ls11ReplaySameBaseline(changed, live, true) {
			t.Errorf("accepted changed %s as an identical baseline", name)
		}
	}
}

func TestLongStop11CapturedRoomTrialsUseBothVariants(t *testing.T) {
	original := []batchEntry{{key: "checkpoint.0", value: []byte(`{"seq":7,"ends_frontier_at":"held"}`)}}
	alternate := []batchEntry{{key: "checkpoint.0", value: []byte(`{"seq":7}`)}}
	manifest := ls11ReplayManifest{Room: 99, Before: ls11ReplayBaseline{Config: []byte(`{"name":"KV_envoy_fanout","max_bytes":1024}`), State: ls11ReplayState{Bytes: 1000}}}
	for _, outcomes := range []struct{ full, alternate string }{
		{"maximum-bytes refusal", "admitted"},
		{"maximum-bytes refusal", "maximum-bytes refusal"},
		{"maximum-bytes refusal", "wrong revision"},
		{"admitted", "admitted"},
		{"admitted", "maximum-bytes refusal"},
		{"admitted", "wrong revision"},
		{"unresolved", "maximum-bytes refusal"},
	} {
		t.Run(outcomes.full+"/"+outcomes.alternate, func(t *testing.T) {
			report := ls11ReplayReport{}
			var calls []string
			err := ls11ReplayAtCapturedRoom(manifest, &report, original, alternate, func(variant, purpose string, room int64, entries []batchEntry) string {
				calls = append(calls, variant)
				if purpose != "captured-free-room" || room != 24 {
					t.Fatalf("captured trial purpose=%s room=%d; want captured-free-room at 24", purpose, room)
				}
				if variant == "captured" && reflect.DeepEqual(entries, original) {
					return outcomes.full
				}
				if variant == "without-only-ends-frontier" && reflect.DeepEqual(entries, alternate) {
					return outcomes.alternate
				}
				t.Fatalf("wrong variant or candidate bytes: %s %+v", variant, entries)
				return "unresolved"
			})
			if !reflect.DeepEqual(calls, []string{"captured", "without-only-ends-frontier"}) {
				t.Fatalf("captured-room variants = %v", calls)
			}
			if report.CapturedMaxBytes != 1024 || report.CapturedBytes != 1000 || report.CapturedFreeRoom != 24 || report.SetupRoom != 99 {
				t.Fatalf("captured baseline association = %+v", report)
			}
			if report.CapturedRefusalReproduced != (outcomes.full == "maximum-bytes refusal") {
				t.Fatalf("captured refusal reproduction=%t for observed full candidate outcome %s", report.CapturedRefusalReproduced, outcomes.full)
			}
			wantOK := (outcomes.full == "admitted" || outcomes.full == "maximum-bytes refusal") && (outcomes.alternate == "admitted" || outcomes.alternate == "maximum-bytes refusal")
			if (err == nil) != wantOK {
				t.Fatalf("captured-room result = %v", err)
			}
		})
	}
}

func TestLongStop11CapturedRoomRejectsInvalidLimits(t *testing.T) {
	for _, row := range []struct {
		config string
		bytes  uint64
	}{
		{`{`, 0},
		{`{}`, 0},
		{`{"max_bytes":0}`, 0},
		{`{"max_bytes":-1}`, 0},
		{`{"max_bytes":10}`, 11},
		{`{"max_bytes":9223372036854775808}`, 0},
		{`{"max_bytes":9223372036854775807}`, ^uint64(0)},
	} {
		manifest := ls11ReplayManifest{Before: ls11ReplayBaseline{Config: []byte(row.config), State: ls11ReplayState{Bytes: row.bytes}}}
		err := ls11ReplayAtCapturedRoom(manifest, &ls11ReplayReport{}, nil, nil, func(string, string, int64, []batchEntry) string {
			t.Fatal("invalid captured limit reached a trial")
			return "unresolved"
		})
		if err == nil {
			t.Errorf("accepted max_bytes configuration %s with stored bytes %d", row.config, row.bytes)
		}
	}
}
