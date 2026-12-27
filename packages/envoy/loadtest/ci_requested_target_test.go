package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIRequestedASameStreamTargetBoundsLaterKVGapExclusions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		evidence         string
		captureOffset    time.Duration
		emptyTarget      bool
		targetAhead      uint64
		laterTargetAhead uint64
		nextAhead        uint64
		excluded         bool
	}{
		{name: "same_stream_target_at_the_horizon", nextAhead: 2},
		{name: "an_empty_stream_target_of_zero_still_caps_later_holes", emptyTarget: true, nextAhead: 2},
		{name: "multiple_eligible_targets_use_the_tightest_cap", nextAhead: 2, laterTargetAhead: 2},
		{name: "a_pre_horizon_tighter_target_does_not_narrow_a_later_eligible_target", captureOffset: -time.Nanosecond, nextAhead: 2, laterTargetAhead: 2, excluded: true},
		{name: "a_target_sampled_before_the_horizon_cannot_cap_it", captureOffset: -time.Nanosecond, nextAhead: 2, excluded: true},
		{name: "a_missing_target_observer_is_not_a_wrapper_target", evidence: "missing", nextAhead: 2, excluded: true},
		{name: "a_legacy_target_has_no_stream_identity", evidence: "legacy", nextAhead: 2, excluded: true},
		{name: "a_zero_target_identity_is_unknown", evidence: "zero", nextAhead: 2, excluded: true},
		{name: "a_target_from_another_stream_cannot_cap_this_one", evidence: "mismatched", nextAhead: 2, excluded: true},
		{name: "conflicting_target_observers_supply_no_cap", evidence: "ambiguous", nextAhead: 2, excluded: true},
		{name: "a_failed_actual_target_read_supplies_no_cap", evidence: "failed", nextAhead: 2, excluded: true},
		{name: "a_damaged_target_KV_prefix_supplies_no_cap", evidence: "damaged_kv", nextAhead: 2, excluded: true},
		{name: "a_nonextending_target_KV_prefix_supplies_no_cap", evidence: "nonextending_kv", nextAhead: 2, excluded: true},
		{name: "the_target_run_record_must_verify_on_its_own", evidence: "damaged_record", nextAhead: 2, excluded: true},
		{name: "the_target_run_record_must_name_the_same_stream", evidence: "mismatched_record", nextAhead: 2, excluded: true},
		{name: "a_terminal_candidate_record_failure_supplies_no_cap", evidence: "candidate_terminal_record", nextAhead: 2, excluded: true},
		{name: "a_candidate_record_stalled_at_the_horizon_supplies_no_cap", evidence: "candidate_stall_at_horizon", nextAhead: 2, excluded: true},
		{name: "a_candidate_record_stalled_before_the_horizon_supplies_no_cap", evidence: "candidate_stall_before_horizon", nextAhead: 2, excluded: true},
		{name: "the_candidate_identity_prefix_must_not_conflict", evidence: "conflicting_candidate_record", nextAhead: 2, excluded: true},
		{name: "a_hole_straddling_the_target_remains_conservative", targetAhead: 2, nextAhead: 4, excluded: true},
		{name: "a_hole_below_the_target_remains_conservative", targetAhead: 2, nextAhead: 2, excluded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const stood = crColdArrivalBase + 95
			e := crSmallEvidence("fixed")
			k, horizon := e.run.Cold.SignalAt, e.run.ObservationEnd
			written := k.Add(3 * time.Minute)
			request := e.request(stood, written)
			e.endBefore(horizon.Add(-time.Minute))
			dir := e.write(t)
			file, err := os.Create(filepath.Join(dir, crFileKV))
			if err != nil {
				t.Fatal(err)
			}
			out := newCrJSONL(file.Name(), file, file)
			t.Cleanup(func() { _ = out.close() })
			out.now = func() time.Time { return horizon.Add(-2 * time.Second) }
			wantTarget := request + row.targetAhead
			if row.emptyTarget {
				wantTarget = 0
			}
			observer := crKVFed(t, wantTarget, out, nil, nil)
			identity := observer.stream.CachedInfo().Created.UnixNano()
			if identity <= 0 {
				t.Fatalf("the real target stream has no positive Created identity: %d", identity)
			}
			e.run.KVIdentity = identity
			for i := range e.kv {
				if rec := e.kv[i].Rec; rec != nil && rec.VerifiedStream == crFixtureStream {
					copied := *rec
					copied.VerifiedStream = identity
					e.kv[i].Rec = &copied
				}
			}
			kv, _ := e.sorted()
			for _, entry := range kv {
				observer.send(crObserved{seq: entry.Rev, stored: entry.T, line: entry})
			}
			crWritten(t, observer, request)
			e.seal(t, dir)
			established := crJudged(t, dir)
			before := crEntryOf(t, established.Cold, crKeyVerify, stood)
			if before.Outcome != "unanswered" || !before.Fails || !before.PastBound || !before.Stands || !before.Final || len(before.Excluded) != 0 {
				t.Fatalf("earlier cold entry %+v; the request's ten minutes ended before the intact tick, so its failure must already stand", before)
			}

			capture := horizon.Add(row.captureOffset)
			record := crRunAt(e.run, capture)
			if row.evidence == "mismatched_record" {
				record.KVIdentity++
			}
			crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: capture, Record: &record}})
			sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
			if err != nil {
				t.Fatal(err)
			}
			sealer.now = func() time.Time { return capture }
			at, release := sealer.stamp()
			deadline := time.Now().Add(time.Second)
			if row.evidence == "failed" {
				deadline = time.Now().Add(-time.Second)
			}
			observed := observer.snapshot(at, deadline, false)
			if row.evidence == "failed" {
				if observed.Error == "" {
					t.Fatal("the expired actual stream.Info read unexpectedly supplied a target")
				}
			} else if observed.Error != "" || observed.TargetSeq != wantTarget || observed.WrittenSeq != request {
				t.Fatalf("actual producer snapshot %+v; want target %d and written request revision %d", observed, wantTarget, request)
			}
			producer, err := crSealAt(sealer, crSealKindTick, at, append([]crBoundaryObserver{observed}, e.tick(dir, at)[1:]...), "")
			release()
			if err != nil {
				t.Fatal(err)
			}
			if row.evidence == "mismatched_record" {
				record = crRunAt(e.run, horizon)
				crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: horizon, Record: &record}})
			}

			after := crKVEntry{Rev: request + row.nextAhead, T: horizon.Add(5 * time.Second), Op: "put", Kind: crKeyOther, Key: "after-horizon"}
			observer.send(crObserved{seq: after.Rev, stored: after.T, line: after})
			crWritten(t, observer, after.Rev)
			if row.laterTargetAhead > 0 {
				js, err := jetstream.New(observer.conn, testnats.RequestTimeout(t))
				if err != nil {
					t.Fatalf("JetStream: %v", err)
				}
				ctx := testnats.Context(t)
				for range row.laterTargetAhead {
					crPublish(t, ctx, js, "kv.more")
				}
				laterAt := horizon.Add(7 * time.Second)
				laterRecord := crRunAt(e.run, laterAt)
				crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: laterAt, Record: &laterRecord}})
				laterSealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
				if err != nil {
					t.Fatal(err)
				}
				laterSealer.now = func() time.Time { return laterAt }
				lat, lrel := laterSealer.stamp()
				laterObserved := observer.snapshot(lat, time.Now().Add(time.Second), false)
				if laterObserved.Error != "" || laterObserved.TargetSeq != request+row.laterTargetAhead || laterObserved.WrittenSeq != after.Rev {
					lrel()
					t.Fatalf("later producer snapshot %+v; want target %d and written revision %d", laterObserved, request+row.laterTargetAhead, after.Rev)
				}
				if _, err := crSealAt(laterSealer, crSealKindExit, lat, append([]crBoundaryObserver{laterObserved}, e.tick(dir, lat)[1:]...), ""); err != nil {
					lrel()
					t.Fatal(err)
				}
				lrel()
			}
			switch row.evidence {
			case "conflicting_candidate_record":
				conflict := crRunAt(e.run, horizon.Add(6*time.Second))
				conflict.KVIdentity++
				restored := crRunAt(e.run, horizon.Add(7*time.Second))
				crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{
					{T: horizon.Add(6 * time.Second), Record: &conflict},
					{T: horizon.Add(7 * time.Second), Record: &restored},
				})
				rows, _ := crStallRecordSave(t, dir, horizon.Add(8*time.Second))
				candidateSealer, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
				if err != nil {
					t.Fatal(err)
				}
				candidateSealer.now = func() time.Time { return horizon.Add(40 * time.Second) }
				if _, err := crSealAt(candidateSealer, crSealKindExit, horizon.Add(8*time.Second), e.tick(dir, horizon.Add(8*time.Second)), ""); err != nil {
					t.Fatal(err)
				}
			case "candidate_terminal_record", "candidate_stall_at_horizon", "candidate_stall_before_horizon":
				failedAt := horizon
				var rows *crJSONL
				terminal := row.evidence == "candidate_terminal_record"
				if terminal {
					path := filepath.Join(dir, crFileRecord)
					saved := crRowsIn[crRecordRow](t, path)
					file, err := os.Create(path)
					if err != nil {
						t.Fatal(err)
					}
					rows = newCrJSONL(path, file, &crFailingFile{w: file, fail: func(line []byte) bool {
						return strings.Contains(string(line), "terminal_save")
					}})
					t.Cleanup(func() { _ = rows.close() })
					rows.now = func() time.Time { return horizon.Add(7 * time.Second) }
					for _, record := range saved {
						rows.write(func(time.Time) any { return record })
					}
					failedAt = horizon.Add(8 * time.Second)
					rows.now = func() time.Time { return failedAt }
					rows.write(func(at time.Time) any {
						return crRecordRow{T: at, Record: &crRunRecord{Mode: "terminal_save"}}
					})
				} else {
					if row.evidence == "candidate_stall_before_horizon" {
						failedAt = failedAt.Add(-time.Nanosecond)
					}
					rows, _ = crStallRecordSave(t, dir, failedAt)
				}
				faultSealer, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
				if err != nil {
					t.Fatal(err)
				}
				faultSealer.now = func() time.Time { return horizon.Add(40 * time.Second) }
				faulted, err := crSealAt(faultSealer, crSealKindExit, horizon.Add(8*time.Second), e.tick(dir, horizon.Add(8*time.Second)), "")
				if err != nil {
					t.Fatal(err)
				}
				if src := faulted.source(crFileRecord); src.Error == "" || src.Stalled == terminal || !src.Failed.Equal(failedAt) {
					t.Fatalf("candidate record source %+v; want terminal=%t at %s", src, terminal, crTimeText(failedAt))
				}
			}
			final, err := crSealFinal(dir, horizon.Add(10*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			producerPath := filepath.Join(dir, crSealDir, crSealName(producer.Number, producer.Kind))
			switch row.evidence {
			case "missing", "legacy", "zero", "mismatched", "ambiguous", "damaged_kv", "damaged_record":
				crTargetSealWire(t, producerPath, func(fields map[string]json.RawMessage) {
					var observers []map[string]json.RawMessage
					if err := json.Unmarshal(fields["observers"], &observers); err != nil {
						t.Fatal(err)
					}
					switch row.evidence {
					case "missing":
						observers = observers[1:]
					case "legacy":
						delete(observers[0], "target_stream_created")
					case "zero":
						observers[0]["target_stream_created"] = json.RawMessage("0")
					case "mismatched":
						observers[0]["target_stream_created"] = crMarshal(t, identity+1)
					case "ambiguous":
						other := make(map[string]json.RawMessage, len(observers[0]))
						for key, value := range observers[0] {
							other[key] = value
						}
						other["target_stream_created"] = crMarshal(t, identity+1)
						observers = append(observers, other)
					}
					fields["observers"] = crMarshal(t, observers)
					if row.evidence == "damaged_kv" || row.evidence == "damaged_record" {
						var sources []crSealedSource
						if err := json.Unmarshal(fields["sources"], &sources); err != nil {
							t.Fatal(err)
						}
						file := crFileKV
						if row.evidence == "damaged_record" {
							file = crFileRecord
						}
						i := slices.IndexFunc(sources, func(src crSealedSource) bool { return src.File == file })
						if i < 0 {
							t.Fatalf("the producer seal has no %s source", file)
						}
						sources[i].SHA256 = strings.Repeat("0", 64)
						fields["sources"] = crMarshal(t, sources)
					}
				})
			case "nonextending_kv":
				path := filepath.Join(dir, crFileKV)
				entries := crRowsIn[crKVEntry](t, path)
				entries[0].Bytes++
				crWriteRows(t, path, entries)
				crTargetSealWire(t, filepath.Join(dir, crSealDir, crSealName(final.Number, final.Kind)), func(fields map[string]json.RawMessage) {
					var sources []crSealedSource
					if err := json.Unmarshal(fields["sources"], &sources); err != nil {
						t.Fatal(err)
					}
					i := slices.IndexFunc(sources, func(src crSealedSource) bool { return src.File == crFileKV })
					if i < 0 {
						t.Fatal("the final seal has no KV source")
					}
					sources[i] = newCrFileHash().seal(path, crFileKV, final.At)
					fields["sources"] = crMarshal(t, sources)
				})
			}

			seals, problems := crReadSeals(dir)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			reader := newCrSealReader(dir, seals)
			eligible, ok := crKVAt(reader.at(&seals[len(seals)-1], horizon).observers)
			if !ok {
				t.Fatal("the wrapper final has no KV observer")
			}
			gapProblem := slices.ContainsFunc(eligible.problems(horizon), func(problem string) bool {
				return strings.Contains(problem, "recorded gaps=")
			})
			if gapProblem != row.excluded {
				t.Errorf("phase KV observer problems %q; want phase-eligible gap problem %t, matching request exclusion eligibility", eligible.problems(horizon), row.excluded)
			}

			j := crJudged(t, dir)
			entry := crEntryOf(t, j.Cold, crKeyVerify, stood)
			if entry.Outcome != "unanswered" || !entry.Fails || !entry.PastBound || entry.Episode != 1 || !entry.Written.Equal(written) || !entry.AnsweredAt.IsZero() {
				t.Errorf("cold entry %+v; target provenance changes only exclusion eligibility, not the actual unanswered request", entry)
			}
			if crExcludedBy(entry, "KV observer gap") != row.excluded || entry.Stands == row.excluded || entry.Final == row.excluded {
				t.Errorf("cold entry %+v; target %d sampled at %s, horizon %s, later missing revisions %d through %d: want conservative gap exclusion %t", entry, observed.TargetSeq, crTimeText(at), crTimeText(horizon), request+1, after.Rev-1, row.excluded)
			}
			if !row.excluded && len(entry.Excluded) != 0 {
				t.Errorf("cold entry %+v; a verified same-stream target at H proves every missing revision is wholly above its target, so no later gap may erase the established failure", entry)
			}
			if j.Cold.VerifyEpisodes != 2 || j.Cold.VerifyFailures != 1 || j.Cold.ReadRequests != 1 || j.Cold.VerifyUnansweredAtEnd != 1 {
				t.Errorf("cold census: verify=%d failed=%d unanswered=%d reads=%d; want the unchanged two verify episodes, one unanswered failure, and one read request", j.Cold.VerifyEpisodes, j.Cold.VerifyFailures, j.Cold.VerifyUnansweredAtEnd, j.Cold.ReadRequests)
			}
			if !j.Cold.End.Equal(horizon) || j.OK || j.Cold.OK || len(j.Cold.Invalid) == 0 || !slices.ContainsFunc(j.Reasons, func(reason string) bool { return strings.Contains(reason, "no O seal") }) {
				t.Errorf("arm %s (OK %t), cold %s (OK %t) at %s, invalid %q, reasons %q; preserving a failure changes neither O nor the invalid arm's pass/control qualification", j.Verdict, j.OK, j.Cold.Verdict, j.Cold.OK, crTimeText(j.Cold.End), j.Cold.Invalid, j.Reasons)
			}
		})
	}
}

