package upkeep_test

//ci:reads packages/envoy/cmd/dispatch-seed/** TestAKeywordMarkSurvivesEveryDeleteOfThisIssue builds and runs dispatch-seed

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	osexec "os/exec"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const oldRegister = `insert into server_processes (instance, commit, owner_lock_protocol) values ($1, 'earlier', 1)`

func registerOlder(t *testing.T, f *fixture) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, f.Pool, oldRegister, id)
	return id
}

func olderGone(t *testing.T, f *fixture, id uuid.UUID) {
	t.Helper()
	exec(t, f.Pool, `delete from server_processes where instance = $1`, id)
	exec(t, f.Pool, `update search_upkeep_state set older_seen_at = now() - interval '151 seconds' where id`)
}

func addMarks(t *testing.T, f *fixture, n int) {
	t.Helper()
	exec(t, f.Pool, `insert into search_upkeep_marks(source, kind, items) select 'count', 'result', 1 from generate_series(1, $1)`, n)
}

// releaseBeforeAdmit is the release before's admission statement, which writes no row of
// server_process_search_upkeep.
//
//go:embed testdata/release_before_admit.sql
var releaseBeforeAdmit string

// The trigger server_processes_search_upkeep_off reads the registering process's row of
// server_process_search_upkeep once the statement that inserted its server_processes row has run,
// so it tells this build's admission, which writes both rows in one statement, from the release
// before's, which writes no such row. Each case starts from marking on and an activation time:
//   - (a) processes.Register of this build leaves both as they were;
//   - (b) the release before's admission (releaseBeforeAdmit) turns marking off and clears the
//     activation, read in its own transaction;
//   - (c) a heartbeat of that process, and the renewal of its lapsed row by the same admission,
//     are updates, which fire no insert trigger, so they leave both as they were;
//   - (d), the control: this build's two rows written in two statements, the process row first,
//     turn marking off, since the trigger fires at the end of the first statement and finds no
//     row there, so a change that moves the row out of admission's statement fails (a).
func TestTheRegistrationTriggerReadsTheRowOfItsOwnStatement(t *testing.T) {
	f := openFixture(t, false)
	activated := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	activate := func() {
		t.Helper()
		exec(t, f.Pool, `update search_upkeep_state set marking = true, activated_at = $1 where id`, activated)
	}
	state := func(q store.Queryer) (bool, *time.Time) {
		t.Helper()
		var marking bool
		var activatedAt *time.Time
		must(t, q.QueryRow(t.Context(), `select marking, activated_at from search_upkeep_state where id`).Scan(&marking, &activatedAt))
		return marking, activatedAt
	}
	requireOn := func(what string, q store.Queryer) {
		t.Helper()
		if marking, at := state(q); !marking || at == nil || !at.Equal(activated) {
			t.Errorf("%s: marking %t, activated_at %v; want marking on and activated_at %s as it was", what, marking, at, activated)
		}
	}
	requireOff := func(what string, q store.Queryer) {
		t.Helper()
		if marking, at := state(q); marking || at != nil {
			t.Errorf("%s: marking %t, activated_at %v; want marking off and no activation", what, marking, at)
		}
	}

	activate()
	registration, err := processes.Register(t.Context(), f.Pool, processes.Instance{SigningKeys: []string{"key"}})
	must(t, err)
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	requireOn("(a) this build's registration", f.Pool)

	activate()
	earlier := uuid.NewString()
	admitEarlier := func(db executer) {
		t.Helper()
		exec(t, db, releaseBeforeAdmit, earlier, "release-before", "build-release-before", []string{"key"}, 1, 1, "", false,
			store.OwnerLockProtocol, processes.LegionStateIntake, processes.KeywordSpecVectors)
	}
	tx := begin(t, f, pgx.ReadCommitted)
	admitEarlier(tx)
	requireOff("(b) the release before's registration, read in its transaction", tx)
	must(t, tx.Commit(t.Context()))

	activate()
	// The release before's heartbeat of a live row (Registration.renew).
	exec(t, f.Pool, `update server_processes set heartbeat_at = now() where instance = $1`, earlier)
	requireOn("(c) a heartbeat of the release before's process", f.Pool)
	exec(t, f.Pool, `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1`, earlier)
	admitEarlier(f.Pool)
	requireOn("(c) the release before's renewal of its lapsed row", f.Pool)

	activate()
	mine := uuid.NewString()
	tx = begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `insert into server_processes (instance, signing_keys, owner_lock_protocol, legion_state_intake) values ($1, '{key}', $2, $3)`,
		mine, store.OwnerLockProtocol, processes.LegionStateIntake)
	exec(t, tx, `insert into server_process_search_upkeep (instance) values ($1)`, mine)
	requireOff("(d) this build's two rows in two statements, the process row first", tx)
}

