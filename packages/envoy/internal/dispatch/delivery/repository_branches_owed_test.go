package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func defaultBranchRunMessage(t *testing.T, repo, branch string) *natsgo.Msg {
	t.Helper()
	id := testID(t)
	body := map[string]any{
		"action":     "completed",
		"repository": map[string]any{"full_name": repo, "default_branch": branch},
		"workflow_run": map[string]any{
			"id": float64(77), "run_attempt": float64(1), "name": "CI", "path": ".github/workflows/ci.yaml", "event": "push",
			"head_branch": branch, "head_sha": "1111111111111111111111111111111111111111", "status": "completed", "conclusion": "success",
			"head_repository": map[string]any{"full_name": repo}, "pull_requests": []any{},
		},
	}
	for _, envelope := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "workflow_run", Delivery: id, Body: body, EventID: id, TraceID: id}, "") {
		if !strings.Contains(envelope.Topic, ".default_branch.") {
			continue
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		return &natsgo.Msg{Subject: envelope.Topic, Data: data}
	}
	t.Fatalf("the listener publishes no default-branch copy of a run on %s of %s", branch, repo)
	return nil
}

func routeDefaultBranchRun(t *testing.T, ctx context.Context, in *Intake, repo, branch string) (key string, wanted bool) {
	t.Helper()
	key, envelope, wanted := intakeKey(defaultBranchRunMessage(t, repo, branch), nil, nil)
	if !wanted {
		return key, false
	}
	if _, failures := in.route(ctx, nil, envelope); len(failures) != 0 {
		t.Fatalf("the default-branch copy of a run on %s failed %v", branch, failures)
	}
	return key, true
}

func storedDefaultBranch(t *testing.T, ctx context.Context, pool *store.Pool, repo string) string {
	t.Helper()
	var branch string
	if err := pool.QueryRow(ctx, `select coalesce((select default_branch from repository_default_branches where repo = $1), '')`, repo).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	return branch
}

func TestARunOnAnotherDefaultBranchOwesTheRepositoryARead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	var answered atomic.Value
	answered.Store("main")
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q,"id":%d}`, repo, answered.Load(), testRepositoryID(repo))
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	in := &Intake{pool: pool, events: broker, attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	pass := func(what string, want int32, branch string) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
			t.Fatal(err)
		}
		if got, stored := reads.Load(), storedDefaultBranch(t, ctx, pool, repo); got != want || stored != branch {
			t.Fatalf("%s: %d reads and the branch %q, want %d and %q", what, got, stored, want, branch)
		}
	}
	run := func(branch string) {
		t.Helper()
		if key, wanted := routeDefaultBranchRun(t, ctx, in, repo, branch); !wanted || key != "default_branch "+repo {
			t.Fatalf("the intake keys the default-branch copy of a run on %s as %q, wanted %t; want %q", branch, key, wanted, "default_branch "+repo)
		}
	}
	age := func(interval string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - $2::interval where repo = $1`, repo, interval); err != nil {
			t.Fatal(err)
		}
	}

	pass("the first pass", 1, "main")
	answered.Store("trunk")
	run("trunk")
	age("59 minutes")
	pass("a pass under an hour after the last read", 1, "main")
	age("61 minutes")
	pass("the pass an hour after the last read", 2, "trunk")
	age("61 minutes")
	pass("a pass after the owed read", 2, "trunk")
	run("trunk")
	pass("a pass after a run on the recorded branch", 2, "trunk")
	answered.Store("main")
	run("main")
	if err := RecordProjectRepository(ctx, pool, broker, client, repo); err != nil {
		t.Fatal(err)
	}
	if got, stored := reads.Load(), storedDefaultBranch(t, ctx, pool, repo); got != 3 || stored != "main" {
		t.Fatalf("a project's read after the run: %d reads and the branch %q, want 3 and main", got, stored)
	}
	age("61 minutes")
	pass("a pass after a newer read answered the run's branch", 3, "main")
}

