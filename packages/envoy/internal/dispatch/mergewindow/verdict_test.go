package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// verdictRig is the window end to end (mergewindowtest.Harness) with the merge bot's view of it in
// stage mode over the harness's database (mergebot.View over mergebotstore), as Dispatch runs it
// for a repository whose bot mode is not off: each issue's design gate open, and each issue's
// results read and passing until a case fails them (issueResults).
type verdictRig struct {
	h       *mergewindowtest.Harness
	store   *mergebotstore.Store
	results *issueResults
	base    string

	mu          sync.Mutex
	evaluations []mergewindow.Evaluation
	snapshots   []mergewindow.Snapshot
}

// issueResults stands in for the bot's read of an issue's results (api.GateReader.ResultsAt): each
// issue's read passes unless failing names it, or rejected names it, whose acceptance:owner run
// did not pass, or unread names it, whose results could not be read.
type issueResults struct {
	mu       sync.Mutex
	failing  map[string]bool
	rejected map[string]bool
	unread   map[string]bool
}

func (r *issueResults) at(_ context.Context, issue, _, _, _ string, _ int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unread[issue] {
		return mergebot.IssueResults{Read: false}, nil
	}
	if r.failing[issue] {
		return mergebot.IssueResults{Read: true, Failing: []string{"b-check"}}, nil
	}
	return mergebot.IssueResults{Read: true, AcceptanceRequired: r.rejected[issue]}, nil
}

func (r *issueResults) fail(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failing[issue] = true
}

func (r *issueResults) reject(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rejected[issue] = true
}

func (r *issueResults) unreadable(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unread == nil {
		r.unread = map[string]bool{}
	}
	r.unread[issue] = true
}

func newVerdictRig(t *testing.T) *verdictRig {
	t.Helper()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	r := &verdictRig{h: h, store: mergebotstore.New(h.Store.Pool), results: &issueResults{failing: map[string]bool{}, rejected: map[string]bool{}}, base: h.Origin.SHA("main")}
	bot := &mergebot.Bot{Modes: mergebot.Modes{mergewindowtest.Repo: mergebot.ModeStage}, Stagings: r.store, Results: r.results.at}
	h.Evaluator.Bot = mergebot.View{Bot: bot, Store: r.store}
	h.Evaluator.ClaimRepos = []string{mergewindowtest.Repo}
	attributor := delivery.NewAttributor()
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := attributor.LoadEveryWindowSnapshot(ctx, h.Store.Pool, repo, now)
		s.BotHeadChecks = bot.Modes.HeadChecksEnabled(repo)
		return s, err
	}
	h.Evaluator.OnEvaluation = func(_ context.Context, _ string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.evaluations, r.snapshots = append(r.evaluations, e), append(r.snapshots, s)
	}
	return r
}

// issue writes issue key of project at priority and board rank, its design gate published open.
func (r *verdictRig) issue(key, project string, priority int, rank string) {
	r.h.Issue(key, project, priority, rank)
	r.h.Exec(`insert into design_gate_publications (issue, published_at, open, open_present) values ($1, now(), true, true)
		on conflict (issue) do update set open = true, open_present = true`, key)
}

func (r *verdictRig) namePullRequestByDaemon(t *testing.T, n int, issue, project string) {
	t.Helper()
	ctx, now := t.Context(), r.h.Clock.Now()
	if err := pgx.BeginFunc(ctx, r.h.Store.Pool, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: issue, Project: new(project), Task: new("default"), Place: new(1),
			Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(int64(1)),
			StartedAt: new(now), PullRequest: &workflowstore.StepPullRequest{Repo: mergewindowtest.Repo, Number: n},
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + project, Proven: true}, now)
		return err
	}); err != nil {
		t.Fatalf("record the daemon's step naming #%d: %v", n, err)
	}
}

// open opens pull request n of issue on main at a new commit that writes each of files, with its
// checks settled clean and GitHub answering it mergeable, and approves it at that head where
// approved says so. It answers the head.
func (r *verdictRig) open(n int, issue string, approved bool, files ...string) string {
	change := map[string]string{}
	for _, f := range files {
		change[f] = fmt.Sprintf("#%d\n", n)
	}
	head := r.h.Commit(r.base, fmt.Sprintf("#%d edits %s", n, strings.Join(files, " ")), change)
	if issue == "" {
		r.h.Open(n, issue, head, fmt.Sprintf("b%d", n), "main")
	} else {
		r.h.OpenLinked(n, issue, head, fmt.Sprintf("b%d", n), "main")
	}
	r.h.Settle(n, head)
	if approved {
		r.h.Approve(n, head)
	}
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	return head
}

