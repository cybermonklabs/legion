package delivery

import (
	"context"
	"net/http"
	"strconv"
	"sync"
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
			r.exec(`update repository_default_branches set read_at = read_at - interval '2 hours'`)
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

// A commit names an issue only while the id of the issue's own repository holds it, so a pull
// request whose commit names it keeps it while the id of the repository it moves to is unknown, and
// is taken from it once that id is known and differs. A title's one key names an issue while its
// project records the pull request's repository id (rule 22, INFRA-6481), so the move leaves it
// credited under the rule throughout.
func TestAPullRequestKeepsAnIssueWhoseRepositoryChangesUntilTheNewIDIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		title, commit string
		absent, known int
		offered       bool
		after         *string
		rule          int
	}{
		{name: "a commit names it", title: "the work", commit: creditedIssue,
			absent: attributionRuleUnidentified, known: attributionRuleUnidentified, offered: true, rule: attributionRuleUncredited},
		{name: "the title names it", title: creditedIssue, commit: "the work",
			absent: AttributionRuleVersion, known: AttributionRuleVersion, after: &creditedIssue, rule: AttributionRuleVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArrivingPullRig(t, deliveryRepo, tc.title, tc.commit)
			r.recordProjectID(creditedRepository)
			r.exec(`update project_repository_ids set recorded_at = now() - interval '1 day'`)
			r.arrive(creditedRepository)
			r.refresh()
			r.want("before the change", &creditedIssue, AttributionRuleVersion, false)
			r.exec(`update issues set repo = 'acme/gizmos' where key = $1`, creditedIssue)
			r.branchPass()
			r.refresh()
			r.want("while the new repository's id is absent", &creditedIssue, tc.absent, false)
			r.answers["acme/gizmos"] = creditedRepository + 1
			r.branchPass()
			r.want("once the new repository's id is recorded", &creditedIssue, tc.known, tc.offered)
			r.refresh()
			r.want("after the refresh that knows both ids", tc.after, tc.rule, false)
		})
	}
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
	if _, err := StoreCommitPulls(r.ctx, r.pool, r.broker, read, StoredCommitPulls{}); err != nil {
		t.Fatal(err)
	}
	r.want("after the write of a read from before the project's id", nil, attributionRuleUncredited, true)
	r.refresh()
	r.want("after the refresh that knows both ids", &creditedIssue, AttributionRuleVersion, false)
}