func TestAnOwedReadKeepsItsNewestRunAndOutlivesAReadThatBeganBeforeIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	broker := events.NewBroker()
	start := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Microsecond)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	read := func(minutes int) {
		t.Helper()
		if err := recordRepositoryBranch(ctx, pool, broker, repo, "main", at(minutes)); err != nil {
			t.Fatal(err)
		}
	}
	owe := func(target, branch string, minutes int) {
		t.Helper()
		if err := oweRepositoryRead(ctx, pool, target, branch, at(minutes)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, minutes int) {
		t.Helper()
		var owed *time.Time
		if err := pool.QueryRow(ctx, `select read_owed_at from repository_default_branches where repo = $1`, repo).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		switch {
		case minutes < 0 && owed != nil:
			t.Fatalf("%s: the read is owed from %s, want none owed", what, owed)
		case minutes >= 0 && (owed == nil || !owed.Equal(at(minutes))):
			t.Fatalf("%s: the read is owed from %v, want %s", what, owed, at(minutes))
		}
	}

	read(0)
	want("the first read", -1)
	owe("Acme/Widgets", "trunk", 120)
	want("a run on another branch, its repository named in another case", 120)
	owe(repo, "trunk", 130)
	want("a later run on another branch", 130)
	owe(repo, "main", 150)
	want("a run on the recorded branch", 130)
	read(125)
	want("a read that began before the newest run", 130)
	read(150)
	want("a read that began after the run", -1)
	owe("acme/absent", "trunk", 160)
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from repository_default_branches where repo = 'acme/absent'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a run on a repository with no recorded branch left %d rows (%v), want none", rows, err)
	}
}

