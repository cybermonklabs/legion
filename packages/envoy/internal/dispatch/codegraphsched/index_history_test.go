package codegraphsched

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestRegionalIndexVerification(t *testing.T) {
	for _, name := range []string{"matching", "wrong-sequence", "wrong-run", "wrong-target", "other-region", "other-bucket", "renamed-repo"} {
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
			regional := [2]*IndexObservation{&observation, nil}
			if name == "matching" || name == "other-region" || name == "other-bucket" || name == "renamed-repo" {
				requireOK(t, f.scheduler().checkSequenceHistory(f.ctx, address, regional))
				if got := testIndexWatermark(t, f, address, indexRegions[0], observation.Bucket); got != 2 {
					t.Fatalf("region's verified watermark = %d, want 2", got)
				}
				f.restart()
			}
			switch name {
			case "matching":
				observation.Entries = observation.Entries[:1]
				requireOK(t, f.scheduler().checkSequenceHistory(f.ctx, address, regional))
				if got := testIndexWatermark(t, f, address, indexRegions[0], observation.Bucket); got != 2 {
					t.Fatalf("reading a lower verified sequence after restart regressed the watermark to %d", got)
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
				regional = [2]*IndexObservation{nil, &observation}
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
			if err := f.scheduler().checkSequenceHistory(f.ctx, address, regional); err == nil || !strings.Contains(err.Error(), sequenceHistoryLost) {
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
	observations := [2]*IndexObservation{{Bucket: west, Entries: entries}, {Bucket: central, Entries: entries}}
	_, err := f.db.Exec(f.ctx, `create function reject_central_verification() returns trigger language plpgsql as $$
		begin
			raise exception 'fixture rejected Central verification';
		end $$;
		create trigger reject_central_verification before insert or update on codegraph_index_watermarks
		for each row when (new.region = 'us-central1') execute function reject_central_verification();`)
	requireOK(t, err)
	if err := f.scheduler().checkSequenceHistory(f.ctx, address, observations); err == nil || !strings.Contains(err.Error(), "fixture rejected Central verification") {
		t.Fatalf("wanted the rejected watermark write, got %v", err)
	}
	for i, bucket := range []string{west, central} {
		if got := testIndexWatermark(t, f, address, indexRegions[i], bucket); got != 0 {
			t.Fatalf("failed verification left region %s at watermark %d", indexRegions[i], got)
		}
	}
	_, err = f.db.Exec(f.ctx, `drop trigger reject_central_verification on codegraph_index_watermarks`)
	requireOK(t, err)
	requireOK(t, f.scheduler().checkSequenceHistory(f.ctx, address, observations))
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

func testIndexWatermark(t *testing.T, f *fixture, chain Chain, region, bucket string) int64 {
	t.Helper()
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select coalesce((select verified_sequence from codegraph_index_watermarks
		where test = $1 and chain_id = $2 and repo = $3 and region = $4 and bucket = $5), 0)`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, bucket).Scan(&sequence))
	return sequence
}
