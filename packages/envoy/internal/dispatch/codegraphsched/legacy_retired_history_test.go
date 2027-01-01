package codegraphsched

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestLegacyRetiredRegionalHistory(t *testing.T) {
	for _, name := range []string{"legacy-tombstone", "baseline-withdrawal-rewrite", "versioned-receipt", "unversioned-receipt", "wrong-run", "wrong-target", "unissued-sequence"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			first := f.latest()
			f.ports.publish(t, first)
			f.push(commitB)
			f.tick()
			second := f.latest()
			if first.RunSequence != 1 || first.Target != commitA || second.RunSequence != 2 || second.Target != commitB ||
				first.RunID == "" || second.RunID == "" || first.RunID == second.RunID || first.ChainID != second.ChainID {
				t.Fatalf("need distinct issued runs at sequences 1 and 2: first=%+v second=%+v", first, second)
			}

			const west, central = "us-west1", "us-central1"
			const generation = "76666666-6666-4666-8666-666666666666"
			chain := Chain{ID: second.ChainID, Source: second.Source, Engine: second.Engine}
			watermark := func(region string) int64 {
				return testIndexWatermark(t, f, chain, region, "fixture-"+region)
			}
			if w, c := watermark(west), watermark(central); w != 1 || c != 1 {
				t.Fatalf("need both regions verified through run 1 before exposing run 2: West=%d Central=%d", w, c)
			}

			entries := f.ports.indexes[chain.ID]
			entries[0] = append(entries[0], Entry{Generation: generation, Commit: commitB, RunSequence: 2})
			f.ports.indexRuns[generation] = second.RunID
			historicalReceipt := name == "versioned-receipt" || name == "unversioned-receipt" || name == "wrong-run" || name == "wrong-target"
			if historicalReceipt {
				const pod = "79999999-9999-4999-8999-999999999999"
				key, err := codegraphbases.RunResultObjectName(second.Source.Repo, second.Source.RepositoryID, second.Engine.Hash, second.Name, pod)
				requireOK(t, err)
				receipt := "gs://fixture-us-central1/" + key
				publication := BucketResult{Result: "ok", Entry: generation, Receipt: receipt}
				result := &Result{Buckets: map[string]BucketResult{west: publication, central: publication}, Pods: []string{pod}}
				if name != "unversioned-receipt" {
					result.Receipts = map[string]int64{receipt: 81}
				}
				f.ports.finish(t, second, result)
				f.tick()
				var stored Result
				requireOK(t, f.db.QueryRow(f.ctx, `select result from codegraph_attempts
					where job_name = $1 and finished_at is not null and outcome = 'ok'`, second.Name).Scan(&stored))
				published := stored.Buckets[central]
				if published.Result != "ok" || published.Entry != generation || published.Receipt != receipt ||
					stored.Receipts[receipt] != result.Receipts[receipt] || watermark(central) != 1 {
					t.Fatalf("need a settled Central publication with its original receipt evidence and watermark 1: result=%+v watermark=%d",
						stored, watermark(central))
				}
			}
			verified := codegraphbases.RetiredEntry{
				Generation: generation, RunSequence: 2, Run: second.RunID, Commit: commitB, LeftAt: f.clock(),
			}
			retired := verified
			wantHalt := false
			switch name {
			case "legacy-tombstone", "versioned-receipt", "unversioned-receipt":
				retired = codegraphbases.RetiredEntry{}
				requireOK(t, jsonv2.Unmarshal(fmt.Appendf(nil, `{"generation":%q,"runSequence":2,"leftAt":%q}`, generation,
					f.clock().Format(time.RFC3339)), &retired))
			case "baseline-withdrawal-rewrite":
				index := rewriteLegacyRetiredIndex(t, second, verified)
				retired = index.Retired[0]
				f.ports.withdrawn[chain.ID] = &[2][]string{nil, index.Withdrawn}
			case "wrong-run":
				retired.Run = first.RunID
				wantHalt = true
			case "wrong-target":
				retired.Commit = first.Target
				wantHalt = true
			case "unissued-sequence":
				retired.RunSequence, retired.Run, retired.Commit = 3, "", ""
				wantHalt = true
			}
			if !wantHalt && (retired.Generation != generation || retired.RunSequence != 2 ||
				retired.Run != "" || retired.Commit != "" || !retired.LeftAt.Equal(verified.LeftAt)) {
				t.Fatalf("need a legacy retirement for run 2, got %+v", retired)
			}

			ports := &legacyRetiredHistoryPorts{fakePorts: f.ports, retired: retired}
			wantBuilds := 3
			if !historicalReceipt {
				observed, err := ports.ReadState(f.ctx, chain)
				requireOK(t, err)
				centralResult := BucketResult{Result: "unresolved", Reason: "Central publication could not be joined to a usable entry"}
				if name == "legacy-tombstone" {
					centralResult.ObservedIndex = observed[1].Index
				}
				f.ports.finish(t, second, &Result{Buckets: map[string]BucketResult{
					west:    {Result: "ok", Entry: generation, ObservedIndex: observed[0].Index},
					central: centralResult,
				}})
				if !wantHalt {
					// Run 2 stays open after Central's unresolved publication, and a due mark
					// leaves it to its end (ruling 213 item 1): its retry finds its commit at West
					// and a newer entry at Central, which closes the run without a Central receipt.
					_ = New(f.db, ports, f.clock).Tick(f.ctx)
					f.now = f.now.Add(time.Minute)
					_ = New(f.db, ports, f.clock).Tick(f.ctx)
					retry := f.latest()
					if retry.RunID != second.RunID || retry.Attempt != 2 || retry.Target != commitB {
						t.Fatalf("run 2 did not retry its own target: %+v", retry)
					}
					f.ports.finish(t, retry, &Result{Buckets: map[string]BucketResult{west: {Result: "skipped"}, central: {Result: "superseded"}}})
					wantBuilds = 4
				}
			}
			f.push(commitC)
			scheduler := New(f.db, ports, f.clock)
			tickErr := scheduler.Tick(f.ctx)
			wantCentral := int64(1)
			wantReason := central + ": UNKNOWN: retired generation " + generation + " at sequence 2 lacks a verified publication receipt"
			if name == "versioned-receipt" {
				wantCentral, wantReason = 2, ""
			}
			var state, reason string
			var issued int64
			requireOK(t, f.db.QueryRow(f.ctx, `select state, last_error, last_run_sequence from codegraph_chains
				where not test and chain_id = $1`, chain.ID).Scan(&state, &reason, &issued))
			builds := f.ports.builds()
			if wantHalt {
				if !errors.Is(tickErr, errIndexHistoryMismatch) || state != "failing" || reason != "sequence-history-lost" ||
					!slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) || watermark(central) != 1 ||
					issued != 2 || len(builds) != 2 {
					t.Fatalf("mismatched Central retirement must halt at sequence 2: state=%q reason=%q watermark=%d issued=%d builds=%d alerts=%v error=%v",
						state, reason, watermark(central), issued, len(builds), f.ports.failures, tickErr)
				}
				return
			}
			if !onlyReadReason(tickErr, wantReason) || state == "failing" || reason == "sequence-history-lost" || len(f.ports.failures) != 0 ||
				watermark(west) != 2 || watermark(central) != wantCentral || issued != 3 || len(builds) != wantBuilds {
				t.Fatalf("legacy Central retirement must leave Central at %d and let West proceed: state=%q reason=%q West=%d Central=%d issued=%d builds=%d alerts=%v error=%v",
					wantCentral, state, reason, watermark(west), watermark(central), issued, len(builds), f.ports.failures, tickErr)
			}
			third := builds[len(builds)-1]
			if third.RunSequence != 3 || third.ChainID != chain.ID || third.Target != commitC || third.Kind != KindUpdate || third.Predecessor != generation {
				t.Fatalf("next Job must update commit C from the verified West publication of run 2: %+v", third)
			}
			if wantCentral == 2 {
				return
			}
			if !historicalReceipt {
				var result Result
				requireOK(t, f.db.QueryRow(f.ctx, `select result from codegraph_attempts where job_name = $1 and finished_at is not null`,
					second.Name).Scan(&result))
				if w, c := result.Buckets[west], result.Buckets[central]; w.Result != "ok" || w.Entry != generation ||
					c.Result != "unresolved" || c.Entry != "" || c.Reason == "" {
					t.Fatalf("run 2 history must retain West's success and Central's unresolved publication: West=%+v Central=%+v", w, c)
				}
			}

			const centralThird = "77777777-7777-4777-8777-777777777777"
			entries[1] = append(entries[1], Entry{Generation: centralThird, Commit: commitC, RunSequence: 3})
			f.ports.indexRuns[centralThird] = third.RunID
			scheduler = New(f.db, ports, f.clock)
			repairErr := scheduler.Repair(f.ctx)
			if repairErr == nil || !strings.Contains(repairErr.Error(), "UNKNOWN") || !strings.Contains(repairErr.Error(), central) ||
				errors.Is(repairErr, errIndexHistoryMismatch) || watermark(central) != 1 {
				t.Fatalf("a verified identity at sequence 3 must leave Central's sequence 2 gap visible and unverified: watermark=%d error=%v",
					watermark(central), repairErr)
			}
			ports.retired = verified
			requireOK(t, scheduler.Repair(f.ctx))
			if got := watermark(central); got != 3 {
				t.Fatalf("Central watermark after restoring the exact retirement identity = %d, want 3", got)
			}
		})
	}
}

