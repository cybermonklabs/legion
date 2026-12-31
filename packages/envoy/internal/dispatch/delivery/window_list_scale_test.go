package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// TestTheCIViewsOfManyApprovedPullRequests prints the time that a pass takes for them.
func TestTheCIViewsOfManyApprovedPullRequests(t *testing.T) {
	t.Parallel()
	const approved, runs = 100, 40
	rig := newPartsRig(t)
	rig.seedRead(t, callsRepo, numbersTo(1, approved)...)
	took := func(source string) {
		t.Helper()
		turn := windowTurn{end: rig.clock.Now().Add(time.Minute)}
		begin := time.Now()
		read, err := rig.r.readApprovedChecks(t.Context(), windowRepo{callsRepo, "acme", "widgets"}, turn, &windowPassCost{})
		if err != nil || read != approved {
			t.Fatalf("%s: %d views made, want %d: %v", source, read, approved, err)
		}
		t.Logf("%s: %d views of %d check runs each in %s", source, read, runs, time.Since(begin).Round(time.Millisecond))
	}

	writer := cieventstest.New(t, rig.r.pool)
	for first := 1; first <= approved; first += 20 {
		var batch []cieventstest.Run
		for number := first; number < first+20; number++ {
			for run := range runs {
				id := int64(number*runs + run)
				batch = append(batch, cieventstest.Run{Repo: callsRepo, SHA: fmt.Sprintf("head-%d", number), Name: fmt.Sprintf("check-%d", run),
					ID: id, SuiteID: id - int64(run%4), Conclusion: "success"})
			}
		}
		writer.Head(batch...)
	}
	rig.exec(t, `delete from pull_request_event_window_checks`)
	rig.r.ci = cievents.StoreReader{Queryer: rig.r.pool}
	took("the CI lane serves")
	if got := rig.count(t, `select count(*) from pull_request_event_window_checks where not unread`); got != approved {
		t.Errorf("%d views are stored, want %d", got, approved)
	}

	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	bucket := testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: natsgo.FileStorage})
	for number := 1; number <= approved; number++ {
		state := cirecord.State{Owner: "acme", Repo: "widgets", Number: fmt.Sprint(number), SHA: fmt.Sprintf("head-%d", number), Checks: map[string]cirecord.Check{}}
		for run := range runs {
			state.Checks[fmt.Sprintf("check-%d", run)] = cirecord.Check{Status: "completed", Conclusion: "success", AppID: "15368", SuiteID: fmt.Sprint(run % 4),
				StartedAt: windowRunStart.Format(time.RFC3339), CompletedAt: windowRunStart.Format(time.RFC3339)}
		}
		value, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bucket.Put(cirecord.Key(state.Owner, state.Repo, state.Number, state.SHA), value); err != nil {
			t.Fatal(err)
		}
	}
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := cirecord.OpenReader(conn, js)
	if err != nil {
		t.Fatal(err)
	}
	if err := cievents.SetServing(t.Context(), rig.r.pool, 0, false); err != nil {
		t.Fatal(err)
	}
	rig.r.WithLegacyCI(legacy)
	took("the CI lane does not serve")
	if got := rig.count(t, `select count(*) from pull_request_window_checks where not unread`); got != approved {
		t.Errorf("%d views of the older record are stored, want %d", got, approved)
	}
}

// TestAConflictAtTenTimesCountsWithinTwoHours has a push to the base before each pass, so no answer is
// ever newer than the last push, and the last approved pull request in the turn has a conflict. A query
// asks about a tenth of the pull requests that it asks about in GitHub, for a tenth of the 4,060.
func TestAConflictAtTenTimesCountsWithinTwoHours(t *testing.T) {
	t.Parallel()
	const approved = 406
	for name, unanswered := range map[string]int{"each has an answer": 0, "more have none": 100} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t)
			rig.r.list.pages, rig.r.list.conflicts = 1, windowApprovedMergeableReads/10
			for number := 1; number <= approved+unanswered; number++ {
				rig.open(number)
			}
			rig.seedRead(t, callsRepo, numbersTo(1, approved+unanswered)...)
			rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
				values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, callsRepo)
			rig.exec(t, `update pull_request_window_facts set mergeable_head = null, mergeable_base_ref = null where number > $1`, approved)
			rig.answerConflicts("UNKNOWN", numbersTo(approved+1, approved+unanswered)...)
			rig.answerConflicts("CONFLICTING", approved)
			begin, base := rig.clock.Now(), "base"
			passes := 0
			for ; rig.mergeables(t, approved) != "-"; passes++ {
				if took := rig.clock.Now().Sub(begin); took >= 2*time.Hour {
					t.Fatalf("the conflict does not count %s after the push", took)
				}
				next := fmt.Sprintf("base-%d", passes)
				rig.pushLost(next)
				rig.route(t, windowBodyEnvelope(t, "push-"+next, "push.branch.main", "push", windowPushBody(base, next, "a.go")))
				base = next
				rig.pass(t)
			}
			t.Logf("the conflict counts after %d passes, %s", passes, rig.clock.Now().Sub(begin))
			if left := rig.count(t, `select count(*) from pull_request_window_facts where number > $1 and mergeable_head is not null`, approved); left != 0 {
				t.Errorf("%d pull requests that GitHub gave no answer for have one", left)
			}
		})
	}
}