// pass reads GitHub once (Reconcile) where read says so, and runs one pass of the evaluator.
func (r *verdictRig) pass(read bool) {
	if read {
		r.h.Reconcile()
	}
	r.h.Pass()
}

// last is the evaluation and snapshot of the last pass that judged the repository.
func (r *verdictRig) last(t *testing.T) (mergewindow.Evaluation, mergewindow.Snapshot) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.evaluations) == 0 {
		t.Fatal("no pass judged the repository")
	}
	return r.evaluations[len(r.evaluations)-1], r.snapshots[len(r.snapshots)-1]
}

// judgements counts the passes that judged the repository.
func (r *verdictRig) judgements() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.evaluations)
}

// verdict is pull request n's verdict in the last judged evaluation, and whether it has one.
func (r *verdictRig) verdict(t *testing.T, n int) (mergewindow.PullRequestVerdict, bool) {
	t.Helper()
	e, _ := r.last(t)
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Number == n {
				return v, true
			}
		}
	}
	return mergewindow.PullRequestVerdict{}, false
}

func holderNumbers(v mergewindow.PullRequestVerdict) []int {
	var numbers []int
	for _, h := range v.Holders {
		numbers = append(numbers, h.Number)
	}
	slices.Sort(numbers)
	return numbers
}

// requireHeld fails the test unless pull request n is held by exactly holders.
func (r *verdictRig) requireHeld(t *testing.T, step string, n int, holders ...int) {
	t.Helper()
	v, ok := r.verdict(t, n)
	if !ok || v.Kind != mergewindow.Held || !slices.Equal(holderNumbers(v), holders) {
		t.Fatalf("%s: #%d's verdict is %+v (judged %t); want held by %v", step, n, v, ok, holders)
	}
}

// requireFree fails the test unless pull request n's verdict is free.
func (r *verdictRig) requireFree(t *testing.T, step string, n int) {
	t.Helper()
	if v, ok := r.verdict(t, n); !ok || v.Kind != mergewindow.Free {
		t.Fatalf("%s: #%d's verdict is %+v (judged %t); want free", step, n, v, ok)
	}
}

// startStaging starts a staging of the bot of members, as the bot's staging step does, and
// answers its id.
func (r *verdictRig) startStaging(t *testing.T, members ...mergebot.Member) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	started, err := r.store.StartStaging(t.Context(), mergebot.Staging{Repo: mergewindowtest.Repo, ID: id, Group: uuid.Must(uuid.NewV7()), BaseSHA: r.base, Members: members, StartedMode: mergebot.ModeStage}, nil)
	if err != nil || !started {
		t.Fatalf("start a staging of %v: started %t, %v", members, started, err)
	}
	return id
}

// endStaging ends staging id with verdict, each of left leaving it.
func (r *verdictRig) endStaging(t *testing.T, id uuid.UUID, verdict mergebot.StagingVerdict, left ...mergebot.StagingLeft) {
	t.Helper()
	for i := range left {
		left[i].Repo, left[i].Staging = mergewindowtest.Repo, id
	}
	ended, err := r.store.EndStaging(t.Context(), mergewindowtest.Repo, id, 0, 0, verdict, left, nil, mergebot.ModeStage)
	if err != nil || !ended {
		t.Fatalf("end staging %s with %s: ended %t, %v", id, verdict, ended, err)
	}
}

