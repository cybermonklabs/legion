package codegraphsched

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAdminRegistersOnlySupportedEngineSettings(t *testing.T) {
	for _, row := range []struct {
		name, value string
		refused     bool
	}{
		{name: "CODEGRAPH_PARSE_TIMEOUT_MS", value: "20000"},
		{name: "CODEGRAPH_VALUE_REFS", value: "0"},
		{name: "CODEGRAPH_AMBIGUOUS_NAME_CEILING", value: "600"},
		{name: "CODEGRAPH_UNKNOWN_SETTING", value: "1", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := setup(t)
			registration := engine(engineA, true)
			registration.Settings = map[string]string{row.name: row.value}
			err := f.admin.AddEngine(f.ctx, registration)
			if row.refused {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), row.name) {
					t.Fatalf("unsupported engine setting returned %v", err)
				}
				engines, err := f.admin.ListEngines(f.ctx, true)
				requireOK(t, err)
				if len(engines) != 0 {
					t.Fatalf("unsupported setting left %d engine rows", len(engines))
				}
				return
			}
			requireOK(t, err)
			engines, err := f.admin.ListEngines(f.ctx, true)
			requireOK(t, err)
			if len(engines) != 1 || !maps.Equal(engines[0].Settings, registration.Settings) {
				t.Fatalf("registered engine settings = %+v, want %v", engines, registration.Settings)
			}
		})
	}
}

func TestSourceRevisionAndListJobRollbackTogether(t *testing.T) {
	f := setup(t)
	tx, err := f.db.BeginTx(f.ctx, pgx.TxOptions{})
	requireOK(t, err)
	defer tx.Rollback(f.ctx)
	admin := NewAdminTx(tx, f.clock)
	if err := admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main~1", Test: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("revision syntax accepted as a literal branch: %v", err)
	}
	requireOK(t, admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
	inside, err := admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if inside.Revision != 1 || len(inside.Sources) != 1 {
		t.Fatalf("transaction did not see its source and revision: %+v", inside)
	}
	outside, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if outside.Revision != 0 || len(outside.Sources) != 0 {
		t.Fatalf("source or revision visible before commit: %+v", outside)
	}
	requireOK(t, tx.Rollback(f.ctx))
	f.tick()
	if len(f.ports.created) != 0 {
		t.Fatalf("rolled-back list job reached the manager: %+v", f.ports.created)
	}
}

func TestVerifiedSourceRenameAndReplacementKeepSeparateChains(t *testing.T) {
	f := setup(t)
	const renamed = "github.com/example/renamed"
	const replacementID int64 = 223456789
	f.add(true, engineA)
	f.tick()
	first := f.latest()
	f.ports.publish(t, first)
	f.tick()

	for _, id := range []int64{0, -1, replacementID} {
		count, err := f.admin.MarkDue(f.ctx, testRepo, "main", id)
		requireOK(t, err)
		if count != 0 {
			t.Fatalf("push with ID %d marked %d chains", id, count)
		}
	}
	if err := f.admin.AddSource(f.ctx, Source{Repo: testRepo, DefaultBranch: "main", Test: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("source without an ID returned %v", err)
	}
	if err := f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: replacementID, DefaultBranch: "main", Test: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("replacement took over an enabled source name: %v", err)
	}
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "Example/Renamed", RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: replacementID, DefaultBranch: "main", Test: true}))
	list, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if list.Revision != 3 || len(list.Sources) != 2 ||
		list.Sources[0].Repo != renamed || list.Sources[0].RepositoryID != testRepositoryID ||
		list.Sources[1].Repo != testRepo || list.Sources[1].RepositoryID != replacementID {
		t.Fatalf("list after rename and replacement = %+v", list)
	}
	for _, push := range []struct {
		repo string
		id   int64
		want int64
	}{
		{testRepo, testRepositoryID, 0},
		{renamed, replacementID, 0},
		{"Example/Renamed", testRepositoryID, 1},
		{"Example/Source", replacementID, 1},
	} {
		got, err := f.admin.MarkDue(f.ctx, push.repo, "main", push.id)
		requireOK(t, err)
		if got != push.want {
			t.Fatalf("push to %s with ID %d marked %d chains, want %d", push.repo, push.id, got, push.want)
		}
	}
	published := f.storedRequest(first.Name)
	if published.Source.Repo != testRepo || published.Source.RepositoryID != testRepositoryID {
		t.Fatalf("rename changed sealed identity: %+v", published.Source)
	}
	rows, err := readChains(f.ctx, f.db, `where c.test`)
	requireOK(t, err)
	if len(rows) != 2 || rows[0].ID != first.ChainID || rows[1].ID == first.ChainID {
		t.Fatalf("rename and replacement moved chains: %+v", rows)
	}
}