type legacyRetiredHistoryPorts struct {
	*fakePorts
	retired codegraphbases.RetiredEntry
}

func (p *legacyRetiredHistoryPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	state, err := p.fakePorts.ReadState(ctx, chain)
	central := &state[1]
	if central.Index != nil {
		central.Index.Retired = []codegraphbases.RetiredEntry{p.retired}
		central.RunSequences[p.retired.Generation] = p.retired.RunSequence
		central.HighestRunSequence = max(central.HighestRunSequence, p.retired.RunSequence)
	}
	return state, err
}

func rewriteLegacyRetiredIndex(t *testing.T, request JobRequest, retired codegraphbases.RetiredEntry) codegraphbases.Index {
	t.Helper()
	current := codegraphbases.Index{
		Engine:  codegraphbases.Engine{Hash: request.Engine.Hash, Release: request.Engine.Release, Settings: map[string]string{}},
		Entries: []codegraphbases.Entry{}, Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{retired},
	}
	encoded, err := json.Marshal(current)
	requireOK(t, err)
	var baseline struct {
		codegraphbases.Index
		Retired []struct {
			Generation  string    `json:"generation"`
			RunSequence int64     `json:"runSequence"`
			LeftAt      time.Time `json:"leftAt"`
		} `json:"retired"`
	}
	requireOK(t, jsonv2.Unmarshal(encoded, &baseline))
	baseline.Withdrawn = append(baseline.Withdrawn, retired.Generation)
	encoded, err = json.Marshal(baseline)
	requireOK(t, err)
	var rewritten codegraphbases.Index
	requireOK(t, jsonv2.Unmarshal(encoded, &rewritten))
	if len(rewritten.Retired) != 1 || !slices.Equal(rewritten.Withdrawn, []string{retired.Generation}) {
		t.Fatalf("baseline rewrite must retain the retirement and add the withdrawal: %+v", rewritten)
	}
	return rewritten
}