func TestPeerReadDoesNotReplacePublishedVerdict(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unread_head", "unread_head_journal", "pending_mergeable", "expired", "worker_crosses_bound", "subject_refused", "real_holder"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.h.Clock = clocktest.New(r.h.Clock.Now().UTC().Truncate(time.Microsecond))
			r.h.Evaluator.Clock = r.h.Clock
			r.issue("ACME-1", "ACME", 2, "0035")
			r.issue("ACME-2", "ACME", 1, "0020")
			subject := r.open(1, "ACME-1", true, "s.txt")
			peer := r.open(2, "ACME-2", true, "other.txt")
			r.pass(true)
			before, ok := r.h.GitHub.LatestCheckRun(subject)
			if !ok || before.Conclusion != "success" {
				t.Fatalf("initial verdict: %+v, present %t", before, ok)
			}

			if name == "subject_refused" {
				r.results.reject("ACME-1")
			}
			next := r.h.Commit(peer, "peer now edits the subject's file", map[string]string{"s.txt": "peer\n"})
			if name == "unread_head" || name == "unread_head_journal" {
				r.h.PushUnread(2, next)
				r.pass(false)
			} else {
				r.h.Push(2, next)
				r.h.Settle(2, next)
				r.h.Approve(2, next)
				r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) {
					p.Mergeable = mergewindow.MergeableUnknown
					if name == "real_holder" {
						p.Mergeable = mergewindow.MergeableYes
					}
				})
				r.pass(true)
			}
			if name == "expired" || name == "worker_crosses_bound" {
				kept, _ := r.h.GitHub.LatestCheckRun(subject)
				if kept.ID != before.ID {
					t.Errorf("the check flipped before the bound: %+v", kept)
				}
				if name == "worker_crosses_bound" {
					r.h.Clock.Advance(mergewindow.GitHubReadBound - time.Second)
					r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
					newBase := r.h.Commit(r.base, "unrelated base change", map[string]string{"base.txt": "base\n"})
					load := r.h.Evaluator.Load
					r.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
						s, err := load(ctx, repo, now)
						s.BaseSHA = newBase
						return s, err
					}
					worker := conflicts.NewHandler(t.TempDir(), r.h.Origin.URL(), 4)
					var crossed sync.Once
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						crossed.Do(func() { r.h.Clock.Advance(2 * time.Second) })
						worker.ServeHTTP(w, req)
					}))
					t.Cleanup(server.Close)
					r.h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
				} else {
					r.h.Clock.Advance(mergewindow.GitHubReadBound)
					r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
				}
				r.pass(false)
			}
			e, _ := r.last(t)
			if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool {
				return a.Number == 1 && a.Kind == mergewindow.Free
			}) {
				t.Fatal("the subject entered admission despite the conflicting peer")
			}
			after, ok := r.h.GitHub.LatestCheckRun(subject)
			if !ok {
				t.Fatal("the subject lost its published check")
			}
			switch name {
			case "real_holder":
				r.requireHeld(t, "read peer", 1, 2)
				if after.Conclusion != "failure" {
					t.Fatalf("confirmed hold did not replace success: %+v", after)
				}
			case "expired", "worker_crosses_bound", "subject_refused":
				if after.Conclusion != "failure" || !strings.HasPrefix(after.Title, "Not judged:") {
					t.Fatalf("expired peer read did not replace success: %+v", after)
				}
				if name == "subject_refused" {
					v, _ := r.verdict(t, 1)
					if !v.PeerReadUntil.IsZero() {
						t.Fatalf("a confirmed subject refusal got a peer deadline: %+v", v)
					}
				}
			default:
				if after.Conclusion != before.Conclusion || after.Title != before.Title || after.Summary != before.Summary {
					t.Fatalf("transient peer read replaced the verdict: before %+v; after %+v", before, after)
				}
				if name == "unread_head_journal" {
					var got time.Time
					err := r.h.Store.Pool.QueryRow(t.Context(), `select peer_read_until from merge_window_events
						where repo = $1 and number = 1 and head = $2 and kind = 'peer_read_decision' and verdict = 'unread' and changed`,
						mergewindowtest.Repo, subject).Scan(&got)
					if err != nil || !got.Equal(r.h.Clock.Now().Add(mergewindow.GitHubReadBound)) {
						t.Fatalf("peer push did not journal the affected head's deadline: deadline=%v err=%v", got, err)
					}
				}
				r.h.Settle(2, next)
				r.h.Approve(2, next)
				r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
				r.pass(true)
				r.requireHeld(t, "peer recovered as a confirmed holder", 1, 2)
			}
		})
	}
}

func TestMergeWindowReadsTheDesignGateForANonSelectedLegionPullRequest(t *testing.T) {
	t.Parallel()
	r := newVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	head := r.h.Commit(r.base, "change on a Legion branch", map[string]string{"s.txt": "branch change\n"})
	const branch = "legion/ACME-1"
	r.h.OpenLinked(1, "ACME-1", head, branch, "release")
	r.h.OpenLinked(2, "ACME-1", head, branch, "main")
	for _, number := range []int{1, 2} {
		r.h.Settle(number, head)
		r.h.Approve(number, head)
		r.h.GitHub.Edit(number, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	}
	r.pass(true)
	_, snapshot := r.last(t)
	index := slices.IndexFunc(snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 2 })
	if index < 0 || snapshot.PullRequests[index].HeadRef != "" {
		t.Fatalf("want #2 present but not selected for its head branch; snapshot = %+v", snapshot.PullRequests)
	}
	pr := snapshot.PullRequests[index]
	if take, unread := r.h.Evaluator.Bot.WouldTake(t.Context(), snapshot, pr); !take || unread != "" {
		t.Fatalf("with its gate open, would take #2 = %t, unread = %q; want true and fully read", take, unread)
	}
	r.h.Exec(`update design_gate_publications set open = false where issue = 'ACME-1'`)
	if take, unread := r.h.Evaluator.Bot.WouldTake(t.Context(), snapshot, pr); take || unread != "" {
		t.Fatalf("with its gate closed, would take #2 = %t, unread = %q; want false and fully read", take, unread)
	}
}

