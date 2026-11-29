package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/events"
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
	reads := answerRepositoryReads(fake, repositoryAnswer(t, gadgetsRepoID, gadgetsRepo), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fmt.Sprintf("/repositories/%d", gadgetsRepoID), http.StatusMovedPermanently)
	})
	fake.handle(fmt.Sprintf("GET /repositories/%d", gadgetsRepoID), repositoryAnswer(t, gadgetsRepoID, gadgetsRepo))
	in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renamesOf(t, ctx, pool)))

	for range 2 {
		if _, err := in.recordPullRequestHead(ctx, oldNameHeadEvent(issue, 530), 530); err != nil {
			t.Fatalf("record the head of #530 from an envelope under %s: %v", gadgetsOldRepo, err)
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

// TestAHeadUnderAnOldNameAnotherRepositoryTookIsAFork: GitHub stops redirecting a renamed
// repository's old name once a new repository is created under it, and the new repository's
// pull request events name `repo` and `head_repo` both under the old name, as an event the renamed
// repository sent before its rename does. Where GitHub answers the old name with another
// repository, or answers it unreadable, which a redirect to the renamed repository would not be,
// the head is held to the canonical name, so it is a fork's and its title credits nobody. Where
// GitHub's answers cannot be read, or name no repository id, nothing says which repository the
// event is: the head is credited to nobody and the write is incomplete, so it deletes no stored
// attribution and leaves the row unstamped for the reconcile's read.
func TestAHeadUnderAnOldNameAnotherRepositoryTookIsAFork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		number         int
		canonical, old func(t *testing.T) http.HandlerFunc
		// stamped is whether the write stamps the row read, which it does only when GitHub's
		// answers decided which repository the event is.
		stamped bool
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
			fake := renamedGadgetsFake(t)
			reads := answerRepositoryReads(fake, tc.canonical(t), tc.old(t))
			in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor(renamesOf(t, ctx, pool)))

			if _, err := in.recordPullRequestHead(ctx, oldNameHeadEvent(issue, tc.number), tc.number); err != nil {
				t.Fatalf("record the head of #%d from an envelope under %s: %v", tc.number, gadgetsOldRepo, err)
			}

			row := readHead(t, ctx, pool, gadgetsRepo, tc.number)
			if row.IssueKey != nil || row.AttributionSource != string(sourceNone) || (row.CheckedAt != nil) != tc.stamped {
				t.Fatalf("#%d, under %s, which GitHub no longer answers with %s, = %+v; want a fork's head credited to nobody, stamped read %t",
					tc.number, gadgetsOldRepo, gadgetsRepo, row, tc.stamped)
			}
			if tc.stamped && reads.Load() != 1 {
				t.Fatalf("the old name was read %d times, want once: the answer is what decides", reads.Load())
			}
		})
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
