package codegraphsched

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type retirementTerminalPorts struct {
	*fakePorts
	beforeReceipt func(JobRequest)
	receipt       *Result
	receiptErr    error
}

func (p retirementTerminalPorts) RunResult(_ context.Context, request JobRequest) (*Result, error) {
	p.beforeReceipt(request)
	return p.receipt, p.receiptErr
}

type retirementTerminalAttempt struct {
	request                 JobRequest
	created, intent, closed *time.Time
	terminal                bool
	outcome, runState       string
}

func readRetirementTerminalAttempt(t *testing.T, f *fixture, name string) retirementTerminalAttempt {
	t.Helper()
	var row retirementTerminalAttempt
	requireOK(t, f.db.QueryRow(f.ctx, `select a.request, a.job_created_at, a.job_create_started_at, a.finished_at,
		coalesce(a.request->>'RetirementTerminalVerified' = 'true', false), coalesce(a.outcome, ''), r.state
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1`, name).
		Scan(&row.request, &row.created, &row.intent, &row.closed, &row.terminal, &row.outcome, &row.runState))
	return row
}

func TestRetirementLifecycleTerminal(t *testing.T) {
	rows := []struct {
		name                         string
		sealed, intent, bound, proof bool
		stale                        bool
	}{
		{name: "current-positively-unissued"},
		{name: "current-inherited-seal-no-intent-or-uid", sealed: true},
		{name: "stale-inherited-seal-no-intent-or-uid", sealed: true, stale: true},
		{name: "current-create-intent-recorded-uid-unknown", sealed: true, intent: true},
		{name: "stale-create-intent-recorded-uid-unknown", sealed: true, intent: true, stale: true},
		{name: "current-bound-uid-no-terminal-proof", sealed: true, intent: true, bound: true},
		{name: "stale-bound-uid-no-terminal-proof", sealed: true, intent: true, bound: true, stale: true},
		{name: "current-verified-terminal-durable", sealed: true, intent: true, bound: true, proof: true},
		{name: "stale-verified-terminal-durable", sealed: true, intent: true, bound: true, proof: true, stale: true},
	}
	type event string
	const (
		missingBefore event = "missing-manager-before-expiry"
		missingAfter  event = "missing-manager-after-expiry"
		refusal       event = "manager-refused-or-uid-changed"
		terminal      event = "exact-verified-terminal-observation"
		scanError     event = "receipt-scan-error"
		partial       event = "partial-or-degraded-receipt-or-readback"
		absent        event = "proven-absent-receipt-or-final-failure"
		complete      event = "both-verified-regional-outcomes-and-strict-empty-indexes"
		restart       event = "stop-and-restart"
		returnToPath  event = "sealed-path-becomes-current"
		mismatch      event = "mismatch-delete-accepted"
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, step := range []event{missingBefore, missingAfter, refusal, terminal, scanError, partial, absent, complete, restart, returnToPath, mismatch} {
				t.Run(string(step), func(t *testing.T) {
					f := setup(t)
					f.add(true, engineA)
					s := f.scheduler()
					owns := func() error { return nil }
					requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
					requireOK(t, s.advanceRetirements(f.ctx, f.now))
					requireOK(t, s.scheduleMaintenance(f.ctx, f.now, owns))
					attempts, err := s.queuedAttempts(f.ctx, f.now)
					requireOK(t, err)
					attempts = slices.DeleteFunc(attempts, func(a attemptRow) bool { return a.request.Kind != KindRetire })
					if len(attempts) != 1 {
						t.Fatalf("fixture did not prepare one retirement: %+v", attempts)
					}
					a := attempts[0]
					if row.sealed {
						open, err := s.sealJobManifest(f.ctx, &a, owns)
						requireOK(t, err)
						if !open {
							t.Fatal("fixture did not seal its retirement")
						}
					}
					if row.intent {
						requireOK(t, s.permitWriter(f.ctx, a.request, owns, nil)())
					}
					const originalUID = "durable-retirement-uid"
					if row.bound {
						marked, err := s.recordJobObservation(f.ctx, a.request, Job{UID: originalUID, Finished: row.proof}, f.now, false, owns)
						requireOK(t, err)
						if !marked {
							t.Fatal("fixture did not bind the retirement UID")
						}
					}
					if row.stale {
						current := a.request.Source
						current.Repo = "github.com/example/other-address"
						requireOK(t, f.admin.AddSource(f.ctx, current))
					}
					before := readRetirementTerminalAttempt(t, f, a.request.Name)
					if before.terminal != row.proof || (before.created != nil) != row.bound || (before.intent != nil) != row.intent {
						t.Fatalf("starting evidence differs from selected row: %+v", before)
					}

					var reads, deletes int
					ports := retirementTerminalPorts{fakePorts: f.ports, beforeReceipt: func(request JobRequest) {
						reads++
						stored := readRetirementTerminalAttempt(t, f, request.Name)
						if !stored.terminal || stored.request.JobUID != request.JobUID || request.JobUID == "" || request.Source != before.request.Source {
							t.Fatalf("receipt started without exact durable terminal evidence: request=%+v stored=%+v", request, stored)
						}
					}}
					var wantCreated, wantClosed, wantMarker bool
					wantProof, wantReads, wantDeletes := row.proof, 0, 0
					var wantOutcome, wantUID string
					wantUID = before.request.JobUID
					listed := false
					if step != terminal && step != mismatch && step != refusal && step != missingBefore && step != restart && step != returnToPath {
						f.now = f.now.Add(2 * uncreatedLimit)
					}
					switch step {
					case missingBefore, missingAfter:
						if row.proof {
							ports.receipt = regionalSuccess()
							wantReads, wantClosed, wantMarker, wantOutcome = 1, true, !row.stale, "ok"
						} else if step == missingBefore && !row.bound && !row.stale {
							wantCreated, wantUID = true, a.request.Name+"-uid"
						} else if step == missingAfter && !row.sealed {
							wantClosed, wantOutcome = true, "no result"
						}
					case refusal:
						listed = true
						f.ports.jobs[a.request.Name] = Job{UID: "someone-else", Finished: true}
						if !row.bound {
							f.ports.adoptErr = ErrJobRefused
						}
						if row.proof {
							wantReads, ports.receiptErr = 1, errStop
						}
					case terminal:
						listed = true
						f.ports.jobs[a.request.Name] = Job{UID: originalUID, Finished: true}
						ports.receiptErr = errStop
						if row.sealed {
							wantProof, wantReads, wantUID = true, 1, originalUID
						}
					case scanError:
						ports.receiptErr = errStop
						if row.proof {
							wantReads = 1
						}
					case partial:
						ports.receipt = &Result{Buckets: map[string]BucketResult{
							"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved"},
						}}
						if row.proof {
							wantReads = 1
						}
					case absent:
						if row.proof {
							wantReads, wantClosed, wantOutcome = 1, true, "no result"
						}
					case complete:
						ports.receipt = regionalSuccess()
						if row.proof {
							wantReads, wantClosed, wantMarker, wantOutcome = 1, true, !row.stale, "ok"
						}
					case restart:
						if row.proof {
							wantReads, ports.receiptErr = 1, errStop
						}
					case returnToPath:
						if row.stale {
							requireOK(t, f.admin.AddSource(f.ctx, before.request.Source))
						}
						if row.proof {
							wantReads, wantClosed, wantMarker, wantOutcome = 1, true, true, "ok"
							ports.receipt = regionalSuccess()
						}
					case mismatch:
						listed = true
						f.ports.jobs[a.request.Name] = Job{UID: originalUID}
						if !row.sealed {
							f.ports.adoptErr = ErrJobRefused
						} else {
							f.ports.adoptErr = &JobSpecMismatch{UID: originalUID, ExpectedHash: engineA, ObservedHash: engineB}
							f.ports.deleteMismatch = func(_ context.Context, request JobRequest) error {
								deletes++
								if request.JobUID != originalUID || request.JobMismatch == nil || request.Source != before.request.Source {
									t.Fatalf("delete attempted without the original job and address: %+v", request)
								}
								delete(f.ports.jobs, request.Name)
								return nil
							}
							if row.proof {
								wantReads, ports.receiptErr = 1, errStop
							} else {
								wantDeletes, wantUID = 1, originalUID
							}
						}
					}

					// The scheduler cannot read a retirement receipt until it verifies
					// termination. An unsealed attempt cannot claim an unrelated Job.
					if !row.sealed && (step == scanError || step == partial || step == absent || step == complete) {
						f.ports.jobs[a.request.Name] = Job{UID: "unverified-job"}
						f.ports.adoptErr = ErrJobRefused
						listed = true
					}
					s = New(f.db, ports, f.clock)
					live, err := s.openAttempts(f.ctx)
					requireOK(t, err)
					live = slices.DeleteFunc(live, func(a attemptRow) bool { return a.request.Kind != KindRetire })
					if len(live) != 1 || live[0].request.Name != before.request.Name || live[0].terminalVerified != row.proof {
						t.Fatalf("relaunch did not read original open evidence: %+v", live)
					}
					if step == returnToPath {
						requireOK(t, s.scheduleMaintenance(f.ctx, f.now, owns))
						var count int
						requireOK(t, f.db.QueryRow(f.ctx, `select count(*) from codegraph_runs where test and kind = 'retire' and state = 'open'`).Scan(&count))
						if count != 1 {
							t.Fatalf("return to sealed address produced %d open retirements, want original only", count)
						}
					}
					if step != restart && step != returnToPath || row.proof {
						err = s.reconcile(f.ctx, live[0], listed, f.now, owns)
						if err != nil && !strings.Contains(err.Error(), "UNKNOWN:") &&
							!errors.Is(err, ErrJobRefused) && !errors.Is(err, errStop) {
							t.Fatalf("reconciliation failed outside the selected transition: %v", err)
						}
					}
					after := readRetirementTerminalAttempt(t, f, a.request.Name)
					created := jobsOf(f.ports, KindRetire, engineA)
					if (len(created) == 1) != wantCreated || len(created) > 1 || reads != wantReads || deletes != wantDeletes {
						t.Fatalf("events: creates=%d (want %t) reads=%d (want %d) deletes=%d (want %d) err=%v", len(created), wantCreated, reads, wantReads, deletes, wantDeletes, err)
					}
					if wantCreated && (created[0].Name != a.request.Name || created[0].Source != before.request.Source ||
						row.sealed && !bytes.Equal(created[0].JobManifest, before.request.JobManifest)) {
						t.Fatalf("retry changed the sealed attempt: %+v", created[0])
					}
					if (after.closed != nil) != wantClosed || after.terminal != wantProof || after.request.JobUID != wantUID || after.outcome != wantOutcome {
						t.Fatalf("attempt evidence: closed=%t terminal=%t uid=%q outcome=%q; want %t/%t/%q/%q; err=%v",
							after.closed != nil, after.terminal, after.request.JobUID, after.outcome, wantClosed, wantProof, wantUID, wantOutcome, err)
					}
					if after.request.Source != before.request.Source || row.sealed && !bytes.Equal(after.request.JobManifest, before.request.JobManifest) ||
						!wantClosed && after.runState != "open" {
						t.Fatalf("retirement lost original scope, seal or queue: before=%+v after=%+v", before, after)
					}
					var marker *string
					requireOK(t, f.db.QueryRow(f.ctx, `select retirement_run_id::text from codegraph_chains where test and chain_id = $1`, a.request.ChainID).Scan(&marker))
					if (marker != nil) != wantMarker || marker != nil && *marker != a.runID {
						t.Fatalf("retirement marker = %v, want original run %s present=%t", marker, a.runID, wantMarker)
					}
				})
			}
		})
	}
}

