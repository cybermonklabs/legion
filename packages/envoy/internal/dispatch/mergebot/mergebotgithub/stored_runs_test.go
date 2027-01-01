package mergebotgithub_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
)

const pushBranch = "automation/merge-bot/x/1"

func nineAt(minute int) time.Time { return time.Date(2026, 12, 7, 9, minute, 0, 0, time.UTC) }

func storedAttempt(run int64, attempt int, branch, status, conclusion string, started, updated int) cievents.StoredAttempt {
	start := nineAt(started)
	return cievents.StoredAttempt{RunID: run, Attempt: attempt, HeadBranch: branch, Status: status, Conclusion: conclusion,
		RunStartedAt: &start, UpdatedAt: nineAt(updated)}
}

type runReads struct{ listings, attempts, jobs, failedJobs atomic.Int32 }

func runsGitHub(t *testing.T, counts *runReads) mergebotgithub.Reads {
	t.Helper()
	listings := map[string]string{
		"pull_request " + head: `{"id":31,"run_attempt":2,"head_sha":%q,"event":"pull_request","path":".github/workflows/ci.yaml","head_branch":"feature",` +
			`"status":"completed","conclusion":"success","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:20:00Z","updated_at":"2026-12-07T09:30:00Z"}`,
		"merge_group " + group: `{"id":21,"run_attempt":2,"head_sha":%q,"event":"merge_group","path":".github/workflows/ci.yaml","head_branch":"gh-readonly-queue/main/pr-7",` +
			`"status":"completed","conclusion":"success","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:20:00Z","updated_at":"2026-12-07T09:30:00Z"}`,
		"push " + head: `{"id":701,"run_attempt":2,"head_sha":%q,"event":"push","path":".github/workflows/ci.yaml","head_branch":"` + pushBranch + `",` +
			`"status":"in_progress","created_at":"2026-12-07T09:00:00Z","run_started_at":"2026-12-07T09:20:00Z","updated_at":"2026-12-07T09:25:00Z","actor":{"login":"merge-bot-tests[bot]"}}`,
	}
	attempts := map[string]string{
		"runs/21/attempts/1": `{"id":21,"run_attempt":1,"head_sha":"` + group + `","event":"merge_group","status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:10:00Z"}`,
		"runs/701/attempts/1": `{"id":701,"run_attempt":1,"head_sha":"` + head + `","event":"push","head_branch":"` + pushBranch + `",` +
			`"status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:10:00Z"}`,
		"runs/31/attempts/2/jobs": `{"total_count":1,"jobs":[{"name":"` + mergebot.CICheck + `","head_sha":"` + head + `","run_attempt":2,"status":"completed",` +
			`"conclusion":"success","check_run_url":"https://api.github.com/repos/acme/widgets/check-runs/3101","steps":[{"name":"Set up job","status":"completed","conclusion":"success"}]}]}`,
	}
	failedJobs := map[string]int{
		"runs/32/attempts/1/jobs":  http.StatusNotFound,
		"runs/33/attempts/1/jobs":  http.StatusForbidden,
		"runs/702/attempts/1/jobs": http.StatusNotFound,
	}
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/actions/")
		switch {
		case path == "workflows/ci.yaml/runs":
			counts.listings.Add(1)
			item, ok := listings[r.URL.Query().Get("event")+" "+r.URL.Query().Get("head_sha")]
			if !ok {
				t.Errorf("listed %s", r.URL)
				_, _ = fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[`+item+`]}`, r.URL.Query().Get("head_sha"))
		case attempts[path] != "":
			if strings.HasSuffix(path, "/jobs") {
				counts.jobs.Add(1)
			} else {
				counts.attempts.Add(1)
			}
			_, _ = fmt.Fprint(w, attempts[path])
		case failedJobs[path] != 0:
			counts.failedJobs.Add(1)
			w.WriteHeader(failedJobs[path])
			_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(failedJobs[path]))
		default:
			t.Errorf("unexpected read %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	return mergebotgithub.New(client)
}

// OwnCI, MergeGroupRuns and EventRun take run state from a whole stored answer with no runs
// listing and no attempt read, and give main's answer. A store that is not set, not whole, fails,
// lacks a run's attempt 1, (for MergeGroupRuns) holds a newest attempt not completed, or (for
// EventRun) lacks the bound run or the head branch of its attempt 1 reads GitHub as main does: one
// listing, with the same answer. Mutants: the store's answer taken when not whole; attempt 1 not
// required; a merge group's running attempt taken; the bound run taken with no head branch; the
// store left unread (each whole case lists).
func TestRunStateReadsTakeAWholeStoredAnswerAndReadGitHubForAnyOther(t *testing.T) {
	t.Parallel()
	type answer func(held []cievents.StoredAttempt) (cievents.StoredRuns, error)
	whole := func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
		return cievents.StoredRuns{Attempts: held, Whole: true}, nil
	}
	answers := []struct {
		name   string
		answer answer
		listed bool
	}{
		{"no store", nil, true},
		{"a whole answer", whole, false},
		{"a stale answer", func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
			return cievents.StoredRuns{Attempts: held, Why: "stale_unfinished"}, nil
		}, true},
		{"a failed store read", func([]cievents.StoredAttempt) (cievents.StoredRuns, error) {
			return cievents.StoredRuns{}, errors.New("the database is unreachable")
		}, true},
		{"a whole answer without attempt 1", func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
			return cievents.StoredRuns{Attempts: held[1:], Whole: true}, nil
		}, true},
		{"a whole answer with no start of attempt 1", func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
			held = slices.Clone(held)
			held[0].RunStartedAt = nil
			return cievents.StoredRuns{Attempts: held, Whole: true}, nil
		}, true},
	}
	for _, read := range []struct {
		name         string
		sha, event   string
		held         []cievents.StoredAttempt
		want         any
		mainAttempts int32
		read         func(context.Context, mergebotgithub.Reads) (any, error)
	}{
		{"OwnCI", head, "pull_request", []cievents.StoredAttempt{
			storedAttempt(31, 1, "feature", "completed", "failure", 0, 10), storedAttempt(31, 2, "feature", "completed", "success", 20, 30),
		}, mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 31}, 0, func(ctx context.Context, r mergebotgithub.Reads) (any, error) {
			return r.OwnCI(ctx, repo, 7, head, "main"), nil
		}},
		{"MergeGroupRuns", group, "merge_group", []cievents.StoredAttempt{
			storedAttempt(21, 1, "gh-readonly-queue/main/pr-7", "completed", "failure", 0, 10),
			storedAttempt(21, 2, "gh-readonly-queue/main/pr-7", "completed", "success", 20, 30),
		}, []mergebot.GroupRun{
			{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: nineAt(10)},
			{ID: 21, Attempt: 2, Completed: true, Conclusion: "success", CompletedAt: nineAt(30)},
		}, 1, func(ctx context.Context, r mergebotgithub.Reads) (any, error) {
			runs, err := r.MergeGroupRuns(ctx, repo, group)
			slices.SortFunc(runs, func(a, b mergebot.GroupRun) int {
				return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Attempt, b.Attempt))
			})
			return runs, err
		}},
		{"EventRun", head, mergebot.StagingRunEvent, []cievents.StoredAttempt{
			storedAttempt(701, 1, pushBranch, "completed", "failure", 0, 10), storedAttempt(701, 2, pushBranch, "in_progress", "", 20, 25),
		}, []mergebot.StagingRun{
			{GroupRun: mergebot.GroupRun{ID: 701, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: nineAt(10)}, Branch: pushBranch},
		}, 1, func(ctx context.Context, r mergebotgithub.Reads) (any, error) {
			return r.EventRun(ctx, repo, head, mergebot.StagingRunEvent, 701)
		}},
	} {
		cases := answers
		switch read.name {
		case "MergeGroupRuns":
			cases = append(slices.Clone(answers), struct {
				name   string
				answer answer
				listed bool
			}{"a whole answer whose newest attempt runs", func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
				held = slices.Clone(held)
				held[1].Status, held[1].Conclusion = "in_progress", ""
				return whole(held)
			}, true})
		case "EventRun":
			cases = append(slices.Clone(answers), []struct {
				name   string
				answer answer
				listed bool
			}{
				{"a whole answer without the bound run", func([]cievents.StoredAttempt) (cievents.StoredRuns, error) {
					return whole([]cievents.StoredAttempt{storedAttempt(702, 1, pushBranch, "completed", "success", 0, 10)})
				}, true},
				{"a whole answer with no head branch of attempt 1", func(held []cievents.StoredAttempt) (cievents.StoredRuns, error) {
					held = slices.Clone(held)
					held[0].HeadBranch = ""
					return whole(held)
				}, true},
			}...)
		}
		for _, tc := range cases {
			t.Run(read.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				var counts runReads
				reads := runsGitHub(t, &counts)
				if tc.answer != nil {
					reads = reads.WithStoredRuns(func(_ context.Context, askedRepo, sha, event string) (cievents.StoredRuns, error) {
						if askedRepo != repo || sha != read.sha || event != read.event {
							t.Errorf("the store was asked for %s %s %s, want %s %s %s", askedRepo, sha, event, repo, read.sha, read.event)
						}
						return tc.answer(read.held)
					})
				}
				got, err := read.read(t.Context(), reads)
				if err != nil || !reflect.DeepEqual(got, read.want) {
					t.Errorf("%s answered %+v, %v; want %+v", read.name, got, err, read.want)
				}
				wantListings, wantAttempts := int32(0), int32(0)
				if tc.listed {
					wantListings, wantAttempts = 1, read.mainAttempts
				}
				if listings, attempts := counts.listings.Load(), counts.attempts.Load(); listings != wantListings || attempts != wantAttempts {
					t.Errorf("%s sent %d runs listings and %d attempt reads, want %d and %d", read.name, listings, attempts, wantListings, wantAttempts)
				}
			})
		}
	}
}

// A merge group's completed attempts taken from the store are kept as those GitHub answers are, so
// a later pass that reads GitHub lists the runs and reads no attempt main would already hold.
// Mutant: the stored attempts left out of the kept attempts (the second pass reads attempt 1).
func TestMergeGroupRunsKeepTheStoredCompletedAttemptsForALaterGitHubRead(t *testing.T) {
	t.Parallel()
	var counts runReads
	var storeDown atomic.Bool
	held := []cievents.StoredAttempt{
		storedAttempt(21, 1, "gh-readonly-queue/main/pr-7", "completed", "failure", 0, 10),
		storedAttempt(21, 2, "gh-readonly-queue/main/pr-7", "completed", "success", 20, 30),
	}
	reads := runsGitHub(t, &counts).WithStoredRuns(func(context.Context, string, string, string) (cievents.StoredRuns, error) {
		if storeDown.Load() {
			return cievents.StoredRuns{}, errors.New("the database is unreachable")
		}
		return cievents.StoredRuns{Attempts: held, Whole: true}, nil
	})
	want := []mergebot.GroupRun{
		{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: nineAt(10)},
		{ID: 21, Attempt: 2, Completed: true, Conclusion: "success", CompletedAt: nineAt(30)},
	}
	for pass, wantListings := range []int32{0, 1} {
		storeDown.Store(pass == 1)
		runs, err := reads.MergeGroupRuns(t.Context(), repo, group)
		slices.SortFunc(runs, func(a, b mergebot.GroupRun) int {
			return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Attempt, b.Attempt))
		})
		if err != nil || !reflect.DeepEqual(runs, want) {
			t.Errorf("pass %d answered %+v, %v; want %+v", pass+1, runs, err, want)
		}
		if listings, attempts := counts.listings.Swap(0), counts.attempts.Swap(0); listings != wantListings || attempts != 0 {
			t.Errorf("pass %d sent %d runs listings and %d attempt reads, want %d and 0", pass+1, listings, attempts, wantListings)
		}
	}
}

// OwnCI reads the pass again from GitHub's listing where the jobs read of a run from a whole stored
// answer answers not found (a run GitHub no longer has, which the record keeps), and gives main's
// fact for that listing; a later stored answer that holds the run reads GitHub with no failed jobs
// read. A jobs read GitHub refuses is no such answer: it stays unread on that pass with no listing,
// as main's failed jobs read does. Mutants: no second read on that pass (the first call is unread);
// the run kept in later stored answers (the second call fails a jobs read again); any failed jobs
// read taken as not found (the refused case lists).
func TestOwnCIReadsGitHubWhereGitHubDoesNotFindAStoredRun(t *testing.T) {
	t.Parallel()
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 31}
	refused := mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: 33, Why: "jobs"}
	for _, tc := range []struct {
		name                   string
		run                    int64
		want                   [2]mergebot.OwnCI
		listings, jobs, failed [2]int32
	}{
		{"a run GitHub does not find", 32, [2]mergebot.OwnCI{passed, passed}, [2]int32{1, 1}, [2]int32{1, 0}, [2]int32{1, 0}},
		{"a run whose jobs GitHub refuses", 33, [2]mergebot.OwnCI{refused, refused}, [2]int32{0, 0}, [2]int32{0, 0}, [2]int32{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var counts runReads
			held := []cievents.StoredAttempt{
				storedAttempt(31, 1, "feature", "completed", "failure", 0, 10), storedAttempt(31, 2, "feature", "completed", "success", 20, 30),
				storedAttempt(tc.run, 1, "feature", "completed", "success", 40, 50),
			}
			reads := runsGitHub(t, &counts).WithStoredRuns(func(context.Context, string, string, string) (cievents.StoredRuns, error) {
				return cievents.StoredRuns{Attempts: held, Whole: true}, nil
			})
			for call := range 2 {
				if got := reads.OwnCI(t.Context(), repo, 7, head, "main"); !reflect.DeepEqual(got, tc.want[call]) {
					t.Errorf("call %d answered %+v, want %+v", call+1, got, tc.want[call])
				}
				listings, jobs, failed := counts.listings.Swap(0), counts.jobs.Swap(0), counts.failedJobs.Swap(0)
				if listings != tc.listings[call] || jobs != tc.jobs[call] || failed != tc.failed[call] {
					t.Errorf("call %d sent %d runs listings, %d jobs reads and %d failed jobs reads, want %d, %d and %d",
						call+1, listings, jobs, failed, tc.listings[call], tc.jobs[call], tc.failed[call])
				}
			}
		})
	}
}

// EventRun reads EventRuns once the bound run's jobs read (RunJobs) answered not found, though the
// whole stored answer still holds the run: the record keeps a run GitHub no longer has, and main's
// listing decides it. Mutant: the run kept in later stored answers (the second EventRun sends no
// listing and answers the stored run).
func TestEventRunReadsGitHubOnceGitHubDoesNotFindTheBoundRunsJobs(t *testing.T) {
	t.Parallel()
	var counts runReads
	held := []cievents.StoredAttempt{storedAttempt(702, 1, pushBranch, "completed", "success", 0, 10)}
	reads := runsGitHub(t, &counts).WithStoredRuns(func(context.Context, string, string, string) (cievents.StoredRuns, error) {
		return cievents.StoredRuns{Attempts: held, Whole: true}, nil
	})
	stored := []mergebot.StagingRun{{GroupRun: mergebot.GroupRun{ID: 702, Attempt: 1, Completed: true, Conclusion: "success", CompletedAt: nineAt(10)}, Branch: pushBranch}}
	got, err := reads.EventRun(t.Context(), repo, head, mergebot.StagingRunEvent, 702)
	if listings := counts.listings.Load(); err != nil || !reflect.DeepEqual(got, stored) || listings != 0 {
		t.Fatalf("before the jobs read EventRun answered %+v, %v with %d runs listings; want %+v with none", got, err, listings, stored)
	}
	if _, err := reads.RunJobs(t.Context(), repo, 702); err == nil || counts.failedJobs.Load() != 1 {
		t.Fatalf("RunJobs answered %v with %d failed jobs reads, want an error with 1", err, counts.failedJobs.Load())
	}
	got, err = reads.EventRun(t.Context(), repo, head, mergebot.StagingRunEvent, 702)
	if listings := counts.listings.Load(); err != nil || len(got) != 0 || listings != 1 {
		t.Errorf("after the jobs read EventRun answered %+v, %v with %d runs listings; want none with 1", got, err, listings)
	}
}
