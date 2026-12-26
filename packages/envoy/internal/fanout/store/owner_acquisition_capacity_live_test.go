//go:build natslive

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type acq129Report struct {
	Version                  int
	Source                   string
	Candidate                string
	ScanSelectionVerified    bool `json:"scan_selection_verified"`
	Barrier                  string
	Unmeasured               []string
	Limitations              []string
	Started                  time.Time
	Ended                    time.Time
	Fixture                  acq129Fixture
	Baseline                 acq129Baseline
	SnapshotReadback         acq129Baseline
	RestoredBaseline         acq129Reset
	SnapshotResetDifferences map[string][2]time.Time
	ServerVersions           []string
	ServerCommits            []string
	UpperBracket             int64
	UpperBracketMethod       string
	Trials                   []*acq129Trial
	CommonCapacity           *int64
	AdjacentNoCommon         *[2]int64
	CapacityStatus           string
	Negative                 *acq129Trial
	Resolved                 bool
	Error                    string
}

func TestFreshStoreOwnerAcquisitionCapacityMeasurement(t *testing.T) {
	output := os.Getenv("OWNER_ACQUISITION129_OUTPUT_DIR")
	if output == "" {
		t.Skip("requires a new OWNER_ACQUISITION129_OUTPUT_DIR for the source-only-authorized measurement")
	}
	if !filepath.IsAbs(output) {
		t.Fatal("OWNER_ACQUISITION129_OUTPUT_DIR must be absolute")
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		t.Fatal(err)
	}
	report := acq129Report{
		Version: 2, Source: os.Getenv("OWNER_ACQUISITION129_SOURCE_COMMIT"), Candidate: "declared-store-candidate",
		Barrier:     "production store Activate; all three fence readbacks; witnessed recovered checkpoint/state; real new-owner liveness; target commit and source acknowledgement disposition",
		Unmeasured:  []string{"scan activation", "Partition.Start", "scan changed-key selection", "full eleventh fixture", "historical refusal reproduction"},
		Limitations: []string{"fresh declared protocol state, not the captured candidate", "context head revisions and state transitions are declared, not sourced heads", "frontier is the real seed source stored time retained as declared checkpoint data, not a measured marks hold", "capacity interval applies only to this complete fixture and store barrier", "all trial resets preserve fresh stream identities; actual stream and durable creation changes are retained"},
		Started:     time.Now(),
	}
	defer func() {
		report.Ended = time.Now()
		if t.Failed() {
			report.Resolved = false
			if report.Error == "" {
				report.Error = "assertion failed; see native log and partial receipts"
			}
		}
		if err := acq129WriteJSON(filepath.Join(output, "acquisition.json"), report); err != nil {
			t.Errorf("write acquisition artifact: %v", err)
		}
	}()
	fail := func(err error) {
		report.Error = err.Error()
		t.Fatalf("unresolved store acquisition measurement: %v", err)
	}
	if report.Source == "" {
		fail(errors.New("OWNER_ACQUISITION129_SOURCE_COMMIT must name the published source pin"))
	}
	t.Run("unchanged-witness-boundary", func(t *testing.T) {
		w := startWorld(t)
		a, _, _ := w.acquire(t, 0, config(0, holderA))
		seq := w.source(t, 0)
		message := w.messageAt(t, bus.Stream, seq)
		if message == nil {
			t.Fatal("seed source missing")
		}
		checkpoint := w.checkpointAt(t, seq)
		checkpoint.EndsFrontierAt = message.Time
		witnessBoundaryRecoveredCheckpoint(t, w, a, checkpoint)
	})
	if t.Failed() {
		fail(errors.New("unchanged witness proof failed"))
	}
	w := startWorld(t, durable(0))
	ctx := context.WithValue(testnats.Context(t), acq129TestKey{}, t)
	var ingress []*testnats.ClientIngress
	for _, server := range w.rig.Servers {
		version, commit := testnats.ReadServerInfo(t, server.URL())
		report.ServerVersions = append(report.ServerVersions, version)
		report.ServerCommits = append(report.ServerCommits, commit)
		ingress = append(ingress, server.RecordClientPublishes(t, stateSubject("")))
	}
	a, _, _ := w.acquire(t, 0, config(0, holderA))
	seedSeq, targetSeq := w.source(t, 0), w.source(t, 0)
	seed, target := w.rawRecord(t, "source", "seed", bus.Stream, map[string]any{"seq": seedSeq}), w.rawRecord(t, "source", "target", bus.Stream, map[string]any{"seq": targetSeq})
	seedAt, targetAt := w.messageAt(t, bus.Stream, seedSeq), w.messageAt(t, bus.Stream, targetSeq)
	if seedAt == nil || targetAt == nil {
		fail(errors.New("fresh source missing"))
	}
	fixture, err := acq129Declare(t, w, acq129Message{Subject: seed.subject, Sequence: seed.seq, Header: seed.header, Data: seed.data, Time: seedAt.Time}, acq129Message{Subject: target.subject, Sequence: target.seq, Header: target.header, Data: target.data, Time: targetAt.Time})
	if err != nil {
		fail(err)
	}
	report.Fixture = fixture
	if err := a.Advance(ctx, fixture.SeedCheckpoint, fixture.BeforeEntries); err != nil {
		fail(err)
	}
	if err := a.Checkpoint(ctx); err != nil {
		fail(err)
	}
	original := w.rawRecord(t, "checkpoint", "original declared progress", stateStream, map[string]any{"last_by_subj": stateSubject(listenerwire.CheckpointKey(0))})
	originalAt := w.messageAt(t, stateStream, original.seq)
	if originalAt == nil {
		fail(errors.New("original committed checkpoint missing"))
	}
	fixture.OriginalCheckpoint = acq129Message{Subject: original.subject, Sequence: original.seq, Header: original.header, Data: original.data, Time: originalAt.Time}
	if _, _, err := a.WitnessCheckpoint(ctx); err != nil {
		fail(err)
	}
	w.createDurable(t, 0)
	report.Baseline, err = acq129Capture(ctx, w)
	if err != nil {
		fail(err)
	}
	fixture.WitnessedCheckpoint, err = acq129Last(report.Baseline, stateStream, stateSubject(listenerwire.CheckpointKey(0)))
	if err != nil {
		fail(err)
	}
	report.Fixture = fixture
	if err := acq129WriteJSON(filepath.Join(output, "fixture.json"), fixture); err != nil {
		fail(err)
	}
	if err := acq129WriteJSON(filepath.Join(output, "baseline.json"), report.Baseline); err != nil {
		fail(err)
	}
	snapshots, err := acq129Snapshots(ctx, w, report.Baseline, output)
	if err != nil {
		fail(err)
	}
	report.SnapshotReadback, err = acq129Capture(ctx, w)
	if err != nil {
		fail(err)
	}
	report.SnapshotResetDifferences = map[string][2]time.Time{}
	if err := acq129SameBaseline(report.Baseline, report.SnapshotReadback, report.SnapshotResetDifferences); err != nil {
		fail(fmt.Errorf("snapshot bracket changed: %w", err))
	}
	report.RestoredBaseline, err = acq129InitialRestore(ctx, w, report.Baseline, snapshots)
	if writeErr := acq129WriteJSON(filepath.Join(output, "restored-baseline.json"), report.RestoredBaseline); writeErr != nil {
		fail(errors.Join(err, writeErr))
	}
	if err != nil {
		fail(err)
	}
	run := func(purpose string, capacity int64) *acq129Trial {
		trial := &acq129Trial{Purpose: purpose, AbsoluteMaxBytes: capacity, Started: time.Now(), Disposition: "unresolved"}
		report.Trials = append(report.Trials, trial)
		acq129RunTrial(t, ctx, w, fixture, report.Baseline, report.RestoredBaseline.Actual, snapshots, ingress, trial)
		if err := acq129WriteJSON(filepath.Join(output, fmt.Sprintf("trial-%02d.json", len(report.Trials))), trial); err != nil {
			fail(err)
		}
		if trial.Disposition == "unresolved" {
			fail(errors.New(trial.Error))
		}
		return trial
	}
	calibration := run("uncapped actual-write accounting", 0)
	if calibration.Disposition != "admitted" {
		fail(errors.New("uncapped fixture did not complete"))
	}
	stateBaseline, err := acq129StreamOf(report.RestoredBaseline.Actual, stateStream)
	if err != nil {
		fail(err)
	}
	upper := int64(stateBaseline.State.Bytes)
	for _, publish := range calibration.Publishes {
		upper += int64(topology.StoredRecordBytes(len(publish.Subject), acq129HeaderBytes(publish.Header), len(publish.Data)))
	}
	report.UpperBracket, report.UpperBracketMethod = upper, "baseline actual bytes plus every observed uncapped acquisition and complete-target state write at its actual subject/body/header size; no overwritten-message credit, no padding, one fixed upper probe never increased"
	low := int64(stateBaseline.State.Bytes)
	lower := run("lowest legal absolute capacity", low)
	if lower.Disposition == "target maximum-bytes refusal" {
		report.CommonCapacity = &low
		report.CapacityStatus = "common capacity observed"
	} else if lower.Disposition == "admitted" {
		report.CapacityStatus = "target admitted at lowest legal capacity; no lower baseline-preserving capacity is testable"
	} else {
		higher := run("observed-write upper bracket", upper)
		if higher.Disposition != "admitted" {
			fail(errors.New("fixed observed-write upper bracket did not admit; no slack increase is permitted"))
		}
		for probes := 0; upper-low > 1 && report.CommonCapacity == nil; probes++ {
			if probes >= 20 {
				fail(errors.New("capacity discrimination exceeded 20 bisection probes"))
			}
			middle := low + (upper-low)/2
			trial := run("independent capacity discrimination", middle)
			switch trial.Disposition {
			case "target maximum-bytes refusal":
				value := middle
				report.CommonCapacity = &value
				report.CapacityStatus = "common capacity observed"
			case "acquisition maximum-bytes refusal":
				low = middle
			case "admitted":
				upper = middle
			default:
				fail(errors.New("unexpected trial disposition"))
			}
		}
		if report.CommonCapacity == nil {
			pair := [2]int64{low, upper}
			report.AdjacentNoCommon = &pair
			report.CapacityStatus = "adjacent acquisition-refusal and target-admission capacities; no common integer capacity for this fixture under the observed monotone admission boundary"
		}
	}
	report.Negative = &acq129Trial{Purpose: "actually full destination fence", Started: time.Now(), Disposition: "unresolved"}
	acq129FullFence(t, ctx, w, report.Baseline, report.RestoredBaseline.Actual, snapshots, ingress, report.Negative)
	if err := acq129WriteJSON(filepath.Join(output, "full-fence-negative.json"), report.Negative); err != nil {
		fail(err)
	}
	if report.Negative.Disposition != "full-fence refusal, still acquiring" {
		fail(errors.New(report.Negative.Error))
	}
	report.Resolved = true
	t.Logf("declared-store-candidate: scan_selection_verified=false common_capacity=%v adjacent_no_common=%v; store owner only; artifacts=%s", report.CommonCapacity, report.AdjacentNoCommon, output)
}

