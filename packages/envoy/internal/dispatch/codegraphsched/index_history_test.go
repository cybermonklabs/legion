package codegraphsched

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestRegionalIndexVerification(t *testing.T) {
	for _, name := range []string{"matching", "conflicting", "wrong-sequence", "wrong-run", "wrong-target", "other-region", "other-bucket", "renamed-repo"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			first := f.latest()
			// The first run ends with no entry before the push, so the push's run starts (a due
			// mark leaves an open run to its end, ruling 213 item 1).
			f.ports.finish(t, first, skippedBoth())
			f.push(commitB)
			f.tick()
			second := f.latest()
			if first.RunSequence != 1 || second.RunSequence != 2 || first.RunID == second.RunID {
				t.Fatalf("want distinct issued sequences 1 and 2, got %+v and %+v", first, second)
			}
			address := Chain{ID: first.ChainID, Source: first.Source, Engine: first.Engine}
			observation := IndexObservation{Bucket: "fixture-west", Entries: []codegraphbases.Entry{
				{RunSequence: 1, Run: first.RunID, Commit: first.Target},
				{RunSequence: 2, Run: second.RunID, Commit: second.Target},
			}}
			regional := regionalIndexHistory{{&observation}, nil}
			if name == "matching" || name == "other-region" || name == "other-bucket" || name == "renamed-repo" {
				_, err := f.scheduler().checkSequenceHistory(f.ctx, address, regional)
				requireOK(t, err)
				if got := testIndexWatermark(t, f, address, indexRegions[0], observation.Bucket); got != 2 {
					t.Fatalf("region's verified watermark = %d, want 2", got)
				}
				f.restart()
			}
			switch name {
			case "matching":
				observation.Entries = observation.Entries[:1]
				_, err := f.scheduler().checkSequenceHistory(f.ctx, address, regional)
				requireOK(t, err)
				if got := testIndexWatermark(t, f, address, indexRegions[0], observation.Bucket); got != 2 {
					t.Fatalf("reading a lower verified sequence after restart regressed the watermark to %d", got)
				}
				return
			case "conflicting":
				observation.ConflictingSequences = true
				_, err := f.scheduler().checkSequenceHistory(f.ctx, address, regional)
				requireOK(t, err)
				if got := testIndexWatermark(t, f, address, indexRegions[0], observation.Bucket); got != 0 {
					t.Fatalf("structurally conflicting history advanced its watermark to %d", got)
				}
				return
			case "wrong-sequence":
				observation.Entries = observation.Entries[:1]
				observation.Entries[0].RunSequence = second.RunSequence
			case "wrong-run":
				observation.Entries[0].Run = second.RunID
			case "wrong-target":
				observation.Entries[0].Commit = second.Target
			case "other-region":
				regional = regionalIndexHistory{nil, {&observation}}
				observation.Entries[0].Run = second.RunID
			case "other-bucket":
				observation.Bucket = "fixture-west-replacement"
				observation.Entries[0].Run = second.RunID
			case "renamed-repo":
				address.Source.Repo = "github.com/example/renamed"
				requireOK(t, f.admin.AddSource(f.ctx, address.Source))
			}
			region := indexRegions[0]
			if regional[1] != nil {
				region = indexRegions[1]
			}
			if _, err := f.scheduler().checkSequenceHistory(f.ctx, address, regional); err == nil || !strings.Contains(err.Error(), sequenceHistoryLost) {
				t.Fatalf("want a durable %s halt for %s, got %v", sequenceHistoryLost, name, err)
			}
			var reason string
			requireOK(t, f.db.QueryRow(f.ctx, `select last_error from codegraph_chains where test = $1 and chain_id = $2`,
				address.Source.Test, address.ID).Scan(&reason))
			if reason != sequenceHistoryLost || !slices.Equal(f.ports.failures, []string{sequenceHistoryLost}) {
				t.Fatalf("mismatch reason = %q, alerts = %v", reason, f.ports.failures)
			}
			if got := testIndexWatermark(t, f, address, region, observation.Bucket); got != 0 {
				t.Fatalf("unverified index at %s/%s advanced its watermark to %d", region, observation.Bucket, got)
			}
		})
	}
}

