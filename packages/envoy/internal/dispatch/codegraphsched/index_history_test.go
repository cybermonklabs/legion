package codegraphsched

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestRegionalIndexVerification(t *testing.T) {
	for _, name := range []string{"matching", "conflicting", "wrong-sequence", "wrong-run", "wrong-target", "other-region", "other-bucket", "renamed-repo"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			first := f.latest()
			f.ports.finish(t, first, &Result{Outcome: "source"})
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
			f.ports.finish(t, first, &Result{Outcome: "source"})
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
			if err != nil || len(f.ports.builds()) != 2 || f.latest().RunSequence != 14 {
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