func TestCIRequestedAPostOMarkerStallKeepsAHealthyTargetCap(t *testing.T) {
	t.Parallel()
	const stood = crColdArrivalBase + 96
	e := crSmallEvidence("fixed")
	k, horizon := e.run.Cold.SignalAt, e.run.ObservationEnd
	written := horizon.Add(-crAnswerBound - 40*time.Second)
	request := e.request(stood, written)
	dir := e.write(t)
	file, err := os.Create(filepath.Join(dir, crFileKV))
	if err != nil {
		t.Fatal(err)
	}
	out := newCrJSONL(file.Name(), file, file)
	t.Cleanup(func() { _ = out.close() })
	out.now = func() time.Time { return horizon.Add(-2 * time.Second) }
	observer := crKVFed(t, request, out, nil, nil)
	identity := observer.stream.CachedInfo().Created.UnixNano()
	if identity <= 0 {
		t.Fatalf("the actual target stream has no positive Created identity: %d", identity)
	}
	e.run.KVIdentity = identity
	for i := range e.kv {
		if rec := e.kv[i].Rec; rec != nil && rec.VerifiedStream == crFixtureStream {
			copied := *rec
			copied.VerifiedStream = identity
			e.kv[i].Rec = &copied
		}
	}
	kv, notes := e.sorted()
	for _, row := range kv {
		observer.send(crObserved{seq: row.Rev, stored: row.T, line: row})
	}
	crWritten(t, observer, request)

	js, err := jetstream.New(observer.conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: crTestNotes, Subjects: []string{crSettlementSubjects()}, FirstSeq: notes[len(notes)-1].Seq, Storage: jetstream.FileStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	noteTarget := crPublish(t, ctx, js, strings.ReplaceAll(crSettlementSubjects(), "*", "1"))
	noteFile, err := os.Create(filepath.Join(dir, crFileNotifications))
	if err != nil {
		t.Fatal(err)
	}
	noteOut := newCrJSONL(noteFile.Name(), noteFile, noteFile)
	t.Cleanup(func() { _ = noteOut.close() })
	noteOut.now = out.now
	noteObserver := newCrStreamObserver("notifications", stream, false, noteOut, nil, nil)
	noteObserver.conn, noteObserver.filter = observer.conn, crSettlementSubjects()
	t.Cleanup(func() {
		noteObserver.closeChannel()
		<-noteObserver.done
	})
	for _, note := range notes {
		noteObserver.send(crObserved{seq: note.Seq, stored: note.T, line: note})
	}
	crWritten(t, noteObserver, noteTarget)
	e.coldObservers = crObserve(horizon, time.Now().Add(time.Second), []*crStreamObserver{observer, noteObserver}, true)
	for _, observed := range e.coldObservers {
		if observed.Error != "" || !observed.covers(horizon) {
			t.Fatalf("O observer %+v; want a healthy actual target read and complete output", observed)
		}
	}
	e.seal(t, dir)
	producer, _ := crSealOf(t, dir, crSealKindCold)
	if target, created, ok := crKVTarget(&producer, horizon); !ok || target != request || created != identity {
		t.Fatalf("O target=%d identity=%d eligible=%t; want revision %d and identity %d", target, created, ok, request, identity)
	}
	established := crJudged(t, dir)
	before := crEntryOf(t, established.Cold, crKeyVerify, stood)
	if before.Outcome != "unanswered" || !before.Fails || !before.PastBound || !before.Stands || !before.Final || len(before.Excluded) != 0 {
		t.Fatalf("O entry %+v; the unanswered request's deadline is O-40s in complete evidence", before)
	}
	crRequireVerdict(t, established, "FIXED_FAIL")

	for _, want := range []uint64{request + 1, request + 2} {
		if got := crPublish(t, ctx, js, "kv.after-o"); got != want {
			t.Fatalf("post-O stream revision %d, want %d", got, want)
		}
	}
	exitAt := time.Now().UTC().Add(time.Second)
	out.now = func() time.Time { return exitAt.Add(-2 * time.Millisecond) }
	after := crKVEntry{Rev: request + 2, T: horizon.Add(5 * time.Second), Op: "put", Kind: crKeyOther, Key: "after-o"}
	observer.send(crObserved{seq: after.Rev, stored: after.T, line: after})
	crWritten(t, observer, after.Rev)

	recordPath := filepath.Join(dir, crFileRecord)
	saved := crRowsIn[crRecordRow](t, recordPath)
	rows, entered, release := crStalledWriter(t, recordPath, `"t":"`+exitAt.Format(time.RFC3339Nano)+`"`)
	rows.now = func() time.Time { return exitAt.Add(-time.Millisecond) }
	for _, record := range saved {
		rows.write(func(time.Time) any { return record })
	}
	rows.now = func() time.Time { return exitAt }
	marked, done := make(chan time.Time, 1), make(chan struct{})
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the post-O exit marker to finish", done)
		_ = rows.close()
	})
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out, crFileNotifications: noteOut, crFileRecord: rows})
	if err != nil {
		t.Fatal(err)
	}
	sealer.bound = 300 * time.Millisecond
	stamp := true
	pending := false
	sealer.now = func() time.Time {
		if stamp {
			stamp = false
			return exitAt
		}
		if !pending {
			testwait.Receive(t, "the actual exit marker to enter its write", entered)
			pending = true
		}
		return exitAt.Add(sealer.bound + time.Millisecond)
	}
	exit, err := sealer.boundary(crSealKindExit, []*crStreamObserver{observer, noteObserver}, func(at time.Time) {
		defer close(done)
		marked <- at
		record := crRunAt(e.run, at)
		record.Ended = at
		rows.writeAt(at, func(time.Time) any { return crRecordRow{T: at, Record: &record} })
	}, "")
	if err == nil {
		t.Fatal("the actual exit boundary returned no error for its stalled marker")
	}
	if at := testwait.Receive(t, "the actual exit marker to receive its stamp", marked); !at.Equal(exitAt) {
		t.Fatalf("exit marker stamp %s, want %s", at, exitAt)
	}
	src, prior := exit.source(crFileRecord), producer.source(crFileRecord)
	if !src.Stalled || src.Error == "" || !src.Failed.Equal(exitAt) || !src.Failed.After(horizon) ||
		src.Bytes != prior.Bytes || src.Lines != prior.Lines || src.SHA256 != prior.SHA256 {
		t.Fatalf("exit record source %+v, O record source %+v; only the new post-O marker may be pending", src, prior)
	}
	if state := rows.reached(crWholeCut.At); state.Error != "" || !state.writing || !state.stamp.Equal(exitAt) {
		t.Fatalf("live record state %+v; the capture-local stall must not be a terminal writer failure", state)
	}
	for _, observed := range exit.Observers {
		if observed.Error != "" || !observed.covers(exitAt) {
			t.Fatalf("exit observer %+v; only the record marker may stall", observed)
		}
	}
	if got := exit.source(crFileKV); got.Error != "" || got.Bytes <= producer.source(crFileKV).Bytes {
		t.Fatalf("exit KV source %+v; want an intact extension of O's complete prefix", got)
	}
	seals, problems := crReadSeals(dir)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	if last := seals[len(seals)-1]; last.Number != exit.Number || last.Kind != crSealKindExit {
		t.Fatalf("last seal %+v; want the actual exit, without a wrapper final", last)
	}
	reader := newCrSealReader(dir, seals)
	complete, ok := crWitnessRows(reader, &exit, time.Time{}, crFileRecord, crRecordKept)
	if !ok {
		t.Fatal("the exit's complete record prefix does not verify")
	}
	completed := false
	for _, row := range complete {
		if row.Record == nil {
			continue
		}
		if row.Record.KVIdentity != identity {
			t.Fatalf("complete identity prefix contains %d, want only %d", row.Record.KVIdentity, identity)
		}
		completed = completed || row.T.Equal(horizon) && row.Record.Completed && row.Record.ObservationEnd.Equal(horizon)
	}
	if !completed {
		t.Fatal("the complete prefix lost O's Completed marker")
	}
	view := reader.at(&exit, horizon)
	eligible, ok := crKVAt(view.observers)
	if !ok {
		t.Fatal("the selected exit has no phase KV observer")
	}
	if slices.ContainsFunc(view.kv, func(row crKVEntry) bool { return row.Rev > request || row.T.After(horizon) }) {
		t.Fatal("the target cap admitted post-O KV rows into the phase")
	}
	if gapProblem := slices.ContainsFunc(eligible.problems(horizon), func(problem string) bool {
		return strings.Contains(problem, "recorded gaps=")
	}); gapProblem {
		t.Errorf("phase KV observer problems %q; O's healthy target R=%d makes the sole hole R+1 ineligible", eligible.problems(horizon), request)
	}
	j := crJudged(t, dir)
	entry := crEntryOf(t, j.Cold, crKeyVerify, stood)
	if entry.Outcome != "unanswered" || !entry.Fails || !entry.PastBound || entry.Episode != 1 ||
		!entry.Written.Equal(written) || !entry.AnsweredAt.IsZero() {
		t.Errorf("cold entry %+v; target provenance must not change the unanswered request", entry)
	}
	episode := slices.IndexFunc(j.Cold.Verify, func(ep *crVerifyEpisode) bool { return ep.Key == "verify."+crFixtureKey(stood) })
	if episode < 0 || !slices.ContainsFunc(j.Cold.Verify[episode].Requests, func(revision crRevision) bool {
		return revision.Rev == request
	}) {
		t.Errorf("cold verify evidence %+v; the original request revision %d must remain recorded", j.Cold.Verify, request)
	}
	if !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("cold entry %+v; the intact O target and complete identity prefix must preserve the established failure despite the later marker's local stall", entry)
	}
	if j.Verdict != "FIXED_FAIL" || j.OK || j.Cold.Verdict != "FAIL" || j.Cold.OK {
		t.Errorf("arm %s (OK %t), cold %s (OK %t); want the established failure, never a pass", j.Verdict, j.OK, j.Cold.Verdict, j.Cold.OK)
	}
	if j.Cold.VerifyEpisodes != 2 || j.Cold.VerifyFailures != 1 || j.Cold.ReadRequests != 1 || j.Cold.VerifyUnansweredAtEnd != 1 ||
		j.VerifyEpisodes != established.VerifyEpisodes || j.VerifyFailures != established.VerifyFailures || j.ReadRequests != established.ReadRequests {
		t.Errorf("cold census verify=%d failed=%d unanswered=%d reads=%d; the cap must change no request census", j.Cold.VerifyEpisodes, j.Cold.VerifyFailures, j.Cold.VerifyUnansweredAtEnd, j.Cold.ReadRequests)
	}
	if !j.End.Equal(horizon) || !j.Cold.End.Equal(horizon) || !j.ColdSignal.SignalAt.Equal(k) || !j.WarmEnd.Equal(established.WarmEnd) ||
		!view.run.Completed || !view.run.ObservationEnd.Equal(horizon) || !view.run.Cold.SignalAt.Equal(k) {
		t.Errorf("arm O=%s, cold O=%s, K=%s, selected record %+v; the cap must change neither K nor O", crTimeText(j.End), crTimeText(j.Cold.End), crTimeText(j.ColdSignal.SignalAt), view.run)
	}
}

func crTargetSealWire(t *testing.T, path string, change func(map[string]json.RawMessage)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	change(fields)
	if err := crWriteJSON(path, fields); err != nil {
		t.Fatal(err)
	}
}