// A commit names an issue only while the id of the issue's own repository holds it, so once the
// issue moves to another repository the event's inputs, which are the stored read's, no longer show
// the name. A title's one key names an issue while its project records the pull request's
// repository id (rule 22, INFRA-6481), so the move leaves it credited.
func TestAnEventReusesNoReadOfAnIssueThatItsRepositoryIDHoldsNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		title, commit string
		id            int64
		want          *string
		rule          int
	}{
		{name: "a commit names it, the other repository's id differs", title: "the work", commit: creditedIssue, id: creditedRepository + 1, rule: attributionRuleUncredited},
		{name: "a commit names it, the other repository's id is absent", title: "the work", commit: creditedIssue, want: &creditedIssue, rule: attributionRuleUnidentified},
		{name: "the title names it, the other repository's id differs", title: creditedIssue, commit: "the work", id: creditedRepository + 1, want: &creditedIssue, rule: AttributionRuleVersion},
		{name: "the title names it, the other repository's id is absent", title: creditedIssue, commit: "the work", want: &creditedIssue, rule: AttributionRuleVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArrivingPullRig(t, deliveryRepo, tc.title, tc.commit)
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

// No write ends a merge or lays an older copy over a row. Within an hour of the row's event GitHub's
// answer can be a late copy, so the row stays due. Later the name belongs to another repository.
func TestAnAnswerThatARowRefusesIsNotReadInEveryPass(t *testing.T) {
	t.Parallel()
	const stored, other = "7575757575757575757575757575757575757575", "7676767676767676767676767676767676767676"
	const older = "2026-12-01T00:00:00Z"
	settled, ofThisHour := [...]int32{1, 1, 1, 1}, [...]int32{1, 2, 3, 3}
	for _, kind := range []struct {
		name, repo, readVia string
		pass                func(*Reconcile, context.Context, time.Time) error
		open                [4]int32
	}{
		{name: "a parent's pull request", repo: parentRepo, readVia: forkRepo, pass: (*Reconcile).ReadParentPullRequests, open: [...]int32{1, 1, 2, 3}},
		{name: "a repository's own", repo: gadgetsRepo, pass: (*Reconcile).reconcilePullRequestHeads, open: settled},
	} {
		for _, tc := range []struct {
			name            string
			state, answered string
			updated         string
			unread          bool
			event           time.Duration
			reads           [4]int32
		}{
			{name: "a merged one, GitHub answers an open one", state: "merged", answered: "open", reads: settled},
			{name: "a merged one, GitHub answers a closed one", state: "merged", answered: "closed", reads: settled},
			{name: "a merged one that no read stamped, GitHub answers an open one", state: "merged", answered: "open", unread: true, reads: settled},
			{name: "a merged one, GitHub answers an older merged one", state: "merged", answered: "merged", updated: older, reads: settled},
			{name: "an open one, GitHub answers an older open one", state: "open", answered: "open", updated: older, reads: kind.open},
			{name: "a merge of ten minutes ago, GitHub still answers an open one", state: "merged", answered: "open", event: 10 * time.Minute, reads: ofThisHour},
		} {
			t.Run(kind.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issue := seedHeadIssue(t, ctx, pool, 3)
				now := time.Now()
				storeParentRow(t, ctx, pool, 74, stored, issue, now.Add(-2*time.Hour))
				// A repository's own row holds its own url, as GitHub's answer below names it. A row whose
				// url names another repository's pull request is a legacy row, which the head pass reads
				// through that url (readPullRequestHead's foreignURL), not as this repository's own.
				if _, err := pool.Exec(ctx, `update pull_request_heads set state = $1, attribution_rule = 18, repo = $3, read_via = nullif($4, ''),
					url = case when $4 = '' then 'https://github.com/' || $3 || '/pull/74' else url end,
					checked_at = case when not $2 then checked_at end where number = 74`, tc.state, tc.unread, kind.repo, kind.readVia); err != nil {
					t.Fatal(err)
				}
				if tc.event != 0 {
					if _, err := pool.Exec(ctx, `update pull_request_heads set event_at = $1`, now.Add(-tc.event)); err != nil {
						t.Fatal(err)
					}
				}
				seedProjectRepositoryID(t, ctx, pool, deliveryProject, forkRepo, testRepositoryID(forkRepo))
				answer := parentPullJSON(74, "another work", "topic", other, tc.answered)
				if kind.readVia == "" {
					answer["html_url"] = "https://github.com/" + kind.repo + "/pull/74"
					answer["base"] = map[string]any{"ref": "main", "repo": repositoryJSON(kind.repo, testRepositoryID(kind.repo))}
				}
				if tc.answered == "merged" {
					answer["state"], answer["merged"], answer["merged_at"], answer["merge_commit_sha"] = "closed", true, older, arrivingBase
				}
				if tc.updated != "" {
					answer["updated_at"] = tc.updated
				}
				fake := newFakeGitHub(t)
				fake.answerInstallation(parentRepo, http.StatusNotFound)
				var reads atomic.Int32
				pull := "GET /repos/" + kind.repo + "/pulls/74"
				fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
					reads.Add(1)
					mustEncode(t, w, answer)
				})
				fake.handle(pull+"/commits", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{map[string]any{"sha": other, "commit": map[string]any{"message": "another work"}}})
				})
				reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
				for i, after := range []time.Duration{0, 5 * time.Minute, ParentPullRequestReadEvery + time.Minute, 2 * (ParentPullRequestReadEvery + time.Minute)} {
					if err := kind.pass(reconcile, ctx, now.Add(after)); err != nil {
						t.Fatal(err)
					}
					if got := reads.Load(); got != tc.reads[i] {
						t.Errorf("after the pass at %s GitHub was asked %d times, want %d", after, got, tc.reads[i])
					}
					if row := readHead(t, ctx, pool, kind.repo, 74); row.HeadSHA != stored || row.State != tc.state || creditedTo(row.IssueKey) != issue {
						t.Errorf("after the pass at %s the row is %s at %s, credited to %q, want it as stored", after, row.State, row.HeadSHA, creditedTo(row.IssueKey))
					}
				}
			})
		}
	}
}

