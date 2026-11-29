package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedRenamedDeploySettings records the rename pair gadgetsOldRepo to gadgetsRepo and saves
// delivery settings whose deploy repository is gadgetsRepo, the name the boot's rename pass
// (store.RewriteRenamedRepositories) and every settings write store (api's putDeliverySettings),
// and answers those settings with the pairs read after the seed, as a boot reads them.
func seedRenamedDeploySettings(t *testing.T, ctx context.Context, pool *store.Pool) (DeliverySettings, refs.Renames) {
	t.Helper()
	seedRenamedGadgets(t, ctx, pool)
	return seedDeliverySettingsOn(t, ctx, pool, gadgetsRepo), renamesOf(t, ctx, pool)
}

// renamedGadgetsFake is a fake GitHub that answers 404 for gadgetsOldRepo's installation lookup,
// which is what GitHub answers for a name a repository was renamed away from: a read that does
// not canonicalise that name mints no token and learns nothing.
func renamedGadgetsFake(t *testing.T) *fakeGitHub {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.answerInstallation(gadgetsOldRepo, http.StatusNotFound)
	return fake
}

// runRepos is every repository delivery_runs holds run runID under, in order.
func runRepos(t *testing.T, ctx context.Context, pool *store.Pool, runID int64) []string {
	t.Helper()
	var repos []string
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(repo order by repo), '{}') from delivery_runs where run_id = $1`, runID).Scan(&repos); err != nil {
		t.Fatalf("read run %d's rows: %v", runID, err)
	}
	return repos
}

// TestAWorkflowRunUnderARenamedRepositorysOldNameIsRecorded: a publisher can key a `workflow_run`
// envelope by the name its repository was renamed away from — GitHub names the repository as it
// was called when it sent the event, so a run event sent before the rename and handled after it
// does — while the boot's rename pass has moved the settings' deploy repository to the new name.
// The route matches the run under the repository's canonical name and hands that name to
// handleWorkflowEnvelope, which reads and stores the run under it, for either configured workflow.
func TestAWorkflowRunUnderARenamedRepositorysOldNameIsRecorded(t *testing.T) {
	t.Parallel()
	for _, workflow := range []struct {
		name string
		path func(DeliverySettings) string
		kind DeliveryRunKind
	}{
		{"the deploy workflow", func(s DeliverySettings) string { return s.DeployWorkflowPath }, DeliveryRunKindDeploy},
		{"the PR-checks workflow", func(s DeliverySettings) string { return s.PRChecksWorkflowPath }, DeliveryRunKindPRChecks},
	} {
		t.Run(workflow.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings, renames := seedRenamedDeploySettings(t, ctx, pool)
			fake := renamedGadgetsFake(t)
			fake.handle("GET /repos/acme/gadgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, shippedRun(900))
			})
			fake.handle("GET /repos/acme/gadgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, shippedRunJobs())
			})
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renames))

			envelope, err := json.Marshal(map[string]string{
				"kind": "workflow", "action": "completed", "repo": gadgetsOldRepo,
				"path": workflow.path(settings), "run_id": "900",
			})
			if err != nil {
				t.Fatalf("encode the envelope: %v", err)
			}
			// route answers handled whenever settings are saved, so its error is what it says here;
			// the rows below are what show the run was taken.
			if _, err := intake.route(ctx, &settings, string(envelope)); err != nil {
				t.Fatalf("route run 900's envelope under %s: %v", gadgetsOldRepo, err)
			}

			if repos := runRepos(t, ctx, pool, 900); len(repos) != 1 || repos[0] != gadgetsRepo {
				t.Fatalf("run 900, published under %s, is stored under %v, want one row under %s alone", gadgetsOldRepo, repos, gadgetsRepo)
			}
			var kind DeliveryRunKind
			if err := pool.QueryRow(ctx, `select kind from delivery_runs where repo = $1 and run_id = 900`, gadgetsRepo).Scan(&kind); err != nil || kind != workflow.kind {
				t.Fatalf("run 900's kind = %q, %v; want %q", kind, err, workflow.kind)
			}
			if jobs, err := ListRunJobs(ctx, pool, gadgetsRepo, 900); err != nil || len(jobs) != 1 {
				t.Fatalf("run 900's jobs under %s = %+v, %v; want the one job GitHub listed", gadgetsRepo, jobs, err)
			}
		})
	}
}

// TestAJobUnderARenamedRepositorysOldNameReadsItsRun is the job intake's half of the same rule: a
// job event keyed by the name its repository was renamed away from, of a deploy run Dispatch
// tracks under the new name, reads that run's jobs once its burst goes quiet: the job intake
// compares, looks up and keys the run under the repository's canonical name.
func TestAJobUnderARenamedRepositorysOldNameReadsItsRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	_, renames := seedRenamedDeploySettings(t, ctx, pool)
	started := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	run := changeTestRun(500, DeliveryRunKindDeploy, started.Add(-time.Minute), started)
	run.Repo = gadgetsRepo
	if err := UpsertRun(ctx, pool, run); err != nil {
		t.Fatalf("seed run 500 of %s: %v", gadgetsRepo, err)
	}
	fake := renamedGadgetsFake(t)
	fake.handle("GET /repos/acme/gadgets/actions/runs/500/jobs", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_count": 1, "jobs": []map[string]any{
			{"name": "widgets-release / widgets-release", "started_at": "2026-09-03T12:05:00Z", "completed_at": "2026-09-03T12:09:00Z", "conclusion": "success"},
		}})
	})
	clock := newFakeJobClock()
	jobs := newJobIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), clock, loadedSettingsCache(t, ctx, pool), renames)

	jobs.receive(ctx, jobPayload(gadgetsOldRepo, 500))
	clock.Advance(jobQuiet)

	stored, err := ListRunJobs(ctx, pool, gadgetsRepo, 500)
	if err != nil || len(stored) != 1 {
		t.Fatalf("run 500's jobs under %s after a job event under %s = %+v, %v; want the one job GitHub listed", gadgetsRepo, gadgetsOldRepo, stored, err)
	}
}

// The ids GitHub answers for gadgetsRepo and for a new repository created under gadgetsOldRepo.
const (
	gadgetsRepoID  = 4242
	squatterRepoID = 9191
)

// repositoryAnswer answers a read of a repository as GitHub does, with its id and full name; an
// id of 0 leaves the id out of the answer.
func repositoryAnswer(t *testing.T, id int64, fullName string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		answer := map[string]any{"full_name": fullName}
		if id != 0 {
			answer["id"] = id
		}
		mustEncode(t, w, answer)
	}
}

// answerRepositoryReads makes fake answer a read of gadgetsRepo with canonical and a read of
// gadgetsOldRepo with oldName, and answers how many reads of the old name it has taken.
func answerRepositoryReads(fake *fakeGitHub, canonical, oldName http.HandlerFunc) *atomic.Int64 {
	reads := &atomic.Int64{}
	fake.handle("GET /repos/acme/gadgets", canonical)
	fake.handle("GET /repos/oldco/gadgets", func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		oldName(w, r)
	})
	return reads
}

// answerGadgetsRenamed makes fake answer gadgetsOldRepo as GitHub answers a renamed repository's
// old name, with a 301 to the id of gadgetsRepo, and answers how many reads of the old name it
// has taken.
func answerGadgetsRenamed(t *testing.T, fake *fakeGitHub) *atomic.Int64 {
	reads := answerRepositoryReads(fake, repositoryAnswer(t, gadgetsRepoID, gadgetsRepo), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fmt.Sprintf("/repositories/%d", gadgetsRepoID), http.StatusMovedPermanently)
	})
	fake.handle(fmt.Sprintf("GET /repositories/%d", gadgetsRepoID), repositoryAnswer(t, gadgetsRepoID, gadgetsRepo))
	return reads
}

// oldNameHeadEvent is the `opened` event of pull request number of a repository GitHub named
// gadgetsOldRepo, with its head in that same repository and its title naming issue.
func oldNameHeadEvent(issue string, number int) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "opened", "repo": gadgetsOldRepo, "number": strconv.Itoa(number), "state": "open",
		"title": issue + ": the work", "head_sha": fmt.Sprintf("%040d", number), "head_ref": "legion/work",
		"head_repo": gadgetsOldRepo, "base_ref": "main", "url": fmt.Sprintf("https://github.com/oldco/gadgets/pull/%d", number),
	}
}

// TestAHeadUnderARenamedRepositorysOldNameIsItsOwnRepositorysHead: GitHub names a pull request's
// repository, its head's repository and its URL in one payload, so a `pull_request` envelope sent
// before a rename and handled after it names all three under the old name. While GitHub answers
// the old name with a redirect to the renamed repository, the head is compared with the envelope's
// own `repo`, both as the envelope gives them, so the pull request is its own repository's and is
// credited to the issue its title names, and the URL is stored under the new name
// (refs.Renames.CanonicalURL). A second event within oldNameAnswerLife reads the old name no
// second time.
func TestAHeadUnderARenamedRepositorysOldNameIsItsOwnRepositorysHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedGadgetsIssue(t, ctx, pool, 30)
	seedRenamedGadgets(t, ctx, pool)
	fake := renamedGadgetsFake(t)
	reads := answerGadgetsRenamed(t, fake)
	in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renamesOf(t, ctx, pool)))

	for range 2 {
		if _, err := in.handlePullRequestEnvelope(ctx, nil, oldNameHeadEvent(issue, 530)); err != nil {
			t.Fatalf("handle the event of #530 under %s: %v", gadgetsOldRepo, err)
		}
	}

	if repos := headRepos(t, ctx, pool, 530); len(repos) != 1 || repos[0] != gadgetsRepo {
		t.Fatalf("#530 is stored under %v, want one row under %s alone", repos, gadgetsRepo)
	}
	row := readHead(t, ctx, pool, gadgetsRepo, 530)
	if row.IssueKey == nil || *row.IssueKey != issue || row.AttributionSource != "title_body" || row.CheckedAt == nil {
		t.Fatalf("#530, whose head GitHub names %s as it names the pull request's repository, a name GitHub still answers with %s, = %+v; want %s from its title, stamped read",
			gadgetsOldRepo, gadgetsRepo, row, issue)
	}
	var url string
	if err := pool.QueryRow(ctx, `select url from pull_request_heads where repo = $1 and number = 530`, gadgetsRepo).Scan(&url); err != nil {
		t.Fatalf("read #530's URL: %v", err)
	}
	if want := "https://github.com/acme/gadgets/pull/530"; url != want {
		t.Fatalf("#530's stored URL = %q, want %q: a URL GitHub sent under %s is stored under %s", url, want, gadgetsOldRepo, gadgetsRepo)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("two events under %s read the old name %d times, want once: the answer stands for %s", gadgetsOldRepo, got, oldNameAnswerLife)
	}
}

// headFacts is every fact a `pull_request` event writes on the head row of acme/gadgets#number, as
// one line, and the number of branch_commits rows that hold sha, whatever their repository.
func headFacts(t *testing.T, ctx context.Context, pool *store.Pool, number int, sha string) (string, int) {
	t.Helper()
	var facts string
	if err := pool.QueryRow(ctx, `
		select concat_ws(' | ', head_sha, head_ref, base_ref, state, url, coalesce(merge_commit_sha, ''),
			coalesce(merged_at::text, ''), coalesce(issue_key, ''), attribution_source, coalesce(event_at::text, ''))
		from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&facts); err != nil {
		t.Fatalf("read the head row of %s#%d: %v", gadgetsRepo, number, err)
	}
	var commits int
	if err := pool.QueryRow(ctx, `select count(*) from branch_commits where sha = $1`, sha).Scan(&commits); err != nil {
		t.Fatalf("count the branch_commits rows of %s: %v", sha, err)
	}
	return facts, commits
}

