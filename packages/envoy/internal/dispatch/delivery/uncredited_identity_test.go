package delivery

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const (
	arrivingHead = "7171717171717171717171717171717171717171"
	arrivingBase = "7373737373737373737373737373737373737373"
)

type arrivingPullRig struct {
	*creditedPullRig
	intake        *Intake
	title, commit string
	at            string
	answers       map[string]int64
}

func newArrivingPullRig(t *testing.T, repo, title, commit string) *arrivingPullRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedHeadIssue(t, ctx, pool, 78)
	r := &arrivingPullRig{title: title, commit: commit, at: "2026-12-01T00:00:00Z", answers: map[string]int64{}, creditedPullRig: &creditedPullRig{
		t: t, ctx: ctx, pool: pool, attributor: NewAttributor(), fake: newFakeGitHub(t), broker: events.NewBroker(), repo: repo,
	}}
	r.recordProjectID(0)
	r.fake.installationRepos = []string{deliveryRepo, "acme/gizmos"}
	for _, named := range r.fake.installationRepos {
		r.fake.handle("GET /repos/"+named, func(w http.ResponseWriter, _ *http.Request) {
			id, answered := r.answers[named]
			if !answered {
				http.Error(w, `{"message":"Service unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			answer := map[string]any{"full_name": named, "default_branch": "main"}
			if id != 0 {
				answer["id"] = id
			}
			mustEncode(t, w, answer)
		})
	}
	pull := "GET /repos/" + repo + "/pulls/" + strconv.Itoa(creditedPull)
	r.fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
		repository := map[string]any{"id": creditedRepository, "full_name": repo}
		mustEncode(t, w, map[string]any{
			"id": 772772, "number": creditedPull, "title": r.title, "html_url": "https://github.com/" + repo + "/pull/772",
			"state": "open", "merged": false, "user": map[string]any{"login": "octocat"},
			"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
			"head": map[string]any{"ref": "topic", "sha": arrivingHead, "repo": repository},
			"base": map[string]any{"ref": "main", "sha": arrivingBase, "repo": repository},
		})
	})
	r.fake.handle(pull+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": arrivingHead, "commit": map[string]any{"message": r.commit}}})
	})
	r.intake = newIntake(tuningFor(t), nil, pool, nil, r.fake.newTestClient(), r.broker, nil, r.attributor)
	return r
}

func (r *arrivingPullRig) arrive(repositoryID int64) {
	r.t.Helper()
	payload := map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "state": "open", "repo": r.repo, "number": strconv.Itoa(creditedPull),
		"title": r.title, "body": "", "head_ref": "topic", "head_repo": r.repo, "head_sha": arrivingHead,
		"base_ref": "main", "base_sha": arrivingBase, "url": "https://github.com/" + r.repo + "/pull/772",
		"updated_at": r.at,
	}
	if repositoryID != 0 {
		payload["pull_repository_id"], payload["pull_request_id"] = strconv.FormatInt(repositoryID, 10), "772772"
	}
	if _, err := r.intake.pullRequestWriter().recordPullRequestHead(r.ctx, payload, creditedPull); err != nil {
		r.t.Fatal(err)
	}
}

func (r *arrivingPullRig) branchPass() {
	r.t.Helper()
	r.exec(`delete from repository_default_branch_read_retries`)
	if err := RefreshRepositoryBranches(r.ctx, r.pool, r.broker, r.fake.newTestClient()); err != nil {
		r.t.Logf("the branch pass: %v", err)
	}
}

// Dispatch reads the ids of the projects' repositories in a pass of its own, so a pull request can
// arrive before its project's id. No later event has to come for it to get its issue.
func TestAPullRequestThatArrivesBeforeItsProjectsRepositoryIDGetsItsIssueOnceTheIDIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, title, commit string
		projectID           int64
		want                *string
		rule                int
	}{
		{name: "the ids are the same, the title names the issue", title: creditedIssue, commit: "the work", projectID: creditedRepository, want: &creditedIssue, rule: AttributionRuleVersion},
		{name: "the ids are the same, only a commit names the issue", title: "the work", commit: creditedIssue, projectID: creditedRepository, want: &creditedIssue, rule: AttributionRuleVersion},
		{name: "the ids are the same, nothing names an issue", title: "the work", commit: "the work", projectID: creditedRepository, rule: AttributionRuleVersion},
		{name: "the ids differ", title: creditedIssue, commit: "the work", projectID: creditedRepository + 1, rule: attributionRuleUncredited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArrivingPullRig(t, deliveryRepo, tc.title, tc.commit)
			r.arrive(creditedRepository)
			r.want("after its event", nil, attributionRuleUncredited, false)
			r.refresh()
			r.want("after a refresh before the project's id", nil, attributionRuleUncredited, false)

			r.branchPass()
			r.want("while GitHub does not answer", nil, attributionRuleUncredited, false)
			r.answers[deliveryRepo] = 0
			r.branchPass()
			r.want("once GitHub's answer named no id", nil, attributionRuleUncredited, false)

			r.answers[deliveryRepo] = tc.projectID
			r.exec(`update repository_default_branches set read_at = read_at - interval '2 hours'`)
			r.branchPass()
			r.want("once the project's id is recorded", nil, attributionRuleUncredited, tc.projectID == creditedRepository)
			r.refresh()
			r.want("after a refresh that knows both ids", tc.want, tc.rule, false)
		})
	}
}

func TestAPullRequestThatArrivesWithoutItsOwnRepositoryIDGetsItsIssueByOneRead(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
	r.recordProjectID(creditedRepository)
	r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
	r.arrive(0)
	r.want("after an event that carries no id", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after the refresh", &creditedIssue, AttributionRuleVersion, false)
}

func TestAPullRequestThatArrivesWithoutItsOwnRepositoryIDIsReadOnce(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
	r.arrive(0)
	var own *int64
	if err := r.pool.QueryRow(r.ctx, `select pull_repository_id from pull_request_heads where number = $1`, creditedPull).Scan(&own); err != nil || own != nil {
		t.Errorf("after an event that carries no id the pull request has the repository id %v, %v, want none", own, err)
	}
	r.want("after an event that carries no id", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after a refresh before the project's id", nil, attributionRuleUncredited, false)
	r.answers[deliveryRepo] = creditedRepository
	r.branchPass()
	r.refresh()
	r.want("after the refresh that knows both ids", &creditedIssue, AttributionRuleVersion, false)
}

// An issue can name a repository that is not its project's default, from its creation or by a
// later change, and no write of an issue records that repository's id: the branch pass does.
func TestAPullRequestInTheRepositoryAnIssueNamesGetsTheIssueOnceThePassRecordsItsID(t *testing.T) {
	t.Parallel()
	const own = "acme/gizmos"
	for _, tc := range []struct {
		name    string
		answer  *int64
		offered bool
		want    *string
		rule    int
	}{
		{name: "the ids are the same", answer: new(int64(creditedRepository)), offered: true, want: &creditedIssue, rule: AttributionRuleVersion},
		{name: "the id is absent", rule: attributionRuleUncredited},
		{name: "the ids differ", answer: new(int64(creditedRepository + 1)), rule: attributionRuleUncredited},
	} {
		for _, changed := range []bool{false, true} {
			name := "the issue is created with it"
			if changed {
				name = "the issue is changed to it after the pull request arrived"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				r := newArrivingPullRig(t, own, creditedIssue, "the work")
				r.recordProjectID(creditedRepository + 10)
				if !changed {
					r.exec(`update issues set repo = $2 where key = $1`, creditedIssue, own)
				}
				r.arrive(creditedRepository)
				r.want("after its event", nil, attributionRuleUncredited, false)
				if changed {
					r.exec(`update issues set repo = $2 where key = $1`, creditedIssue, own)
				}
				if tc.answer != nil {
					r.answers[own] = *tc.answer
				}
				r.branchPass()
				r.want("after the branch pass", nil, attributionRuleUncredited, tc.offered)
				r.refresh()
				r.want("after a refresh", tc.want, tc.rule, false)
			})
		}
	}
}

func TestAPullRequestKeepsAnIssueWhoseRepositoryChangesUntilTheNewIDIsRecorded(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
	r.recordProjectID(creditedRepository)
	r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
	r.arrive(creditedRepository)
	r.want("before the change", &creditedIssue, AttributionRuleVersion, false)
	r.exec(`update issues set repo = 'acme/gizmos' where key = $1`, creditedIssue)
	r.branchPass()
	r.refresh()
	r.want("while the new repository's id is absent", &creditedIssue, attributionRuleUnidentified, false)
	r.answers["acme/gizmos"] = creditedRepository + 1
	r.branchPass()
	r.want("once the new repository's id is recorded", &creditedIssue, attributionRuleUnidentified, true)
	r.refresh()
	r.want("after the refresh that knows both ids", nil, attributionRuleUncredited, false)
}

// Two projects can name one repository, and the second's id can come later than the first's.
func TestAPullRequestWaitsForTheIDOfTheProjectItNames(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
	seedProjectRepositoryID(t, r.ctx, r.pool, "OTHR", deliveryRepo, creditedRepository)
	r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
	r.arrive(creditedRepository)
	r.want("while only another project's id is recorded", nil, attributionRuleUncredited, false)
	r.answers[deliveryRepo] = creditedRepository
	r.branchPass()
	r.want("once its own project's id is recorded", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after the refresh that knows both ids", &creditedIssue, AttributionRuleVersion, false)
}

func TestAnIDRecordedBetweenAReadAndItsWriteLeavesThePullRequestDue(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, "the work", creditedIssue)
	read, err := r.attributor.ReadPullRequestHead(r.ctx, r.pool, r.fake.newTestClient(), nil, deliveryRepo, creditedPull, time.Now(), HeadAnswers{})
	if err != nil {
		t.Fatal(err)
	}
	r.answers[deliveryRepo] = creditedRepository
	r.branchPass()
	if _, err := StoreCommitPulls(r.ctx, r.pool, r.broker, read); err != nil {
		t.Fatal(err)
	}
	r.want("after the write of a read from before the project's id", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after the refresh that knows both ids", &creditedIssue, AttributionRuleVersion, false)
}

// A title names an issue only while a repository id holds it, so once the issue moves to another
// repository the event's inputs, which are the stored read's, no longer show the name.
func TestAnEventReusesNoReadOfAnIssueThatItsRepositoryIDHoldsNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   int64
		want *string
		rule int
	}{
		{name: "the other repository's id differs", id: creditedRepository + 1, rule: attributionRuleUncredited},
		{name: "the other repository's id is absent", want: &creditedIssue, rule: attributionRuleUnidentified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
			r.recordProjectID(creditedRepository)
			r.arrive(creditedRepository)
			r.refresh()
			r.want("before the issue moves", &creditedIssue, AttributionRuleVersion, false)
			r.exec(`update issues set repo = 'acme/gizmos' where key = $1`, creditedIssue)
			seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, "acme/gizmos", tc.id)
			r.at = "2026-12-02T00:00:00Z"
			r.arrive(creditedRepository)
			if read := readHead(t, r.ctx, r.pool, r.repo, creditedPull); !sameText(read.IssueKey, tc.want) || read.attributionRule != tc.rule {
				t.Errorf("after its next event the pull request is credited to %q under rule %d, want %q under rule %d",
					creditedTo(read.IssueKey), read.attributionRule, creditedTo(tc.want), tc.rule)
			}
		})
	}
}

func TestAMergedParentPullRequestWhoseReadFailsIsJudgedOnALaterPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	const head = "8585858585858585858585858585858585858585"
	now := time.Now()
	storeParentRow(t, ctx, pool, 85, head, issue, now.Add(-2*time.Hour))
	if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', attribution_rule = $2, pull_repository_id = $3, pull_request_id = $4,
		held_repository_id = $5 where number = $1`, 85, attributionRuleUnidentified, testRepositoryID(parentRepo), testPullRequestID(parentRepo, 85),
		testRepositoryID(forkRepo)); err != nil {
		t.Fatal(err)
	}
	seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, testRepositoryID(forkRepo)+1)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	var failing atomic.Bool
	failing.Store(true)
	merged := parentPullJSON(85, "the work", "legion/"+issue, head, "closed")
	merged["merged"], merged["merged_at"], merged["merge_commit_sha"] = true, "2026-12-14T00:00:00Z", arrivingBase
	fake.handle("GET /repos/"+parentRepo+"/pulls/85", func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mustEncode(t, w, merged)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	pass := func(at time.Time, step, want string) {
		t.Helper()
		if err := reconcile.ReadParentPullRequests(ctx, at); err != nil {
			t.Fatal(err)
		}
		if row, held := readParentRow(t, ctx, pool, parentRepo, 85); !held || creditedTo(row.issueKey) != want {
			t.Errorf("after %s the pull request is credited to %q (stored %t), want %q", step, creditedTo(row.issueKey), held, want)
		}
	}
	pass(now, "a read that fails", issue)
	failing.Store(false)
	pass(now.Add(ParentPullRequestReadEvery+time.Minute), "a read a period on", "")
}