func TestRetiredRegionalIndexVerification(t *testing.T) {
	for _, name := range []string{"matching", "wrong-run", "wrong-target"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			first := f.latest()
			f.ports.publish(t, first)
			f.push(commitB)
			f.tick()
			second := f.latest()
			if first.RunSequence != 1 || second.RunSequence != 2 || first.RunID == second.RunID || first.Target == second.Target {
				t.Fatalf("need different issued runs and targets at sequences 1 and 2, got %+v and %+v", first, second)
			}
			const west, bucket = "us-west1", "fixture-us-west1"
			chain := Chain{ID: second.ChainID, Source: second.Source, Engine: second.Engine}
			if got := testIndexWatermark(t, f, chain, west, bucket); got != 1 {
				t.Fatalf("first publication left the West watermark at %d, want 1", got)
			}

			run, target := second.RunID, second.Target
			switch name {
			case "wrong-run":
				run = first.RunID
			case "wrong-target":
				target = first.Target
			}
			var retired codegraphbases.RetiredEntry
			requireOK(t, jsonv2.Unmarshal(fmt.Appendf(nil, `{
				"generation":"76666666-6666-4666-8666-666666666666",
				"runSequence":2,"leftAt":"2000-01-01T00:00:00Z","run":%q,"commit":%q
			}`, run, target), &retired))
			f.ports.finish(t, second, &Result{Outcome: "source", Buckets: map[string]BucketResult{
				west: {ObservedIndex: &IndexObservation{Bucket: bucket, Retired: []codegraphbases.RetiredEntry{retired}}},
			}})
			f.restart()
			err := f.scheduler().Tick(f.ctx)
			var state, reason string
			requireOK(t, f.db.QueryRow(f.ctx, `select state, last_error from codegraph_chains where not test and chain_id = $1`,
				chain.ID).Scan(&state, &reason))
			watermark := testIndexWatermark(t, f, chain, west, bucket)
			if name == "matching" {
				if err != nil || reason != "" || len(f.ports.failures) != 0 || watermark != 2 {
					t.Fatalf("matching retired identity did not verify: watermark=%d state=%q reason=%q alerts=%v error=%v",
						watermark, state, reason, f.ports.failures, err)
				}
				return
			}
			if !errors.Is(err, errIndexHistoryMismatch) || state != "failing" || reason != "sequence-history-lost" ||
				!slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) || watermark != 1 {
				t.Fatalf("retired identity mismatch must halt and keep watermark 1: watermark=%d state=%q reason=%q alerts=%v error=%v",
					watermark, state, reason, f.ports.failures, err)
			}
		})
	}
}

func TestRegionalIndexVerificationRollsBack(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	f.tick()
	request := f.latest()
	address := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
	entries := []codegraphbases.Entry{{RunSequence: request.RunSequence, Run: request.RunID, Commit: request.Target}}
	const west, central = "fixture-west", "fixture-central"
	observations := regionalIndexHistory{{{Bucket: west, Entries: entries}}, {{Bucket: central, Entries: entries}}}
	_, err := f.db.Exec(f.ctx, `create function reject_central_verification() returns trigger language plpgsql as $$
		begin
			raise exception 'fixture rejected Central verification';
		end $$;
		create trigger reject_central_verification before insert or update on codegraph_index_watermarks
		for each row when (new.region = 'us-central1') execute function reject_central_verification();`)
	requireOK(t, err)
	if _, err := f.scheduler().checkSequenceHistory(f.ctx, address, observations); err == nil || !strings.Contains(err.Error(), "fixture rejected Central verification") {
		t.Fatalf("wanted the rejected watermark write, got %v", err)
	}
	for i, bucket := range []string{west, central} {
		if got := testIndexWatermark(t, f, address, indexRegions[i], bucket); got != 0 {
			t.Fatalf("failed verification left region %s at watermark %d", indexRegions[i], got)
		}
	}
	_, err = f.db.Exec(f.ctx, `drop trigger reject_central_verification on codegraph_index_watermarks`)
	requireOK(t, err)
	_, err = f.scheduler().checkSequenceHistory(f.ctx, address, observations)
	requireOK(t, err)
	for i, bucket := range []string{west, central} {
		if got := testIndexWatermark(t, f, address, indexRegions[i], bucket); got != request.RunSequence {
			t.Fatalf("successful retry left region %s at watermark %d, want %d", indexRegions[i], got, request.RunSequence)
		}
	}
}