// A legacy row's url names another repository's pull request. Where GitHub serves that repository
// no installation, the head pass refuses to read the row's own repository's pull request of the
// number in its place (errOwnPullRequestUnread). Main read that pull request there and offered a
// row that refused its answer no retry; an open row without provider ids that the refusal left
// unstamped would come back to the retry (refusedOpenPullWithoutIdentity) and ask GitHub for the
// installation again in every pass.
func TestARowThatRefusesItsOwnRepositorysPullRequestIsNotAskedForEveryPass(t *testing.T) {
	t.Parallel()
	const stored = "7575757575757575757575757575757575757575"
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	now := time.Now()
	storeParentRow(t, ctx, pool, 74, stored, issue, now.Add(-2*time.Hour))
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = 18, repo = $1, read_via = null where number = 74`, gadgetsRepo); err != nil {
		t.Fatal(err)
	}
	requirePullProviderIDs(t, ctx, pool, gadgetsRepo, 74, 0, 0)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	lookups := countLookups(t, fake, parentRepo)
	var reads atomic.Int32
	fake.handle("GET /repos/"+gadgetsRepo+"/pulls/74", func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), nil, NewAttributor())
	for _, after := range []time.Duration{0, ReconcileInterval, 2 * ReconcileInterval, ParentPullRequestReadEvery + time.Minute} {
		if err := reconcile.reconcilePullRequestHeads(ctx, now.Add(after)); err != nil {
			t.Fatal(err)
		}
		if got := lookups.of(parentRepo); got != 1 {
			t.Errorf("after the pass at %s GitHub was asked %d times for the installation of the url's repository, want 1", after, got)
		}
	}
	if got := reads.Load(); got != 0 {
		t.Errorf("the passes read %s#74 %d times: it is another pull request than the one the row's url names", gadgetsRepo, got)
	}
	var digest string
	if err := pool.QueryRow(ctx, `select read_inputs_digest from pull_request_heads where number = 74`).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if digest != refusedAnswerDigest {
		t.Errorf("the refused read stamped read_inputs_digest %q, want %q", digest, refusedAnswerDigest)
	}
	if row := readHead(t, ctx, pool, gadgetsRepo, 74); row.HeadSHA != stored || row.State != "open" || creditedTo(row.IssueKey) != issue {
		t.Errorf("the row is %s at %s, credited to %q, want it as stored", row.State, row.HeadSHA, creditedTo(row.IssueKey))
	}
}

func TestAReadThatStoresNothingLeavesTheReadThatAnotherWriteAsksFor(t *testing.T) {
	t.Parallel()
	const pull, stored = "GET /repos/" + parentRepo + "/pulls/77", "7777777777777777777777777777777777777777"
	event := PullRequestHead{FromEvent: true}
	for _, tc := range []struct {
		name   string
		unread bool
		write  PullRequestHead
		status int
	}{
		{name: "an event, GitHub answers an older copy", unread: true, write: event, status: http.StatusOK},
		{name: "an event, the read fails", unread: true, write: event, status: http.StatusInternalServerError},
		{name: "an incomplete read-through, GitHub answers an older copy", write: PullRequestHead{ReadVia: forkRepo}, status: http.StatusOK},
		{name: "an incomplete read-through, the read fails", write: PullRequestHead{ReadVia: forkRepo}, status: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 3)
			now := time.Now()
			storeParentRow(t, ctx, pool, 77, stored, issue, now.Add(-2*time.Hour))
			if tc.unread {
				if _, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null where number = 77`); err != nil {
					t.Fatal(err)
				}
			}
			var written sync.Once
			fake := newFakeGitHub(t)
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			fake.handle(pull, func(w http.ResponseWriter, _ *http.Request) {
				written.Do(func() {
					write := tc.write
					write.Repo, write.Number, write.HeadSHA, write.HeadRef, write.BaseRef, write.State = parentRepo, 77, stored, "topic", "main", "open"
					write.Title, write.URL, write.EventAt = "the work", parentURL(77), &now
					if err := UpsertPullRequestHead(ctx, pool, nil, write); err != nil {
						t.Errorf("write the row during the read: %v", err)
					}
				})
				if tc.status != http.StatusOK {
					w.WriteHeader(tc.status)
					return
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
			if !held || row.readViaText() != tc.write.ReadVia {
				t.Fatalf("control: the write did not land during the read: %+v (held %t)", row, held)
			}
			if row.checkedAt != nil {
				t.Errorf("the pass stamped the row that the write left unread at %s", row.checkedAt)
			}
		})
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

// Main's rule is 22 (AttributionGitHubReadRule). Main keeps the read of a row that rule judged,
// complete and read, when an event of the same head and inputs arrives, and pages no commit list.
// The head repository rule (23) changes no verdict of a pull request whose head is its own
// repository's, so the event keeps that read too, with no GitHub request, and stamps the row under
// this build's rule. That holds also for a row the settle does not stamp, as one with no pull
// request ids (sameRepositoryRuleRaiseProof). The row holds no commit keys, as a row read before
// the keys were stored, so only the kept read spares the page.
//
// Mutant mE: keptHeadRead matches this build's rule alone, as before Gemini r37 note 2. The event
// then pages the commit list once for each row at rule 22.
func TestASameHeadEventKeepsTheReadThatRule22JudgedOfAnOwnRepositoryRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rule  int
		noIDs bool
	}{
		{name: "control: a row at this build's rule", rule: AttributionRuleVersion},
		{name: "a row at rule 22 that the settle stamps", rule: AttributionGitHubReadRule},
		{name: "a row at rule 22 with no pull request ids, which the settle skips", rule: AttributionGitHubReadRule, noIDs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArrivingPullRig(t, deliveryRepo, "the work", creditedIssue)
			r.recordProjectID(creditedRepository)
			r.arrive(creditedRepository)
			r.refresh()
			r.want("after the refresh", &creditedIssue, AttributionRuleVersion, false)
			r.exec(`update pull_request_heads set commit_keys_head = null, commit_keys_base = null, commit_keys = null,
				commit_trailer_keys = null, attribution_rule = $2,
				pull_repository_id = case when $3::boolean then null else pull_repository_id end,
				pull_request_id = case when $3::boolean then null else pull_request_id end
				where number = $1`, creditedPull, tc.rule, tc.noIDs)
			var digested bool
			if err := r.pool.QueryRow(r.ctx, `select coalesce(read_inputs_digest, '') <> '' and checked_at is not null and attribution_complete
				from pull_request_heads where number = $1`, creditedPull).Scan(&digested); err != nil || !digested {
				t.Fatalf("the refreshed row holds a read-input digest, a read time and a complete verdict: %v, %v; want true", digested, err)
			}

			client, sent := recordedClient(t, r.fake)
			payload := map[string]string{
				"kind": "pr", "action": "edited", "merged": "false", "state": "open", "repo": r.repo, "number": strconv.Itoa(creditedPull),
				"head_repo": r.repo, "base_ref": "main", "base_sha": arrivingBase, "updated_at": "2026-12-02T00:00:00Z",
				"title": r.title, "head_ref": "topic", "head_sha": arrivingHead, "url": "https://github.com/" + r.repo + "/pull/772",
				"pull_repository_id": strconv.Itoa(creditedRepository), "pull_request_id": "772772",
			}
			intake := newIntake(tuningFor(t), nil, r.pool, nil, client, r.broker, nil, r.attributor)
			if _, err := intake.pullRequestWriter().recordPullRequestHead(r.ctx, payload, creditedPull); err != nil {
				t.Fatal(err)
			}
			pages := 0
			for _, request := range sent() {
				if request == "GET /repos/"+r.repo+"/pulls/772/commits" {
					pages++
				}
			}
			if requests := sent(); pages != 0 || len(requests) != 0 {
				t.Errorf("the same-head event paged the commit list %d times and sent %v; want no request, as main sends none", pages, requests)
			}
			r.want("after the same-head event", &creditedIssue, AttributionRuleVersion, false)
		})
	}
}
