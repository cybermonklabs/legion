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

	"github.com/sjawhar/envoy/internal/fanout/fanouttest/batchjson"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestLongStop11FrontierSplicePreservesOtherBytes(t *testing.T) {
	for _, row := range []struct{ raw, want string }{
		{`{"ends_frontier_at":"t", "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`, `{ "future" : [ 1, {"ends_frontier_at":2} ],"seq":7}`},
		{`{"seq":7, "ends_frontier_at" : "t", "future" : {"x":true}}`, `{"seq":7,  "future" : {"x":true}}`},
		{`{"seq":7 , "ends_frontier_at":"t" }`, `{"seq":7  }`},
		{`{ "ends_frontier_at":"t" }`, `{  }`},
	} {
		got, err := batchjson.RemoveFrontier([]byte(row.raw))
		if err != nil || !bytes.Equal(got, []byte(row.want)) {
			t.Errorf("splice %s = %s, %v; want %s", row.raw, got, err, row.want)
		}
	}
	for _, raw := range []string{`{}`, `{"nested":{"ends_frontier_at":1}}`, `{"ends_frontier_at":1,"ends_frontier_at":2}`, `{"ends_frontier_at":`, `[]`} {
		if _, err := batchjson.RemoveFrontier([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestLongStop11RoomSplicePreservesConfigurationBytes(t *testing.T) {
	got, err := batchjson.ReplaceTopLevel([]byte(" {\n\"max_bytes\" : 42, \"future\" : [ 1, 2 ] } "), "max_bytes", []byte("105"))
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

func TestLongStop11ReplayAcrossRestoreRequiresExactAdmissionState(t *testing.T) {
	live := ls11ReplayManifestLiveBaseline(t, json.RawMessage(`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1,"deleted":[1,2],"num_deleted":2,"lost":{"msgs":[1,2],"bytes":9007199254740993,"future":{"label":"<loss> & retained","items":[true,null,3]}}}`))
	live.Config = []byte(`{"name":"KV_envoy_fanout","max_bytes":1024,"metadata":{"envoy_stream_id":"captured-stream","future":"retained"}}`)
	ls11ReplayCheckManifestBaseline(t, ls11ReplayManifest{Before: live, After: live}, live)
}

func TestLongStop11ReplayProvenanceSeparatesCaptureAndExecutable(t *testing.T) {
	for _, name := range []string{"exact", "matching vcs", "relabelled capture", "relabelled executable", "short source", "uppercase source", "missing build", "wrong vcs revision", "modified build", "missing executable", "invalid executable hash", "wrong version", "incomplete capture", "unresolved capture", "wrong snapshot", "missing server build"} {
		t.Run(name, func(t *testing.T) {
			manifest := ls11ReplayManifest{Version: 1, Source: ls11ResetCaptureSource, Resolved: true, SnapshotFile: "fanout.snapshot.json", ServerVersions: []string{"2.15.4", "2.15.4", "2.15.4"}, ServerCommits: []string{"pinned", "pinned", "pinned"}}
			report := ls11ReplayReport{ReplaySource: "f3c4b0de7ff1cdde1f62204398060883b87f7c97", ReplayBuild: "go test build information", ReplayExecutable: ls11ResetInputHash{Bytes: 3, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}}
			switch name {
			case "matching vcs":
				report.ReplayVCSRevision = report.ReplaySource
				report.ReplayVCSModified = "false"
			case "relabelled capture":
				manifest.Source = report.ReplaySource
			case "relabelled executable":
				report.ReplaySource = ls11ResetCaptureSource
			case "short source":
				report.ReplaySource = report.ReplaySource[:8]
			case "uppercase source":
				report.ReplaySource = strings.ToUpper(report.ReplaySource)
			case "missing build":
				report.ReplayBuild = ""
			case "wrong vcs revision":
				report.ReplayVCSRevision = ls11ResetCaptureSource
			case "modified build":
				report.ReplayVCSModified = "true"
			case "missing executable":
				report.ReplayExecutable = ls11ResetInputHash{}
			case "invalid executable hash":
				report.ReplayExecutable.SHA256 = strings.Repeat("z", 64)
			case "wrong version":
				manifest.Version = 2
			case "incomplete capture":
				manifest.Resolved = false
			case "unresolved capture":
				manifest.Unresolved = "historical failure"
			case "wrong snapshot":
				manifest.SnapshotFile = "another.snapshot.json"
			case "missing server build":
				manifest.ServerCommits = manifest.ServerCommits[:2]
			}
			if err := ls11ReplayValidateProvenance(manifest, report); (err == nil) != (name == "exact" || name == "matching vcs") {
				t.Fatalf("capture/executable provenance %s: %v", name, err)
			}
		})
	}
}

func TestLongStop11ReplayRetainsEveryActualReset(t *testing.T) {
	captured := ls11ReplayManifestLiveBaseline(t, json.RawMessage(`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"num_subjects":1}`))
	for _, name := range []string{"restored", "comparison failure", "read failure", "restore failure"} {
		t.Run(name, func(t *testing.T) {
			actual := captured
			actual.Created = actual.Created.Add(time.Hour)
			actual.Leader = "restored-server"
			var restoreErr, readErr error
			switch name {
			case "comparison failure":
				actual.Config = []byte(`{"name":"different-stream"}`)
			case "read failure":
				readErr = errors.New("partial inventory")
			case "restore failure":
				restoreErr = errors.New("restore interrupted")
			}
			trial := ls11ReplayTrial{}
			err := ls11ReplayCheckReset(&trial, captured, actual, restoreErr, readErr)
			if (err == nil) != (name == "restored") {
				t.Fatalf("reset disposition %s: %v", name, err)
			}
			raw, err := json.MarshalIndent(ls11ReplayReport{Version: 2, Trials: []ls11ReplayTrial{trial}}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			var report ls11ReplayReport
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Trials) != 1 {
				t.Fatalf("reset trial was discarded: %s", raw)
			}
			retained := report.Trials[0]
			if retained.Reset == nil || !reflect.DeepEqual(*retained.Reset, actual) || retained.ResetComplete != (readErr == nil) {
				t.Fatalf("actual restored baseline was discarded or changed: %+v", retained)
			}
			if (retained.RestoreError != "") != (restoreErr != nil) || (retained.ResetReadError != "") != (readErr != nil) {
				t.Fatalf("reset errors were discarded: %+v", retained)
			}
		})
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
	if !ls11ReplayAcrossRestore(decoded.Before, live) || !ls11ReplayAcrossRestore(decoded.After, live) {
		t.Fatal("exact captured baseline is not admission-equivalent across restore")
	}
	restored := live
	restored.Created = restored.Created.Add(time.Hour)
	restored.Leader = "restored-server"
	restored.At = restored.At.Add(time.Hour)
	restored.ServerTime = restored.ServerTime.Add(time.Hour)
	restored.RawInfo = []byte(`{"created":"restored","leader":"restored-server","ts":"new-observation"}`)
	if !ls11ReplayAcrossRestore(decoded.Before, restored) {
		t.Fatal("creation time and leader alone prevent cross-restore admission equivalence")
	}
	for _, name := range []string{"messages", "bytes", "first", "last", "first time", "last time", "deleted", "deleted shape", "num deleted", "num subjects", "lost messages", "lost bytes", "lost future", "created", "config", "config bytes", "config stream identity", "leader", "subjects", "stored subject", "stored sequence", "stored header", "stored data", "stored time"} {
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
		case "config bytes":
			changed.Config = append([]byte(" "), changed.Config...)
		case "config stream identity":
			changed.Config = []byte(`{"name":"KV_envoy_fanout","max_bytes":1024,"metadata":{"envoy_stream_id":"different-stream","future":"retained"}}`)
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
		if got, want := ls11ReplaySameBaseline(changed, live, false), name == "leader"; got != want {
			t.Errorf("same live stream with changed %s and an unpinned leader = %t; want %t", name, got, want)
		}
		if name == "created" && ls11ReplaySameStored(changed, live) {
			t.Error("room-only live guard accepted a changed creation time")
		}
		if got, want := ls11ReplayAcrossRestore(changed, restored), name == "created" || name == "leader"; got != want {
			t.Errorf("cross-restore admission equivalence with changed %s = %t; want %t", name, got, want)
		}
	}
}

func TestLongStop11CapturedRoomTrialsUseBothVariants(t *testing.T) {
	original := []batchEntry{{key: "checkpoint.0", value: []byte(`{"seq":7,"ends_frontier_at":"held"}`)}}
	alternate := []batchEntry{{key: "checkpoint.0", value: []byte(`{"seq":7}`)}}
	manifest := ls11ReplayManifest{Room: 99, Before: ls11ReplayBaseline{Config: []byte(`{"name":"KV_envoy_fanout","max_bytes":1024}`), State: ls11ReplayState{Bytes: 1000}}}
	full19 := ls11ReplayBoundary{Variant: "captured", RefusedRoom: 18, AdmittedRoom: 19, HasRefused: true, HasAdmitted: true}
	full37 := ls11ReplayBoundary{Variant: "captured", RefusedRoom: 36, AdmittedRoom: 37, HasRefused: true, HasAdmitted: true}
	free11 := ls11ReplayBoundary{Variant: "without-only-ends-frontier", RefusedRoom: 10, AdmittedRoom: 11, HasRefused: true, HasAdmitted: true}
	free29 := ls11ReplayBoundary{Variant: "without-only-ends-frontier", RefusedRoom: 28, AdmittedRoom: 29, HasRefused: true, HasAdmitted: true}
	for _, row := range []struct {
		name                       string
		fullAt, frontierFreeAt     int64
		failVariant, failPurpose   string
		failRoom                   int64
		failOutcome                string
		wantFull, wantFrontierFree string
		wantError                  string
		wantBoundaries             []ls11ReplayBoundary
	}{
		{name: "both-snapshot-admitted", fullAt: 19, frontierFreeAt: 11, wantFull: "admitted", wantFrontierFree: "admitted", wantBoundaries: []ls11ReplayBoundary{full19, free11}},
		{name: "full-snapshot-refused", fullAt: 37, frontierFreeAt: 11, wantFull: "maximum-bytes refusal", wantFrontierFree: "admitted", wantBoundaries: []ls11ReplayBoundary{full37, free11}},
		{name: "frontier-free-snapshot-refused", fullAt: 19, frontierFreeAt: 29, wantFull: "admitted", wantFrontierFree: "maximum-bytes refusal", wantBoundaries: []ls11ReplayBoundary{full19, free29}},
		{name: "both-snapshot-refused", fullAt: 37, frontierFreeAt: 29, wantFull: "maximum-bytes refusal", wantFrontierFree: "maximum-bytes refusal", wantBoundaries: []ls11ReplayBoundary{full37, free29}},
		{name: "full-snapshot-unresolved", fullAt: 19, frontierFreeAt: 11, failVariant: "captured", failPurpose: "captured-free-room", failRoom: 24, failOutcome: "unresolved", wantFull: "unresolved", wantFrontierFree: "admitted", wantError: "full candidate at captured free room 24 returned non-capacity outcome unresolved"},
		{name: "full-snapshot-wrong-revision", fullAt: 19, frontierFreeAt: 11, failVariant: "captured", failPurpose: "captured-free-room", failRoom: 24, failOutcome: "wrong revision", wantFull: "wrong revision", wantFrontierFree: "admitted", wantError: "full candidate at captured free room 24 returned non-capacity outcome wrong revision"},
		{name: "frontier-free-snapshot-unresolved", fullAt: 19, frontierFreeAt: 11, failVariant: "without-only-ends-frontier", failPurpose: "captured-free-room", failRoom: 24, failOutcome: "unresolved", wantFull: "admitted", wantFrontierFree: "unresolved", wantError: "frontier-free candidate at captured free room 24 returned non-capacity outcome unresolved"},
		{name: "frontier-free-snapshot-wrong-revision", fullAt: 19, frontierFreeAt: 11, failVariant: "without-only-ends-frontier", failPurpose: "captured-free-room", failRoom: 24, failOutcome: "wrong revision", wantFull: "admitted", wantFrontierFree: "wrong revision", wantError: "frontier-free candidate at captured free room 24 returned non-capacity outcome wrong revision"},
		{name: "zero-room-admitted", fullAt: 0, frontierFreeAt: 11, wantFull: "admitted", wantFrontierFree: "admitted", wantError: "zero room admitted the candidate; no maximum-bytes refusal boundary was observed", wantBoundaries: []ls11ReplayBoundary{{Variant: "captured", HasAdmitted: true}}},
		{name: "zero-room-wrong-revision", fullAt: 19, frontierFreeAt: 11, failVariant: "captured", failPurpose: "adjacent-boundary-search", failRoom: 0, failOutcome: "wrong revision", wantFull: "admitted", wantFrontierFree: "admitted", wantError: "zero-room trial is unresolved; see admission.json"},
		{name: "expanding-room-unresolved", fullAt: 19, frontierFreeAt: 11, failVariant: "captured", failPurpose: "adjacent-boundary-search", failRoom: 8, failOutcome: "unresolved", wantFull: "admitted", wantFrontierFree: "admitted", wantError: "expanding-room trial is unresolved; see admission.json"},
		{name: "bisection-wrong-revision", fullAt: 19, frontierFreeAt: 11, failVariant: "captured", failPurpose: "adjacent-boundary-search", failRoom: 20, failOutcome: "wrong revision", wantFull: "admitted", wantFrontierFree: "admitted", wantError: "boundary trial is unresolved; see admission.json"},
		{name: "frontier-free-bisection-unresolved", fullAt: 19, frontierFreeAt: 11, failVariant: "without-only-ends-frontier", failPurpose: "adjacent-boundary-search", failRoom: 12, failOutcome: "unresolved", wantFull: "admitted", wantFrontierFree: "admitted", wantError: "boundary trial is unresolved; see admission.json", wantBoundaries: []ls11ReplayBoundary{full19}},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := ls11ReplayReport{Acquisition: "pending"}
			err := ls11ReplayAdmissionBoundaries(manifest, &report, original, alternate, func(variant, purpose string, room int64, entries []batchEntry) string {
				threshold, wantValue := row.fullAt, `{"seq":7,"ends_frontier_at":"held"}`
				switch variant {
				case "captured":
				case "without-only-ends-frontier":
					threshold, wantValue = row.frontierFreeAt, `{"seq":7}`
				default:
					t.Fatalf("unknown variant %s", variant)
				}
				if !reflect.DeepEqual(entries, []batchEntry{{key: "checkpoint.0", value: []byte(wantValue)}}) {
					t.Fatalf("wrong candidate bytes for %s: %+v", variant, entries)
				}
				if purpose != "captured-free-room" && purpose != "adjacent-boundary-search" {
					t.Fatalf("unknown trial purpose %s", purpose)
				}
				outcome := "maximum-bytes refusal"
				if room >= threshold {
					outcome = "admitted"
				}
				if variant == row.failVariant && purpose == row.failPurpose && room == row.failRoom {
					outcome = row.failOutcome
				}
				report.Trials = append(report.Trials, ls11ReplayTrial{Variant: variant, Purpose: purpose, Room: room, MaxBytes: 1000 + room, Outcome: outcome})
				return outcome
			})
			if row.wantError == "" {
				if err != nil {
					t.Fatalf("admission boundary search: %v", err)
				}
			} else if err == nil || err.Error() != row.wantError {
				t.Fatalf("admission boundary error = %v; want %q", err, row.wantError)
			}
			if report.Resolved != (row.wantError == "") || !reflect.DeepEqual(report.Boundaries, row.wantBoundaries) {
				t.Fatalf("resolved=%t boundaries=%+v; want %+v, error=%q", report.Resolved, report.Boundaries, row.wantBoundaries, row.wantError)
			}
			if report.CapturedMaxBytes != 1024 || report.CapturedBytes != 1000 || report.CapturedFreeRoom != 24 || report.SetupRoom != 99 {
				t.Fatalf("captured baseline association = %+v", report)
			}
			if report.SnapshotFullOutcome != row.wantFull || report.SnapshotFrontierFreeOutcome != row.wantFrontierFree || report.OriginalRefusalReproduction != "unestablished" || report.CaptureManifest != "capture.json" || report.Acquisition != "pending" {
				t.Fatalf("snapshot outcome or original-refusal provenance differs: %+v", report)
			}
			if len(report.Trials) < 2 {
				t.Fatalf("missing independently observed snapshot trials: %+v", report.Trials)
			}
			for i, variant := range []string{"captured", "without-only-ends-frontier"} {
				trial := report.Trials[i]
				if trial.Variant != variant || trial.Purpose != "captured-free-room" || trial.Room != 24 || trial.MaxBytes != 1024 {
					t.Fatalf("snapshot trial %d = %+v", i, trial)
				}
			}
			if row.failPurpose == "captured-free-room" && len(report.Trials) != 2 {
				t.Fatalf("snapshot non-capacity outcome reached searches: %+v", report.Trials)
			}
			if row.failPurpose == "adjacent-boundary-search" {
				last := report.Trials[len(report.Trials)-1]
				if last.Variant != row.failVariant || last.Purpose != row.failPurpose || last.Room != row.failRoom || last.Outcome != row.failOutcome {
					t.Fatalf("search continued after non-capacity outcome: %+v", report.Trials)
				}
			}
			if row.name == "zero-room-admitted" && (len(report.Trials) != 3 || report.Trials[2].Room != 0 || report.Trials[2].Outcome != "admitted") {
				t.Fatalf("zero-room admission continued searching: %+v", report.Trials)
			}
			for _, boundary := range report.Boundaries {
				if !boundary.HasRefused || !boundary.HasAdmitted {
					continue
				}
				for _, sample := range []struct {
					room    int64
					outcome string
				}{{0, "maximum-bytes refusal"}, {boundary.RefusedRoom, "maximum-bytes refusal"}, {boundary.AdmittedRoom, "admitted"}} {
					observed := false
					for _, trial := range report.Trials[2:] {
						if trial.Variant == boundary.Variant && trial.Purpose == "adjacent-boundary-search" && trial.Room == sample.room && trial.Outcome == sample.outcome {
							observed = true
							break
						}
					}
					if !observed {
						t.Fatalf("boundary %+v has no observed room=%d outcome=%s: %+v", boundary, sample.room, sample.outcome, report.Trials)
					}
				}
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
		report := ls11ReplayReport{}
		err := ls11ReplayAdmissionBoundaries(manifest, &report, nil, nil, func(string, string, int64, []batchEntry) string {
			t.Fatal("invalid captured limit reached a trial")
			return "unresolved"
		})
		if err == nil {
			t.Errorf("accepted max_bytes configuration %s with stored bytes %d", row.config, row.bytes)
		}
		if report.Resolved || len(report.Trials) != 0 || len(report.Boundaries) != 0 || report.SnapshotFullOutcome != "unresolved" || report.SnapshotFrontierFreeOutcome != "unresolved" || report.OriginalRefusalReproduction != "unestablished" || report.CaptureManifest != "capture.json" {
			t.Errorf("invalid-limit provenance = %+v", report)
		}
	}
}