// TestMergeWindowVerdictForEveryPullRequest holds one case for each fault of c-verdict's control:
// for a repository whose bot mode is not off, each open pull request that is not a draft gets a
// verdict, approved or not; a held verdict names each holder; a pull request holds others only
// while the bot would take it at its current head (not excluded at it, and every fact of R1 holding
// there); a member of a group in flight holds at any rank; a ready pull request of lower rank holds
// nothing of higher rank; a pull request whose rank was not read is unread, which the bot does not
// take; and a pull request whose results could not be read leaves a lower one that conflicts with
// it not judged rather than free. R11's cases move a held pull request's issue to position 0 of the
// board (moveToTop): the next decision frees it of a ready pull request of higher rank, a member of
// a group in flight still holds it, and it and an unfinished prerequisite of its issue, which then
// share one effective rank, hold nothing for each other outside a group in flight (INFRA-6648's
// R3), while that prerequisite's pull request, as a member of a group in flight, still holds it.
func TestMergeWindowVerdictForEveryPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("an open pull request with no approval gets a verdict", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		unapproved := r.open(2, "ACME-2", false, "s.txt")
		r.pass(true)
		r.requireHeld(t, "the pass", 2, 1)
		if run, ok := r.h.GitHub.LatestCheckRun(unapproved); !ok || run.Conclusion != "failure" || run.Title != "Held by #1" {
			t.Fatalf("the check run at #2's head %s is %+v (posted %t); want a failure titled Held by #1", unapproved, run, ok)
		}
	})

	t.Run("a held verdict names each holder and the files of the conflict", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 1, "B")
		r.issue("ACME-3", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "t.txt")
		held := r.open(3, "ACME-3", false, "s.txt", "t.txt")
		r.pass(true)
		r.requireHeld(t, "the pass", 3, 1, 2)
		run, ok := r.h.GitHub.LatestCheckRun(held)
		if !ok || run.Conclusion != "failure" {
			t.Fatalf("the check run at #3's head is %+v (posted %t); want a failure", run, ok)
		}
		for _, want := range []string{"#1 (", "#2 (", "`s.txt`", "`t.txt`"} {
			if !strings.Contains(run.Summary, want) {
				t.Errorf("the held run's summary does not name %s:\n%s", want, run.Summary)
			}
		}
	})

	t.Run("a ready pull request that left a group at its current head holds nothing", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		left := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		id := r.startStaging(t, mergebot.Member{Number: 1, Head: left})
		r.endStaging(t, id, mergebot.StagingLeaves, mergebot.StagingLeft{Number: 1, Head: left, IssueKey: "ACME-1", Reason: mergebot.LeftOwnFailure, Test: "//pkg:test"})
		r.pass(true)
		r.requireFree(t, "the pass", 2)
	})

	t.Run("a pull request that fails a fact of R1 at its head holds nothing", func(t *testing.T) {
		t.Parallel()
		closeGate := func(r *verdictRig) {
			r.h.Exec(`update design_gate_publications set open = false where issue = 'ACME-1'`)
		}
		for _, row := range []struct {
			name   string
			legion bool
			holds  bool
			fail   func(r *verdictRig)
		}{
			{name: "its issue's before_merge results fail", fail: func(r *verdictRig) { r.results.fail("ACME-1") }},
			{name: "its issue's design gate is not open", legion: true, fail: closeGate},
			{name: "its issue's design gate is not open on a pull request no daemon names", holds: true, fail: closeGate},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 1, "A")
				r.issue("ACME-2", "ACME", 2, "M")
				r.open(1, "ACME-1", true, "s.txt")
				r.open(2, "ACME-2", true, "s.txt")
				if row.legion {
					r.namePullRequestByDaemon(t, 1, "ACME-1", "ACME")
				}
				row.fail(r)
				r.pass(true)
				if row.holds {
					r.requireHeld(t, "the pass", 2, 1)
				} else {
					r.requireFree(t, "the pass", 2)
				}
			})
		}
	})

	t.Run("the explicit claim supplies both the holder rank and the results recheck", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "Z")
		r.issue("ACME-2", "ACME", 1, "A")
		r.issue("ACME-3", "ACME", 1, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-3", true, "s.txt")
		r.h.Exec(`update issue_external_links set issue_key = 'ACME-2' where url = $1`,
			"https://github.com/"+mergewindowtest.Repo+"/pull/1")
		r.results.fail("ACME-1")

		r.pass(true)
		r.requireFree(t, "the claimed issue has passing results", 1)
		r.requireHeld(t, "the claimed issue outranks the conflicting pull request", 2, 1)

		r.results.fail("ACME-2")
		appendIssueEvent(t, r, "ACME-2", "result.recorded")
		r.pass(false)
		r.requireFree(t, "the claimed issue's failed results remove the holder", 2)
	})

	t.Run("only an unread claim leaves other pull requests unjudged", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, body, reason string
			known, read        bool
			other              mergewindow.VerdictKind
		}{
			{"missing issue", "NOPE-1", "dispatch_claim_unknown_issue", true, true, mergewindow.Free},
			{"no declaration", "", "", true, true, mergewindow.Free},
			{"claim not read", "", "fact_not_read", false, false, mergewindow.NotJudged},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 1, "A")
				r.open(1, "", true, "s.txt")
				r.open(2, "ACME-1", true, "s.txt")
				if tc.read {
					r.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
						select repo, number, head_sha, event_at, $2, true
						from pull_request_heads where repo = $1 and number = 1`, mergewindowtest.Repo, tc.body)
				}
				r.pass(true)
				_, snapshot := r.last(t)
				for _, pr := range snapshot.PullRequests {
					if pr.Number != 1 {
						continue
					}
					if pr.Rank.Known != tc.known || pr.Rank.HasIssue {
						t.Errorf("#1 rank = %+v, want known=%t without an issue", pr.Rank, tc.known)
					}
					ready := mergebot.Ready(pr, mergewindow.Admission{Kind: mergewindow.Free}, mergebot.IssueResults{Read: true},
						snapshot.RequiredChecks, snapshot.Rules.CheckApps, snapshot.DefaultBranch, snapshot.ApprovalCheck)
					if got := string(ready.Reason); got != tc.reason || ready.Ready != (tc.reason == "") {
						t.Errorf("#1 readiness = %+v, want reason %q", ready, tc.reason)
					}
					if verdict, ok := r.verdict(t, 2); !ok || verdict.Kind != tc.other {
						t.Fatalf("#2 verdict = %+v (judged %t), want %v", verdict, ok, tc.other)
					}
					return
				}
				t.Fatal("#1 missing from the snapshot")
			})
		}
	})

	t.Run("a pull request whose results could not be read leaves a lower conflicting one unjudged", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.results.unreadable("ACME-1")
		r.pass(true)
		v, ok := r.verdict(t, 2)
		if !ok || v.Kind != mergewindow.NotJudged || !slices.ContainsFunc(v.Unread, func(fact string) bool { return strings.Contains(fact, "#1") }) {
			t.Fatalf("#2's verdict is %+v (judged %t); want not judged for a fact of #1 not read", v, ok)
		}
	})

	t.Run("a member of a group in flight holds a conflicting pull request of higher rank", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		member := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.startStaging(t, mergebot.Member{Number: 1, Head: member})
		r.pass(true)
		r.requireHeld(t, "the pass", 2, 1)
		r.requireFree(t, "the pass", 1)
	})

	t.Run("a ready pull request of lower rank in no group holds nothing of higher rank", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireFree(t, "the pass", 2)
		r.requireHeld(t, "the pass", 1, 2)
	})

	t.Run("a pull request whose rank was not read is unread and the bot does not take it", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.open(1, "", true, "s.txt")
		r.open(2, "", false, "t.txt")
		r.h.Reconcile()
		// No read has decided either pull request's issue link, so neither rank was read.
		r.h.Exec(`update pull_request_heads set checked_at = null where repo = $1`, mergewindowtest.Repo)
		r.pass(false)
		e, s := r.last(t)
		for _, n := range []int{1, 2} {
			v, ok := r.verdict(t, n)
			if !ok || v.Kind != mergewindow.NotJudged {
				t.Fatalf("#%d's verdict is %+v (judged %t); want not judged", n, v, ok)
			}
			at := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == n })
			pr := s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == n })]
			admission := mergewindow.Admission{Number: n, Head: pr.Head, Kind: mergewindow.NotJudged}
			if at >= 0 {
				admission = e.Admissions[at]
			}
			if ready := mergebot.Ready(pr, admission, mergebot.IssueResults{Read: true}, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck); ready.Ready {
				t.Fatalf("the bot takes #%d, whose rank was not read: %+v", n, ready)
			}
		}
	})

	// R11: a person who wants a held pull request merged moves its issue to position 0 of the
	// board. The move alone, with no read of GitHub, makes the next pass decide again, and no ready
	// pull request outranks position 0, so the hold of #1 (ACME-1, A) on #2 (ACME-2, M) ends, and #2
	// holds #1 in turn.
	t.Run("a held pull request whose issue moves to position 0 is free at the next decision", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireHeld(t, "before the move", 2, 1)
		move := moveToTop(t, r, "ACME-2")
		r.pass(false)
		r.requireFree(t, "after ACME-2 moved to position 0", 2)
		r.requireHeld(t, "after ACME-2 moved to position 0", 1, 2)
		requireJournalled(t, r, "rank", fmt.Sprint(move), 2)
	})

	// R11 and R12: a member of a group in flight holds at any rank. #1 (ACME-1, B) is one, above #2
	// (ACME-2, M), and the ready #3 (ACME-3, A) also holds #2. Once ACME-2 moves to position 0, #3's
	// hold ends, and #1, now below #2, still holds it.
	t.Run("a held pull request whose issue moves to position 0 stays held by a member of a group in flight", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "B")
		r.issue("ACME-2", "ACME", 2, "M")
		r.issue("ACME-3", "ACME", 1, "A")
		member := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt", "t.txt")
		r.open(3, "ACME-3", true, "t.txt")
		r.startStaging(t, mergebot.Member{Number: 1, Head: member})
		r.pass(true)
		r.requireHeld(t, "before the move", 2, 1, 3)
		move := moveToTop(t, r, "ACME-2")
		r.pass(false)
		r.requireHeld(t, "after ACME-2 moved to position 0", 2, 1)
		requireJournalled(t, r, "rank", fmt.Sprint(move), 2)
	})

	// INFRA-6648's R3 (dispatch://INFRA-6648/spec#b-r-merge): an unfinished prerequisite inherits
	// the effective rank of each issue it blocks, and a hold by rank compares effective ranks alone,
	// so outside a group in flight an issue at position 0 and its unfinished prerequisite share one
	// rank and hold nothing for each other. #1 (ACME-1, B), an unfinished prerequisite of ACME-2 and
	// in no group, holds #2 (ACME-2, M) by its own rank, and the ready #3 (ACME-3, A) holds #2 too.
	// Once ACME-2 moves to position 0, #1 inherits that rank: neither of #1 and #2 holds the other,
	// and #2 holds #3.
	t.Run("a pull request whose issue moves to position 0 and one of an unfinished prerequisite of its issue hold nothing for each other", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "B")
		r.issue("ACME-2", "ACME", 2, "M")
		r.issue("ACME-3", "ACME", 1, "A")
		r.h.BlockedBy("ACME-2", "ACME-1")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt", "t.txt")
		r.open(3, "ACME-3", true, "t.txt")
		r.pass(true)
		r.requireHeld(t, "before the move", 2, 1, 3)
		move := moveToTop(t, r, "ACME-2")
		r.pass(false)
		r.requireFree(t, "after ACME-2 moved to position 0", 2)
		r.requireFree(t, "after ACME-2 moved to position 0", 1)
		r.requireHeld(t, "after ACME-2 moved to position 0", 3, 2)
		requireJournalled(t, r, "rank", fmt.Sprint(move), 2)
	})

	// R11 and R12: an issue at position 0 and its unfinished prerequisite hold nothing for each
	// other only outside a group in flight; a member of one holds at any rank, a shared one
	// included. #1 (ACME-1, B), an unfinished prerequisite of ACME-2, is a member of a group in
	// flight and holds #2 (ACME-2, M). Once ACME-2 moves to position 0, #1 inherits that rank and
	// still holds #2.
	t.Run("a pull request whose issue moves to position 0 stays held by a member of a group in flight of an unfinished prerequisite of its issue", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "B")
		r.issue("ACME-2", "ACME", 2, "M")
		r.h.BlockedBy("ACME-2", "ACME-1")
		member := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.startStaging(t, mergebot.Member{Number: 1, Head: member})
		r.pass(true)
		r.requireHeld(t, "before the move", 2, 1)
		move := moveToTop(t, r, "ACME-2")
		r.pass(false)
		r.requireHeld(t, "after ACME-2 moved to position 0", 2, 1)
		requireJournalled(t, r, "rank", fmt.Sprint(move), 2)
	})
}

// TestMergeWindowVerdictForEveryPullRequestWhenOnlyABotFactChanges: each case starts from a
// completed pass, changes one fact the verdict reads that GitHub's facts do not carry, and passes
// again with GitHub's facts as they were; the affected verdict must change. Each fails where the
// fact's revision is left out of the completed input (fingerprintOf), since the second pass then
// finds the input unchanged and judges nothing.
func TestMergeWindowVerdictForEveryPullRequestWhenOnlyABotFactChanges(t *testing.T) {
	t.Parallel()
	// holderAndHeld is #1 (ACME-1, P1) ready, holding #2 (ACME-2, P2) after a completed pass.
	holderAndHeld := func(t *testing.T) (*verdictRig, string) {
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		holder := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.namePullRequestByDaemon(t, 1, "ACME-1", "ACME")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		requireCompleted(t, r)
		return r, holder
	}
	// lowerInGroup is #1 (ACME-1, P2) and #2 (ACME-2, P1), ready, after a completed pass.
	lowerInGroup := func(t *testing.T) (*verdictRig, string) {
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		lower := r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireFree(t, "the first pass", 2)
		requireCompleted(t, r)
		return r, lower
	}

	t.Run("only an issue result changes", func(t *testing.T) {
		t.Parallel()
		r, _ := holderAndHeld(t)
		r.results.fail("ACME-1")
		event := appendIssueEvent(t, r, "ACME-1", "result.recorded")
		r.pass(false)
		r.requireFree(t, "after #1's result failed", 2)
		requireJournalled(t, r, "result", fmt.Sprint(event), 1)
	})

	t.Run("only an acceptance step's result changes", func(t *testing.T) {
		t.Parallel()
		r, _ := holderAndHeld(t)
		r.results.reject("ACME-1")
		step := uuid.NewString()
		if err := pgx.BeginFunc(t.Context(), r.h.Store.Pool, func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
				ID: step, Issue: "ACME-1", Project: new("ACME"), Task: new("default"), Place: new(4),
				Kind: new(workflowstore.StepKindStep), Role: new("acceptance"), Generation: new(int64(1)),
				Result: new(workflowstore.ResultFailed), EndedAt: new(r.h.Clock.Now()),
			}, model.Actor{Kind: "session", ID: "legion-daemon:ACME"}, r.h.Clock.Now())
			return err
		}); err != nil {
			t.Fatalf("write ACME-1's acceptance run: %v", err)
		}
		r.pass(false)
		r.requireFree(t, "after #1's acceptance run failed", 2)
		requireJournalled(t, r, "result", step, 1)
	})

	t.Run("only a new plan generation adds an acceptance step", func(t *testing.T) {
		t.Parallel()
		r, _ := holderAndHeld(t)
		r.results.reject("ACME-1")
		plan := uuid.NewString()
		if err := pgx.BeginFunc(t.Context(), r.h.Store.Pool, func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutPlan(t.Context(), tx, workflowstore.PlanWrite{
				ID: plan, Issue: "ACME-1", Project: new("ACME"), Generation: new(int64(2)), Source: new(workflowstore.PlanSourceDefault),
				Tasks: []workflowstore.PlanTask{{ID: "default", Steps: []string{"implementer", "reviewer", "acceptance:owner"}}},
			}, model.Actor{Kind: "session", ID: "legion-daemon:ACME"}, r.h.Clock.Now())
			return err
		}); err != nil {
			t.Fatalf("write ACME-1's plan: %v", err)
		}
		r.pass(false)
		r.requireFree(t, "after #1's new plan asked for its owner's acceptance", 2)
		requireJournalled(t, r, "result", plan, 1)
	})

	// A control: an event of the issue's conversation moves no input of the verdict, so the pass
	// judges nothing and #1 still holds #2.
	t.Run("a comment changes no input", func(t *testing.T) {
		t.Parallel()
		r, _ := holderAndHeld(t)
		judged := r.judgements()
		appendIssueEvent(t, r, "ACME-1", "comment.created")
		r.pass(false)
		if got := r.judgements(); got != judged {
			t.Fatalf("a pass after a comment judged the repository (%d judgements, %d before); want none", got, judged)
		}
		r.requireHeld(t, "after a comment", 2, 1)
	})

	t.Run("only a design gate changes", func(t *testing.T) {
		t.Parallel()
		r, _ := holderAndHeld(t)
		var change int64
		if err := r.h.Store.Pool.QueryRow(t.Context(), `with closed as (update design_gate_publications set open = false where issue = 'ACME-1')
			insert into design_gate_changes (issue) values ('ACME-1') returning id`).Scan(&change); err != nil {
			t.Fatal(err)
		}
		r.pass(false)
		r.requireFree(t, "after #1's design gate closed", 2)
		requireJournalled(t, r, "design_gate", fmt.Sprint(change), 1)
	})

	t.Run("only an exclusion is added at the current head", func(t *testing.T) {
		t.Parallel()
		r, holder := holderAndHeld(t)
		id := r.startStaging(t, mergebot.Member{Number: 1, Head: holder})
		r.endStaging(t, id, mergebot.StagingLeaves, mergebot.StagingLeft{Number: 1, Head: holder, IssueKey: "ACME-1", Reason: mergebot.LeftOwnFailure, Test: "//pkg:test"})
		r.pass(false)
		r.requireFree(t, "after #1 left a group for its own failure", 2)
		requireJournalled(t, r, "group_ended", id.String(), 1)
	})

	t.Run("only a group starts or ends", func(t *testing.T) {
		t.Parallel()
		r, lower := lowerInGroup(t)
		id := r.startStaging(t, mergebot.Member{Number: 1, Head: lower})
		r.pass(false)
		r.requireHeld(t, "after #1's group started", 2, 1)
		requireJournalled(t, r, "group_started", id.String(), 1)
		r.endStaging(t, id, mergebot.StagingNotReady)
		r.pass(false)
		r.requireFree(t, "after #1's group ended", 2)
		requireJournalled(t, r, "group_ended", id.String(), 1)
	})
}

// requireCompleted fails the test unless the repository's last pass completed its input, so a pass
// of the same input judges nothing.
func requireCompleted(t *testing.T, r *verdictRig) {
	t.Helper()
	var completed string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select completed from merge_window_passes where repo = $1`, mergewindowtest.Repo).Scan(&completed); err != nil || completed == "" {
		t.Fatalf("the first pass completed %q, %v; want its input completed", completed, err)
	}
}