// An owed read that fails waits ten minutes, as every failed read does, and the next owed read waits
// until that failure is an hour old. A read that something else makes due, here a project that names
// the repository without its GitHub id, comes at the end of the ten minutes.
func TestAFailedOwedReadWaitsTenMinutesAndTheNextOwedReadAnHour(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	var failing atomic.Bool
	var answered atomic.Value
	answered.Store("main")
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
			return
		}
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":%q,"id":%d}`, repo, answered.Load(), testRepositoryID(repo))
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	in := &Intake{pool: pool, events: broker, attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	elapse := func(minutes int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `with branches as (
				update repository_default_branches set read_at = read_at - $1::interval, read_owed_at = read_owed_at - $1::interval)
			update repository_default_branch_read_retries set retry_at = retry_at - $1::interval`, time.Duration(minutes)*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	pass := func(what string, want int32) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil && !failing.Load() {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want {
			t.Fatalf("%s: %d reads, want %d", what, got, want)
		}
	}
	wantWait := func(what string) {
		t.Helper()
		var minutes float64
		if err := pool.QueryRow(ctx, `select extract(epoch from retry_at - statement_timestamp()) / 60
			from repository_default_branch_read_retries where repo = $1`, repo).Scan(&minutes); err != nil {
			t.Fatal(err)
		}
		if minutes < 9 || minutes > 10.5 {
			t.Fatalf("%s: the next read waits %.1f minutes, want ten", what, minutes)
		}
	}

	pass("the first read", 1)
	elapse(61)
	routeDefaultBranchRun(t, ctx, in, repo, "trunk")
	failing.Store(true)
	pass("the owed read", 2)
	wantWait("after the owed read failed")
	elapse(11)
	pass("eleven minutes after the failed owed read", 2)
	elapse(58)
	pass("69 minutes after the failed owed read", 2)
	elapse(2)
	pass("71 minutes after the failed owed read", 3)
	wantWait("after the second owed read failed")
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee, default_repo) values ('OTHER', 'Another project', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	elapse(11)
	failing.Store(false)
	answered.Store("trunk")
	pass("a project that names the repository without its id, eleven minutes after a failed owed read", 4)
	if stored := storedDefaultBranch(t, ctx, pool, repo); stored != "trunk" {
		t.Fatalf("the read recorded the branch %q, want trunk", stored)
	}
}

// A pull request that merges into the recorded default branch more than an hour after its last read
// owes the repository a read, and the merge waits for it (MergesAwaitingBranchRead): the next pass
// reads the branch, which settles both. A merge within the hour, or into another branch, owes none.
func TestAMergeIntoTheRecordedBranchOwesARead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	pass := func(what string, want int32) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want {
			t.Fatalf("%s: %d reads, want %d", what, got, want)
		}
	}
	merge := func(number int, base string) {
		t.Helper()
		at := time.Now()
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: repo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: fmt.Sprintf("work-%d", number), BaseRef: base,
			State: "merged", MergeCommitSHA: fmt.Sprintf("%040x", 0xa000+number), MergedAt: &at, EventAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	age := func(minutes int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `with heads as (
				update pull_request_heads set merged_at = merged_at - $2::interval, closed_at = closed_at - $2::interval,
					event_at = event_at - $2::interval where repo = $1)
			update repository_default_branches set read_at = read_at - $2::interval where repo = $1`, repo, time.Duration(minutes)*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, owed bool, waiting ...string) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `select read_owed_at is not null from repository_default_branches where repo = $1`, repo).Scan(&got); err != nil {
			t.Fatal(err)
		}
		waits, err := MergesAwaitingBranchRead(ctx, pool, []PullRequestKey{{Repo: repo, Number: 1}, {Repo: repo, Number: 2}, {Repo: repo, Number: 3}, {Repo: repo, Number: 4}})
		if err != nil {
			t.Fatal(err)
		}
		var merges []string
		for _, wait := range waits {
			merges = append(merges, fmt.Sprintf("%s#%d", wait.Pull.Repo, wait.Pull.Number))
		}
		if got != owed || !slices.Equal(merges, waiting) {
			t.Fatalf("%s: a read owed %t and the merges %v waiting, want %t and %v", what, got, merges, owed, waiting)
		}
	}

	pass("the first read", 1)
	merge(1, "main")
	want("a merge within the hour of the read", false)
	age(61)
	merge(2, "feature")
	want("a merge into another branch", false)
	merge(3, "main")
	want("a merge into the recorded branch over an hour after the read", true, repo+"#3")
	pass("the pass after the merge", 2)
	want("after the owed read", false)
	merge(4, "main")
	pass("a pass after a merge within the hour of the owed read", 2)
	want("after a merge within the hour of the owed read", false)
}