// TestAnEventUnderAnOldNameAnotherRepositoryTookStoresNothing: GitHub stops redirecting a renamed
// repository's old name once a new repository is created under it, and the new repository's
// pull request events name `repo` and `head_repo` both under the old name, as an event the renamed
// repository sent before its rename does. Where GitHub answers the old name with another
// repository, or answers it unreadable, which a redirect to the renamed repository would not be,
// the event is the other repository's and is stored nowhere: the renamed repository's row of the
// same number keeps every fact its own event wrote, the other repository's merge seeds no branch
// evidence, and the merge handling never asks GitHub for that pull request, though the settings
// are saved and the merge's author is in the population. Where GitHub's answers cannot be read,
// or name no repository id, nothing says which repository the event is, so nothing is stored
// either, and the envelope is handed back (ErrHeadNotStored). The App is installed on the other
// repository's owner, as it must be for its events to reach Dispatch at all.
func TestAnEventUnderAnOldNameAnotherRepositoryTookStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		ownHead     = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		foreignHead = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		foreignSHA  = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	)
	for _, tc := range []struct {
		name           string
		number         int
		canonical, old func(t *testing.T) http.HandlerFunc
		// decided is whether GitHub's answers decided which repository the event is: the event
		// is then acknowledged, and handed back otherwise.
		decided bool
	}{
		{"a new repository under the old name", 541,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, gadgetsRepoID, gadgetsRepo) },
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, squatterRepoID, gadgetsOldRepo) },
			true},
		{"a new repository under the old name that the token cannot read", 542,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, gadgetsRepoID, gadgetsRepo) },
			func(*testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
				}
			},
			true},
		{"answers that name no repository id", 543,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, 0, gadgetsRepo) },
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, 0, gadgetsRepo) },
			false},
		{"an answer for the old name that does not decode", 544,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, gadgetsRepoID, gadgetsRepo) },
			func(*testing.T) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "not a repository") }
			},
			false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedGadgetsIssue(t, ctx, pool, tc.number)
			seedRenamedGadgets(t, ctx, pool)
			fake := newFakeGitHub(t)
			reads := answerRepositoryReads(fake, tc.canonical(t), tc.old(t))
			var pullReads atomic.Int64
			for _, pulls := range []string{"GET /repos/oldco/gadgets/pulls/", "GET /repos/acme/gadgets/pulls/"} {
				fake.handle(pulls, func(w http.ResponseWriter, _ *http.Request) {
					pullReads.Add(1)
					w.WriteHeader(http.StatusNotFound)
				})
			}
			settings := seedDeliverySettingsOn(t, ctx, pool, gadgetsRepo)
			in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renamesOf(t, ctx, pool)))
			number := strconv.Itoa(tc.number)

			if _, err := in.handlePullRequestEnvelope(ctx, &settings, map[string]string{
				"kind": "pr", "action": "opened", "repo": gadgetsRepo, "number": number, "state": "open",
				"title": issue + ": the work", "head_sha": ownHead, "head_ref": "legion/work", "head_repo": gadgetsRepo,
				"base_ref": "main", "url": "https://github.com/acme/gadgets/pull/" + number, "updated_at": "2026-11-28T10:00:00Z",
			}); err != nil {
				t.Fatalf("record %s#%d from its own event: %v", gadgetsRepo, tc.number, err)
			}
			before, _ := headFacts(t, ctx, pool, tc.number, foreignSHA)
			pullsBefore := pullReads.Load()

			_, err := in.handlePullRequestEnvelope(ctx, &settings, map[string]string{
				"kind": "pr", "action": "closed", "merged": "true", "repo": gadgetsOldRepo, "number": number, "state": "closed",
				"title": issue + ": the other repository's work", "head_sha": foreignHead, "head_ref": "other/work",
				"head_repo": gadgetsOldRepo, "base_ref": "main", "url": "https://github.com/oldco/gadgets/pull/" + number,
				"updated_at": "2026-11-28T11:00:00Z", "merge_commit_sha": foreignSHA, "merged_at": "2026-11-28T11:00:00Z",
				"author": "octocat",
			})

			after, commits := headFacts(t, ctx, pool, tc.number, foreignSHA)
			if after != before {
				t.Errorf("%s#%d after the merge of #%d under %s = %q; want it as its own event wrote it, %q", gadgetsRepo, tc.number, tc.number, gadgetsOldRepo, after, before)
			}
			if commits != 0 {
				t.Errorf("the merge commit %s of #%d under %s is in %d branch_commits rows; want none", foreignSHA, tc.number, gadgetsOldRepo, commits)
			}
			if got := pullReads.Load() - pullsBefore; got != 0 {
				t.Errorf("the merge of #%d under %s read GitHub's pull request %d times; want none: the merge handling never runs for it", tc.number, gadgetsOldRepo, got)
			}
			if tc.decided && err != nil {
				t.Fatalf("the other repository's merge of #%d = %v; want it acknowledged, with nothing stored", tc.number, err)
			}
			if !tc.decided && !errors.Is(err, ErrHeadNotStored) {
				t.Fatalf("the merge of #%d under %s, whose answer could not be read, = %v; want it handed back (ErrHeadNotStored)", tc.number, gadgetsOldRepo, err)
			}
			if tc.decided && reads.Load() != 1 {
				t.Fatalf("the old name was read %d times, want once: the answer is what decides", reads.Load())
			}
		})
	}
}