// appendIssueEvent appends an event of kind to issue's events, as a write of it does, and answers
// its id.
func appendIssueEvent(t *testing.T, r *verdictRig, issue, kind string) int64 {
	t.Helper()
	var id int64
	if err := r.h.Store.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), $2, '{"kind":"system","id":"verdict-test"}', jsonb_build_object('issue', $1::text), false)
		returning id`, issue, kind).Scan(&id); err != nil {
		t.Fatalf("append %s to %s: %v", kind, issue, err)
	}
	return id
}

// moveToTop moves issue to position 0 of the board, as a person's board move does (R11). In one
// transaction it writes the issue a board rank below every other issue's in byte order, the order
// the delivery rank compares (deliveryrank.Compare), and appends the issue.updated event that names
// its rank as changed, which journals a rank change for each pull request of the issue. It answers
// the event's id.
func moveToTop(t *testing.T, r *verdictRig, issue string) int64 {
	t.Helper()
	const top = "0" // below each board rank the cases write, which starts with a capital letter
	var id int64
	if err := pgx.BeginFunc(t.Context(), r.h.Store.Pool, func(tx pgx.Tx) error {
		moved, err := tx.Exec(t.Context(), `update issues set rank = $2 where key = $1`, issue, top)
		if err != nil {
			return err
		}
		if moved.RowsAffected() != 1 {
			return fmt.Errorf("no issue %s", issue)
		}
		var above int
		if err := tx.QueryRow(t.Context(), `select count(*) from issues where key <> $1 and rank collate "C" <= $2`, issue, top).Scan(&above); err != nil {
			return err
		}
		if above != 0 {
			return fmt.Errorf("%d other issues are at or above board rank %q", above, top)
		}
		return tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1), 'issue.updated', '{"kind":"system","id":"verdict-test"}',
				jsonb_build_object('issue', $1::text, 'changed', jsonb_build_array('rank')), false)
			returning id`, issue).Scan(&id)
	}); err != nil {
		t.Fatalf("move %s to position 0 of the board: %v", issue, err)
	}
	return id
}