// A close's read of a default branch is the owed read: it begins only once the repository's last
// read and its last failed read are an hour old, and it claims the read first, so neither another
// close nor a pass that listed the repository before it reads too. A pass's read cut short puts back
// the retry time that its claim replaced.
func TestACloseReadsTheBranchOnceAnHourAndClaimsItFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
	fake := newFakeGitHub(t)
	var reads atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, repo); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update repository_default_branches set read_at = now() - interval '2 hours' where repo = $1`)
	listed, merged := time.Now(), time.Now()
	var wg sync.WaitGroup
	var read atomic.Int32
	for range 4 {
		wg.Go(func() {
			now, err := ReadBranchForClose(ctx, pool, broker, client, repo, merged)
			if err != nil {
				t.Error(err)
			}
			if now != nil {
				read.Add(1)
				if now.Read != RepositoryReadable || now.Answer.DefaultBranch == "" {
					t.Errorf("the close's good read answered %+v, want the repository readable with its default branch", *now)
				}
			}
		})
	}
	wg.Wait()
	if read.Load() != 1 || reads.Load() != 2 {
		t.Fatalf("four closes at once made %d reads and GitHub saw %d in all, want 1 and 2", read.Load(), reads.Load())
	}
	if _, claimed, err := claimRepositoryRead(ctx, pool, repo, listed, time.Now()); err != nil || claimed {
		t.Fatalf("a pass that listed the repository before the close's read claims another: %t, %v; want false", claimed, err)
	}
	if now, err := ReadBranchForClose(ctx, pool, broker, client, repo, time.Now()); err != nil || now != nil || reads.Load() != 2 {
		t.Fatalf("a close within the hour of the read read again: %t, %v, %d reads in all; want no read", now != nil, err, reads.Load())
	}
	exec(`with prior as (
			insert into repository_default_branch_read_retries (repo, retry_at) values ($1, now() - interval '61 minutes'))
		update repository_default_branches set read_at = now() - interval '2 hours' where repo = $1`)
	due := time.Now().Add(-repositoryBranchOwedAfter)
	claim, claimed, err := claimRepositoryRead(ctx, pool, repo, due, due)
	if err != nil || !claimed || claim.prior == nil {
		t.Fatalf("a claim over an hour-old failed read: %+v, %t, %v; want it claimed with the failure's retry time", claim, claimed, err)
	}
	if err := releaseRepositoryRead(ctx, pool, repo, claim); err != nil {
		t.Fatal(err)
	}
	var restored bool
	if err := pool.QueryRow(ctx, `select retry_at = $2 from repository_default_branch_read_retries where repo = $1`, repo, *claim.prior).Scan(&restored); err != nil || !restored {
		t.Fatalf("after the release the retry time is back: %t, %v; want true", restored, err)
	}
}

// A close whose caller leaves while GitHub is slow to answer keeps its claim, and its read runs to
// the end: callers that give up and ask again at once get no other read of GitHub within the hour,
// whether GitHub then answers or fails, and the next read comes once the hour has passed.
func TestACloseWhoseCallerLeavesDuringASlowAnswerReadsOnceAnHour(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			const repo = "acme/widgets"
			seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
			fake := newFakeGitHub(t)
			var reads atomic.Int32
			arrived, left := make(chan struct{}, 1), make(chan struct{}, 1)
			fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
				if reads.Add(1) > 1 {
					select {
					case arrived <- struct{}{}:
					case <-r.Context().Done():
						return
					}
					select {
					case <-left:
					case <-r.Context().Done():
						return
					}
					if status != http.StatusOK {
						w.WriteHeader(status)
						return
					}
				}
				fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","id":%d}`, repo, testRepositoryID(repo))
			})
			client, broker := fake.newTestClient(), events.NewBroker()
			if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
				t.Fatal(err)
			}
			age := func(minutes int) {
				t.Helper()
				if _, err := pool.Exec(ctx, `
					with retry as (
						update repository_default_branch_read_retries set retry_at = retry_at - make_interval(mins => $2) where repo = $1)
					update repository_default_branches set read_at = read_at - make_interval(mins => $2) where repo = $1`,
					repo, minutes); err != nil {
					t.Fatal(err)
				}
			}
			ask := func() {
				t.Helper()
				caller, leave := context.WithCancel(ctx)
				defer leave()
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, err := ReadBranchForClose(caller, pool, broker, client, repo, time.Now())
					if err != nil && !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "read the default branch of "+repo) {
						t.Errorf("a close's read of the branch: %v", err)
					}
				}()
				select {
				case <-arrived:
					leave()
					left <- struct{}{}
					<-done
				case <-done:
				}
				select {
				case <-left:
				default:
				}
			}
			closeReads := func(when string, want int32) {
				t.Helper()
				if got := reads.Load() - 1; got != want {
					t.Fatalf("%s: closes whose callers left during a slow answer made %d reads of GitHub in all, want %d", when, got, want)
				}
			}
			age(120)
			for range 4 {
				ask()
			}
			closeReads("four closes at once", 1)
			age(59)
			for range 4 {
				ask()
			}
			closeReads("four more closes 59 minutes later", 1)
			age(12)
			ask()
			closeReads("a close 71 minutes after the first", 2)
		})
	}
}

