package delivery

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOrdinaryCIEventIsAppliedWhileTheAnswersStandStill(t *testing.T) {
	t.Parallel()
	const answers = 300
	ctx := t.Context()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	r.standIn()
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybustest.DispatchCIDurable, cievidence.CopiesSubjects)

	held := r.tuning
	free := newCIIntakeTuning()
	free.fetchWait, free.bindEvery, free.log = held.fetchWait, held.bindEvery, held.log
	release, reached := r.blockCommits(nil)
	r.startLane(cievidence.NotificationsDurable)
	r.tuning = free
	r.startLane(envoybustest.DispatchCIDurable)
	t.Cleanup(release)

	answered, ordinary := repairSHA(1), repairSHA(2)
	for i := range answers {
		at := time.Now()
		r.publish(contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: int64(1000 + i), Need: "11", HeadSHA: answered,
			Reason: contracts.RepairOverdue, Boundary: 1, BoundaryEpoch: 1, ReadAt: at, Status: 200,
			Phase: contracts.RepairPhaseObject,
			Body:  json.RawMessage(runSeed{id: int64(1000 + i), suite: 5, sha: answered, status: "completed", conclusion: "success", at: at}.json()),
		}))
	}
	testwait.Until(t, "the answers' first batch to reach its commit", func() (string, bool) {
		return fmt.Sprintf("%d batches", reached()), reached() > 0
	})

	recorded := func(sha string) (n int) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `select count(*) from ci_check_runs where head_sha = $1`, sha).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	event := ciEnvelope(contracts.GithubCheckRun, "ordinary",
		runSeed{id: 9000, suite: 6, sha: ordinary, status: "completed", conclusion: "success", at: time.Now()}.delivery("completed"))
	event.Topic = contracts.GitHubCICopyReferenceStreamSubject(event.Topic)
	r.publish(event)
	testwait.Until(t, "the ordinary event to be recorded while the answers stand still", func() (string, bool) {
		n := recorded(ordinary)
		return fmt.Sprintf("%d recorded", n), n == 1
	})
	if n := recorded(answered); n != 0 {
		t.Fatalf("%d answers are recorded while their lane is held, want 0", n)
	}
	release()
	testwait.Until(t, "every answer to be recorded after the release", func() (string, bool) {
		n := recorded(answered)
		return fmt.Sprintf("%d of %d recorded", n, answers), n == answers
	})
}