func TestBootstrapRegionalIndexWatermarks(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	var id string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where not test`).Scan(&id))
	f.ports.retired[0] = []Entry{{Generation: "fixture-retired-west", RunSequence: 7}}
	f.ports.seedReceipts[0] = map[string]string{"fixture-west/seed-receipt": "fixture-retired-west"}
	f.ports.indexes[id] = &[2][]Entry{{}, {{Generation: "fixture-seed-central", Commit: commitB, RunSequence: 12}}}
	f.tick()
	request := f.latest()
	if request.ChainID != id || request.RunSequence != 13 || request.Predecessor != "fixture-seed-central" {
		t.Fatalf("first run did not follow the regional seed floor: %+v", request)
	}
	address := Chain{ID: id, Source: request.Source, Engine: request.Engine}
	for i, want := range []int64{7, 12} {
		if got := testIndexWatermark(t, f, address, indexRegions[i], "fixture-"+indexRegions[i]); got != want {
			t.Fatalf("bootstrap watermark for %s = %d, want %d", indexRegions[i], got, want)
		}
	}
}

func TestInitializerSettlementCommitsRegionalHistory(t *testing.T) {
	f, initializer := startHistoryInitializer(t)
	seedInitializationHistory(f, initializer.ChainID)
	_, err := f.db.Exec(f.ctx, `create function reject_central_bootstrap() returns trigger language plpgsql as $$
		begin
			raise exception 'fixture rejected Central bootstrap commit';
		end $$;
		create constraint trigger reject_central_bootstrap after insert or update on codegraph_index_watermarks
		deferrable initially deferred for each row when (new.test and new.region = 'us-central1')
		execute function reject_central_bootstrap();`)
	requireOK(t, err)
	finishHistoryInitializer(t, f, initializer)
	err = f.scheduler().Tick(f.ctx)
	if err == nil || !strings.Contains(err.Error(), "fixture rejected Central bootstrap commit") {
		t.Fatalf("deferred Central watermark rejection did not reach commit: %v", err)
	}
	if got := readInitializerHistory(t, f, initializer.ChainID); got != (initializerHistoryState{}) {
		t.Fatalf("failed bootstrap commit exposed partial initialization: %+v", got)
	}

	_, err = f.db.Exec(f.ctx, `drop trigger reject_central_bootstrap on codegraph_index_watermarks`)
	requireOK(t, err)
	rejectFirstHistoryAllocation(t, f)
	f.restart()
	err = f.scheduler().Tick(f.ctx)
	if err == nil || !strings.Contains(err.Error(), "fixture rejected first normal allocation") {
		t.Fatalf("ordinary allocation control did not fire after bootstrap retry: %v", err)
	}
	want := initializerHistoryState{initialized: true, floor: 57, west: 41, central: 57, watermarks: 2, sameTransaction: true}
	if got := readInitializerHistory(t, f, initializer.ChainID); got != want {
		t.Fatalf("before ordinary allocation, want committed initialization %+v, got %+v", want, got)
	}
	if got := len(f.ports.builds()); got != 0 {
		t.Fatalf("sent %d build Jobs before a normal allocation committed", got)
	}

	_, err = f.db.Exec(f.ctx, `drop trigger reject_first_allocation on codegraph_runs`)
	requireOK(t, err)
	f.restart()
	f.tick()
	builds := f.ports.builds()
	if len(builds) != 1 || builds[0].ChainID != initializer.ChainID || builds[0].RunSequence != 58 ||
		builds[0].Kind != KindUpdate || builds[0].Predecessor != bootstrapWestParent {
		t.Fatalf("first normal allocation did not follow floor 57 with the usable West parent: %+v", builds)
	}
}

func TestEmptyInitializerSettlementFencesUnissuedHistory(t *testing.T) {
	f, initializer := startHistoryInitializer(t)
	rejectFirstHistoryAllocation(t, f)
	finishHistoryInitializer(t, f, initializer)
	err := f.scheduler().Tick(f.ctx)
	if err == nil || !strings.Contains(err.Error(), "fixture rejected first normal allocation") {
		t.Fatalf("empty initializer did not reach the first normal allocation: %v", err)
	}
	want := initializerHistoryState{initialized: true, watermarks: 2, sameTransaction: true}
	if got := readInitializerHistory(t, f, initializer.ChainID); got != want {
		t.Errorf("empty bootstrap did not commit both zero watermarks with the initialization mark before allocation: got %+v, want %+v", got, want)
	}

	_, err = f.db.Exec(f.ctx, `drop trigger reject_first_allocation on codegraph_runs`)
	requireOK(t, err)
	const unissuedGeneration = "78888888-8888-4888-8888-888888888888"
	f.ports.indexes[initializer.ChainID] = &[2][]Entry{
		nil, {{Generation: unissuedGeneration, Commit: commitB, RunSequence: 1}},
	}
	f.ports.indexRuns = map[string]string{unissuedGeneration: "7a222222-2222-4222-8222-222222222222"}
	f.restart()
	err = f.scheduler().Tick(f.ctx)
	var state, reason string
	requireOK(t, f.db.QueryRow(f.ctx, `select state, last_error from codegraph_chains where test and chain_id = $1`,
		initializer.ChainID).Scan(&state, &reason))
	got := readInitializerHistory(t, f, initializer.ChainID)
	if !errors.Is(err, errIndexHistoryMismatch) || state != "failing" || reason != "sequence-history-lost" ||
		!slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) || !got.initialized ||
		got.floor != 0 || got.west != 0 || got.central != 0 || got.watermarks != 2 || got.builds != 0 || len(f.ports.builds()) != 0 {
		t.Fatalf("unissued sequence 1 after empty initialization must halt with both watermarks at zero and no build: history=%+v state=%q reason=%q jobs=%+v alerts=%v error=%v",
			got, state, reason, f.ports.builds(), f.ports.failures, err)
	}
}

func TestInitializerSettlementWaitsForUnjoinedSeedReceipt(t *testing.T) {
	f, initializer := startHistoryInitializer(t)
	seedInitializationHistory(f, initializer.ChainID)
	f.ports.retired[1] = nil
	finishHistoryInitializer(t, f, initializer)
	err := f.scheduler().Tick(f.ctx)
	if got := readInitializerHistory(t, f, initializer.ChainID); got != (initializerHistoryState{}) {
		t.Fatalf("initializer committed before Central's seed receipt could be joined: %+v, tick error=%v", got, err)
	}
}

func TestInitializedChainWithoutSequenceFloorRecovers(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	priorMark := f.now.Add(-time.Hour)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `update codegraph_chains set indexes_initialized_at = $1
		where test returning chain_id::text`, priorMark).Scan(&chainID))
	if got := readInitializerHistory(t, f, chainID); got != (initializerHistoryState{initialized: true}) {
		t.Fatalf("fixture must contain a prior initialization mark with no floor or watermarks: %+v", got)
	}
	seedInitializationHistory(f, chainID)
	f.restart()
	f.ports.blind[1] = true
	f.ports.indexReadErrors[1] = errors.New("fixture denied Central index read")
	err := f.scheduler().Tick(f.ctx)
	if got := readInitializerHistory(t, f, chainID); got != (initializerHistoryState{initialized: true}) {
		t.Fatalf("legacy initialization changed before both regions could supply the floor: %+v, tick error=%v", got, err)
	}
	f.ports.blind[1] = false
	f.tick()
	builds := f.ports.builds()
	got := readInitializerHistory(t, f, chainID)
	var mark time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select indexes_initialized_at from codegraph_chains where test and chain_id = $1`,
		chainID).Scan(&mark))
	if !mark.Equal(priorMark) || !got.initialized || got.floor != 58 || got.west != 41 || got.central != 57 ||
		got.builds != 1 || len(jobsOf(f.ports, KindInitializeIndex, engineA)) != 0 ||
		len(builds) != 1 || builds[0].ChainID != chainID || builds[0].RunSequence != 58 ||
		builds[0].Kind != KindUpdate || builds[0].Predecessor != bootstrapWestParent {
		t.Fatalf("legacy initialization did not resume above its recovered floor: mark=%v (want %v), history=%+v, jobs=%+v",
			mark, priorMark, got, f.ports.created)
	}
}