// A good read of a repository that GitHub refused before ends the refusal, whichever read records
// it, also where the write of an earlier answer failed and its retry time stands.
func TestAGoodReadEndsTheRefusalOfARepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	for _, writeFailed := range []bool{false, true} {
		if _, err := pool.Exec(ctx, `
			insert into repository_default_branch_read_retries (repo, retry_at, write_failed, github_refused) values ($1, now() + interval '1 hour', $2, true)
			on conflict (repo) do update set retry_at = excluded.retry_at, write_failed = excluded.write_failed, github_refused = true`,
			repo, writeFailed); err != nil {
			t.Fatal(err)
		}
		if err := recordRepositoryBranch(ctx, pool, events.NewBroker(), repo, "main", time.Now()); err != nil {
			t.Fatal(err)
		}
		var refused bool
		if err := pool.QueryRow(ctx, `select github_refused from repository_default_branch_read_retries where repo = $1`, repo).Scan(&refused); err != nil || refused {
			t.Fatalf("after a good read, where the write of an earlier answer failed: %t, github_refused is %t (%v); want false", writeFailed, refused, err)
		}
	}
}

type branchRequests struct {
	reads, notModified, all int
}

func (r branchRequests) charged() int {
	return r.all - r.notModified
}

type branchPath struct {
	name    string
	namedAt int
	answer  func(step int) (status int, branch string)
	busy    bool
	run     func(step int) string
	merge   func(step int) bool
	close   bool
	repeats int
	learned int
	quieter bool
}

const branchPathSteps = 24 * 60 / 5

var mainsBranchReads = repositoryBranchSchedule{staleAfter: time.Hour, owedAfter: time.Duration(math.MaxInt64)}

func answering(branch string) func(int) (int, string) {
	return func(int) (int, string) { return http.StatusOK, branch }
}

func answeringAfter(step int, before, after func(int) (int, string)) func(int) (int, string) {
	return func(at int) (int, string) {
		if at < step {
			return before(at)
		}
		return after(at)
	}
}

func refusing(status int) func(int) (int, string) {
	return func(int) (int, string) { return status, "" }
}

func runsFrom(step int, branch string) func(int) string {
	return func(at int) string {
		if at < step {
			return ""
		}
		return branch
	}
}

func mergesFrom(step int) func(int) bool {
	return func(at int) bool { return at >= step }
}

// Each path walks one day in steps of five minutes, once on this schedule and once on main's, against
// the same GitHub answers, runs and merges. Main's schedule (mainsBranchReads) reads every recorded
// branch an hour after its last read, and nothing makes a read owed sooner. A path sends no more
// requests than main's schedule, and a quieter one fewer, so a pass that reads every hour again fails
// it. learned is the step at which the walk on this schedule records trunk, and -1 where it never
// does. TestRepositoryBranchReadsOfClosesStayWithinMains walks the paths with closes.
func TestRepositoryBranchReadsStayWithinMains(t *testing.T) {
	t.Parallel()
	walkBranchPaths(t, []branchPath{
		{name: "an answer that stays the same", answer: answering("main"), learned: -1, quieter: true},
		{name: "a busy repository whose every answer differs", answer: answering("main"), busy: true, learned: -1, quieter: true},
		{
			name: "a run on another branch before each pass while GitHub answers the old one", answer: answering("main"),
			run: runsFrom(0, "trunk"), learned: -1,
		},
		{
			name: "a new default branch at step 50 and runs on it", answer: answeringAfter(50, answering("main"), answering("trunk")),
			run: runsFrom(50, "trunk"), learned: 50, quieter: true,
		},
		{
			name: "a new default branch at step 50 and no run on it", answer: answeringAfter(50, answering("main"), answering("trunk")),
			learned: -1, quieter: true,
		},
		{
			name:   "a new default branch at step 50 and a merge into the old one before each pass from then",
			answer: answeringAfter(50, answering("main"), answering("trunk")), merge: mergesFrom(50), learned: 50, quieter: true,
		},
		{name: "a merge into the recorded branch before each pass", answer: answering("main"), merge: mergesFrom(0), learned: -1},
		{name: "a repository that the App cannot see", answer: refusing(http.StatusNotFound), learned: -1},
		{name: "reads that fail", answer: refusing(http.StatusInternalServerError), learned: -1},
		{
			name: "reads that fail after the first answer", answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)),
			learned: -1, quieter: true,
		},
		{
			name: "reads that fail after the first answer and a run on another branch before each pass", run: runsFrom(0, "trunk"),
			answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)), learned: -1, quieter: true,
		},
		{
			name: "reads that fail from step 13, just after main's hourly read, and a run on another branch before each pass from then",
			run:  runsFrom(13, "trunk"), answer: answeringAfter(13, answering("main"), refusing(http.StatusInternalServerError)), learned: -1, quieter: true,
		},
		{name: "a repository first named at step 100", namedAt: 100, answer: answering("main"), learned: -1, quieter: true},
	})
}

