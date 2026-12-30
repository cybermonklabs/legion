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
	return r
}

func (r *arrivingPullRig) arrive(repositoryID int64) {
	r.t.Helper()
	facts := map[string]string{
		"title": r.title, "head_ref": "topic", "head_sha": arrivingHead, "url": "https://github.com/" + r.repo + "/pull/772",
	}
	if repositoryID != 0 {
		facts["pull_repository_id"], facts["pull_request_id"] = strconv.FormatInt(repositoryID, 10), "772772"
	}
	r.event(r.at, facts)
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
			r.exec(`update repository_default_branches set read_at = read_at - interval '25 hours'`)
			r.branchPass()
			r.want("once the project's id is recorded", nil, attributionRuleUncredited, tc.projectID == creditedRepository)
			r.refresh()
			r.want("after a refresh that knows both ids", tc.want, tc.rule, false)
		})
	}
}

func TestAPullRequestWithoutItsRepositoryIDGetsItsIssueAtItsNextReadWhereTheProjectsIDIsKnown(t *testing.T) {
	t.Parallel()
	r := newArrivingPullRig(t, deliveryRepo, creditedIssue, "the work")
	r.recordProjectID(creditedRepository)
	r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
	r.arrive(0)
	r.want("after an event that carries no id", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after the refresh", &creditedIssue, AttributionRuleVersion, false)
}

func TestAPullRequestWithoutItsRepositoryIDIsReadOnceBeforeTheProjectsIDAndOnceAfterIt(t *testing.T) {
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

// Each release up to 59.7.2 stamps a row whose read GitHub failed with its own rule, so such a row
// looks judged.
func TestAMergedParentPullRequestThatAnOlderReleaseStampedAfterAFailedReadIsReadOnce(t *testing.T) {
	t.Parallel()
	const pull, head = "GET /repos/" + parentRepo + "/pulls/73", "7474747474747474747474747474747474747474"
	const olderRule = 18
	for _, tc := range []struct {
		name           string
		refused, again bool
	}{
		{name: "GitHub answers"},
		{name: "GitHub refuses the pull request", refused: true},
		{name: "the older release fails a read once more beside this one", again: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			now := time.Now()
			storeParentRow(t, ctx, pool, 73, head, issue, now.Add(-2*time.Hour))
			stampedByTheOlderRelease := func(at time.Time) {
				t.Helper()
				if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', issue_key = null, attribution_complete = false, attribution_rule = $1,
					pull_repository_id = null, pull_request_id = null, read_inputs_digest = '', checked_at = $2 where number = 73`, olderRule, at); err != nil {
					t.Fatal(err)
				}
			}
			stampedByTheOlderRelease(now.Add(-2 * time.Hour))
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, testRepositoryID(forkRepo))
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			var reads atomic.Int32
			merged := parentPullJSON(73, "the work", "topic", head, "closed")
			merged["merged"], merged["merged_at"], merged["merge_commit_sha"] = true, "2026-12-14T00:00:00Z", arrivingBase
			fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if tc.refused {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mustEncode(t, w, merged)
			})
			fake.handle(pull+"/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{"message": issue + ": the work"}}})
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			pass := func(step string, at time.Time, wantReads int32) {
				t.Helper()
				if err := reconcile.ReadParentPullRequests(ctx, at); err != nil {
					t.Fatal(err)
				}
				if got := reads.Load(); got != wantReads {
					t.Errorf("after %s GitHub was asked %d times for the pull request, want %d", step, got, wantReads)
				}
				row := readHead(t, ctx, pool, parentRepo, 73)
				if row.attributionRule != AttributionRuleVersion {
					t.Errorf("after %s the row stands at rule %d, want %d", step, row.attributionRule, AttributionRuleVersion)
				}
				var pullRequestID int64
				if err := pool.QueryRow(ctx, `select coalesce(pull_request_id, 0) from pull_request_heads where number = 73`).Scan(&pullRequestID); err != nil {
					t.Fatal(err)
				}
				if credited := !tc.refused; (creditedTo(row.IssueKey) == issue) != credited || (pullRequestID != 0) != credited {
					t.Errorf("after %s the row is credited to %q with pull request id %d, want both only from an answered read", step, creditedTo(row.IssueKey), pullRequestID)
				}
			}
			pass("the first pass", now, 1)
			pass("a pass at the same moment", now, 1)
			later := now.Add(ParentPullRequestReadEvery + time.Minute)
			pass("a pass a period on", later, 1)
			if tc.again {
				stampedByTheOlderRelease(later)
				pass("a pass a period after the older release's failed read", later.Add(ParentPullRequestReadEvery+time.Minute), 2)
			}
		})
	}
}

func TestAnAnswerThatAParentPullRequestsRowRefusesIsNotReadInEveryPass(t *testing.T) {
	t.Parallel()
	const pull, stored, other = "GET /repos/" + parentRepo + "/pulls/74", "7575757575757575757575757575757575757575", "7676767676767676767676767676767676767676"
	const older = "2026-12-01T00:00:00Z"
	for _, tc := range []struct {
		name            string
		state, answered string
		updated         string
		unread          bool
		readAPeriodOn   bool
	}{
		{name: "a merged one, GitHub answers an open one", state: "merged", answered: "open"},
		{name: "a merged one, GitHub answers a closed one", state: "merged", answered: "closed"},
		{name: "a merged one that no read stamped, GitHub answers an open one", state: "merged", answered: "open", unread: true},
		{name: "a merged one, GitHub answers an older merged one", state: "merged", answered: "merged", updated: older, readAPeriodOn: true},
		{name: "an open one, GitHub answers an older open one", state: "open", answered: "open", updated: older, readAPeriodOn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			now := time.Now()
			storeParentRow(t, ctx, pool, 74, stored, issue, now.Add(-2*time.Hour))
			if _, err := pool.Exec(ctx, `update pull_request_heads set state = $1, attribution_rule = 18,
				checked_at = case when not $2 then checked_at end where number = 74`, tc.state, tc.unread); err != nil {
				t.Fatal(err)
			}
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, testRepositoryID(forkRepo))
			answer := parentPullJSON(74, "another work", "topic", other, tc.answered)
			if tc.answered == "merged" {
				answer["state"], answer["merged"], answer["merged_at"], answer["merge_commit_sha"] = "closed", true, older, arrivingBase
			}
			if tc.updated != "" {
				answer["updated_at"] = tc.updated
			}
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			var reads atomic.Int32
			fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				mustEncode(t, w, answer)
			})
			fake.handle(pull+"/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{map[string]any{"sha": other, "commit": map[string]any{"message": "another work"}}})
			})
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			pass := func(step string, at time.Time, wantReads int32) {
				t.Helper()
				if err := reconcile.ReadParentPullRequests(ctx, at); err != nil {
					t.Fatal(err)
				}
				if got := reads.Load(); got != wantReads {
					t.Errorf("after %s GitHub was asked %d times, want %d", step, got, wantReads)
				}
				if row := readHead(t, ctx, pool, parentRepo, 74); row.HeadSHA != stored || row.State != tc.state || creditedTo(row.IssueKey) != issue {
					t.Errorf("after %s the row is %s at %s, credited to %q, want it as stored", step, row.State, row.HeadSHA, creditedTo(row.IssueKey))
				}
			}
			pass("the first pass", now, 1)
			pass("the next pass", now.Add(5*time.Minute), 1)
			wantReads := int32(1)
			if tc.readAPeriodOn {
				wantReads = 2
			}
			pass("a pass a period on", now.Add(ParentPullRequestReadEvery+time.Minute), wantReads)
		})
	}
}

func TestARefusedAnswerLeavesTheReadThatAnEventAsksFor(t *testing.T) {
	t.Parallel()
	const pull, stored = "GET /repos/" + parentRepo + "/pulls/77", "7777777777777777777777777777777777777777"
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now()
	storeParentRow(t, ctx, pool, 77, stored, issue, now.Add(-2*time.Hour))
	if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where number = 77`); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: parentRepo, Number: 77, HeadSHA: stored, HeadRef: "topic", BaseRef: "main", State: "open",
			Title: "the work", URL: parentURL(77), EventAt: &now, FromEvent: true,
		}); err != nil {
			t.Errorf("write the event during the read: %v", err)
		}
		mustEncode(t, w, parentPullJSON(77, "the work", "topic", stored, "open"))
	})
	fake.handle(pull+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": stored, "commit": map[string]any{"message": "the work"}}})
	})
	if err := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor()).ReadParentPullRequests(ctx, now); err != nil {
		t.Fatal(err)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 77)
	if !held || row.readVia != nil {
		t.Fatalf("control: the event did not write the row during the read: %+v (held %t)", row, held)
	}
	if row.checkedAt != nil {
		t.Errorf("the pass stamped the row that the event left unread at %s", row.checkedAt)
	}
}