const bootstrapWestParent = "73333333-3333-4333-8333-333333333333"

func seedInitializationHistory(f *fixture, chainID string) {
	const westWithdrawn = "74444444-4444-4444-8444-444444444444"
	const centralRetired = "75555555-5555-4555-8555-555555555555"
	f.ports.indexes[chainID] = &[2][]Entry{
		{
			{Generation: bootstrapWestParent, Commit: commitB, RunSequence: 7},
			{Generation: westWithdrawn, Commit: commitC, RunSequence: 41},
		},
		nil,
	}
	f.ports.withdrawn[chainID] = &[2][]string{{westWithdrawn}, nil}
	if f.ports.indexRuns == nil {
		f.ports.indexRuns = make(map[string]string)
	}
	f.ports.indexRuns[bootstrapWestParent] = "fixture-" + bootstrapWestParent
	f.ports.indexRuns[westWithdrawn] = "fixture-" + westWithdrawn
	f.ports.seedReceipts[0] = map[string]string{
		"gs://fixture-us-west1/seed-receipts/" + bootstrapWestParent + ".json": bootstrapWestParent,
		"gs://fixture-us-west1/seed-receipts/" + westWithdrawn + ".json":       westWithdrawn,
	}
	f.ports.retired[1] = []Entry{{Generation: centralRetired, RunSequence: 57}}
	f.ports.seedReceipts[1] = map[string]string{"gs://fixture-us-central1/seed-receipts/" + centralRetired + ".json": centralRetired}
}