// On a close path, a verified close follows each merge on this schedule and reads the branch while
// the merge waits (ReadBranchForClose); main's close reads nothing. A repeat of a refused close reads
// as a first close does, so a path with repeats sends each close again while the merge still waits.
// The walks and their bounds are those of TestRepositoryBranchReadsStayWithinMains, so a close that
// reads every hour again fails it.
func TestRepositoryBranchReadsOfClosesStayWithinMains(t *testing.T) {
	t.Parallel()
	walkBranchPaths(t, []branchPath{
		{name: "a merge and its close before each pass", answer: answering("main"), merge: mergesFrom(0), close: true, learned: -1},
		{
			name: "a merge and its close before each pass while reads fail after the first answer", merge: mergesFrom(0), close: true,
			answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)), learned: -1, quieter: true,
		},
		{
			name: "a merge and its close before each pass while GitHub refuses the repository after the first answer", merge: mergesFrom(0), close: true,
			answer: answeringAfter(1, answering("main"), refusing(http.StatusNotFound)), learned: -1, quieter: true,
		},
		{
			name:   "a new default branch at step 50 and a merge into the old one and its close before each pass",
			answer: answeringAfter(50, answering("main"), answering("trunk")), merge: mergesFrom(0), close: true, learned: 60, quieter: true,
		},
		{name: "a merge, its close and a repeat of the close before each pass", answer: answering("main"), merge: mergesFrom(0), close: true, repeats: 1, learned: -1},
		{
			name: "a merge, its close and a repeat of the close before each pass while reads fail after the first answer", merge: mergesFrom(0),
			close: true, repeats: 1, answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)), learned: -1, quieter: true,
		},
	})
}

func walkBranchPaths(t *testing.T, paths []branchPath) {
	t.Helper()
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			got, learned := walkBranchPath(t, path, repositoryBranchReads, path.close)
			mains, mainsLearned := walkBranchPath(t, path, mainsBranchReads, false)
			t.Logf("%s: %d repository reads (%d answered 304), %d requests in all, %d charged, trunk recorded at step %d; "+
				"main's schedule: %d reads (%d answered 304), %d requests, %d charged, trunk recorded at step %d (-1: never)",
				path.name, got.reads, got.notModified, got.all, got.charged(), learned,
				mains.reads, mains.notModified, mains.all, mains.charged(), mainsLearned)
			if got.reads == 0 || mains.reads == 0 {
				t.Fatalf("%s: UNKNOWN, a walk never read the repository from GitHub", path.name)
			}
			if got.all > mains.all || got.charged() > mains.charged() {
				t.Errorf("%s: %d requests, %d charged, over main's %d and %d", path.name, got.all, got.charged(), mains.all, mains.charged())
			}
			if path.quieter && got.all >= mains.all {
				t.Errorf("%s: %d requests, want fewer than main's %d", path.name, got.all, mains.all)
			}
			if learned != path.learned {
				t.Errorf("%s: trunk recorded at step %d, want %d", path.name, learned, path.learned)
			}
		})
	}
}