func TestRetiredCollectionCannotStopANewerRetirementAtTheSameAddress(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
	f.tick()
	retirements := jobsOf(f.ports, KindRetire, engineA)
	if len(retirements) != 1 {
		t.Fatalf("want one original retirement, got %+v", retirements)
	}
	original := retirements[0]
	f.ports.finish(t, original, regionalSuccess())
	f.tick()
	f.now = f.now.Add(gcInterval)
	f.tick()
	collections := jobsOf(f.ports, KindBucketGC, engineA)
	if len(collections) != 1 || collections[0].RetirementRunID != original.RunID {
		t.Fatalf("original collection lost its retirement identity: %+v", collections)
	}
	oldCollection := collections[0]
	renamed := original.Source
	renamed.Repo = "github.com/example/another-collection-address"
	for i, source := range []Source{renamed, original.Source} {
		requireOK(t, f.admin.AddSource(f.ctx, source))
		f.tick()
		retirements = jobsOf(f.ports, KindRetire, engineA)
		if len(retirements) != i+2 || retirements[i+1].Source != source {
			t.Fatalf("retirement did not follow current address %s: %+v", source.Repo, retirements)
		}
		f.ports.finish(t, retirements[i+1], regionalSuccess())
		f.tick()
	}
	current := retirements[2]
	stopped := func() bool {
		t.Helper()
		var run string
		var stopped bool
		requireOK(t, f.db.QueryRow(f.ctx, `select retirement_run_id::text, gc_stopped from codegraph_chains
			where test and chain_id = $1`, original.ChainID).Scan(&run, &stopped))
		if run != current.RunID {
			t.Fatalf("current retirement marker=%s, want %s", run, current.RunID)
		}
		return stopped
	}
	f.ports.finish(t, oldCollection, regionalSuccess())
	f.tick()
	if stopped() {
		t.Fatal("a collection from the earlier retirement stopped the current one")
	}
	f.now = f.now.Add(gcInterval)
	f.tick()
	collections = jobsOf(f.ports, KindBucketGC, engineA)
	if len(collections) != 2 || collections[1].RetirementRunID != current.RunID {
		t.Fatalf("expected a collection bound to the current retirement: %+v", collections)
	}
	f.ports.finish(t, collections[1], regionalSuccess())
	f.tick()
	if !stopped() {
		t.Fatal("the completed collection for the current retirement did not stop collection")
	}
}