func TestSourceRenameBackKeepsInitializerProofWithEngineHash(t *testing.T) {
	const originalCLI = "1.0.0-fork.1"
	const timeoutSetting = "CODEGRAPH_PARSE_TIMEOUT_MS"
	newEngine := func(cli string, timeoutMS int, settings map[string]string) Engine {
		body := []byte(fmt.Sprintf(`{"cli":%q,"extraction":3,"schema":4,"search":1,"resolutionInputs":3,"overlay":2,"ambiguousNameCeiling":500,"parseTimeoutMs":%d,"valueReferences":true}`, cli, timeoutMS))
		e := engine(fmt.Sprintf("%x", sha256.Sum256(body)), true)
		e.Release, e.JSON, e.Settings = "v"+cli, body, settings
		return e
	}
	original := newEngine(originalCLI, 10000, map[string]string{})
	for _, tc := range []struct {
		name         string
		registration Engine
		sameHash     bool
	}{
		{"explicit-default-same-hash", newEngine(originalCLI, 10000, map[string]string{timeoutSetting: "10000"}), true},
		{"non-default-timeout-new-hash", newEngine(originalCLI, 20000, map[string]string{timeoutSetting: "20000"}), false},
		{"changed-release-new-hash", newEngine("1.0.0-fork.2", 10000, map[string]string{}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			source := Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}
			renamed := source
			renamed.Repo = "github.com/example/renamed"
			other := Source{Repo: "github.com/example/another", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main", Test: true}
			readTarget := func(hash string) chainState {
				t.Helper()
				chain, err := readChain(f.db.QueryRow(f.ctx, selectChains+` where c.test and c.repository_id = $1 and c.engine_hash = $2`, source.RepositoryID, hash))
				requireOK(t, err)
				return chain
			}
			assertRegistration := func(got, want Engine) {
				t.Helper()
				if got.Hash != want.Hash || got.Release != want.Release || string(got.JSON) != string(want.JSON) ||
					!maps.Equal(got.Settings, want.Settings) {
					t.Fatalf("engine registration hash=%s release=%s JSON=%s settings=%v, want hash=%s release=%s JSON=%s settings=%v",
						got.Hash, got.Release, got.JSON, got.Settings, want.Hash, want.Release, want.JSON, want.Settings)
				}
			}
			if (tc.registration.Hash == original.Hash) != tc.sameHash {
				t.Fatalf("registration hash %s has an unexpected relationship to original hash %s", tc.registration.Hash, original.Hash)
			}

			requireOK(t, f.admin.AddSource(f.ctx, source))
			requireOK(t, f.admin.AddEngine(f.ctx, original))
			f.ports.indexMissing[1] = true
			f.tick()
			initializers := jobsOf(f.ports, KindInitializeIndex, original.Hash)
			if len(initializers) != 1 || !maps.Equal(initializers[0].Engine.Settings, original.Settings) {
				t.Fatalf("want one initializer with the original engine settings, got %+v", initializers)
			}
			first := initializers[0]
			f.ports.indexMissing[1] = false
			f.ports.finish(t, first, regionalSuccess())
			f.ports.onHead = func() { f.ports.indexMissing[1] = true }
			err := f.scheduler().Tick(f.ctx)
			if err == nil || !strings.Contains(err.Error(), "initialized regional index missing in [us-central1]") {
				t.Fatalf("want Central index loss after initializer settlement, got %v", err)
			}
			old := readTarget(original.Hash)
			assertRegistration(old.Engine, original)
			originalProof := f.now
			if state := f.runState(first.Name); state != "done" || old.ID != first.ChainID || old.lastSequence != 0 ||
				old.indexesInitializedAt == nil || !old.indexesInitializedAt.Equal(originalProof) {
				t.Fatalf("original initializer state=%s, chain=%s, sequence=%d, proof=%v, want proof %v before allocation",
					state, old.ID, old.lastSequence, old.indexesInitializedAt, originalProof)
			}

			requireOK(t, f.admin.RemoveSource(f.ctx, source.Repo, true))
			requireOK(t, f.admin.AddSource(f.ctx, other))
			f.ports.indexMissing[1] = false
			f.tick()
			builds := f.ports.builds()
			if len(builds) != 1 || builds[0].Source.RepositoryID != other.RepositoryID || builds[0].Engine.Hash != original.Hash {
				t.Fatalf("want one build of the other source under the original engine, got %+v", builds)
			}
			f.ports.finish(t, builds[0], &Result{Outcome: "engine-mismatch"})
			f.tick()
			if state := f.runState(builds[0].Name); state != "broken" {
				t.Fatalf("engine mismatch build state=%s, want broken", state)
			}
			requireOK(t, f.admin.RemoveSource(f.ctx, other.Repo, true))
			requireOK(t, f.admin.AddSource(f.ctx, renamed))
			moved := readTarget(original.Hash)
			if moved.ID != old.ID || moved.Source.Repo != renamed.Repo || moved.Engine.State != Broken ||
				moved.lastSequence != 0 || moved.indexesInitializedAt != nil {
				t.Fatalf("rename away did not clear proof on the original chain at sequence zero: %+v", moved)
			}

			requireOK(t, f.admin.AddEngine(f.ctx, tc.registration))
			current := readTarget(tc.registration.Hash)
			assertRegistration(current.Engine, tc.registration)
			wantState := Preparing
			if tc.sameHash {
				wantState = Broken
			}
			if (current.ID == old.ID) != tc.sameHash || current.Engine.State != wantState ||
				current.Source.Repo != renamed.Repo || !current.Source.Enabled ||
				current.lastSequence != 0 || current.indexesInitializedAt != nil {
				t.Fatalf("unexpected chain after engine registration: %+v", current)
			}

			f.now = f.now.Add(time.Minute)
			requireOK(t, f.admin.AddSource(f.ctx, source))
			restored := readTarget(original.Hash)
			if restored.ID != old.ID || restored.Source.Repo != source.Repo ||
				restored.Source.RepositoryID != source.RepositoryID || !restored.Source.Enabled || restored.lastSequence != 0 {
				t.Fatalf("rename back did not return the original chain to its storage at sequence zero: %+v", restored)
			}
			if restored.indexesInitializedAt == nil || !restored.indexesInitializedAt.Equal(originalProof) {
				t.Fatalf("rename back did not restore the original initializer proof: got %v, want %v", restored.indexesInitializedAt, originalProof)
			}
			if tc.sameHash {
				assertRegistration(restored.Engine, tc.registration)
				return
			}
			assertRegistration(restored.Engine, original)
			returned := readTarget(tc.registration.Hash)
			assertRegistration(returned.Engine, tc.registration)
			if returned.ID != current.ID || returned.Source.Repo != source.Repo || returned.lastSequence != 0 {
				t.Fatalf("rename back did not retain the new engine chain at sequence zero: %+v", returned)
			}
			if returned.indexesInitializedAt != nil {
				t.Fatalf("rename back copied initializer proof onto the new engine hash: got %v, want no proof", returned.indexesInitializedAt)
			}

			f.ports.indexMissing = [2]bool{true, true}
			f.tick()
			fresh := jobsOf(f.ports, KindInitializeIndex, tc.registration.Hash)
			if len(fresh) != 1 || fresh[0].ChainID != returned.ID || fresh[0].Source.Repo != source.Repo ||
				fresh[0].Engine.Release != tc.registration.Release || !maps.Equal(fresh[0].Engine.Settings, tc.registration.Settings) {
				t.Fatalf("want one fresh initializer with the current registration on the new engine chain, got %+v", fresh)
			}
			f.ports.indexMissing = [2]bool{}
			f.ports.finish(t, fresh[0], regionalSuccess())
			f.tick()
			initialized := readTarget(tc.registration.Hash)
			if state := f.runState(fresh[0].Name); state != "done" || initialized.indexesInitializedAt == nil ||
				!initialized.indexesInitializedAt.Equal(f.now) || initialized.lastSequence != 1 {
				t.Fatalf("fresh initializer state=%s, proof=%v, sequence=%d", state, initialized.indexesInitializedAt, initialized.lastSequence)
			}
		})
	}
}

