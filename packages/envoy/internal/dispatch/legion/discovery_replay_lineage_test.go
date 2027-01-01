//go:build testhooks

package legion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	lineageProject = "LINUX"
	lineageIssue   = "LINUX-1"
	lineageRunB    = "4b8e1d6a-2c7f-4a93-b5e0-9d3c6f1a8e24"
	lineageRunC    = "5d2e8a1c-7b3f-4e9a-a6c0-1f8b4d2e7c93"
	lineageStoreC  = "7ce8bc73-f3ee-41ff-9590-bdaa28bca158"
	lineageURL     = "https://legacy.example.invalid"
)

func TestDiscoveryReplayLineageKeepsIntermediateStores(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, lineageProject)
	rig.start()
	at := time.Now().UTC().Truncate(time.Microsecond)
	lineagePublish(rig, rigRun, rigStateID, 200, at, "planning")
	baseline := rig.storedSeq()
	first := lineagePublish(rig, rigRun, rigStateID, 201, at.Add(time.Millisecond), "implementing")
	rig.publishMessage(lineageProject, map[string]any{
		"project": "OTHER", "run": lineageRunB, "stateId": otherStateID, "firstSeq": 1, "seq": 1,
		"at": at.Format(time.RFC3339Nano), "events": []map[string]any{change(1, "OTHER-1", moved("phase", "merging"))},
	})
	foreign := rig.storedSeq()
	second := lineagePublish(rig, lineageRunB, otherStateID, 1, at.Add(2*time.Millisecond), "testing")
	third := lineagePublish(rig, lineageRunC, lineageStoreC, 1, at.Add(3*time.Millisecond), "reviewing")
	end := rig.storedSeq()
	settleLegacyLineage(t, rig, 200, baseline)

	ctx := testwait.Context(t)
	stored, err := rig.publisher.JS().GetMsg(testnatsstream.NotificationsStream, foreign, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if message, err := decodeStateMessage(nil, stored.Data); err != nil || message.Project != "OTHER" {
		t.Fatalf("foreign publication at %d decoded as %q, error %v", foreign, message.Project, err)
	}
	ceiling, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := scanProjectReplay(ctx, rig.publisher, lineageProject, ceiling)
	if err != nil {
		t.Fatal(err)
	}
	var retained []uint64
	if err := scanReplay(scan, baseline, func(item replayMessage) error {
		retained = append(retained, item.streamSeq)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []uint64{baseline + 1, foreign + 1, end}; !slices.Equal(retained, want) {
		t.Fatalf("retained project publications = %v, want %v with the foreign project at %d excluded", retained, want, foreign)
	}

	sub := registerSnapshotDaemon(t, rig, lineageProject)
	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	answerSnapshotRequest(t, rig, sub, daemonStateIn(lineageProject, 1, lineageIssues("reviewing"), lineageStoreC, lineageRunC))
	assertLineage(t, rig, lineageStoreC, lineageRunC, 1, end, []discoveryRestartPhase{first, second, third}, nil)
}

func TestDiscoveryReplayLineageReanchorsOnPhysicalStreamReplacement(t *testing.T) {
	t.Parallel()
	t.Run("saved checkpoint", func(t *testing.T) {
		testDiscoveryReplayStreamReplacement(t, true)
	})
	t.Run("canceled reads saved only a floor", func(t *testing.T) {
		testDiscoveryReplayStreamReplacement(t, false)
	})
}

func testDiscoveryReplayStreamReplacement(t *testing.T, useCheckpoint bool) {
	t.Helper()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, lineageProject)
	rig.start()
	at := time.Now().UTC().Truncate(time.Microsecond)
	lineagePublish(rig, lineageRunB, otherStateID, 1, at, "implementing")
	lineagePublish(rig, rigRun, rigStateID, 200, at.Add(time.Millisecond), "planning")
	checkpoint := rig.storedSeq()
	if useCheckpoint {
		settleLegacyLineage(t, rig, 200, checkpoint)
	} else {
		settleLegacyLineage(t, rig, 200, 0)
	}

	ctx := testwait.Context(t)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into legion_reads (project, kind, ok, bytes, read_at, projects)
		values ($1, 'events', true, 1, $2, array[$1::text])
	`, lineageProject, at); err != nil {
		t.Fatalf("record old stream delivery evidence: %v", err)
	}
	js := rig.publisher.JS()
	oldStream, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	sub := registerSnapshotDaemon(t, rig, lineageProject)
	start := func(in *Intake) { in.discoveryBus = rig.publisher }
	cancelRead := func() {
		t.Helper()
		rig.stopBudget = -1
		rig.startWith(start)
		request := receiveSnapshotRequest(t, rig, sub)
		if _, err := grantSnapshotRequest(t, rig, request, 0); err != nil {
			t.Fatal(err)
		}
		rig.stop()
		rig.intake.durable.Stop()
		rig.clock.advance(ReadRetryAfter + time.Second)
	}
	var oldEpoch int64
	if useCheckpoint {
		prior, _, _, _ := discoveryRestartPosition(t, rig, lineageProject)
		if prior == nil || prior.Epoch <= 0 || prior.Sequence != checkpoint {
			t.Fatalf("old replay checkpoint = %+v, want a physical epoch and sequence %d", prior, checkpoint)
		}
		oldEpoch = prior.Epoch
	} else {
		cancelRead()
		prior, saved, owed, _ := discoveryRestartPosition(t, rig, lineageProject)
		if prior != nil || saved == nil || saved.Epoch <= 0 || saved.Sequence != checkpoint || !owed {
			t.Fatalf("canceled read left checkpoint %+v, floor %+v and owed %t, want only a floor at %d and a pending read",
				prior, saved, owed, checkpoint)
		}
		oldEpoch = saved.Epoch
	}
	if err := js.DeleteStream(oldStream.Config.Name, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&oldStream.Config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	lineagePublish(rig, rigRun, rigStateID, 199, at.Add(-time.Millisecond), "planning")
	lineagePublish(rig, rigRun, rigStateID, 200, at.Add(time.Millisecond), "planning")
	lineagePublish(rig, lineageRunB, otherStateID, 1, at, "implementing")
	info, err := js.StreamInfo(oldStream.Config.Name, natsgo.Context(ctx))
	if err != nil || info.State.Msgs != 3 || info.State.LastSeq <= checkpoint {
		t.Fatalf("replacement stream info = %+v, error %v, want three messages ending after the old checkpoint %d", info, err, checkpoint)
	}
	stale := info.State.LastSeq
	for position := info.State.FirstSeq; position < stale; position++ {
		if err := js.DeleteMsg(oldStream.Config.Name, position, natsgo.Context(ctx)); err != nil {
			t.Fatalf("remove replacement stream prefix at %d: %v", position, err)
		}
	}
	info, err = js.StreamInfo(oldStream.Config.Name, natsgo.Context(ctx))
	if err != nil || info.State.FirstSeq != stale || info.State.NumDeleted != 0 {
		t.Fatalf("replacement stream info = %+v, error %v, want a contiguous prefix starting at %d", info, err, stale)
	}
	replacement, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil || replacement.Epoch <= 0 || replacement.Epoch == oldEpoch {
		t.Fatalf("replacement stream = %+v, error %v, want a new physical epoch", replacement, err)
	}

	if !useCheckpoint {
		cancelRead()
		prior, saved, owed, _ := discoveryRestartPosition(t, rig, lineageProject)
		if prior != nil || saved == nil || saved.Epoch != replacement.Epoch || saved.Sequence != stale || !owed {
			t.Fatalf("canceled replacement read left checkpoint %+v, floor %+v and owed %t, want only a floor at %d in epoch %d and a pending read",
				prior, saved, owed, stale, replacement.Epoch)
		}
	}
	rig.startWith(start)
	request := receiveSnapshotRequest(t, rig, sub)
	if _, err := grantSnapshotRequest(t, rig, request, 0); err != nil {
		t.Fatal(err)
	}
	first := lineagePublish(rig, lineageRunB, otherStateID, 2, at.Add(2*time.Millisecond), "testing")
	second := lineagePublish(rig, lineageRunC, lineageStoreC, 1, at.Add(3*time.Millisecond), "reviewing")
	end := rig.storedSeq()
	uploadSnapshot(t, rig, request, daemonStateIn(lineageProject, 1, lineageIssues("reviewing"), lineageStoreC, lineageRunC))
	assertLineage(t, rig, lineageStoreC, lineageRunC, 1, end, []discoveryRestartPhase{first, second}, []replayRange{{from: stale, through: stale}})
	position, _, _, _ := discoveryRestartPosition(t, rig, lineageProject)
	if position.Epoch != replacement.Epoch {
		t.Fatalf("replay checkpoint epoch = %d, want replacement epoch %d", position.Epoch, replacement.Epoch)
	}
}

func TestDiscoveryReplayLineageResumesOriginalStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "one intake"},
		{name: "fresh intake after B1 commits", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIntakeRig(t)
			rig.stopBudget = -1
			seedProject(t, rig.database, lineageProject)
			rig.start()
			at := time.Now().UTC().Truncate(time.Microsecond)
			rig.publishIn(lineageProject, rigRun, rigStateID, at, false, change(200, lineageIssue, moved("phase", "planning")))
			baseline := rig.storedSeq()
			first := lineagePublish(rig, lineageRunB, otherStateID, 1, at.Add(time.Millisecond), "implementing")
			cut := rig.storedSeq()
			second := lineagePublish(rig, rigRun, rigStateID, 202, at.Add(2*time.Millisecond), "testing")
			third := lineagePublish(rig, lineageRunB, otherStateID, 2, at.Add(3*time.Millisecond), "reviewing")
			end := rig.storedSeq()
			settleLegacyLineage(t, rig, 200, baseline)

			var gate pgx.Tx
			if tc.restart {
				gate = holdLineageAfter(t, rig, 1)
			}
			sub := registerSnapshotDaemon(t, rig, lineageProject)
			start := func(in *Intake) { in.discoveryBus = rig.publisher }
			snapshot := daemonStateIn(lineageProject, 2, lineageIssues("reviewing"), otherStateID, lineageRunB)
			rig.startWith(start)
			answerSnapshotRequest(t, rig, sub, snapshot)
			if tc.restart {
				waitLineageCut(t, rig, gate, cut, []discoveryRestartPhase{first})
				rig.startWith(start)
				answerSnapshotRequest(t, rig, sub, snapshot)
			}
			assertLineage(t, rig, otherStateID, lineageRunB, 2, end, []discoveryRestartPhase{first, second, third}, nil)
		})
	}
}

func TestDiscoveryReplayLineageRestartsWithPerRunCounters(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.stopBudget = -1
	seedProject(t, rig.database, lineageProject)
	rig.start()
	at := time.Now().UTC().Truncate(time.Microsecond)
	rig.publishIn(lineageProject, rigRun, rigStateID, at, false, change(200, lineageIssue, moved("phase", "planning")))
	baseline := rig.storedSeq()
	first := lineagePublish(rig, rigRun, rigStateID, 202, at.Add(time.Millisecond), "implementing")
	second := lineagePublish(rig, lineageRunC, rigStateID, 51, at.Add(2*time.Millisecond), "testing")
	cut := rig.storedSeq()
	lineagePublish(rig, rigRun, rigStateID, 202, at.Add(time.Millisecond), "implementing")
	third := lineagePublish(rig, lineageRunB, rigStateID, 48, at.Add(3*time.Millisecond), "reviewing")
	fourth := lineagePublish(rig, lineageRunB, rigStateID, 49, at.Add(4*time.Millisecond), "merging")
	fifth := lineagePublish(rig, lineageRunB, rigStateID, 50, at.Add(5*time.Millisecond), "done")
	end := rig.storedSeq()
	settleLegacyLineage(t, rig, 200, baseline)

	gate := holdLineageAfter(t, rig, 2)
	sub := registerSnapshotDaemon(t, rig, lineageProject)
	start := func(in *Intake) { in.discoveryBus = rig.publisher }
	snapshot := daemonStateIn(lineageProject, 50, lineageIssues("done"), rigStateID, lineageRunB)
	rig.startWith(start)
	answerSnapshotRequest(t, rig, sub, snapshot)
	waitLineageCut(t, rig, gate, cut, []discoveryRestartPhase{first, second})
	rig.startWith(start)
	answerSnapshotRequest(t, rig, sub, snapshot)
	assertLineage(t, rig, rigStateID, lineageRunB, 50, end, []discoveryRestartPhase{first, second, third, fourth, fifth}, nil)
}

func TestDiscoveryReplayLineageUsesFirstFloorAfterRestore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "retry in the same intake"},
		{name: "retry after an intake restart", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIntakeRig(t)
			rig.stopBudget = -1
			seedProject(t, rig.database, lineageProject)
			rig.start()
			at := time.Now().UTC().Truncate(time.Microsecond)
			lineagePublish(rig, rigRun, rigStateID, 47, at, "planning")
			settleLegacyLineage(t, rig, 50, 0)
			floor := rig.storedSeq()

			sub := registerSnapshotDaemon(t, rig, lineageProject)
			start := func(in *Intake) { in.discoveryBus = rig.publisher }
			rig.startWith(start)
			firstRequest := receiveSnapshotRequest(t, rig, sub)
			ctx := testwait.Context(t)
			pool := rig.database.Pool
			if _, err := grantSnapshotRequest(t, rig, firstRequest, 0); err != nil {
				t.Fatalf("accept the first whole read: %v", err)
			}
			first := lineagePublish(rig, lineageRunB, rigStateID, 48, at.Add(time.Millisecond), "implementing")
			second := lineagePublish(rig, lineageRunB, rigStateID, 49, at.Add(2*time.Millisecond), "testing")
			end := rig.storedSeq()
			if tc.restart {
				rig.stop()
				rig.intake.durable.Stop()
			} else {
				if _, err := BeginStateUpload(ctx, pool, lineageProject, firstRequest.ID, 0); err != nil {
					t.Fatalf("reserve the first whole read's upload: %v", err)
				}
				tag, err := pool.Exec(ctx, `
					update legion_state_read_requests set upload_by = clock_timestamp() - interval '1 second'
					where project = $1 and request_id = $2 and snapshot is null
				`, lineageProject, firstRequest.ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("expire the accepted whole read: %v, %v", tag, err)
				}
				rig.awaitWholeReads(1)
				rig.drained(lineageProject)
			}
			_, savedFloor, owed, _ := discoveryRestartPosition(t, rig, lineageProject)
			if savedFloor == nil || savedFloor.Sequence != floor || !owed {
				t.Fatalf("after the first attempt, floor = %+v and owed = %t, want floor %d and a pending read", savedFloor, owed, floor)
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			if tc.restart {
				rig.startWith(start)
			}
			secondRequest := receiveSnapshotRequest(t, rig, sub)
			if secondRequest.ID == firstRequest.ID {
				t.Fatalf("the retry reused request %s", firstRequest.ID)
			}
			if _, err := grantSnapshotRequest(t, rig, secondRequest, 0); err != nil {
				t.Fatalf("accept the retry: %v", err)
			}
			uploadSnapshot(t, rig, secondRequest, daemonStateIn(lineageProject, 49, lineageIssues("testing"), rigStateID, lineageRunB))
			wantReads := 2
			if tc.restart {
				wantReads = 1
			}
			rig.awaitWholeReads(wantReads)
			assertLineage(t, rig, rigStateID, lineageRunB, 49, end, []discoveryRestartPhase{first, second}, nil)
		})
	}
}

func TestDiscoveryReplayLineageUsesLatestQualifyingLegacyRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		kinds       []string
		oldEvents   bool
		interiorGap bool
		delivered   bool
	}{
		{name: "events inserted after a successful whole read", kinds: []string{"read", "events", "failed"}, delivered: true},
		{name: "recent events with a deleted interior baseline", kinds: []string{"events", "failed"}, interiorGap: true},
		{name: "a later successful whole read supersedes events", kinds: []string{"events", "read", "failed"}},
		{name: "no retained cursor-writing row", kinds: []string{"failed"}},
		{name: "the only events row is past read retention", kinds: []string{"events"}, oldEvents: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIntakeRig(t)
			seedProject(t, rig.database, lineageProject)
			rig.start()
			at := time.Now().UTC().Truncate(time.Microsecond)
			publishBaseline := func() uint64 {
				lineagePublish(rig, rigRun, rigStateID, 50, at, "planning")
				return rig.storedSeq()
			}
			var baseline uint64
			if !tc.interiorGap {
				baseline = publishBaseline()
			}
			first := lineagePublish(rig, lineageRunB, otherStateID, 1, at.Add(time.Millisecond), "implementing")
			from := rig.storedSeq()
			if tc.interiorGap {
				baseline = publishBaseline()
			}
			second := lineagePublish(rig, lineageRunB, otherStateID, 2, at.Add(2*time.Millisecond), "testing")
			end := rig.storedSeq()
			settleLegacyLineage(t, rig, 50, 0)
			ctx := testwait.Context(t)
			js := rig.publisher.JS()
			if err := js.DeleteMsg(testnatsstream.NotificationsStream, baseline, natsgo.Context(ctx)); err != nil {
				t.Fatalf("remove the legacy baseline at %d: %v", baseline, err)
			}
			info, err := js.StreamInfo(testnatsstream.NotificationsStream, natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("read stream after removing the baseline: %v", err)
			}
			if info.State.FirstSeq != from || info.State.LastSeq != end || (info.State.NumDeleted != 0) != tc.interiorGap {
				t.Fatalf("retained stream after removing %d = %+v, want range %d-%d and interior gap %t", baseline, info.State, from, end, tc.interiorGap)
			}
			for index, kind := range tc.kinds {
				rowAt := at.Add(-time.Duration(index) * time.Hour)
				ok := kind != "failed"
				if !ok {
					kind = "read"
				}
				if _, err := rig.database.Pool.Exec(testwait.Context(t), `
					insert into legion_reads (project, kind, ok, error, bytes, read_at, projects, recorded_at)
					values ($1, $2, $3, case when $3 then null else 'unavailable' end, 1, $4, array[$1::text],
						case when $5 then now() - interval '8 days' else now() end)
				`, lineageProject, kind, ok, rowAt, tc.oldEvents); err != nil {
					t.Fatalf("record legacy ledger row %s: %v", kind, err)
				}
			}

			sub := registerSnapshotDaemon(t, rig, lineageProject)
			rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
			answerSnapshotRequest(t, rig, sub, daemonStateIn(lineageProject, 2, lineageIssues("testing"), otherStateID, lineageRunB))
			wantReads := 1
			for _, kind := range tc.kinds {
				if kind != "events" {
					wantReads++
				}
			}
			rig.awaitWholeReads(wantReads)
			if tc.delivered {
				assertLineage(t, rig, otherStateID, lineageRunB, 2, end, []discoveryRestartPhase{first, second}, nil)
				return
			}
			rig.awaitLogRecords(wholeReadLine, 1)
			reads := rig.logRecords(wholeReadLine)
			if len(reads) != 1 || reads[0]["ok"] != true {
				t.Fatalf("whole read logs = %v, want one successful snapshot", reads)
			}
			rows := wholeReadsOf(t, rig.database, lineageProject)
			warnings := []replayRange{{from: from, through: end}}
			if tc.interiorGap {
				warnings = []replayRange{{from: from, through: from}, {from: end, through: end}}
			}
			assertLineage(t, rig, otherStateID, lineageRunB, 2, end, []discoveryRestartPhase{{`"testing"`, rows[len(rows)-1].readAt}}, warnings)
		})
	}
}

func TestDiscoveryReplayLegacyDeliveryDoesNotRepeatEarlierRun(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	ctx := testwait.Context(t)
	daemon := newFakeDaemon(t, daemonStateIn(lineageProject, 47, lineageIssues("planning"), rigStateID, lineageRunC))
	seedLegionProject(t, rig.database, lineageProject, daemon.URL)
	rig.start()
	rig.awaitStartingRead(lineageProject)
	original := discoveryRestartPhases(t, rig, lineageProject, lineageIssue)
	if len(original) != 1 || original[0].value != `"planning"` {
		t.Fatalf("starting phase history = %v, want only planning", original)
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	earlier := lineagePublish(rig, lineageRunC, rigStateID, 48, at, "implementing")
	earlierStream := rig.storedSeq()
	later := lineagePublish(rig, lineageRunC, rigStateID, 49, at.Add(time.Millisecond), "testing")
	baseline := lineagePublish(rig, rigRun, rigStateID, 50, at.Add(2*time.Millisecond), "reviewing")
	baselineStream := rig.storedSeq()
	rig.settledThrough(baselineStream)
	requireLastSeq(t, rig.database, lineageProject, 50)
	prefix := append(original, earlier, later, baseline)
	if got := discoveryRestartPhases(t, rig, lineageProject, lineageIssue); !slices.EqualFunc(got, prefix, discoveryRestartPhase.equal) {
		t.Fatalf("history recorded by legacy delivery = %v, want %v", got, prefix)
	}
	rig.stop()
	rig.intake.durable.Stop()
	if checkpoint, _, _, _ := discoveryRestartPosition(t, rig, lineageProject); checkpoint != nil {
		t.Fatalf("legacy delivery saved checkpoint %+v", checkpoint)
	}

	first := lineagePublish(rig, rigRun, rigStateID, 51, at.Add(3*time.Millisecond), "merging")
	second := lineagePublish(rig, rigRun, rigStateID, 52, at.Add(4*time.Millisecond), "done")
	end := rig.storedSeq()
	js := rig.publisher.JS()
	if err := js.DeleteMsg(testnatsstream.NotificationsStream, baselineStream, natsgo.Context(ctx)); err != nil {
		t.Fatalf("remove the baseline publication at %d: %v", baselineStream, err)
	}
	if _, err := js.GetMsg(testnatsstream.NotificationsStream, baselineStream, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read removed baseline publication at %d: %v, want message not found", baselineStream, err)
	}
	if _, err := js.GetMsg(testnatsstream.NotificationsStream, earlierStream, natsgo.Context(ctx)); err != nil {
		t.Fatalf("read the earlier run's retained publication at %d: %v", earlierStream, err)
	}

	sub := registerSnapshotDaemon(t, rig, lineageProject)
	rig.startWith(func(in *Intake) { in.discoveryBus = rig.publisher })
	answerSnapshotRequest(t, rig, sub, daemonState(lineageProject, 52, lineageIssues("done")))
	rig.awaitWholeReads(2)
	rig.settledThrough(end)
	assertLineage(t, rig, rigStateID, rigRun, 52, end, append(prefix, first, second), nil)
}

func TestDiscoveryReplayBootClearsGenerationBeforeSnapshotCommit(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.stopBudget = -1
	const issue = `"LINUX-1":{"phase":"verifying","generation":7}`
	daemon := newFakeDaemon(t, daemonState(lineageProject, 10, issue))
	seedLegionProject(t, rig.database, lineageProject, daemon.URL)
	rig.start()
	rig.awaitStartingRead(lineageProject)
	rig.stop()
	rig.intake.durable.Stop()

	generationHistory := func(want []string) {
		t.Helper()
		rows, err := rig.database.Pool.Query(testwait.Context(t), `
			select value::text from legion_observations
			where project = $1 and issue_key = $2 and field = $3 order by observed_at
		`, lineageProject, lineageIssue, FieldGeneration)
		if err != nil {
			t.Fatalf("read generation history: %v", err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("generation history = %v, want %v: %v", got, want, err)
		}
		if current := currentValues(t, rig.database, lineageProject)[lineageIssue+"/"+FieldGeneration]; current != want[len(want)-1] {
			t.Fatalf("current generation = %q, want %q", current, want[len(want)-1])
		}
	}
	generationHistory([]string{"7"})

	gate := holdDiscoveryRestartRead(t, rig)
	sub := registerSnapshotDaemon(t, rig, lineageProject)
	start := func(in *Intake) { in.discoveryBus = rig.publisher }
	rig.startWith(start)
	firstRequest := receiveSnapshotRequest(t, rig, sub)
	if _, err := grantSnapshotRequest(t, rig, firstRequest, 0); err != nil {
		t.Fatalf("accept the first read: %v", err)
	}
	boot := booted(11, stateSchema, 2)
	boot["settings"].(map[string]any)["project"] = lineageProject
	rig.publishIn(lineageProject, lineageRunB, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, boot)
	checkpoint := rig.storedSeq()
	snapshot := daemonStateIn(lineageProject, 11, issue, rigStateID, lineageRunB)
	uploadSnapshot(t, rig, firstRequest, snapshot)
	testwait.Until(t, "the whole read to wait on the PostgreSQL gate", func() (int, bool) {
		count := discoveryRestartReadWaiters(t, gate)
		return count, count == 1
	})
	position, _, owed, discovered := discoveryRestartPosition(t, rig, lineageProject)
	if position == nil || position.Sequence != checkpoint || position.Run != lineageRunB || !owed || discovered {
		t.Fatalf("at the cut, checkpoint = %+v, owed = %t, discovered = %t. Want the committed boot at %d and the whole read still owed", position, owed, discovered, checkpoint)
	}
	generationHistory([]string{"7", "null"})
	rig.stop()
	rig.intake.durable.Stop()
	testwait.Until(t, "the interrupted whole read to leave the PostgreSQL gate", func() (int, bool) {
		count := discoveryRestartReadWaiters(t, gate)
		return count, count == 0
	})
	generationHistory([]string{"7", "null"})
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the whole-read gate: %v", err)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.startWith(start)
	answerSnapshotRequest(t, rig, sub, snapshot)
	rig.awaitWholeReads(2)
	rig.settledThrough(checkpoint)
	rig.drained(lineageProject)
	if reads := wholeReadsOf(t, rig.database, lineageProject); len(reads) != 2 || !reads[1].ok {
		t.Fatalf("whole reads after restart = %v, want the starting read and one successful snapshot", reads)
	}
	generationHistory([]string{"7", "null", "7"})
}

func settleLegacyLineage(t *testing.T, rig *intakeRig, seq int, checkpoint uint64) {
	t.Helper()
	rig.settledThrough(rig.storedSeq())
	rig.stop()
	rig.intake.durable.Stop()
	seedLegionProject(t, rig.database, lineageProject, lineageURL)
	ctx := testwait.Context(t)
	stream, err := rig.publisher.NotificationStreamInfo(ctx)
	if err != nil {
		t.Fatalf("read the physical stream: %v", err)
	}
	var position *stateStreamPosition
	if checkpoint != 0 {
		position = &stateStreamPosition{Epoch: stream.Epoch, Sequence: checkpoint, StoreID: rigStateID, Run: rigRun, StateSeq: int64(seq)}
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into legion_event_cursors (project, state_url, state_id, run, last_seq, replay_position)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (project) do update set state_url = $2, state_id = $3, run = $4, last_seq = $5, replay_position = $6
	`, lineageProject, lineageURL, rigStateID, rigRun, seq, position); err != nil {
		t.Fatalf("seed the legacy cursor: %v", err)
	}
}