// The pass reads a merged pull request of a fork's parent again only while its row asks for it, so
// a read that GitHub did not answer whole must not count as the one that the row waited for.
func TestAMergedParentPullRequestWhoseReadFailsIsJudgedOnALaterPass(t *testing.T) {
	t.Parallel()
	const pull, head = "GET /repos/" + parentRepo + "/pulls/85", "8585858585858585858585858585858585858585"
	issue := "HEAD-3"
	for _, tc := range []struct {
		name, fails, headRef string
		commit               string
		credited             *string
		rule                 int
		unread               bool
		projectID            int64
		want                 *string
	}{
		{name: "it keeps an issue of another repository, the pull request fails", fails: pull, headRef: "legion/" + issue,
			credited: &issue, rule: attributionRuleUnidentified, projectID: testRepositoryID(forkRepo) + 1},
		{name: "it keeps an issue it no longer names, the commit list fails", fails: pull + "/commits", headRef: "topic",
			credited: &issue, rule: attributionRuleUnidentified, projectID: testRepositoryID(forkRepo)},
		{name: "it is credited to nobody, the pull request fails", fails: pull, headRef: "topic", commit: issue,
			rule: attributionRuleUncredited, projectID: testRepositoryID(forkRepo), want: &issue},
		{name: "it is credited to nobody, the commit list fails", fails: pull + "/commits", headRef: "topic", commit: issue,
			rule: attributionRuleUncredited, projectID: testRepositoryID(forkRepo), want: &issue},
		{name: "no read had its commit list, the pull request fails", fails: pull, headRef: "topic", commit: issue,
			rule: AttributionRuleVersion, unread: true, projectID: testRepositoryID(forkRepo), want: &issue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedHeadIssue(t, ctx, pool, 3)
			now := time.Now()
			storeParentRow(t, ctx, pool, 85, head, issue, now.Add(-2*time.Hour))
			if _, err := pool.Exec(ctx, `update pull_request_heads set state = 'merged', issue_key = $6, attribution_rule = $2, pull_repository_id = $3,
				pull_request_id = $4, held_repository_id = $5 where number = $1`, 85, tc.rule, testRepositoryID(parentRepo), testPullRequestID(parentRepo, 85),
				testRepositoryID(forkRepo), tc.credited); err != nil {
				t.Fatal(err)
			}
			if tc.unread {
				if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null, facts_at = null, attribution_complete = false where number = 85`); err != nil {
					t.Fatal(err)
				}
			}
			seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, tc.projectID)
			if _, err := pool.Exec(ctx, `update project_repository_ids set recorded_at = $1`, now.Add(-30*time.Minute)); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			var failing atomic.Bool
			var reads atomic.Int32
			failing.Store(true)
			merged := parentPullJSON(85, "the work", tc.headRef, head, "closed")
			merged["merged"], merged["merged_at"], merged["merge_commit_sha"] = true, "2026-12-14T00:00:00Z", arrivingBase
			for route, answer := range map[string]any{
				pull:              merged,
				pull + "/commits": []any{map[string]any{"sha": head, "commit": map[string]any{"message": tc.commit + ": the work"}}},
			} {
				fake.handle(route, func(w http.ResponseWriter, _ *http.Request) {
					if route == pull {
						reads.Add(1)
					}
					if failing.Load() && route == tc.fails {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					mustEncode(t, w, answer)
				})
			}
			reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
			at := now
			pass := func(step string, want *string, wantReads bool) {
				t.Helper()
				before := reads.Load()
				if err := reconcile.ReadParentPullRequests(ctx, at); err != nil {
					t.Fatal(err)
				}
				if row, held := readParentRow(t, ctx, pool, parentRepo, 85); !held || !sameText(row.issueKey, want) {
					t.Errorf("after %s the pull request is credited to %q (stored %t), want %q", step, creditedTo(row.issueKey), held, creditedTo(want))
				}
				if read := reads.Load() > before; read != wantReads {
					t.Errorf("%s asks GitHub for the pull request: %t, want %t", step, read, wantReads)
				}
			}
			pass("the pass whose read fails", tc.credited, true)
			at = now.Add(ParentPullRequestReadEvery / 2)
			pass("a pass less than a period on", tc.credited, false)
			failing.Store(false)
			at = now.Add(ParentPullRequestReadEvery + time.Minute)
			pass("a pass a period on", tc.want, true)
			at = at.Add(ParentPullRequestReadEvery + time.Minute)
			pass("a pass after the answered read", tc.want, false)
		})
	}
}
