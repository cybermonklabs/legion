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
