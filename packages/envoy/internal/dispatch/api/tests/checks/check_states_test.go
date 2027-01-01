//go:build testhooks

package checks_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type failingCIReader struct{ err error }

func (r failingCIReader) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, r.err
}

func (r failingCIReader) ReadHeads(context.Context, []cievents.HeadRef) ([]cievents.Head, error) {
	return nil, r.err
}

func newCheckStatesRigWith(t *testing.T, verification string, options apitest.CheckStatesRigOptions) *testserver.CheckStatesRig {
	t.Helper()
	listener := apitest.NewListenerCIRig(t, cirecordtest.WithVerify(options.CiVerify))
	listener.Reader = listener.Open(listener.Conn)
	return testserver.NewCheckStatesRigOf(t, verification, options, apitest.SettlerServerOptions{CiRecords: listener.Reader, CurrentHeadExpiry: options.CurrentHeadExpiry}, listener)
}

func markIDs(marks []apitest.CheckStateMark) []int64 {
	ids := make([]int64, 0, len(marks))
	for _, mark := range marks {
		ids = append(ids, mark.Id)
	}
	return ids
}

func settleBy(t *testing.T, rig *testserver.CheckStatesRig, settler *apiMoveDelivery.CheckStatesSettlerForTest) []apitest.CheckStatesEvent {
	t.Helper()
	after := apitest.LastEventID(t, rig.Database)
	ran, failed, owed := apiMoveDelivery.CheckStatesSettlerSettleForTest(settler, poolguard.WithTransactionTracking(t.Context()), rig.Issue)
	if !ran || failed || owed {
		t.Fatalf("the settle of %s answered ran=%v failed=%v owed=%v, want a settle that ran and left nothing owed", rig.Issue, ran, failed, owed)
	}
	return apitest.CheckStateEventsAfter(t, rig.Database, after)
}

func wantEventSet(t *testing.T, what string, events []apitest.CheckStatesEvent, want ...apitest.StateWant) {
	t.Helper()
	got := make([]apitest.StateWant, 0, len(events))
	for _, event := range events {
		got = append(got, apitest.WantOf(event))
	}
	wanted := slices.Clone(want)
	compare := func(a, b apitest.StateWant) int {
		return cmp.Or(cmp.Compare(a.Check, b.Check), cmp.Compare(a.Head, b.Head), cmp.Compare(a.State, b.State), cmp.Compare(a.Reason, b.Reason))
	}
	slices.SortFunc(got, compare)
	slices.SortFunc(wanted, compare)
	if !slices.Equal(got, wanted) {
		t.Fatalf("%s: the events are %v, want %v in any order (%v)", what, got, wanted, apitest.EventLines(events))
	}
}

func eventsAt(events []apitest.CheckStatesEvent, repo, head string) []apitest.CheckStatesEvent {
	var at []apitest.CheckStatesEvent
	for _, event := range events {
		if event.Payload.Repo == repo && event.Payload.Head == head {
			at = append(at, event)
		}
	}
	return at
}

