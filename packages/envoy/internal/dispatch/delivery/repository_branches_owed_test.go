package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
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
	owe(repo, "trunk", 60)
	want("an older run delivered late", 120)
	owe(repo, "main", 150)
	want("a run on the recorded branch", 120)
	read(90)
	want("a read that began before the run", 120)
	read(150)
	want("a read that began after the run", -1)
	owe("acme/absent", "trunk", 160)
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from repository_default_branches where repo = 'acme/absent'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a run on a repository with no recorded branch left %d rows (%v), want none", rows, err)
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
	main    branchRequests
}

const branchPathSteps = 24 * 60 / 5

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

func TestRepositoryBranchReadsStayWithinMainsOnEveryPath(t *testing.T) {
	t.Parallel()
	for _, path := range []branchPath{
		{name: "an answer that stays the same", answer: answering("main"), main: branchRequests{24, 23, 26}},
		{name: "a busy repository whose every answer differs", answer: answering("main"), busy: true, main: branchRequests{24, 0, 26}},
		{
			name: "a run on another branch before each pass while GitHub answers the old one", answer: answering("main"),
			run: runsFrom(0, "trunk"), main: branchRequests{24, 23, 26},
		},
		{
			name: "a new default branch at step 50 and runs on it", answer: answeringAfter(50, answering("main"), answering("trunk")),
			run: runsFrom(50, "trunk"), main: branchRequests{24, 22, 26},
		},
		{name: "a new default branch at step 50 and no run on it", answer: answeringAfter(50, answering("main"), answering("trunk")), main: branchRequests{24, 22, 26}},
		{name: "a repository that the App cannot see", answer: refusing(http.StatusNotFound), main: branchRequests{24, 0, 26}},
		{name: "reads that fail", answer: refusing(http.StatusInternalServerError), main: branchRequests{144, 0, 146}},
		{name: "reads that fail after the first answer", answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)), main: branchRequests{139, 0, 141}},
		{
			name: "reads that fail after the first answer and a run on another branch before each pass", run: runsFrom(0, "trunk"),
			answer: answeringAfter(1, answering("main"), refusing(http.StatusInternalServerError)), main: branchRequests{139, 0, 141},
		},
		{
			name: "reads that fail from step 13, just after main's hourly read, and a run on another branch before each pass from then",
			run:  runsFrom(13, "trunk"), answer: answeringAfter(13, answering("main"), refusing(http.StatusInternalServerError)), main: branchRequests{134, 1, 136},
		},
		{name: "a repository first named at step 100", namedAt: 100, answer: answering("main"), main: branchRequests{16, 15, 18}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			got, learned := walkBranchPath(t, path)
			t.Logf("%s: %d repository reads (%d answered 304), %d requests in all, %d charged; GitHub's trunk recorded at step %d (-1: never); main sent %d, %d charged",
				path.name, got.reads, got.notModified, got.all, got.charged(), learned, path.main.all, path.main.charged())
			if got.reads == 0 {
				t.Fatalf("%s: UNKNOWN, the walk never read the repository from GitHub", path.name)
			}
			if got.all > path.main.all || got.charged() > path.main.charged() {
				t.Errorf("%s: %d requests, %d charged, over main's %d and %d", path.name, got.all, got.charged(), path.main.all, path.main.charged())
			}
		})
	}
}

func walkBranchPath(t *testing.T, path branchPath) (got branchRequests, learned int) {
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
	for at := range branchPathSteps {
		step.Store(int32(at))
		if at > 0 {
			if _, err := pool.Exec(ctx, `do $$
				declare c record;
				begin
					for c in select table_name, column_name from information_schema.columns
						where table_schema = any(current_schemas(false)) and data_type = 'timestamp with time zone'
							and table_name in ('repository_default_branches', 'repository_default_branch_read_retries')
					loop
						execute format('update %I set %I = %I - interval ''5 minutes''', c.table_name, c.column_name, c.column_name);
					end loop;
				end $$`); err != nil {
				t.Fatal(err)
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
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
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