// TestAnEditUnderAnOldNameAnotherRepositoryTookForgetsNothing: an `edited` envelope of a merged
// pull request marks the attribution inputs of its delivery row stale (ForgetAttributionInputs),
// and an envelope under a renamed repository's old name reaches the renamed repository's row of
// the same number, since both are keyed by the canonical name. Where GitHub answers the old name
// with another repository, the edit is that repository's; where its answer cannot be read, or a
// rate limit stops the read, nothing shows whose the edit is. In each case, over two edits, the
// renamed repository's delivery row keeps its inputs unmarked and its updated_at, and no head row
// is written: the old-name read comes before every write the event makes. The other repository's
// edit is acknowledged, and its answer is kept, so the second edit reads the old name no second
// time. An unread answer is handed back (ErrHeadNotStored). A rate limit is acknowledged, since a
// redelivery would spend the limit again, and is taken as no answer at all, so the second edit
// reads the old name again: taken as an answer, it would hold the renamed repository's own
// events off for a minute.
func TestAnEditUnderAnOldNameAnotherRepositoryTookForgetsNothing(t *testing.T) {
	t.Parallel()
	rateLimited := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	}
	for _, tc := range []struct {
		name   string
		number int
		old    func(t *testing.T) http.HandlerFunc
		// answered is whether GitHub's answer decided whose the edit is. That answer is kept for
		// oldNameAnswerLife, so the second edit reads the old name no second time; an answer that
		// was not had is kept by nothing, so the second edit reads it again.
		answered bool
		// outcome is why err is not the answer an edit of this case gets, and "" where it is.
		outcome func(err error) string
	}{
		{"a new repository under the old name", 545,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, squatterRepoID, gadgetsOldRepo) },
			true,
			func(err error) string {
				if err != nil {
					return "want it acknowledged, with no error"
				}
				return ""
			}},
		{"an answer for the old name that names no repository id", 546,
			func(t *testing.T) http.HandlerFunc { return repositoryAnswer(t, 0, gadgetsOldRepo) },
			false,
			func(err error) string {
				if !errors.Is(err, errOldNameUnread) || !errors.Is(err, ErrHeadNotStored) {
					return "want the old name unread (errOldNameUnread) and the envelope handed back (ErrHeadNotStored)"
				}
				return ""
			}},
		{"a rate limit on the read of the old name", 547,
			func(*testing.T) http.HandlerFunc { return rateLimited },
			false,
			func(err error) string {
				if _, limited := githubapp.AsRateLimit(err); !limited || !errors.Is(err, errOldNameUnread) || errors.Is(err, ErrHeadNotStored) {
					return "want the old name unread (errOldNameUnread) for a rate limit (githubapp.AsRateLimit), acknowledged and not handed back (ErrHeadNotStored)"
				}
				return ""
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			seedRenamedGadgets(t, ctx, pool)
			fake := newFakeGitHub(t)
			reads := answerRepositoryReads(fake, repositoryAnswer(t, gadgetsRepoID, gadgetsRepo), tc.old(t))
			pull := firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
				commits: []string{"Do the work"}, merged: true,
			}
			storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, &issues.bystander)
			stored := func() (stale bool, updated time.Time) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select attribution_inputs_stale, updated_at from delivery_pull_requests where repo = $1 and number = $2`,
					gadgetsRepo, tc.number).Scan(&stale, &updated); err != nil {
					t.Fatalf("read the delivery row of %s#%d: %v", gadgetsRepo, tc.number, err)
				}
				return stale, updated
			}
			_, updatedBefore := stored()

			pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
			payload := sentBeforeTheRename(firstSourceEnvelope(t, tc.number, "edited", pull))
			in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renamesOf(t, ctx, pool)))
			for edit := 1; edit <= 2; edit++ {
				if _, err := in.handlePullRequestEnvelope(ctx, nil, payload); tc.outcome(err) != "" {
					t.Errorf("edit %d of #%d under %s = %v; %s", edit, tc.number, gadgetsOldRepo, err, tc.outcome(err))
				}
			}

			if stale, updated := stored(); stale || !updated.Equal(updatedBefore) {
				t.Errorf("%s#%d's delivery row after two edits of #%d under %s = stale %t, updated_at %s; want unmarked at %s: the edit is not shown to be its own",
					gadgetsRepo, tc.number, tc.number, gadgetsOldRepo, stale, updated, updatedBefore)
			}
			if repos := headRepos(t, ctx, pool, tc.number); len(repos) != 0 {
				t.Errorf("#%d's head rows after two edits under %s are under %v; want none", tc.number, gadgetsOldRepo, repos)
			}
			want, why := int64(2), "an answer that was not had is kept by nothing, so the second edit reads again"
			if tc.answered {
				want, why = 1, "the answer is kept for "+oldNameAnswerLife.String()
			}
			if got := reads.Load(); got != want {
				t.Errorf("two edits under %s read the old name %d times, want %d: %s", gadgetsOldRepo, got, want, why)
			}
		})
	}
}

// TestTheOldNameAnswerOfTheReadThatStartedLastStands: reads of one old name overlap, and a read
// that started before a repository took the name can answer true after a read that started later
// answered false. The later read's false stands, a minute from its own start: the earlier read
// answers it too and keeps nothing, and the next event within that minute reads nothing.
func TestTheOldNameAnswerOfTheReadThatStartedLastStands(t *testing.T) {
	t.Parallel()
	fake := renamedGadgetsFake(t)
	var taken atomic.Bool
	arrived, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	releaseSlow := func() { released.Do(func() { close(release) }) }
	t.Cleanup(releaseSlow)
	reads := answerRepositoryReads(fake, repositoryAnswer(t, gadgetsRepoID, gadgetsRepo), func(w http.ResponseWriter, r *http.Request) {
		if taken.Load() {
			repositoryAnswer(t, squatterRepoID, gadgetsOldRepo)(w, r)
			return
		}
		close(arrived)
		<-release
		repositoryAnswer(t, gadgetsRepoID, gadgetsRepo)(w, r)
	})
	client := fake.newTestClient()
	clock := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	advance := func(by time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		clock = clock.Add(by)
	}
	reader := newOldNameReads()
	reader.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	ctx := context.Background()

	type answer struct {
		renamed bool
		err     error
	}
	slow := make(chan answer, 1)
	go func() {
		renamed, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo)
		slow <- answer{renamed, err}
	}()
	<-arrived
	taken.Store(true)
	advance(10 * time.Second)
	fast, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo)
	if err != nil || fast {
		t.Fatalf("the read that started second, after a repository took %s, = %t, %v; want false", gadgetsOldRepo, fast, err)
	}
	releaseSlow()
	if got := <-slow; got.err != nil || got.renamed {
		t.Fatalf("the read that started first and finished last = %t, %v; want false, the answer of the read that started after it", got.renamed, got.err)
	}

	advance(oldNameAnswerLife - time.Second)
	if renamed, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo); err != nil || renamed {
		t.Fatalf("an event %s after the second read started = %t, %v; want false, kept", oldNameAnswerLife-time.Second, renamed, err)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("the old name was read %d times, want 2: the second read's answer stands its minute", got)
	}
	advance(2 * time.Second)
	if _, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo); err != nil {
		t.Fatalf("an event past the minute: %v", err)
	}
	if got := reads.Load(); got != 3 {
		t.Fatalf("the old name was read %d times, want 3: past its minute the answer is read again", got)
	}
}

// TestAnOldNameAnswerOfAnotherRepositoryWinsOverAHeldTrue: the order reads start in is not the
// order they read the old name in. A read that starts first can be slow on its canonical lookup
// and read the old name after a repository took it (false), while a read that started after it
// read the old name before (true) and kept that. GitHub's answer moves one way, so the false
// wins: the slow read answers false and keeps it, and the next event within the minute reads
// nothing and answers false.
func TestAnOldNameAnswerOfAnotherRepositoryWinsOverAHeldTrue(t *testing.T) {
	t.Parallel()
	fake := renamedGadgetsFake(t)
	var taken atomic.Bool
	var canonicalReads atomic.Int64
	arrived, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	releaseSlow := func() { released.Do(func() { close(release) }) }
	t.Cleanup(releaseSlow)
	reads := answerRepositoryReads(fake, func(w http.ResponseWriter, r *http.Request) {
		if canonicalReads.Add(1) == 1 {
			close(arrived)
			<-release
		}
		repositoryAnswer(t, gadgetsRepoID, gadgetsRepo)(w, r)
	}, func(w http.ResponseWriter, r *http.Request) {
		if taken.Load() {
			repositoryAnswer(t, squatterRepoID, gadgetsOldRepo)(w, r)
			return
		}
		repositoryAnswer(t, gadgetsRepoID, gadgetsRepo)(w, r)
	})
	client := fake.newTestClient()
	clock := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	advance := func(by time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		clock = clock.Add(by)
	}
	reader := newOldNameReads()
	reader.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	ctx := context.Background()

	type answer struct {
		renamed bool
		err     error
	}
	slow := make(chan answer, 1)
	go func() {
		renamed, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo)
		slow <- answer{renamed, err}
	}()
	<-arrived
	advance(5 * time.Second)
	fast, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo)
	if err != nil || !fast {
		t.Fatalf("the read that started second and read %s before a repository took it = %t, %v; want true", gadgetsOldRepo, fast, err)
	}
	taken.Store(true)
	releaseSlow()
	if got := <-slow; got.err != nil || got.renamed {
		t.Fatalf("the read that started first and read %s after a repository took it = %t, %v; want false", gadgetsOldRepo, got.renamed, got.err)
	}

	advance(time.Second)
	if renamed, err := reader.stillRenamed(ctx, client, gadgetsOldRepo, gadgetsRepo); err != nil || renamed {
		t.Fatalf("an event after both reads = %t, %v; want false: a mismatch GitHub answered stands over the true a read that started later kept", renamed, err)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("the old name was read %d times, want 2: the false stands its minute", got)
	}
}

// TestAForkNamedAfterARenamedRepositorysOldNameStaysAFork: after an owner-to-owner transfer, the
// former owner's fork of the moved repository has the old name by default, and after an account
// rename anyone who claims the freed login can make one. A pull request from such a fork names
// `repo` under the new name and `head_repo` under the old one, in an event and in GitHub's answer
// alike. Held to the head's repository under its canonical name, it would be the repository's own
// head, and its title would attribute the row a `before_merge` pass stands at, at a commit the
// fork's owner chose. Held to the repository the same event or answer names, as given, it is a
// fork's head and is credited to nobody, through the webhook intake and the GitHub readers both.
func TestAForkNamedAfterARenamedRepositorysOldNameStaysAFork(t *testing.T) {
	t.Parallel()
	const head = "3131313131313131313131313131313131313131"
	for _, path := range []struct {
		name   string
		number int
		record func(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor, fake *fakeGitHub, title string)
	}{
		{"the webhook intake", 531, func(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor, fake *fakeGitHub, title string) {
			in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, attributor)
			if _, err := in.recordPullRequestHead(ctx, map[string]string{
				"kind": "pr", "action": "opened", "repo": gadgetsRepo, "number": "531", "state": "open",
				"title": title, "head_sha": head, "head_ref": "legion/work", "head_repo": gadgetsOldRepo,
				"base_ref": "main", "url": "https://github.com/acme/gadgets/pull/531",
			}, 531); err != nil {
				t.Fatalf("record the head of #531 from %s: %v", gadgetsOldRepo, err)
			}
		}},
		{"a read of GitHub", 532, func(t *testing.T, ctx context.Context, pool *store.Pool, attributor *Attributor, fake *fakeGitHub, title string) {
			pull := gadgetsPullPayload(532, title, head)
			pull["head"] = map[string]any{"ref": "legion/work", "sha": head, "repo": map[string]any{"full_name": gadgetsOldRepo}}
			fake.handle("GET /repos/acme/gadgets/pulls/532", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, pull)
			})
			fake.handle("GET /repos/acme/gadgets/pulls/532/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{})
			})
			if err := attributor.RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, gadgetsRepo, 532, time.Now()); err != nil {
				t.Fatalf("refresh %s#532: %v", gadgetsRepo, err)
			}
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedGadgetsIssue(t, ctx, pool, path.number)
			seedRenamedGadgets(t, ctx, pool)
			path.record(t, ctx, pool, NewAttributor(renamesOf(t, ctx, pool)), renamedGadgetsFake(t), issue+": the work")

			row := readHead(t, ctx, pool, gadgetsRepo, path.number)
			if row.IssueKey != nil || row.AttributionSource != string(sourceNone) {
				t.Fatalf("#%d, from a fork named %s into %s, = %+v; want a fork's head credited to nobody, whatever its title names",
					path.number, gadgetsOldRepo, gadgetsRepo, row)
			}
		})
	}
}

// TestAnEnvelopeUnderARenamedRepositorysOldNameRunsUnderItsNewNamesKey: an envelope GitHub sent
// before a rename names the old name in its subject and its payload alike, so intakeKey wants it,
// and one sent after names the new name, in GitHub's own capitals in the payload. Each is keyed by
// the repository's canonical name, without case, so all of them run under one key, in turn.
func TestAnEnvelopeUnderARenamedRepositorysOldNameRunsUnderItsNewNamesKey(t *testing.T) {
	t.Parallel()
	keyOf := intakeKey(refs.NewRenames([]store.RepoRename{{From: gadgetsOldRepo, To: gadgetsRepo}}))
	for _, tc := range []struct{ name, kind, payload, key string }{
		{"a pull request", "pr.42", `{"kind":"pr","action":"synchronize","repo":%q,"number":"42"}`, "pr acme/gadgets#42"},
		{"a workflow run", "workflow.deploy_yml.completed", `{"kind":"workflow","action":"completed","repo":%q,"run_id":"77"}`, "workflow acme/gadgets#77"},
		{"a push of a branch", "push.branch.main", `{"kind":"push","repo":%q,"ref":"refs/heads/main"}`, "push acme/gadgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, repo := range []string{gadgetsOldRepo, gadgetsRepo, "Acme/Gadgets"} {
				subject := "notifications.github." + strings.ReplaceAll(strings.ToLower(repo), "/", ".") + "." + tc.kind
				key, _, wanted := keyOf(&natsgo.Msg{Subject: subject, Data: githubEnvelopeData(t, subject, fmt.Sprintf(tc.payload, repo))})
				if !wanted || key != tc.key {
					t.Fatalf("intakeKey(%s) with a payload naming %s = key %q, wanted %t; want key %q, wanted", subject, repo, key, wanted, tc.key)
				}
			}
		})
	}
}