func holdsPublishedSet(t *testing.T, database *store.Store, issue, repo, head string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select 1 from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3)`, issue, repo, head).Scan(&held); err != nil {
		t.Fatalf("read the published set of checks at %s: %v", head, err)
	}
	return held
}

func computedState(t *testing.T, settler *apiMoveDelivery.CheckStatesSettlerForTest, issue, repo, head, check string) (apiMoveDelivery.CheckStateAtForTest, bool) {
	t.Helper()
	computed, err := apiMoveDelivery.CheckStatesSettlerComputeForTest(settler, poolguard.WithTransactionTracking(t.Context()), issue)
	if err != nil {
		t.Fatalf("compute the states of %s: %v", issue, err)
	}
	for _, at := range apiMoveDelivery.CheckStatesComputedHeadsForTest(&computed) {
		if apiMoveDelivery.HeadStatesRepoForTest(&at) != repo || apiMoveDelivery.HeadStatesHeadForTest(&at) != head {
			continue
		}
		for _, state := range *apiMoveDelivery.HeadStatesStatesForTest(&at) {
			if (*apiMoveDelivery.CheckStateAtCheckForTest(&state)) == check {
				return state, true
			}
		}
	}
	return apiMoveDelivery.CheckStateAtForTest{}, false
}

func wantPublishedIsComputed(t *testing.T, what string, rig *testserver.CheckStatesRig, check, head string) {
	t.Helper()
	computed, found := computedState(t, rig.Settler, rig.Issue, apitest.CiJobRepository, head, check)
	if !found {
		t.Fatalf("%s: Dispatch computes no state of %s at %s", what, check, head)
	}
	row, held := apitest.PublishedRow(t, rig.Database, rig.Issue, apitest.CiJobRepository, head, check)
	if !held {
		t.Fatalf("%s: no state of %s at %s is published, and Dispatch computes %s/%s", what, check, head, (*apiMoveDelivery.CheckStateAtStateForTest(&computed)), (*apiMoveDelivery.CheckStateAtReasonForTest(&computed)))
	}
	if row.State != (*apiMoveDelivery.CheckStateAtStateForTest(&computed)) || row.Reason != (*apiMoveDelivery.CheckStateAtReasonForTest(&computed)) || row.CiCase != apiMoveDelivery.CheckStateAtCiCaseForTest(&computed) || !apiMoveDelivery.SameStringSetForTest(row.Roles, (*apiMoveDelivery.CheckStateAtRolesForTest(&computed))) {
		t.Fatalf("%s: the published state of %s at %s is %s/%s roles %v, and Dispatch computes %s/%s roles %v",
			what, check, head, row.State, row.Reason, row.Roles, (*apiMoveDelivery.CheckStateAtStateForTest(&computed)), (*apiMoveDelivery.CheckStateAtReasonForTest(&computed)), (*apiMoveDelivery.CheckStateAtRolesForTest(&computed)))
	}
	if left := apitest.MarksOf(t, rig.Database, rig.Issue); left != 0 {
		t.Fatalf("%s: %d marks of %s are left", what, left, rig.Issue)
	}
}

func writerFail(t *testing.T, rig *testserver.CheckStatesRig, exec func(context.Context, string, ...any) error, check, commit string) {
	t.Helper()
	if err := exec(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'fail', 1,
			'{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $3::uuid and block_id = $4`,
		rig.Issue, commit, rig.Verification, check); err != nil {
		t.Fatalf("insert a fail of %s at %s: %v", check, commit, err)
	}
}

func storedResult(t *testing.T, rig *testserver.CheckStatesRig, check, role, verdict, commit, repo string) string {
	t.Helper()
	var id string
	failed := 0
	if verdict == "fail" {
		failed = 1
	}
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor, commit_repo)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, $5, $2, $6, $7,
			'{"kind":"user","id":"alice"}'::jsonb, nullif($8, '')
		from document_blocks where artifact_id = $3::uuid and block_id = $4
		returning id::text`,
		rig.Issue, commit, rig.Verification, check, role, verdict, failed, repo).Scan(&id); err != nil {
		t.Fatalf("store %s's %s of %s at %s: %v", role, verdict, check, commit, err)
	}
	return id
}

func pushHead(t *testing.T, database *store.Store, repo string, number int, before, sha, issue string, at time.Time) {
	t.Helper()
	attributed := issue
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: sha, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, FromEvent: true, Before: before,
	}
	if issue == "" {
		head.IssueKey, head.AttributionSource = nil, "none"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, head); err != nil {
		t.Fatalf("write %s#%d at %.7s: %v", repo, number, sha, err)
	}
}

type holdOnce struct {
	reached chan struct{}
	unblock chan struct{}
	ended   <-chan struct{}
	first   sync.Once
	once    sync.Once
}

func newHoldOnce(t *testing.T) *holdOnce {
	hold := &holdOnce{reached: make(chan struct{}), unblock: make(chan struct{}), ended: t.Context().Done()}
	testcleanup.Add(t, hold.Release)
	return hold
}

func (h *holdOnce) Hook(string) {
	first := false
	h.first.Do(func() { first = true })
	if !first {
		return
	}
	close(h.reached)
	select {
	case <-h.unblock:
	case <-h.ended:
	}
}

func (h *holdOnce) Release() { h.once.Do(func() { close(h.unblock) }) }

func (h *holdOnce) await(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what+" to reach its hook", h.reached)
}