func TestMarksDoNotPileUpWhileTheGateIsOff(t *testing.T) {
	f := openFixture(t, false)
	f.api(t)
	issue := f.create(t, "Title before the older process", "")
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	must(t, embedqueue.FillCoverage(t.Context(), f.Store))
	must(t, hold.Release(t.Context()))
	const held = "Title whose write was in flight at registration"
	barrier := holdTitle(t, f, held, false)
	write := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": held})
	storetest.WaitForLockWaiters(t, barrier, 1)
	older := registerOlder(t, f)
	f.start(t, nil)
	must(t, barrier.Rollback(t.Context()))
	answered(t, testwait.Receive(t, "the in-flight title to commit", write), http.StatusOK)
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the holder to discard the in-flight write's marks", func() bool {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	before := number(t, f, `select count(*) from search_upkeep_enqueues`)
	for i := range 1200 {
		if i%20 == 0 {
			exec(t, f.Pool, `update server_processes set heartbeat_at = now() where instance = $1`, older)
		}
		f.title(t, issue.Key, fmt.Sprintf("Title while marking is off %d", i))
	}
	requireNoMarkLeft(t, f)
	if wrote := number(t, f, `select count(*) from search_upkeep_enqueues`); wrote != before {
		t.Fatalf("the worker applied %d records while the gate was off", wrote-before)
	}
	olderGone(t, f, older)
	testwait.Eventually(t, "the holder to reactivate", func() bool {
		g, err := upkeep.ReadGate(t.Context(), f.Pool)
		must(t, err)
		return g.On
	})
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	testwait.Eventually(t, "no marks left after reactivation", func() bool {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	requireNoMarkLeft(t, f)
	requireHeadCounts(t, f)
	for _, path := range coveragePaths {
		data := f.request(t, http.MethodGet, path, nil, http.StatusOK)
		var got model.SearchCoverage
		must(t, json.Unmarshal(data, &got))
		if got.Kinds.Issue.Items != 1 || got.Kinds.Issue.Lacking != 1 {
			t.Fatalf("%s: issue counts = %+v, want one lacking issue", path, got.Kinds.Issue)
		}
	}
}

func TestAKeywordMarkSurvivesEveryDeleteOfThisIssue(t *testing.T) {
	f := openFixture(t, false)
	f.api(t)
	w, _ := f.worker(t)
	exec(t, f.Pool, `insert into search_upkeep_marks(source) values ('keyword')`)
	check := func() {
		t.Helper()
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = 'keyword'`); n != 1 {
			t.Fatalf("%d keyword marks, want 1", n)
		}
	}
	addMarks(t, f, 1)
	must(t, w.Activate(t.Context()))
	requireNoMarkLeft(t, f)
	check()
	f.create(t, "Worker batch", "")
	drain(t, w, f)
	check()
	addMarks(t, f, 1)
	registerOlder(t, f)
	must(t, w.GateOff(t.Context()))
	requireNoMarkLeft(t, f)
	check()

	// The seed requires an empty corpus. Reuse the same keyword sentinel in
	// an empty migrated database and run the actual command's delete path.
	seed := openFixture(t, false)
	exec(t, seed.Pool, `insert into search_upkeep_marks (source, key) values ('keyword', 'seed sentinel')`)
	bin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed", Flags: []string{"-p=1"}})
	cmd := osexec.CommandContext(t.Context(), bin, "--no-migrate", "--scale", "0.001", "--database-url", seed.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run dispatch-seed: %v\n%s", err, output)
	}
	requireNoMarkLeft(t, seed)
	if n := number(t, seed, `select count(*) from search_upkeep_marks where source='keyword' and key='seed sentinel'`); n != 1 {
		t.Fatalf("dispatch-seed left %d keyword sentinel marks, want 1", n)
	}
}

// Run's release of its hold as it stops is bounded by two seconds unless Config.ReleaseTimeout
// names a shorter bound: the zero value every deployment leaves keeps the two seconds, a longer
// value is cut to them, and a shorter one is taken, so the setting can only shorten the release.
func TestTheWorkersReleaseBoundIsTwoSecondsUnlessShorter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero", timeout: 0, want: 2 * time.Second},
		{name: "above two seconds", timeout: 5 * time.Second, want: 2 * time.Second},
		{name: "below two seconds", timeout: 90 * time.Millisecond, want: 90 * time.Millisecond},
	} {
		if got := upkeep.ReleaseBound(upkeep.Config{ReleaseTimeout: row.timeout}); got != row.want {
			t.Errorf("%s: the release bound of Config{ReleaseTimeout: %v} is %v, want %v", row.name, row.timeout, got, row.want)
		}
	}
}