func startHistoryInitializer(t *testing.T) (*fixture, JobRequest) {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	jobs := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(jobs) != 1 || jobs[0].RunSequence != 0 || len(f.ports.builds()) != 0 {
		t.Fatalf("fixture needs one unsequenced initializer and no builds, got %+v", f.ports.created)
	}
	f.ports.indexMissing[1] = false
	return f, jobs[0]
}

func finishHistoryInitializer(t *testing.T, f *fixture, initializer JobRequest) {
	t.Helper()
	state, err := f.ports.ReadState(f.ctx, Chain{ID: initializer.ChainID, Source: initializer.Source, Engine: initializer.Engine})
	requireOK(t, err)
	f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
		"us-west1":    {Result: "ok", ObservedIndex: state[0].Index},
		"us-central1": {Result: "ok", ObservedIndex: state[1].Index},
	}})
}

func rejectFirstHistoryAllocation(t *testing.T, f *fixture) {
	t.Helper()
	_, err := f.db.Exec(f.ctx, `create function reject_first_allocation() returns trigger language plpgsql as $$
		begin
			raise exception 'fixture rejected first normal allocation';
		end $$;
		create trigger reject_first_allocation before insert on codegraph_runs
		for each row when (new.test and new.kind in ('full', 'update'))
		execute function reject_first_allocation();`)
	requireOK(t, err)
}

type initializerHistoryState struct {
	initialized          bool
	floor, west, central int64
	watermarks, builds   int
	sameTransaction      bool
}

func readInitializerHistory(t *testing.T, f *fixture, chainID string) initializerHistoryState {
	t.Helper()
	var got initializerHistoryState
	requireOK(t, f.db.QueryRow(f.ctx, `select c.indexes_initialized_at is not null, c.last_run_sequence,
		coalesce(w.verified_sequence, 0), coalesce(z.verified_sequence, 0),
		(w.verified_sequence is not null)::integer + (z.verified_sequence is not null)::integer,
		(select count(*) from codegraph_runs r where r.test = c.test and r.chain_id = c.chain_id and r.kind in ('full', 'update')),
		coalesce(c.xmin = w.xmin and c.xmin = z.xmin, false)
		from codegraph_chains c
		left join codegraph_index_watermarks w on w.test = c.test and w.chain_id = c.chain_id
			and w.repo = $2 and w.region = 'us-west1' and w.bucket = 'fixture-us-west1'
		left join codegraph_index_watermarks z on z.test = c.test and z.chain_id = c.chain_id
			and z.repo = $2 and z.region = 'us-central1' and z.bucket = 'fixture-us-central1'
		where c.test and c.chain_id = $1`, chainID, testRepo).Scan(
		&got.initialized, &got.floor, &got.west, &got.central, &got.watermarks, &got.builds, &got.sameTransaction))
	return got
}

