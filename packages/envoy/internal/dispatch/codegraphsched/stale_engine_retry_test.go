package codegraphsched

import (
	"testing"
	"time"
)

func TestSameTargetBuildCoverageRequiresCurrentEngineVersion(t *testing.T) {
	for _, tc := range []struct {
		name          string
		engineVersion int64
		sequence      int64
		attempt       int
		oldState      string
		runs          int64
	}{
		{name: "same-engine-version", engineVersion: 1, sequence: 2, attempt: 2, oldState: "open", runs: 2},
		{name: "retried-engine-version", engineVersion: 2, sequence: 3, attempt: 1, oldState: "superseded", runs: 3},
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
			var oldState, outcome string
			var finished bool
			var attempts int64
			requireOK(t, f.db.QueryRow(f.ctx, `select r.state, r.next_attempt_at, a.outcome, a.finished_at is not null,
				(select count(*) from codegraph_attempts other where other.run_id = r.run_id)
				from codegraph_runs r join codegraph_attempts a using (run_id)
				where r.test and r.run_id = $1 and a.job_name = $2`, old.RunID, old.Name).
				Scan(&oldState, &retryAt, &outcome, &finished, &attempts))
			if oldState != "open" || outcome != "source" || !finished || attempts != 1 || !retryAt.After(f.now) {
				t.Fatalf("fixture needs an open run in backoff after a closed attempt: state=%s outcome=%s finished=%t attempts=%d retry_at=%v now=%v",
					oldState, outcome, finished, attempts, retryAt, f.now)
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
			if got := readCoverage(); got != (coverage{due: 3, covered: 2, sequence: 2, engineVersion: tc.engineVersion, runs: 2}) {
				t.Fatalf("fixture needs one uncovered build request at the fixed target: %+v", got)
			}

			var creates []JobRequest
			checkManifest := f.ports.beforeCreate
			f.ports.beforeCreate = func(request JobRequest) {
				checkManifest(request)
				if buildKind(request.Kind) && (request.ChainID == old.ChainID || request.Source.RepositoryID == testRepositoryID) {
					creates = append(creates, request)
				}
			}
			if tc.engineVersion == 1 {
				f.tick()
				row := readCoverage()
				if row != (coverage{due: 3, covered: 3, sequence: 2, engineVersion: 1, runs: 2}) || len(creates) != 0 || f.runState(old.Name) != "open" {
					t.Fatalf("eligible same-target run must cover the request and stay in backoff: coverage=%+v creates=%d old_run=%s",
						row, len(creates), f.runState(old.Name))
				}
			}

			f.now = retryAt.Add(time.Second)
			f.tick()
			row, oldState := readCoverage(), f.runState(old.Name)
			if len(creates) != 1 {
				t.Fatalf("expected one build create for engine version %d: got %d (due=%d covered=%d last_sequence=%d old_run=%s)",
					tc.engineVersion, len(creates), row.due, row.covered, row.sequence, oldState)
			}
			next := creates[0]
			if next.ChainID != old.ChainID || next.Source != source || !next.Test || next.Engine.Hash != engineA || next.Engine.Version != tc.engineVersion ||
				next.Target != commitB || next.RunSequence != tc.sequence || next.Attempt != tc.attempt || next.Name == "" || next.Name == old.Name || next.RunID == "" ||
				(next.RunID == old.RunID) != (tc.engineVersion == 1) {
				t.Fatalf("unexpected build identity after backoff: %+v", next)
			}
			if tc.engineVersion == 1 && (next.Kind != old.Kind || next.Predecessor != old.Predecessor) {
				t.Fatalf("same-version retry changed the build kind or predecessor: %+v", next)
			}
			want := coverage{due: 3, covered: 3, sequence: tc.sequence, engineVersion: tc.engineVersion, runs: tc.runs}
			if row != want || oldState != tc.oldState {
				t.Fatalf("unexpected persisted coverage after backoff: got %+v and old_run=%s, want %+v and old_run=%s", row, oldState, want, tc.oldState)
			}

			var stored JobRequest
			var sequence int64
			var created bool
			requireOK(t, f.db.QueryRow(f.ctx, `select r.request, r.run_sequence, a.job_created_at is not null
				from codegraph_runs r join codegraph_attempts a using (run_id)
				where r.test and r.chain_id = $1 and r.run_id = $2 and r.state = 'open'
				and a.job_name = $3 and a.attempt_number = $4 and a.finished_at is null`, old.ChainID, next.RunID, next.Name, tc.attempt).
				Scan(&stored, &sequence, &created))
			if stored.Source != source || stored.ChainID != old.ChainID || stored.Target != commitB || stored.Engine.Hash != engineA ||
				stored.Engine.Version != tc.engineVersion || stored.RunSequence != tc.sequence || sequence != tc.sequence || !created {
				t.Fatalf("unexpected stored run or missing create mark: request=%+v sequence=%d created=%t", stored, sequence, created)
			}

			f.tick()
			if got := readCoverage(); len(creates) != 1 || got != want {
				t.Fatalf("repeated tick changed coverage or repeated a build create: coverage=%+v creates=%d", got, len(creates))
			}
		})
	}
}
