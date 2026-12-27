package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// A pull an issue's task plan binds is read through its binding even before Dispatch attributes its
// row again, but only with the repository proof of the row's current head and, while no observation
// has proved the pull's immutable identity, on the branch the binding recorded. A row of another
// issue is never read for the binding.
func TestTheObservationReaderReadsAnUnassignedBoundRowOnlyWithItsProof(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 73
	for _, tc := range []struct {
		name, change string
		want         bool
	}{
		{name: "an unassigned bound row with the proof of its head", change: "unassigned", want: true},
		{name: "an unassigned bound row without that proof", change: "unproved"},
		{name: "a bound row another issue holds", change: "other"},
		{name: "an unassigned bound row with that proof on a branch the binding did not record", change: "branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			serveOriginalPull(t, rig, http.StatusOK, repo)
			rig.setPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": number})
			bound := originalPullSnapshot{Repository: repo, Number: number, Head: taskWorkflowHead,
				HeadRepository: repo, OriginalAuthor: "renovate[bot]", OriginalBranch: "deps/x"}
			if got := readOriginalPullWorkflow(t, rig).PullRequests; len(got) != 1 || got[0] != bound {
				t.Fatalf("the binding reads %+v, want %+v", got, bound)
			}
			switch tc.change {
			case "unassigned":
				seedExec(t, rig.database, "no issue holds the bound row yet",
					`update pull_request_heads set issue_key = null where repo = $1 and number = $2`, repo, number)
			case "unproved":
				seedExec(t, rig.database, "no issue holds the bound row, whose head is proven in a fork",
					`update pull_request_heads set issue_key = null, verified_head_repository = 'a-fork/widgets'
					 where repo = $1 and number = $2`, repo, number)
			case "other":
				other := rig.routeTour.issue(t)
				seedExec(t, rig.database, "another issue holds the bound row",
					`update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, repo, number, other.Key)
			case "branch":
				seedExec(t, rig.database, "no issue holds the bound row, now on another branch with the proof of its head",
					`update pull_request_heads set issue_key = null, head_ref = 'deps/other' where repo = $1 and number = $2`, repo, number)
			}
			got := readOriginalPullWorkflow(t, rig).PullRequests
			t.Logf("%s: the workflow reads %+v", tc.change, got)
			if tc.want {
				if len(got) != 1 || got[0] != bound {
					t.Fatalf("the workflow reads %+v, want the proven unassigned bound row %+v", got, bound)
				}
				return
			}
			if len(got) != 0 {
				t.Fatalf("the workflow reads %+v, want no observation of %s#%d", got, repo, number)
			}
		})
	}
}

// An accepted report that holds no pull IDs (an older writer's receipt) still finds its pull by an
// unambiguous attributed observation at the reported name; an observation no issue holds delivers
// nothing, even at the reported name and with the IDs the launch recorded.
func TestTheObservationReaderNeverInfersADeliveryFromAName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		attributed bool
	}{
		{name: "an attributed observation delivers a receipt without IDs", attributed: true},
		{name: "an observation no issue holds delivers nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			seedExec(t, f.database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, settlementRepo)
			attempt := f.take(t, "source", f.team)
			worker := f.worker(t, "session-0123456789abcdef")
			binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
			receipt := f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}"})
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			mergedAt := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
				Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/work",
				VerifiedHeadRepository: settlementRepo, PullRepositoryID: repositoryID, PullRequestID: pullID,
				BaseRef: "main", State: "merged", IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
				EventAt: &mergedAt, CheckedAt: &mergedAt, MergeCommitSHA: strings.Repeat("c", 40), MergedAt: &mergedAt,
			}); err != nil {
				t.Fatalf("record the merge of %s#%d: %v", settlementRepo, settlementPull, err)
			}
			seedExec(t, f.database, "an older writer accepted the report without IDs", `update workflow_run_reports
				set pull_repository_id = null, pull_request_id = null, pull_identity_checked = false where id = $1`, receipt.ID)
			if !tc.attributed {
				seedExec(t, f.database, "no issue holds the merged observation", `update pull_request_heads
					set issue_key = null where repo = $1 and number = $2`, settlementRepo, settlementPull)
			}
			snapshot := f.workflow(t)
			delivered, ready := taskAttemptIn(t, snapshot, attempt).Delivered, taskSlotIn(t, snapshot, "dependent").Ready
			t.Logf("receipt %s: delivered=%t, dependent ready=%t", receipt.ID, delivered, ready)
			if delivered != tc.attributed || ready != tc.attributed {
				t.Fatalf("receipt %s delivered=%t and released its dependent=%t, want %t", receipt.ID, delivered, ready, tc.attributed)
			}
		})
	}
}

const forkParentRepo = "upstream/widgets"

type forkParentRig struct {
	taskSettlementFixture
	attempt, binding string
	worker           tourCaller
	repoID, pullID   int64
	down             atomic.Bool
}

// newForkParentRig launches the source task at acme/widgets#70, a pull of a fork whose parent is
// upstream/widgets. GitHub answers acme/widgets until down is set.
func newForkParentRig(t *testing.T) *forkParentRig {
	t.Helper()
	f := newTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
		map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	seedExec(t, f.database, "record the protected default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, settlementRepo)
	r := &forkParentRig{taskSettlementFixture: f}
	r.repoID, r.pullID = testPullIDs(settlementRepo, settlementPull)
	f.github.answer(http.MethodGet, "/repos/"+settlementRepo, func(w http.ResponseWriter, _ *http.Request) {
		if r.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"id": r.repoID, "full_name": settlementRepo, "default_branch": "main"})
	})
	f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, settlementPull), func(w http.ResponseWriter, _ *http.Request) {
		if r.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"id": r.pullID, "number": settlementPull,
			"base": map[string]any{"repo": map[string]any{"id": r.repoID, "full_name": settlementRepo}}})
	})
	r.attempt = f.take(t, "source", f.team)
	r.worker = f.worker(t, "session-0123456789abcdef")
	r.binding = f.confirmAt(t, r.attempt, r.worker, taskWorkflowHead)
	if p := r.placement(t); p.RepositoryID != r.repoID || p.PullID != r.pullID {
		t.Fatalf("launch 1 recorded %+v at confirmation, want (%d, %d)", p, r.repoID, r.pullID)
	}
	return r
}

func (r *forkParentRig) placement(t *testing.T) report.Placement {
	t.Helper()
	var placement report.Placement
	if err := r.database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, r.issue.Key, r.attempt).Scan(&placement); err != nil {
		t.Fatalf("read the placement: %v", err)
	}
	return placement
}

// parentPull stores what delivery.ReadCommitPulls stores for a pull of the fork's parent learned
// through the fork (migration 20261222142000): keyed under the parent, read_via the fork, with the
// parent's IDs, attributed to this issue, at the fork pull's head.
func (r *forkParentRig) parentPull(t *testing.T, number int) (int64, int64) {
	t.Helper()
	repositoryID, pullID := testPullIDs(forkParentRepo, number)
	seedExec(t, r.database, "a pull of the fork's parent, learned through the fork", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, read_via, attribution_complete,
		 pull_repository_id, pull_request_id)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, now(), now(), $5, true, $6, $7)`,
		forkParentRepo, number, taskWorkflowHead, r.issue.Key, settlementRepo, repositoryID, pullID)
	return repositoryID, pullID
}

// The fork parent's pull of the same number, learned through the fork, shares the fork pull's head
// commit. It is not an observation of the launch's pull: it gives the launch's repository no held
// ID, binds no launch, and stays out of the fork pull's observations.
func TestTheObservationReaderKeepsAForkParentsPullOutOfTheFork(t *testing.T) {
	t.Parallel()
	t.Run("a launch without IDs while GitHub is down", func(t *testing.T) {
		t.Parallel()
		r := newForkParentRig(t)
		seedExec(t, r.database, "an earlier release wrote the placement without IDs", `update workflow_run_launches
			set placement = placement - 'repository_id' - 'pull_id' where issue_key = $1 and run_id = $2 and launch = 1`, r.issue.Key, r.attempt)
		seedExec(t, r.database, "an earlier release observed the fork's pull without IDs", `update pull_request_heads
			set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, settlementRepo, settlementPull)
		parentRepoID, parentPullID := r.parentPull(t, settlementPull)
		r.down.Store(true)
		held, err := workflowstore.HeldRepositoryIDs(t.Context(), r.database.Pool, r.issue.Key, r.attempt, settlementRepo)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := workflowstore.ReadReportPullIdentity(t.Context(), r.database.Pool, r.issue.Key, settlementRepo, settlementPull)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("held repository IDs of %s: %v; identity of %s#%d: %+v; parent's (%d, %d)",
			settlementRepo, held, settlementRepo, settlementPull, identity, parentRepoID, parentPullID)
		if slices.Contains(held, parentRepoID) || identity.RepositoryID == parentRepoID || identity.PullID == parentPullID {
			t.Errorf("the parent's row of %s counts as an observation of %s#%d", forkParentRepo, settlementRepo, settlementPull)
		}
		response := r.submit(t, r.attempt, r.binding, r.worker, report.Facts{Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}"})
		p := r.placement(t)
		t.Logf("report answered %d %s; launch holds (%d, %d)", response.Code, response.Body.String(), p.RepositoryID, p.PullID)
		if response.Code == http.StatusOK || p.RepositoryID != 0 || p.PullID != 0 {
			t.Errorf("the launch at %s took (%d, %d) from a row of %s: %d %s",
				settlementRepo, p.RepositoryID, p.PullID, forkParentRepo, response.Code, response.Body.String())
		}
		for _, pull := range r.workflow(t).PullRequests {
			if strings.EqualFold(pull.Repository, forkParentRepo) {
				t.Errorf("the task workflow reads the parent's pull %s#%d as a task's pull", pull.Repository, pull.Number)
			}
		}
	})
	t.Run("a launch that recorded its IDs", func(t *testing.T) {
		t.Parallel()
		r := newForkParentRig(t)
		r.parentPull(t, settlementPull)
		response := r.submit(t, r.attempt, r.binding, r.worker, report.Facts{Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}"})
		t.Logf("report answered %d %s", response.Code, response.Body.String())
		if response.Code != http.StatusOK {
			t.Fatalf("the parent's pull of the same number refused the anchored launch's report: %d %s", response.Code, response.Body.String())
		}
		var repositoryID, pullID int64
		if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
			from workflow_run_reports where run_id = $1 and state = 'accepted'`, r.attempt).Scan(&repositoryID, &pullID); err != nil {
			t.Fatal(err)
		}
		if repositoryID != r.repoID || pullID != r.pullID {
			t.Fatalf("the receipt holds (%d, %d), want the launch's (%d, %d)", repositoryID, pullID, r.repoID, r.pullID)
		}
	})
}

// A bound pull stored under two spellings is read under both, and the workflow answers for its name
// with the latest observation, even when an older spelling's row sorts first.
func TestTheObservationReaderAnswersWithTheLatestSpellingOfAPull(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 73
	rig := newTaskWorkflowRig(t)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	serveOriginalPull(t, rig, http.StatusOK, repo)
	rig.setPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": number})
	other := strings.ToUpper(repo)
	var first string
	if err := rig.database.Pool.QueryRow(t.Context(), `select least($1::text, $2::text)`, repo, other).Scan(&first); err != nil {
		t.Fatal(err)
	}
	oldHead, newHead := strings.Repeat("e", 40), strings.Repeat("d", 40)
	observe := func(name, head string, at time.Time) {
		t.Helper()
		seedExec(t, rig.database, "observe "+name+" at "+head, `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete, event_at, checked_at,
			 verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
			values ($1, $2, $3, 'deps/x', 'main', 'open', $4, true, $5, $5, $1, $3, $5)
			on conflict (repo, number) do update set head_sha = excluded.head_sha, event_at = excluded.event_at,
				checked_at = excluded.checked_at, verified_repository_head_sha = excluded.verified_repository_head_sha,
				verified_repository_event_at = excluded.verified_repository_event_at`,
			name, number, head, rig.issue.Key, at)
	}
	// The spelling the reader orders first holds the older head.
	now := time.Now().UTC()
	stale, current := first, other
	if first == other {
		current = repo
	}
	observe(stale, oldHead, now.Add(-time.Hour))
	observe(current, newHead, now)
	pulls := readOriginalPullWorkflow(t, rig).PullRequests
	t.Logf("first spelling %s; the workflow reads %+v", first, pulls)
	if len(pulls) != 2 || pulls[0].Repository != first || pulls[0].Head != oldHead {
		t.Fatalf("the workflow reads %+v, want both spellings, %s first at %s", pulls, first, oldHead)
	}
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{repo, other} {
		if p := w.Pull(name, number); p == nil || p.Repository != current || p.Head != newHead {
			t.Fatalf("the workflow answers %+v for %s#%d, want the latest observation %s at %s", p, name, number, current, newHead)
		}
	}
}

// Once an attributed observation proves a bound pull's immutable identity, an unassigned row of the
// bound name is read by that identity, not by its branch: the proved pull is read on a renamed head
// branch, and a row of another pull is never read, even on the branch the binding recorded.
func TestTheObservationReaderReadsAnUnassignedBoundRowByItsProvedIdentity(t *testing.T) {
	t.Parallel()
	const repo, number, spelling = "acme/widgets", 73, "Acme/Widgets"
	for _, tc := range []struct {
		name, branch string
		otherPull    bool
	}{
		{name: "the proved pull on a renamed branch", branch: "deps/renamed"},
		{name: "another pull on the recorded branch", branch: "deps/x", otherPull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			serveOriginalPull(t, rig, http.StatusOK, repo)
			rig.setPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": number})
			repositoryID, pullID := testPullIDs(repo, number)
			var holder string
			if err := rig.database.Pool.QueryRow(t.Context(), `update pull_request_heads
				set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2 and attribution_complete
				returning coalesce(issue_key, '')`, repo, number, repositoryID, pullID).Scan(&holder); err != nil || holder != rig.issue.Key {
				t.Fatalf("the bound row is held by %q (%v), want %s with a complete attribution", holder, err, rig.issue.Key)
			}
			unassignedPull := pullID
			if tc.otherPull {
				unassignedPull = testPullID(repositoryID, number+1)
			}
			newHead := strings.Repeat("d", 40)
			seedExec(t, rig.database, "a later observation of the bound name that no issue holds yet", `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, attribution_complete, event_at, checked_at,
				 verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id)
				values ($1, $2, $3, $4, 'main', 'open', false, now(), now(), $1, $3, now(), $5, $6)`,
				spelling, number, newHead, tc.branch, repositoryID, unassignedPull)
			w, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			current := w.Pull(repo, number)
			t.Logf("the workflow reads %+v; current %+v", w.PullRequests, current)
			if !tc.otherPull {
				if current == nil || current.Repository != spelling || current.Head != newHead {
					t.Fatalf("the workflow answers %+v for %s#%d, want the proved pull's later row %s at %s", current, repo, number, spelling, newHead)
				}
				return
			}
			if current != nil {
				t.Errorf("the workflow answers %+v for %s#%d, want no current observation", current, repo, number)
			}
			for _, pull := range slices.Concat(w.PullRequests, w.PullRequestsForClose()) {
				if pull.Head == newHead {
					t.Errorf("the workflow reads another pull's row %s at %s for the binding", pull.Repository, pull.Head)
				}
			}
		})
	}
}

// Another issue's observation of a bound pull's name under another spelling, later than the issue's
// own or of the same moment with other facts, leaves the pull's current observation unknown: the
// workflow answers with neither row, whichever spelling orders first, shows nothing of the other
// issue's row, and the close still weighs the issue's own observation.
func TestTheObservationReaderLeavesAPullUnknownBesideAnotherIssuesSpelling(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 73
	for _, tc := range []struct {
		name string
		tied bool
	}{
		{name: "a later spelling of another issue"},
		{name: "a spelling of another issue at the same moment, ordered after the issue's own", tied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			serveOriginalPull(t, rig, http.StatusOK, repo)
			rig.setPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": number})
			other := rig.routeTour.issue(t)
			own, theirs := strings.ToUpper(repo), repo
			ownHead, theirHead := strings.Repeat("e", 40), strings.Repeat("d", 40)
			at := databaseNow(t, rig.database.Pool)
			theirAt := at.Add(time.Hour)
			if tc.tied {
				theirAt = at
			}
			seedExec(t, rig.database, "forget the binding's first observation",
				`delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
			observe := func(what, name, head, issue string, eventAt time.Time) {
				t.Helper()
				seedExec(t, rig.database, what, `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete, event_at,
					 verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
					values ($1, $2, $3, 'deps/x', 'main', 'open', $4, true, $5, $1, $3, $5)`, name, number, head, issue, eventAt)
			}
			observe("the issue's own observation, under the spelling that orders first", own, ownHead, rig.issue.Key, at)
			observe("another issue's observation of the same pull", theirs, theirHead, other.Key, theirAt)
			seedExec(t, rig.database, "both observations checked at the same moment",
				`update pull_request_heads set checked_at = $3 where lower(repo) = $1 and number = $2`, repo, number, at)
			w, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			forClose := w.PullRequestsForClose()
			t.Logf("the workflow reads %+v; the close weighs %+v", w.PullRequests, forClose)
			for _, name := range []string{own, theirs} {
				if p := w.Pull(name, number); p != nil {
					t.Errorf("the workflow answers %s at %s for %s#%d, want no current observation", p.Repository, p.Head, name, number)
				}
			}
			for _, pull := range slices.Concat(w.PullRequests, forClose) {
				if pull.Repository == theirs || pull.Head == theirHead {
					t.Errorf("the workflow shows the other issue's row %s at %s", pull.Repository, pull.Head)
				}
			}
			for _, pull := range readOriginalPullWorkflow(t, rig).PullRequests {
				if pull.Repository == theirs || pull.Head == theirHead {
					t.Errorf("the workflow snapshot shows the other issue's row %+v", pull)
				}
			}
			if len(forClose) != 1 || forClose[0].Repository != own || forClose[0].Head != ownHead || forClose[0].State != "open" {
				t.Errorf("the close weighs %+v, want the issue's own open observation %s#%d at %s", forClose, own, number, ownHead)
			}
		})
	}
}

// An issue with no task plan reads its pulls through the positional reader (readLegacyTaskPulls).
// The close still weighs the issue's own open observation of a pull that another issue observed
// later under another spelling, and the order of two spellings observed at the same moment never
// picks which of the issue's own observations decides the pull's delivery.
func TestThePositionalReaderNeverPicksAnObservationByRowOrder(t *testing.T) {
	t.Parallel()
	const number = 71
	for _, tc := range []struct {
		name, project string
		tied          bool
	}{
		{name: "another issue's later spelling", project: "VCLOL"},
		{name: "the issue's own merged spelling at the same moment, ordered first", project: "VCLOT", tied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseRig(t, tc.project)
			rig.protectedMerge(t, 70)
			at := databaseNow(t, rig.database.Pool)
			observe := func(what, name, issue, state, merge string, eventAt time.Time) {
				t.Helper()
				seedExec(t, rig.database, what, `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
					 event_at, merge_commit_sha, merged_at)
					values ($1, $2, $3, 'legion/work', 'main', $4, $5, 'title', true, $6, $7,
					        case when $4 = 'merged' then $6::timestamptz end)`,
					name, number, newHeadCommit, state, issue, eventAt, merge)
			}
			observe("the issue's own open observation", closeRepo, rig.issue, "open", "", at)
			other := strings.ToUpper(closeRepo)
			if tc.tied {
				observe("the issue's own merged observation at the same moment", other, rig.issue, "merged", mergeCommit, at)
			} else {
				another := requireCreatedIssue(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": rig.project, "title": "Another issue", "force": true}, "alice"))
				observe("another issue's later observation", other, another.Key, "open", "", at.Add(time.Hour))
			}
			seedExec(t, rig.database, "both observations checked at the same moment",
				`update pull_request_heads set checked_at = $3 where lower(repo) = $1 and number = $2`, closeRepo, number, at)
			w, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("the workflow reads %+v; the close weighs %+v", w.PullRequests, w.PullRequestsForClose())
			if p := w.Pull(closeRepo, number); p != nil {
				t.Errorf("the workflow answers %s %s for %s#%d, want no current observation", p.Repository, p.State, closeRepo, number)
			}
			refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.ClosePullRequestOpen, closeRepo+"#71")
			if !tc.tied && strings.Contains(refusal.Reason, other) {
				t.Errorf("the refusal shows the other issue's spelling: %q", refusal.Reason)
			}
		})
	}
}