func lineagePublish(rig *intakeRig, run, store string, seq int, at time.Time, phase string) discoveryRestartPhase {
	rig.publishIn(lineageProject, run, store, at, false, change(seq, lineageIssue, moved("phase", phase)))
	return discoveryRestartPhase{`"` + phase + `"`, at}
}

func lineageIssues(phase string) string {
	return strings.Replace(planning(lineageProject), `"planning"`, `"`+phase+`"`, 1)
}

func holdLineageAfter(t *testing.T, rig *intakeRig, count int) pgx.Tx {
	t.Helper()
	ctx := testwait.Context(t)
	pool := rig.database.Pool
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create function block_lineage_replay() returns trigger language plpgsql as $$
		begin
			if (select count(*) from legion_reads where project = new.project and kind = 'events') >= %d then
				perform pg_advisory_xact_lock(8884, 6);
			end if;
			return new;
		end;
		$$;
		create trigger block_lineage_replay before insert on legion_reads
		for each row when (new.project = 'LINUX' and new.kind = 'events')
		execute function block_lineage_replay();
	`, count)); err != nil {
		t.Fatalf("install the replay gate: %v", err)
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the replay gate transaction: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(8884, 6)`); err != nil {
		t.Fatalf("hold the replay gate: %v", err)
	}
	return gate
}