func TestFreshStoreOwnerAcquisitionFirstRestoredBaseline(t *testing.T) {
	frozenAt := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	restoredAt := time.Date(2026, 12, 26, 12, 0, 1, 0, time.UTC)
	baselines := func() (acq129Baseline, acq129Baseline) {
		frozen := acq129Baseline{Complete: true, Streams: []acq129Stream{
			{Name: "virgin", Account: "STORE", Created: frozenAt, Config: []byte(`{"name":"virgin","max_bytes":-1}`), State: jetstream.StreamState{FirstSeq: 0}},
			{
				Name:      "source",
				Account:   "STORE",
				Created:   frozenAt,
				Config:    []byte(`{"name":"source","max_bytes":-1}`),
				State:     jetstream.StreamState{Msgs: 1, Bytes: 20, FirstSeq: 7, FirstTime: frozenAt, LastSeq: 7, LastTime: frozenAt, Consumers: 1, NumSubjects: 1},
				Subjects:  map[string]uint64{"source": 1},
				Messages:  []acq129Message{{Subject: "source", Sequence: 7, Header: []byte("NATS/1.0\r\n\r\n"), Data: []byte{1}, Time: frozenAt}},
				Consumers: []acq129Consumer{{Info: jetstream.ConsumerInfo{Stream: "source", Name: "reader", Created: frozenAt, Config: jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy}, NumPending: 1}}},
			},
		}}
		restored := acq129Baseline{Complete: true, Streams: []acq129Stream{
			{Name: "virgin", Account: "STORE", Created: restoredAt, Config: []byte(`{"name":"virgin","max_bytes":-1}`), State: jetstream.StreamState{FirstSeq: 1}},
			{
				Name:      "source",
				Account:   "STORE",
				Created:   restoredAt,
				Config:    []byte(`{"name":"source","max_bytes":-1}`),
				State:     jetstream.StreamState{Msgs: 1, Bytes: 20, FirstSeq: 7, FirstTime: frozenAt, LastSeq: 7, LastTime: frozenAt, Consumers: 1, NumSubjects: 1},
				Subjects:  map[string]uint64{"source": 1},
				Messages:  []acq129Message{{Subject: "source", Sequence: 7, Header: []byte("NATS/1.0\r\n\r\n"), Data: []byte{1}, Time: frozenAt}},
				Consumers: []acq129Consumer{{Info: jetstream.ConsumerInfo{Stream: "source", Name: "reader", Created: restoredAt, Config: jetstream.ConsumerConfig{Durable: "reader", AckPolicy: jetstream.AckExplicitPolicy}, NumPending: 1}}},
			},
		}}
		return frozen, restored
	}
	wantCreation := map[string][2]time.Time{
		"virgin":        {frozenAt, restoredAt},
		"source":        {frozenAt, restoredAt},
		"source/reader": {frozenAt, restoredAt},
	}
	t.Run("virgin-first-restore-only", func(t *testing.T) {
		frozen, restored := baselines()
		creation, admitted := map[string][2]time.Time{}, map[string][2]uint64{}
		if err := acq129FirstRestoredBaseline(frozen, restored, creation, admitted); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(admitted, map[string][2]uint64{"virgin": {0, 1}}) || !reflect.DeepEqual(creation, wantCreation) {
			t.Fatalf("admitted=%v creation=%v", admitted, creation)
		}
		wantFrozen, wantRestored := baselines()
		if !reflect.DeepEqual(frozen, wantFrozen) || !reflect.DeepEqual(restored, wantRestored) {
			t.Fatal("first comparison changed a captured baseline")
		}
		creation = map[string][2]time.Time{}
		if err := acq129SameBaseline(frozen, restored, creation); err == nil {
			t.Fatal("strict reset admitted the initial 0-to-1 representation difference")
		}
		if !reflect.DeepEqual(creation, wantCreation) {
			t.Fatalf("strict early mismatch omitted creation differences: %v", creation)
		}
		later, _ := baselines()
		later.Streams[0].State.FirstSeq = 1
		creation = map[string][2]time.Time{}
		if err := acq129SameBaseline(restored, later, creation); err != nil {
			t.Fatalf("strict reset rejected an unchanged restored state: %v", err)
		}
		if !reflect.DeepEqual(creation, map[string][2]time.Time{
			"virgin":        {restoredAt, frozenAt},
			"source":        {restoredAt, frozenAt},
			"source/reader": {restoredAt, frozenAt},
		}) {
			t.Fatalf("strict reset creation differences=%v", creation)
		}
		later.Streams[0].State.FirstSeq = 0
		if err := acq129SameBaseline(restored, later, map[string][2]time.Time{}); err == nil {
			t.Fatal("strict reset accepted a return to the frozen first sequence")
		}
	})
	for _, pair := range [][2]uint64{{0, 2}, {1, 0}, {1, 2}, {2, 0}, {2, 1}, {2, 3}, {0, ^uint64(0)}, {^uint64(0), 0}, {^uint64(0), 1}} {
		t.Run(fmt.Sprintf("reject-first-seq-%d-to-%d", pair[0], pair[1]), func(t *testing.T) {
			frozen, restored := baselines()
			frozen.Streams[0].State.FirstSeq, restored.Streams[0].State.FirstSeq = pair[0], pair[1]
			if err := acq129FirstRestoredBaseline(frozen, restored, map[string][2]time.Time{}, map[string][2]uint64{}); err == nil {
				t.Fatal("admitted another first-sequence difference")
			}
		})
	}
	for _, first := range []uint64{0, 1, 2, ^uint64(0)} {
		t.Run(fmt.Sprintf("unchanged-first-seq-%d", first), func(t *testing.T) {
			frozen, restored := baselines()
			frozen.Streams[0].State.FirstSeq, restored.Streams[0].State.FirstSeq = first, first
			admitted := map[string][2]uint64{}
			if err := acq129FirstRestoredBaseline(frozen, restored, map[string][2]time.Time{}, admitted); err != nil {
				t.Fatal(err)
			}
			if len(admitted) != 0 {
				t.Fatalf("recorded a representation difference for equal states: %v", admitted)
			}
			if err := acq129SameBaseline(frozen, restored, map[string][2]time.Time{}); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, row := range []struct {
		name   string
		change func(*acq129Baseline, *acq129Baseline)
	}{
		{"messages", func(b, a *acq129Baseline) {
			b.Streams[0].State.Msgs, a.Streams[0].State.Msgs = 1, 1
		}},
		{"bytes", func(b, a *acq129Baseline) {
			b.Streams[0].State.Bytes, a.Streams[0].State.Bytes = 1, 1
		}},
		{"nonzero-last-seq", func(b, a *acq129Baseline) {
			b.Streams[0].State.LastSeq, a.Streams[0].State.LastSeq = 1, 1
		}},
		{"changed-last-seq", func(b, a *acq129Baseline) {
			a.Streams[0].State.LastSeq = 1
		}},
		{"deleted-count", func(b, a *acq129Baseline) {
			b.Streams[0].State.NumDeleted, a.Streams[0].State.NumDeleted = 1, 1
		}},
		{"deleted-list", func(b, a *acq129Baseline) {
			b.Streams[0].State.Deleted, a.Streams[0].State.Deleted = []uint64{1}, []uint64{1}
		}},
		{"deleted-list-representation", func(b, a *acq129Baseline) {
			a.Streams[0].State.Deleted = []uint64{}
		}},
		{"empty-lost-report", func(b, a *acq129Baseline) {
			b.Streams[0].State.Lost, a.Streams[0].State.Lost = &jetstream.LostStreamData{}, &jetstream.LostStreamData{}
		}},
		{"lost-messages", func(b, a *acq129Baseline) {
			b.Streams[0].State.Lost = &jetstream.LostStreamData{Msgs: []uint64{1}}
			a.Streams[0].State.Lost = &jetstream.LostStreamData{Msgs: []uint64{1}}
		}},
		{"lost-bytes", func(b, a *acq129Baseline) {
			b.Streams[0].State.Lost, a.Streams[0].State.Lost = &jetstream.LostStreamData{Bytes: 1}, &jetstream.LostStreamData{Bytes: 1}
		}},
		{"first-timestamp", func(b, a *acq129Baseline) {
			b.Streams[0].State.FirstTime, a.Streams[0].State.FirstTime = frozenAt, frozenAt
		}},
		{"last-timestamp", func(b, a *acq129Baseline) {
			b.Streams[0].State.LastTime, a.Streams[0].State.LastTime = frozenAt, frozenAt
		}},
		{"subject-count", func(b, a *acq129Baseline) {
			b.Streams[0].State.NumSubjects, a.Streams[0].State.NumSubjects = 1, 1
		}},
		{"state-subjects", func(b, a *acq129Baseline) {
			b.Streams[0].State.Subjects, a.Streams[0].State.Subjects = map[string]uint64{"s": 1}, map[string]uint64{"s": 1}
		}},
		{"state-subject-representation", func(b, a *acq129Baseline) {
			a.Streams[0].State.Subjects = map[string]uint64{}
		}},
		{"subject-inventory", func(b, a *acq129Baseline) {
			b.Streams[0].Subjects, a.Streams[0].Subjects = map[string]uint64{"s": 1}, map[string]uint64{"s": 1}
		}},
		{"message-inventory", func(b, a *acq129Baseline) {
			b.Streams[0].Messages = []acq129Message{{Subject: "s", Sequence: 1, Data: []byte{1}}}
			a.Streams[0].Messages = []acq129Message{{Subject: "s", Sequence: 1, Data: []byte{1}}}
		}},
		{"stream-name", func(b, a *acq129Baseline) {
			a.Streams[0].Name = "other"
		}},
		{"account", func(b, a *acq129Baseline) {
			a.Streams[0].Account = "OTHER"
		}},
		{"config", func(b, a *acq129Baseline) {
			a.Streams[0].Config = []byte(`{"name":"virgin","max_bytes":1}`)
		}},
		{"state-consumer-count", func(b, a *acq129Baseline) {
			a.Streams[0].State.Consumers = 1
		}},
		{"nonvirgin-first-seq", func(b, a *acq129Baseline) {
			b.Streams[1].State.FirstSeq, a.Streams[1].State.FirstSeq = 0, 1
		}},
		{"other-stream-state", func(b, a *acq129Baseline) {
			a.Streams[1].State.LastSeq = 8
		}},
		{"other-stream-subjects", func(b, a *acq129Baseline) {
			a.Streams[1].Subjects["source"] = 2
		}},
		{"message-subject", func(b, a *acq129Baseline) {
			a.Streams[1].Messages[0].Subject = "other"
		}},
		{"message-sequence", func(b, a *acq129Baseline) {
			a.Streams[1].Messages[0].Sequence = 8
		}},
		{"message-header", func(b, a *acq129Baseline) {
			a.Streams[1].Messages[0].Header = []byte("NATS/1.0\r\nX: changed\r\n\r\n")
		}},
		{"message-data", func(b, a *acq129Baseline) {
			a.Streams[1].Messages[0].Data = []byte{2}
		}},
		{"message-time", func(b, a *acq129Baseline) {
			a.Streams[1].Messages[0].Time = restoredAt
		}},
		{"consumer-count", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers = nil
		}},
		{"consumer-name", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.Name = "other"
		}},
		{"consumer-config", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.Config.MaxDeliver = 1
		}},
		{"consumer-delivered-consumer", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.Delivered.Consumer = 1
		}},
		{"consumer-delivered-stream", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.Delivered.Stream = 1
		}},
		{"consumer-ack-consumer", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.AckFloor.Consumer = 1
		}},
		{"consumer-ack-stream", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.AckFloor.Stream = 1
		}},
		{"consumer-ack-pending", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.NumAckPending = 1
		}},
		{"consumer-pending", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.NumPending = 0
		}},
		{"consumer-redelivered", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.NumRedelivered = 1
		}},
		{"consumer-waiting", func(b, a *acq129Baseline) {
			a.Streams[1].Consumers[0].Info.NumWaiting = 1
		}},
		{"incomplete", func(b, a *acq129Baseline) {
			a.Complete = false
		}},
		{"missing-stream", func(b, a *acq129Baseline) {
			a.Streams = a.Streams[:1]
		}},
	} {
		t.Run("reject-"+row.name, func(t *testing.T) {
			frozen, restored := baselines()
			row.change(&frozen, &restored)
			creation := map[string][2]time.Time{}
			if err := acq129FirstRestoredBaseline(frozen, restored, creation, map[string][2]uint64{}); err == nil {
				t.Fatal("first restore admitted a difference beyond virgin first-sequence representation")
			}
			if row.name == "config" && !reflect.DeepEqual(creation, wantCreation) {
				t.Fatalf("early mismatch omitted later stream or consumer creation differences: %v", creation)
			}
		})
	}
}