func walkBranchPath(t *testing.T, path branchPath, schedule repositoryBranchSchedule, closes bool) (got branchRequests, learned int) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	fake := newFakeGitHub(t)
	var step, reads, notModified, all atomic.Int32
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, r *http.Request) {
		read := reads.Add(1)
		status, branch := path.answer(int(step.Load()))
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		body := fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":%q}`, testRepositoryID(repo), repo, branch)
		if path.busy {
			body = fmt.Sprintf(`{"id":%d,"full_name":%q,"default_branch":%q,"pushed_at":%d}`, testRepositoryID(repo), repo, branch, read)
		}
		digest := sha256.Sum256([]byte(body))
		etag := `"` + hex.EncodeToString(digest[:8]) + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, body)
	})
	client := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		all.Add(1)
		fake.mux.ServeHTTP(w, r)
	}}, githubapp.WithConditionalReads(githubapp.NewConditionalReads()))
	broker := events.NewBroker()
	in := &Intake{pool: pool, events: broker, attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	learned = -1
	shift := branchClockShift(t, ctx, pool)
	for at := range branchPathSteps {
		step.Store(int32(at))
		if at > 0 {
			for _, statement := range shift {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Fatalf("shift the clock of the default-branch tables: %v", err)
				}
			}
		}
		if at == path.namedAt {
			seedProjectRepository(t, ctx, pool, "BRANCH", "Branch metadata", repo)
		}
		if path.run != nil {
			if branch := path.run(at); branch != "" {
				routeDefaultBranchRun(t, ctx, in, repo, branch)
			}
		}
		if path.merge != nil && path.merge(at) {
			mergedAt := time.Now()
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: repo, Number: 1000 + at, HeadSHA: fmt.Sprintf("%040x", 1000+at), HeadRef: fmt.Sprintf("work-%d", at), BaseRef: "main",
				State: "merged", MergeCommitSHA: fmt.Sprintf("%040x", 0x100000+at), MergedAt: &mergedAt, EventAt: &mergedAt,
			}); err != nil {
				t.Fatalf("step %d: %v", at, err)
			}
			for range 1 + path.repeats {
				waits, err := MergesAwaitingBranchRead(ctx, pool, []PullRequestKey{{Repo: repo, Number: 1000 + at}})
				if err != nil {
					t.Fatalf("step %d: %v", at, err)
				}
				if closes && len(waits) == 1 && !waits[0].Ended {
					if _, err := ReadBranchForClose(ctx, pool, broker, client, repo, waits[0].MergedAt); err != nil {
						if status, _ := path.answer(at); status == http.StatusOK {
							t.Fatalf("step %d: %v", at, err)
						}
					}
				}
			}
		}
		if err := refreshRepositoryBranchesOn(ctx, pool, broker, client, "", schedule); err != nil {
			if status, _ := path.answer(at); status == http.StatusOK || !strings.Contains(err.Error(), "read the default branch of "+repo) {
				t.Fatalf("step %d: %v", at, err)
			}
		}
		if learned < 0 && storedDefaultBranch(t, ctx, pool, repo) == "trunk" {
			learned = at
		}
	}
	return branchRequests{reads: int(reads.Load()), notModified: int(notModified.Load()), all: int(all.Load())}, learned
}

func branchClockShift(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select format('update %I set %s', table_name,
			string_agg(format('%I = %I - interval ''5 minutes''', column_name, column_name), ', ' order by column_name))
		from information_schema.columns
		where table_schema = any(current_schemas(false)) and data_type = 'timestamp with time zone'
			and table_name in ('repository_default_branches', 'repository_default_branch_read_retries')
		group by table_name
		order by table_name`)
	if err != nil {
		t.Fatalf("read the time columns of the default-branch tables: %v", err)
	}
	defer rows.Close()
	var shift []string
	for rows.Next() {
		var statement string
		if err := rows.Scan(&statement); err != nil {
			t.Fatalf("read the time columns of the default-branch tables: %v", err)
		}
		shift = append(shift, statement)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the time columns of the default-branch tables: %v", err)
	}
	if len(shift) != 2 {
		t.Fatalf("the clock shift names %d of the 2 default-branch tables: %q", len(shift), shift)
	}
	return shift
}