func TestRegionalIndexVerificationRecoversExistingSeedFloor(t *testing.T) {
	for _, name := range []string{"both-readable", "central-denied", "central-seed-denied", "unauthenticated-seed"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			var id string
			requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test`).Scan(&id))
			const westSeed = "71111111-1111-4111-8111-111111111111"
			const centralSeed = "72222222-2222-4222-8222-222222222222"
			f.ports.retired[0] = []Entry{{Generation: westSeed, RunSequence: 7}}
			f.ports.indexes[id] = &[2][]Entry{{}, {{Generation: centralSeed, Commit: commitB, RunSequence: 12}}}
			f.ports.indexRuns = map[string]string{centralSeed: "fixture-" + centralSeed}
			f.ports.seedReceipts = SeedReceipts{
				{"fixture-west/seed-receipt": westSeed}, {"fixture-central/seed-receipt": centralSeed},
			}
			f.tick()
			first := f.latest()
			if first.RunSequence != 13 {
				t.Fatalf("fixture needs an initial issued sequence of 13, got %d", first.RunSequence)
			}
			deleted, err := f.db.Exec(f.ctx, `delete from codegraph_index_watermarks where test and chain_id = $1`, id)
			requireOK(t, err)
			if deleted.RowsAffected() != 2 {
				t.Fatalf("fixture expected two bootstrap proofs before simulating an upgrade, removed %d", deleted.RowsAffected())
			}
			f.restart()
			switch name {
			case "central-denied":
				f.ports.blind[1] = true
				f.ports.indexReadErrors[1] = errors.New("fixture denied Central index read")
			case "central-seed-denied":
				f.ports.indexSeedErrors[1] = errors.New("fixture denied Central seed receipt read")
			case "unauthenticated-seed":
				f.ports.seedReceipts[1] = map[string]string{}
			}
			f.ports.finish(t, first, skippedBoth())
			f.push(commitC)
			err = f.scheduler().Tick(f.ctx)
			address := Chain{ID: id, Source: first.Source, Engine: first.Engine}
			if name == "unauthenticated-seed" {
				if !errors.Is(err, errIndexHistoryMismatch) || len(f.ports.builds()) != 1 || !slices.Equal(f.ports.failures, []string{sequenceHistoryLost}) {
					t.Fatalf("unproven Central seed did not halt the chain: builds=%d alerts=%v error=%v", len(f.ports.builds()), f.ports.failures, err)
				}
				if got := testIndexWatermark(t, f, address, indexRegions[1], "fixture-"+indexRegions[1]); got != 0 {
					t.Fatalf("unproven Central seed advanced its watermark to %d", got)
				}
				return
			}
			wantReasons := map[string]string{
				"central-denied":      "fixture denied Central index read",
				"central-seed-denied": "us-central1: UNKNOWN: legacy index seed proof: fixture denied Central seed receipt read",
			}
			if !onlyReadReason(err, wantReasons[name]) || len(f.ports.builds()) != 2 || f.latest().RunSequence != 14 {
				t.Fatalf("existing seed history stopped the upgraded chain: builds=%d alerts=%v error=%v", len(f.ports.builds()), f.ports.failures, err)
			}
			if got := testIndexWatermark(t, f, address, indexRegions[0], "fixture-"+indexRegions[0]); got != 7 {
				t.Fatalf("West seed proof = %d, want 7", got)
			}
			centralWant := int64(12)
			if name != "both-readable" {
				centralWant = 0
				if predecessor := f.latest().Predecessor; predecessor != "" {
					t.Fatalf("unavailable Central seed supplied predecessor %s", predecessor)
				}
			}
			if got := testIndexWatermark(t, f, address, indexRegions[1], "fixture-"+indexRegions[1]); got != centralWant {
				t.Fatalf("Central seed proof = %d, want %d", got, centralWant)
			}
		})
	}
}

func TestVerifiedEmptyRegionRejectsLateSeedReceipt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test`).Scan(&chainID))
	const centralSeed = "79999999-9999-4999-8999-999999999999"
	f.ports.indexes[chainID] = &[2][]Entry{
		nil, {{Generation: centralSeed, Commit: commitB, RunSequence: 57}},
	}
	f.ports.indexRuns = map[string]string{centralSeed: "fixture-" + centralSeed}
	f.ports.seedReceipts[1] = map[string]string{"fixture-central/seed-receipt": centralSeed}
	f.tick()
	first := f.latest()
	if first.ChainID != chainID || first.RunSequence != 58 {
		t.Fatalf("need issued sequence 58 after Central's seed at 57, got %+v", first)
	}
	got := readInitializerHistory(t, f, chainID)
	if got.west != 0 || got.central != 57 || got.watermarks != 2 {
		t.Errorf("initialization did not retain separate West zero and Central 57 watermarks: %+v", got)
	}

	const lateWestSeed = "7baaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	f.ports.retired[0] = []Entry{{Generation: lateWestSeed, RunSequence: 7}}
	f.ports.seedReceipts[0] = map[string]string{"fixture-west/late-seed-receipt": lateWestSeed}
	f.ports.finish(t, first, &Result{Outcome: "source"})
	f.push(commitC)
	f.restart()
	err := f.scheduler().Tick(f.ctx)
	got = readInitializerHistory(t, f, chainID)
	var reason string
	requireOK(t, f.db.QueryRow(f.ctx, `select last_error from codegraph_chains where test and chain_id = $1`, chainID).Scan(&reason))
	if !errors.Is(err, errIndexHistoryMismatch) || reason != "sequence-history-lost" ||
		!slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) || got.west != 0 || got.central != 57 ||
		got.watermarks != 2 || got.builds != 1 || len(f.ports.builds()) != 1 {
		t.Fatalf("a late seed receipt must not advance the verified West zero or release another build: history=%+v reason=%q alerts=%v error=%v",
			got, reason, f.ports.failures, err)
	}
}