func TestSourceRenameDuringHeadReadRequiresFreshInputs(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	const renamed = "github.com/example/renamed"
	f.ports.onHead = func() {
		requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: renamed, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
		f.ports.head = commitB
	}
	f.tick()
	if builds := f.ports.builds(); len(builds) != 0 {
		t.Fatalf("proposed a build from a head read under the retired name: %+v", builds)
	}
	f.tick()
	job := f.latest()
	if job.Source.Repo != renamed || job.Source.RepositoryID != testRepositoryID || job.Target != commitB {
		t.Fatalf("fresh build did not use the renamed source and its new head: %+v", job)
	}
}

func TestAuthorizationOnlySourceLookupWithoutSchedulerSideEffects(t *testing.T) {
	f := setup(t)
	const authorizationID int64 = 323456789
	const authorizationRepo = "github.com/example/authorization-fixture"
	f.add(true, engineA)
	source := Source{Repo: authorizationRepo, RepositoryID: authorizationID, DefaultBranch: "main", AuthorizationOnly: true}
	if err := f.admin.AddSource(f.ctx, source); !errors.Is(err, ErrInvalid) {
		t.Fatalf("production authorization-only source returned %v", err)
	}
	source.Test = true
	requireOK(t, f.admin.AddSource(f.ctx, source))
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, true)))
	list, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if list.Revision != 1 || len(list.Sources) != 1 || list.Sources[0].RepositoryID != testRepositoryID {
		t.Fatalf("authorization-only addition changed the published list: %+v", list)
	}
	lookup, err := f.admin.LookupSource(f.ctx, "Example/Authorization-Fixture", authorizationID, true)
	requireOK(t, err)
	if !lookup.Enabled || !lookup.AuthorizationOnly || lookup.RepositoryID != authorizationID {
		t.Fatalf("exact hosted lookup = %+v", lookup)
	}
	for _, missed := range []struct {
		repo string
		id   int64
		test bool
	}{
		{authorizationRepo, testRepositoryID, true},
		{testRepo, authorizationID, true},
		{authorizationRepo, authorizationID, false},
	} {
		if _, err := f.admin.LookupSource(f.ctx, missed.repo, missed.id, missed.test); !errors.Is(err, ErrNotFound) {
			t.Fatalf("hosted lookup %+v returned %v", missed, err)
		}
	}
	if _, err := f.admin.EnqueueFetchProbe(f.ctx, authorizationRepo, "worker-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("authorization-only source qualified for a fetch probe: %v", err)
	}
	if err := f.admin.SetFault(f.ctx, authorizationRepo, Fault{Kind: "invariant"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("authorization-only source qualified for a fault: %v", err)
	}
	marked, err := f.admin.MarkDue(f.ctx, authorizationRepo, "main", authorizationID)
	requireOK(t, err)
	if marked != 0 {
		t.Fatalf("authorization-only push marked %d chains", marked)
	}
	for i, target := range []string{commitA, commitB} {
		f.ports.head = target
		if i == 1 {
			f.repair()
		}
		f.tick()
		for _, job := range f.latestPair(target, int64(i+1)) {
			if job.Source.RepositoryID != testRepositoryID {
				t.Fatalf("build carried the wrong identity: %+v", job.Source)
			}
			f.ports.publish(t, job)
		}
		f.tick()
	}
	chains, err := readChains(f.ctx, f.db, `where c.test`)
	requireOK(t, err)
	if len(chains) != 2 || len(f.ports.builds()) != 4 {
		t.Fatalf("ordinary control should build once per engine in both passes: chains=%+v jobs=%+v", chains, f.ports.created)
	}
	for _, job := range f.ports.created {
		if job.Kind == KindList {
			if job.Source.Repo != "" || job.Source.RepositoryID != 0 || job.Engine.Hash != "" {
				t.Fatalf("list job carried repository or engine identity: %+v", job)
			}
		} else if job.Source.RepositoryID != testRepositoryID {
			t.Fatalf("authorization-only source reached the manager: %+v", job)
		}
	}
	var listRuns, listRunsWithIdentity int
	requireOK(t, f.db.QueryRow(f.ctx, `
		select count(*), count(*) filter (where request ? 'Source' or request ? 'Engine')
		from codegraph_runs where test and kind = 'list'`).Scan(&listRuns, &listRunsWithIdentity))
	if listRuns != 1 || listRunsWithIdentity != 0 {
		t.Fatalf("stored list requests = %d total, %d with repository or engine identity", listRuns, listRunsWithIdentity)
	}
	requireOK(t, f.admin.RemoveSource(f.ctx, authorizationRepo, true))
	after, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if after.Revision != list.Revision {
		t.Fatalf("removing the authorization-only row changed revision from %d to %d", list.Revision, after.Revision)
	}
	if _, err := f.admin.LookupSource(f.ctx, authorizationRepo, authorizationID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed authorization-only row is visible: %v", err)
	}
}