func waitLineageCut(t *testing.T, rig *intakeRig, gate pgx.Tx, through uint64, want []discoveryRestartPhase) {
	t.Helper()
	testwait.Until(t, "the next replay transaction to wait on the gate", func() (int, bool) {
		count := discoveryRestartReadWaiters(t, gate)
		return count, count == 1
	})
	position, _, owed, _ := discoveryRestartPosition(t, rig, lineageProject)
	if position == nil || position.Sequence != through || !owed {
		t.Fatalf("at the cut, checkpoint = %+v, owed = %t, want checkpoint %d and the whole read still owed", position, owed, through)
	}
	if got := discoveryRestartPhases(t, rig, lineageProject, lineageIssue); !slices.EqualFunc(got, want, discoveryRestartPhase.equal) {
		t.Fatalf("phase history at the cut = %v, want %v", got, want)
	}
	rig.stop()
	rig.intake.durable.Stop()
	if err := gate.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("release the replay gate after the intake stops: %v", err)
	}
	rig.clock.advance(ReadRetryAfter + time.Second)
}

func assertLineage(t *testing.T, rig *intakeRig, store, run string, seq int64, through uint64, want []discoveryRestartPhase, warnings []replayRange) {
	t.Helper()
	rig.awaitLogRecords(wholeReadLine, 1)
	rig.drained(lineageProject)
	position, floor, owed, discovered := discoveryRestartPosition(t, rig, lineageProject)
	if position == nil || position.StoreID != store || position.Run != run || position.StateSeq != seq || position.Sequence != through || floor != nil || owed || !discovered {
		t.Fatalf("position = %+v, floor = %+v, owed = %t, discovered = %t. Want %s/%s at %d, through %d, with the snapshot installed", position, floor, owed, discovered, store, run, seq, through)
	}
	if got := discoveryRestartPhases(t, rig, lineageProject, lineageIssue); !slices.EqualFunc(got, want, discoveryRestartPhase.equal) {
		t.Fatalf("phase history = %v, want %v exactly once in retained stream order", got, want)
	}
	got := rig.logRecords("legion intake: retained state cannot be placed against the cursor")
	if len(got) != len(warnings) {
		t.Fatalf("warnings = %v, want ranges %v", got, warnings)
	}
	for k, span := range warnings {
		line := got[k]
		if line["project"] != lineageProject || line["reason"] != "no ordered baseline" ||
			line["firstStreamSequence"] != float64(span.from) || line["lastStreamSequence"] != float64(span.through) {
			t.Fatalf("warning %v, want exact range %d-%d for %s with no ordered baseline", line, span.from, span.through, lineageProject)
		}
	}
}