func TestMergeWindowJournalsOnlyTheExplicitIssueClaim(t *testing.T) {
	t.Parallel()
	r := newVerdictRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "one.txt")
	r.open(2, "", true, "two.txt")
	r.open(3, "", true, "three.txt")
	r.h.Exec(`update pull_request_heads set issue_key = 'ACME-2' where repo = $1 and number in (1, 3)`, mergewindowtest.Repo)
	r.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, case number when 2 then 'ACME-1' else '' end, true
		from pull_request_heads where repo = $1 and number in (2, 3)`, mergewindowtest.Repo)
	claimed := appendIssueEvent(t, r, "ACME-1", "result.recorded")
	broad := appendIssueEvent(t, r, "ACME-2", "result.recorded")
	r.pass(true)
	for _, test := range []struct {
		event int64
		want  []int
	}{{claimed, []int{1, 2}}, {broad, nil}} {
		var got []int
		if err := r.h.Store.Pool.QueryRow(t.Context(),
			`select array_agg(number order by number) from merge_window_events where source = 'dispatch' and kind = 'result' and source_id = $1`,
			fmt.Sprint(test.event)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("event %d journalled %v, want %v", test.event, got, test.want)
		}
	}
}

// requireJournalled fails the test unless the decision journal holds a Dispatch row of kind with
// sourceID for pull request number, decided by the last pass.
func requireJournalled(t *testing.T, r *verdictRig, kind, sourceID string, number int) {
	t.Helper()
	var verdict string
	var decided bool
	err := r.h.Store.Pool.QueryRow(t.Context(), `select verdict, decided_at is not null from merge_window_events
		where repo = $1 and source = 'dispatch' and kind = $2 and source_id = $3 and number = $4`,
		mergewindowtest.Repo, kind, sourceID, number).Scan(&verdict, &decided)
	if err != nil || !decided || verdict == "" {
		t.Fatalf("the journal's %s row %s of #%d: verdict %q, decided %t, %v; want it decided with a verdict", kind, sourceID, number, verdict, decided, err)
	}
}
