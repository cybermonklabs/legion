package codegraphsched

import (
	"testing"
	"time"
)

// A due mark while a run is in backoff marks the chain due again and nothing else (ruling 213 item
// 1). An open run of the current engine version retries its recorded target to its end; a run of a
// retried engine version ends at its retry. Each end wakes the role, and the next run fetches the tip.
func TestADueMarkLeavesTheOpenRunAndAStaleEngineRunEndsAtItsRetry(t *testing.T) {
	for _, tc := range []struct {
		name          string
		engineVersion int64
	}{
		{name: "same-engine-version", engineVersion: 1},
		{name: "retried-engine-version", engineVersion: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.tick()
			seed := f.latest()
			f.ports.publish(t, seed)
			f.tick()

			f.push(commitB)
			f.tick()
			old := f.latest()
			source := Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true, Enabled: true}
			if old.Source != source || old.Engine.Hash != engineA || old.Engine.Version != 1 || old.Kind != KindUpdate ||
				old.Target != commitB || old.RunSequence != 2 || old.Attempt != 1 || old.ChainID != seed.ChainID || old.RunID == seed.RunID {
				t.Fatalf("fixture did not create a version-1 update at sequence 2: %+v", old)
			}
			f.ports.finish(t, old, &Result{Outcome: "source"})
			f.tick()

			var retryAt time.Time
			var oldState string
			requireOK(t, f.db.QueryRow(f.ctx, `select state, next_attempt_at from codegraph_runs where test and run_id = $1`, old.RunID).Scan(&oldState, &retryAt))
			if oldState != "open" || !retryAt.After(f.now) || f.runTarget(old.Name) != commitB {
				t.Fatalf("fixture needs an open run in backoff with its recorded target: state=%s retry_at=%v now=%v target=%q",
					oldState, retryAt, f.now, f.runTarget(old.Name))
			}

			if tc.engineVersion == 2 {
				requireOK(t, f.admin.AddSource(f.ctx, Source{
					Repo: "github.com/example/another", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main", Test: true,
				}))
				f.tick()
				other := f.latest()
				if other.Source.RepositoryID != anotherTestRepositoryID || other.ChainID == old.ChainID || other.Engine.Hash != engineA || other.Engine.Version != 1 {
					t.Fatalf("fixture needs a second chain using the same engine version: %+v", other)
				}
				f.ports.finish(t, other, &Result{Outcome: "engine-mismatch"})
				f.tick()
				engines, err := f.admin.ListEngines(f.ctx, true)
				requireOK(t, err)
				if len(engines) != 1 || engines[0].Hash != engineA || engines[0].State != Broken || engines[0].Version != 1 || f.runState(old.Name) != "open" {
					t.Fatalf("engine mismatch must break version 1 while the first chain's retry stays open: engines=%+v first_run=%s", engines, f.runState(old.Name))
				}
				requireOK(t, f.admin.RetryEngine(f.ctx, engineA, true))
			} else {
				f.push(commitB)
			}

			type coverage struct {
				due, covered, sequence, engineVersion, runs int64
			}
			readCoverage := func() coverage {
				t.Helper()
				var row coverage
				requireOK(t, f.db.QueryRow(f.ctx, `select c.due_version, c.covered_version, c.last_run_sequence, e.version,
					(select count(*) from codegraph_runs r where r.test = c.test and r.chain_id = c.chain_id and r.kind in ('full', 'update'))
					from codegraph_chains c join codegraph_engines e on (e.test, e.hash) = (c.test, c.engine_hash)
					where c.test and c.chain_id = $1`, old.ChainID).
					Scan(&row.due, &row.covered, &row.sequence, &row.engineVersion, &row.runs))
				return row
			}
			due := coverage{due: 3, covered: 2, sequence: 2, engineVersion: tc.engineVersion, runs: 2}
			if got := readCoverage(); got != due {
				t.Fatalf("fixture needs one due mark over the open run: %+v", got)
			}

			var creates []JobRequest
			checkManifest := f.ports.beforeCreate
			f.ports.beforeCreate = func(request JobRequest) {
				checkManifest(request)
				if buildKind(request.Kind) && request.ChainID == old.ChainID {
					creates = append(creates, request)
				}
			}
			f.tick()
			if got := readCoverage(); got != due || len(creates) != 0 || f.runState(old.Name) != "open" {
				t.Fatalf("a due mark replaced the open run: coverage=%+v creates=%d old_run=%s", got, len(creates), f.runState(old.Name))
			}

			f.now = retryAt.Add(time.Second)
			f.tick()
			if tc.engineVersion == 1 {
				if len(creates) != 1 || creates[0].RunID != old.RunID || creates[0].Attempt != 2 || creates[0].Target != commitB ||
					creates[0].Kind != old.Kind || creates[0].Predecessor != old.Predecessor {
					t.Fatalf("the open run did not retry its recorded target: %+v", creates)
				}
				if got := readCoverage(); got != due || f.runState(old.Name) != "open" {
					t.Fatalf("the retry changed the chain's coverage: %+v old_run=%s", got, f.runState(old.Name))
				}
				f.ports.publish(t, f.latest())
			} else if len(creates) != 0 || f.runState(old.Name) != "superseded" {
				t.Fatalf("a run of the retried engine's old version retried: creates=%+v old_run=%s", creates, f.runState(old.Name))
			}
			f.tick()
			if tc.engineVersion == 1 && f.runState(old.Name) != "done" {
				t.Fatalf("the open run did not close after its retry: %s", f.runState(old.Name))
			}
			next := creates[len(creates)-1]
			if next.ChainID != old.ChainID || next.RunID == old.RunID || next.Attempt != 1 || next.Target != "" || next.RunSequence != 3 ||
				next.Engine.Version != tc.engineVersion || next.Source != source {
				t.Fatalf("the next run did not start after the open run ended and fetch the tip again: %+v", next)
			}
			want := coverage{due: 3, covered: 3, sequence: 3, engineVersion: tc.engineVersion, runs: 3}
			if got := readCoverage(); got != want {
				t.Fatalf("coverage after the next run started: got %+v, want %+v", got, want)
			}
			count := len(creates)
			f.tick()
			if got := readCoverage(); len(creates) != count || got != want {
				t.Fatalf("repeated tick changed coverage or repeated a build create: coverage=%+v creates=%d", got, len(creates))
			}
		})
	}
}