func TestRegionalIndexVerificationCoversMaintenance(t *testing.T) {
	for _, operation := range []string{"withdrawal", "retirement"} {
		t.Run(operation, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.tick()
			build := f.latest()
			f.ports.publish(t, build)
			f.tick()
			const generation = "75555555-5555-4555-8555-555555555555"
			switch operation {
			case "withdrawal":
				f.ports.withdrawn[build.ChainID] = &[2][]string{{generation}, {generation}}
				entries := f.ports.indexes[build.ChainID]
				entries[1] = append(entries[1], Entry{Generation: generation, Commit: commitC, RunSequence: 7})
				requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
			case "retirement":
				requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
				f.tick()
				retirements := jobsOf(f.ports, KindRetire, engineA)
				if len(retirements) != 1 {
					t.Fatalf("fixture needs one retirement, got %+v", retirements)
				}
				result := regionalSuccess()
				central := result.Buckets[indexRegions[1]]
				central.ObservedIndex = &IndexObservation{Bucket: "fixture-" + indexRegions[1],
					Retired: []codegraphbases.RetiredEntry{{Generation: generation, RunSequence: 7}}}
				result.Buckets[indexRegions[1]] = central
				f.ports.finish(t, retirements[0], result)
			}
			tickErr := f.scheduler().Tick(f.ctx)
			var reason string
			requireOK(t, f.db.QueryRow(f.ctx, `select last_error from codegraph_chains where test and chain_id = $1`, build.ChainID).Scan(&reason))
			if reason != sequenceHistoryLost || !slices.Equal(f.ports.failures, []string{sequenceHistoryLost}) {
				t.Fatalf("%s observed unissued sequence 7 without halting the chain: reason=%q alerts=%v error=%v",
					operation, reason, f.ports.failures, tickErr)
			}
			if operation == "withdrawal" {
				var finished bool
				requireOK(t, f.db.QueryRow(f.ctx, `select finished_at is not null from codegraph_withdrawals
					where test and generation = $1`, generation).Scan(&finished))
				if !finished {
					t.Fatal("a completed withdrawal should remain recorded after the halt")
				}
			}
		})
	}
}

func testIndexWatermark(t *testing.T, f *fixture, chain Chain, region, bucket string) int64 {
	t.Helper()
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select coalesce((select verified_sequence from codegraph_index_watermarks
		where test = $1 and chain_id = $2 and repo = $3 and region = $4 and bucket = $5), 0)`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, bucket).Scan(&sequence))
	return sequence
}

func onlyReadReason(err error, reason string) bool {
	if err == nil || reason == "" {
		return err == nil && reason == ""
	}
	for _, line := range strings.Split(err.Error(), "\n") {
		if job, rest, cut := strings.Cut(line, ": "); cut && strings.HasPrefix(job, "reconcile job ") {
			line = rest
		}
		if line != reason {
			return false
		}
	}
	return true
}