func acq129PhaseCall(ctx context.Context, w *world, trial *acq129Trial, name string, call func() error) error {
	phase := acq129Phase{Name: name, Started: time.Now()}
	trial.Phases = append(trial.Phases, phase)
	index := len(trial.Phases) - 1
	before, err := acq129Capture(ctx, w)
	trial.Phases[index].Before = before
	if err != nil {
		trial.Phases[index].Error = err.Error()
		trial.Phases[index].ReadError = err.Error()
		return err
	}
	callErr := call()
	after, readErr := acq129Capture(ctx, w)
	if readErr != nil {
		trial.Phases[index].ReadError = readErr.Error()
	}
	trial.Phases[index].After, trial.Phases[index].Ended = after, time.Now()
	err = errors.Join(callErr, readErr)
	if err != nil {
		trial.Phases[index].Error = err.Error()
	}
	return err
}

func acq129RunTrial(t *testing.T, ctx context.Context, w *world, fixture acq129Fixture, frozen, baseline acq129Baseline, snapshots map[string]testnats.StreamSnapshot, ingress []*testnats.ClientIngress, trial *acq129Trial) {
	t.Helper()
	defer func() { trial.Ended = time.Now() }()
	unresolved := func(err error) { trial.Disposition, trial.Error = "unresolved", err.Error() }
	defer func() {
		if t.Failed() {
			trial.Disposition = "unresolved"
			if trial.Error == "" {
				trial.Error = "assertion failed; partial phase and trace retained"
			}
		}
	}()
	var err error
	trial.Reset, err = acq129Restore(ctx, w, frozen, baseline, snapshots)
	if err != nil {
		unresolved(err)
		return
	}
	if err := acq129SetCapacity(ctx, w, trial.AbsoluteMaxBytes); err != nil {
		unresolved(err)
		return
	}
	trial.CapacityBaseline, err = acq129Capture(ctx, w)
	if err != nil {
		unresolved(err)
		return
	}
	if err := acq129CapacityBaseline(trial.Reset.Actual, trial.CapacityBaseline, stateStream, trial.AbsoluteMaxBytes); err != nil {
		unresolved(err)
		return
	}
	starts := make([]int, len(ingress))
	for i, r := range ingress {
		starts[i] = len(r.Publishes(t))
	}
	if trial.AbsoluteMaxBytes > 0 {
		stream, err := acq129StreamOf(trial.CapacityBaseline, stateStream)
		if err != nil {
			unresolved(err)
			return
		}
		var cfg jetstream.StreamConfig
		if err := json.Unmarshal(stream.Config, &cfg); err != nil {
			unresolved(err)
			return
		}
		if cfg.MaxBytes != trial.AbsoluteMaxBytes {
			unresolved(errors.New("actual absolute fanout capacity differs from declared trial"))
			return
		}
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	raw := proxy.RecordPublishes(stateSubject(""))
	defer conn.Close()
	trialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	defer func() {
		if len(trial.MeasuredTrace) == 0 {
			trial.MeasuredTrace = trace.Exchanges()
			trial.AcquisitionStopMark = trace.Mark()
		}
		conn.Close()
		trial.Trace = trace.Exchanges()
		trial.Publishes = acq129CollectIngress(ctx, ingress, starts)
		trial.RawPublishes = raw.Publishes()
	}()
	cfg := config(0, holderB)
	fake := clocktest.New(time.Now())
	cfg.Clock = fake
	cfg.CheckpointEvery, cfg.FenceRefreshEvery = time.Hour, time.Hour
	contender, err := store.NewContender(trialCtx, conn, cfg)
	if err != nil {
		unresolved(err)
		return
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(0)), "Nats-Batch-Sequence: 1\r\n")
	defer func() { cancel(); contender.Close(); held.Release() }()
	defer func() {
		if trial.Teardown == "" {
			trial.Teardown = "contender canceled and raw-state branch joined; real held request released only after cancellation; connection closed"
		}
	}()
	failedAcquisition := func(step string, err error) {
		trial.Trace = trace.Exchanges()
		trial.MeasuredTrace = trial.Trace
		trial.AcquisitionStopMark = trace.Mark()
		if len(trial.Phases) == 0 || trial.Phases[len(trial.Phases)-1].ReadError != "" {
			unresolved(err)
			return
		}
		var refused *jetstream.APIError
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !errors.As(err, &refused) || refused.ErrorCode != 10077 {
			unresolved(err)
			return
		}
		stage, evidenceErr := acq129EvidenceStage(trial.Trace)
		if evidenceErr != nil {
			unresolved(errors.Join(err, evidenceErr))
			return
		}
		trial.Disposition, trial.FailureStage, trial.Error = "acquisition maximum-bytes refusal", stage, err.Error()
		if stage == "InstallCopyFence" || stage == "InstallMailboxFence" || stage == "InstallControlFence" {
			unresolved(fmt.Errorf("unexpected destination refusal during fanout capacity trial at %s", step))
		}
	}
	steps := []struct {
		name string
		call func(context.Context) error
	}{
		{"TakeOwnerKey", contender.TakeOwnerKey}, {"InstallCopyFence", contender.InstallCopyFence}, {"InstallMailboxFence", contender.InstallMailboxFence}, {"InstallControlFence", contender.InstallControlFence},
	}
	for _, step := range steps {
		if err := acq129PhaseCall(ctx, w, trial, step.name, func() error { return step.call(trialCtx) }); err != nil {
			failedAcquisition(step.name, err)
			return
		}
	}
	var owner *store.Owner
	activationStart, activationReturn := 0, 0
	if err := acq129PhaseCall(ctx, w, trial, "Activate", func() error {
		activationStart = trace.Mark()
		trial.ActivationStartMark = activationStart
		held.Release()
		var err error
		owner, err = contender.Activate(trialCtx)
		activationReturn = trace.Mark()
		trial.ActivationReturnMark = activationReturn
		return err
	}); err != nil {
		failedAcquisition("Activate", err)
		return
	}
	trial.Trace = trace.Exchanges()
	trial.OwnerRevision, trial.Term = owner.Revision(), owner.Term()
	if err := acq129CheckAcquisition(ctx, w, trial, trial.CapacityBaseline, fixture, contender, owner, activationStart, activationReturn); err != nil {
		unresolved(err)
		return
	}
	fanouttest.RequireStateFromTheWitnessedCheckpoint(t, trial.Trace, 0)
	if t.Failed() {
		unresolved(errors.New("witnessed snapshot checker failed"))
		return
	}
	runCtx, stopRun := context.WithCancel(trialCtx)
	ran := make(chan error, 1)
	runStarted := false
	defer func() {
		stopRun()
		var runErr error
		if runStarted {
			runErr = testwait.Receive(t, "the measured owner's intervals to stop", ran)
		}
		owner.Release()
		trial.Teardown = fmt.Sprintf("Run canceled and joined: %v; held deliveries released without Nak; connection closed separately", runErr)
	}()
	if err := acq129PhaseCall(ctx, w, trial, "real-liveness", func() error {
		runStarted = true
		go func() { ran <- owner.Run(runCtx) }()
		testwait.Until(t, "new owner's real liveness at its actual term", func() (string, bool) {
			record, revision, ok := w.liveness(t, 0)
			trial.Liveness, trial.LivenessRevision = record, revision
			return fmt.Sprintf("holder=%s term=%d revision=%d", record.Holder, record.Term, revision), ok && record.Holder == holderB && record.Term == owner.Term() && revision > 0
		})
		first := trial.LivenessRevision
		fake.AwaitArmedAt(t, "the real liveness renewal's schedule", fake.Now().Add(store.LivenessEvery))
		fake.Advance(store.LivenessEvery)
		testwait.Until(t, "new owner's real liveness renewal", func() (uint64, bool) {
			record, revision, ok := w.liveness(t, 0)
			trial.Liveness, trial.LivenessRevision = record, revision
			return revision, ok && record.Holder == holderB && record.Term == owner.Term() && revision > first
		})
		return nil
	}); err != nil {
		unresolved(err)
		return
	}
	if err := acq129PhaseCall(ctx, w, trial, "hold-real-source-deliveries", func() error {
		for _, want := range []uint64{fixture.SeedSource.Sequence, fixture.TargetSource.Sequence} {
			message := pull(t, consumer(t, jetStream(t, conn), 0))
			if sequence(t, message) != want {
				return errors.New("source durable delivered another sequence")
			}
			if err := owner.Hold(want, ackOf(t, message)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		unresolved(err)
		return
	}
	if err := owner.Advance(trialCtx, fixture.TargetCheckpoint, fixture.ChangedEntries); err != nil {
		unresolved(err)
		return
	}
	publishStart := len(acq129CollectIngress(ctx, ingress, starts))
	commitErr := acq129PhaseCall(ctx, w, trial, "complete-target-commit", func() error { return owner.Checkpoint(trialCtx) })
	trial.Trace, trial.Publishes = trace.Exchanges(), acq129CollectIngress(ctx, ingress, starts)
	trial.RawPublishes = raw.Publishes()
	trial.MeasuredTrace = trial.Trace
	trial.AcquisitionStopMark = trace.Mark()
	if err := acq129TargetAttempts(trial, fixture, publishStart); err != nil {
		unresolved(errors.Join(commitErr, err))
		return
	}
	phase := trial.Phases[len(trial.Phases)-1]
	if phase.ReadError != "" {
		unresolved(errors.New(phase.ReadError))
		return
	}
	admitted := commitErr == nil
	if admitted {
		if len(trial.Attempts) != 1 || trial.Attempts[0].Outcome != "admitted" {
			unresolved(errors.New("successful commit lacks one complete acknowledged actual batch"))
			return
		}
	} else {
		if !errors.Is(commitErr, store.ErrWriteUnavailable) || owner.Err() != nil || len(trial.Attempts) != 5 {
			unresolved(fmt.Errorf("target failure is not five capacity refusals with a live owner: %v", commitErr))
			return
		}
		for _, attempt := range trial.Attempts {
			if attempt.Outcome != "maximum-bytes refusal" {
				unresolved(errors.New("target refusal has noncapacity or ambiguous evidence"))
				return
			}
		}
	}
	if err := acq129Readback(phase.Before, phase.After, fixture, trial.Attempts, admitted); err != nil {
		unresolved(err)
		return
	}
	if err := acq129TargetSafety(phase.Before, phase.After, fixture.TargetSource.Sequence, admitted); err != nil {
		unresolved(err)
		return
	}
	if owner.Revision() != trial.OwnerRevision {
		unresolved(errors.New("owner revision moved during target commit"))
		return
	}
	if live, revision, ok := w.liveness(t, 0); !ok || live.Holder != holderB || live.Term != owner.Term() || revision != trial.LivenessRevision {
		unresolved(errors.New("real new-owner liveness expired or changed during target commit"))
		return
	}
	trial.Disposition = "admitted"
	if !admitted {
		trial.Disposition, trial.FailureStage, trial.Error = "target maximum-bytes refusal", "complete-target-commit", commitErr.Error()
	}
}

func acq129FullFence(t *testing.T, ctx context.Context, w *world, frozen, baseline acq129Baseline, snapshots map[string]testnats.StreamSnapshot, ingress []*testnats.ClientIngress, trial *acq129Trial) {
	t.Helper()
	defer func() { trial.Ended = time.Now() }()
	fail := func(err error) { trial.Disposition, trial.Error = "unresolved", err.Error() }
	var err error
	defer func() {
		if t.Failed() && trial.Error == "" {
			fail(errors.New("negative control assertion failed; partial trace retained"))
		}
	}()
	trial.Reset, err = acq129Restore(ctx, w, frozen, baseline, snapshots)
	if err != nil {
		fail(err)
		return
	}
	stream, err := w.ops.JetStream(bus.Stream).Stream(ctx, bus.Stream)
	if err != nil {
		fail(err)
		return
	}
	cfg := stream.CachedInfo().Config
	cfg.MaxBytes = int64(stream.CachedInfo().State.Bytes)
	if _, err := w.ops.JetStream(bus.Stream).UpdateStream(ctx, cfg); err != nil {
		fail(err)
		return
	}
	trial.CapacityBaseline, err = acq129Capture(ctx, w)
	if err != nil {
		fail(err)
		return
	}
	if err := acq129CapacityBaseline(trial.Reset.Actual, trial.CapacityBaseline, bus.Stream, cfg.MaxBytes); err != nil {
		fail(err)
		return
	}
	starts := make([]int, len(ingress))
	for i, r := range ingress {
		starts[i] = len(r.Publishes(t))
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	defer conn.Close()
	raw := proxy.RecordPublishes(stateSubject(""))
	defer func() {
		trial.Trace = trace.Exchanges()
		trial.Publishes = acq129CollectIngress(ctx, ingress, starts)
		trial.RawPublishes = raw.Publishes()
	}()
	acquiring, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	contender, err := store.NewContender(acquiring, conn, config(0, holderB))
	if err != nil {
		fail(err)
		return
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(0)), "Nats-Batch-Sequence: 1\r\n")
	defer func() { cancel(); contender.Close(); held.Release() }()
	if err := acq129PhaseCall(ctx, w, trial, "TakeOwnerKey", func() error { return contender.TakeOwnerKey(acquiring) }); err != nil {
		fail(err)
		return
	}
	done := make(chan error, 1)
	go func() { done <- contender.InstallCopyFence(acquiring) }()
	joined := false
	defer func() {
		if !joined {
			cancel()
			testwait.Receive(t, "full-fence install canceled", done)
		}
	}()
	testwait.Until(t, "an actual full-destination fence capacity refusal", func() (int, bool) {
		count := 0
		for _, e := range trace.Exchanges() {
			if e.Subject == native.CopyFenceSubject(0) && acq129CapacityAnswer(e) {
				count++
			}
		}
		return count, count > 0
	})
	beforeClose, err := acq129Capture(ctx, w)
	if err != nil {
		fail(err)
		return
	}
	trial.Phases = append(trial.Phases, acq129Phase{Name: "full-fence-refusal-before-cancel", Started: time.Now(), Ended: time.Now(), Before: trial.CapacityBaseline, After: beforeClose})
	trial.MeasuredTrace = trace.Exchanges()
	trial.AcquisitionStopMark = trace.Mark()
	key, err := acq129Last(beforeClose, stateStream, stateSubject(store.OwnerKey(0)))
	if err != nil {
		fail(err)
		return
	}
	record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](key.Data)
	if err != nil {
		fail(err)
		return
	}
	if record.Holder != holderB || record.Term != contender.Term() || record.Phase != listenerwire.FanoutPhaseAcquiring {
		fail(errors.New("full fence activated owner"))
		return
	}
	trial.OwnerRevision, trial.Term = key.Sequence, record.Term
	if live, _, ok := w.liveness(t, 0); ok && live.Holder == holderB && live.Term == record.Term {
		fail(errors.New("full fence published new-owner liveness"))
		return
	}
	beforeDurable, err := acq129Durable(trial.CapacityBaseline)
	if err != nil {
		fail(err)
		return
	}
	afterDurable, err := acq129Durable(beforeClose)
	if err != nil {
		fail(err)
		return
	}
	if beforeDurable.AckFloor.Consumer != afterDurable.AckFloor.Consumer || beforeDurable.AckFloor.Stream != afterDurable.AckFloor.Stream ||
		beforeDurable.Delivered.Consumer != afterDurable.Delivered.Consumer || beforeDurable.Delivered.Stream != afterDurable.Delivered.Stream ||
		beforeDurable.NumAckPending != afterDurable.NumAckPending {
		fail(errors.New("full fence acknowledged or took source delivery"))
		return
	}
	fenceBefore, err := acq129Last(trial.CapacityBaseline, bus.Stream, native.CopyFenceSubject(0))
	if err != nil {
		fail(err)
		return
	}
	fenceAfter, err := acq129Last(beforeClose, bus.Stream, native.CopyFenceSubject(0))
	if err != nil || !reflect.DeepEqual(fenceBefore, fenceAfter) {
		fail(errors.New("full destination changed fence"))
		return
	}
	beforeDestination, err := acq129StreamOf(trial.CapacityBaseline, bus.Stream)
	if err != nil {
		fail(err)
		return
	}
	afterDestination, err := acq129StreamOf(beforeClose, bus.Stream)
	if err != nil {
		fail(err)
		return
	}
	if !reflect.DeepEqual(beforeDestination.State, afterDestination.State) || !reflect.DeepEqual(beforeDestination.Messages, afterDestination.Messages) {
		fail(errors.New("full destination mutated while its fence was refused"))
		return
	}
	var destination jetstream.StreamConfig
	if err := json.Unmarshal(beforeDestination.Config, &destination); err != nil {
		fail(err)
		return
	}
	if destination.MaxBytes != int64(beforeDestination.State.Bytes) {
		fail(errors.New("destination was not actually at its absolute byte limit"))
		return
	}
	var active bool
	for _, e := range trace.Exchanges() {
		if e.Subject == stateSubject(store.OwnerKey(0)) {
			r, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](e.Data)
			if err != nil {
				fail(err)
				return
			}
			active = active || r.Phase == listenerwire.FanoutPhaseActive
		}
	}
	if active {
		fail(errors.New("active-owner request sent while fence refused"))
		return
	}
	select {
	case err := <-done:
		joined = true
		fail(fmt.Errorf("full-fence install returned before cancellation: %v", err))
		return
	default:
	}
	cancel()
	installErr := testwait.Receive(t, "full-fence install to end after explicit refusal", done)
	joined = true
	contender.Close()
	trial.Teardown = fmt.Sprintf("after explicit refusal and acquiring/liveness/ack readback, canceled and joined InstallCopyFence: %v; contender state branch closed", installErr)
	if !errors.Is(installErr, context.Canceled) {
		fail(errors.New("full fence install did not end at explicit cancellation"))
		return
	}
	trial.Disposition, trial.FailureStage = "full-fence refusal, still acquiring", "InstallCopyFence"
}
