package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// bindingIdentityRig records pull request envelopes that carry GitHub's ids, as the listener
// sends them, against a fake GitHub that answers each repository's commits with none: the pull's
// list names no last commit, so the read compares base and head, and that comparison is empty.
type bindingIdentityRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	intake *Intake
	at     int
}

func newBindingIdentityRig(t *testing.T) *bindingIdentityRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	fake.installationRepos = []string{"acme/widgets", "acme/widgets-renamed", "acme/gizmos"}
	for _, repo := range fake.installationRepos {
		fake.handle("GET /repos/"+repo+"/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		})
		fake.handle("GET /repos/"+repo+"/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"commits": []any{}})
		})
	}
	intake := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), nil, nil, NewAttributor())
	return &bindingIdentityRig{t: t, ctx: ctx, pool: pool, intake: intake}
}

// bind binds repo#number to issue as a plan's selection does: the binding row, and the binding's
// credit on the head stored under that name (RecordTaskPullAttribution).
func (r *bindingIdentityRig) bind(repo string, number int, issue string) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(r.ctx) }()
	if _, err := tx.Exec(r.ctx, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values (lower($1), $2, $3, 'produce')`, repo, number, issue); err != nil {
		r.t.Fatalf("bind %s#%d to %s: %v", repo, number, issue, err)
	}
	if _, err := RecordTaskPullAttribution(r.ctx, tx, nil, repo, number, issue); err != nil {
		r.t.Fatalf("credit %s#%d to %s by its binding: %v", repo, number, issue, err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// record writes an opened envelope of repo#number whose title, branch and commits name no
// issue, with GitHub's repository and pull request ids, and answers the head row it left.
func (r *bindingIdentityRig) record(repo string, number int, repositoryID, pullID int64) storedHead {
	r.t.Helper()
	return r.recordTitled(repo, number, repositoryID, pullID, "The work")
}

func (r *bindingIdentityRig) recordTitled(repo string, number int, repositoryID, pullID int64, title string) storedHead {
	r.t.Helper()
	r.at++
	head := fmt.Sprintf("%040d", r.at)
	payload := map[string]string{
		"kind": "pr", "action": "opened", "merged": "false", "repo": repo, "number": strconv.Itoa(number),
		"title": title, "body": "", "head_ref": "topic", "head_repo": repo, "head_sha": head,
		"base_ref": "main", "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
		"updated_at":         fmt.Sprintf("2026-02-%02dT00:00:00Z", r.at),
		"pull_repository_id": strconv.FormatInt(repositoryID, 10), "pull_request_id": strconv.FormatInt(pullID, 10),
	}
	if _, err := r.intake.recordPullRequestHead(r.ctx, payload, number); err != nil {
		r.t.Fatalf("record %s#%d: %v", repo, number, err)
	}
	stored := readHead(r.t, r.ctx, r.pool, repo, number)
	if stored.HeadSHA != head {
		r.t.Fatalf("%s#%d holds head %s, want the recorded %s: the write did not apply", repo, number, stored.HeadSHA, head)
	}
	return stored
}

const bindingOld, bindingRenamed, bindingOther = "acme/widgets", "acme/widgets-renamed", "acme/gizmos"

type bindingIdentityCase struct {
	name     string
	number   int
	observe  func(r *bindingIdentityRig, number int, pullID int64) storedHead
	credited bool
	// unidentified records the bound head before its binding with no GitHub ids.
	unidentified bool
	// before runs after the bound head's first record and before its binding.
	before func(r *bindingIdentityRig, number int, pullID int64)
}

// A task binding credits only the pull request GitHub's immutable ids name (R34): a rename keeps
// both ids, and another repository, another pull request or a head holding no ids under the bound
// name and number gets no credit by the name.
func TestATaskBindingFollowsItsPullRequestByGitHubsIDs(t *testing.T) {
	t.Parallel()
	runBindingIdentityCases(t, []bindingIdentityCase{
		{"a rename keeps the binding through both ids", 3581, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingRenamed, n, 31, id)
		}, true, false, nil},
		{"another repository under the bound name and number gets no credit", 3582, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingOld, n, 41, id)
		}, false, false, nil},
		{"another pull request under the bound repository and name gets no credit", 3586, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingOld, n, 31, id+1)
		}, false, false, nil},
		{"a bound head holding no ids gives no credit by the name", 3587, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingOld, n, 31, id)
		}, false, true, nil},
	})
}

// Controls: the renamed repository's name with another repository id, or an id that reaches the
// bindings of two issues, names nobody, and the bound name with its own ids keeps its binding.
func TestATaskBindingNamesNoPullRequestItsIDsDoNotSingleOut(t *testing.T) {
	t.Parallel()
	runBindingIdentityCases(t, []bindingIdentityCase{
		{"control: the pull request id under another repository id is no match", 3583, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingRenamed, n, 99, id)
		}, false, false, nil},
		// The second binding is made before the first: once the first binds the ids, GitHub's ids
		// credit the other name's head to it, and a plan binds no head another issue holds.
		{"control: an id that reaches two bindings names neither", 3584, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingRenamed, n, 31, id)
		}, false, false, func(r *bindingIdentityRig, n int, id int64) {
			r.record(bindingOther, n, 31, id)
			r.bind(bindingOther, n, seedHeadIssue(r.t, r.ctx, r.pool, n+100))
		}},
		{"control: the bound name keeps its binding", 3585, func(r *bindingIdentityRig, n int, id int64) storedHead {
			return r.record(bindingOld, n, 31, id)
		}, true, false, nil},
	})
}

func runBindingIdentityCases(t *testing.T, cases []bindingIdentityCase) {
	t.Helper()
	const old = bindingOld
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBindingIdentityRig(t)
			issue, pullID := seedHeadIssue(t, r.ctx, r.pool, tc.number), int64(7000+tc.number)
			firstRepository, firstPull := int64(31), pullID
			if tc.unidentified {
				firstRepository, firstPull = 0, 0
			}
			if first := r.record(old, tc.number, firstRepository, firstPull); first.IssueKey != nil {
				t.Fatalf("%s#%d before its binding is credited to %s, want nobody", old, tc.number, *first.IssueKey)
			}
			requirePullProviderIDs(t, r.ctx, r.pool, old, tc.number, firstRepository, firstPull)
			if tc.before != nil {
				tc.before(r, tc.number, pullID)
			}
			r.bind(old, tc.number, issue)
			got, want := tc.observe(r, tc.number, pullID), ""
			if tc.credited {
				want = issue
			}
			if creditedTo(got.IssueKey) != want || tc.credited && got.AttributionSource != string(sourceTaskBinding) {
				t.Fatalf("%s#%d is credited to %q from %q, want %q from the task binding",
					got.Repo, tc.number, creditedTo(got.IssueKey), got.AttributionSource, want)
			}
		})
	}
}

// A task binding credits its issue only where the pull's repository id is the one the issue's
// project recorded (ruling (a)): a head bound under id 222 while the project recorded 111 gives
// the binding no credit. Control: the same binding under the recorded id keeps its credit.
func TestATaskBindingHoldsOnlyTheProjectsRecordedRepositoryID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded int64
		credited bool
	}{
		{"a binding under another repository id than the project's recorded one gives no credit", 111, false},
		{"control: a binding under the project's recorded id keeps its credit", 222, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBindingIdentityRig(t)
			const number = 3588
			issue, pullID := seedHeadIssue(t, r.ctx, r.pool, number), testPullIDOf(222, number)
			seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, bindingOld, tc.recorded)
			// A plan's binding (api bindTaskPull) asks this before it binds the pull.
			if held, reason, err := RepositoryIDHeld(r.ctx, r.pool, issue, 222); err != nil || held != tc.credited {
				t.Fatalf("binding %s#%d under repository id 222 to %s, project %s recorded %d: held %t (%q, %v), want %t",
					bindingOld, number, issue, deliveryProject, tc.recorded, held, reason, err, tc.credited)
			}
			if first := r.record(bindingOld, number, 222, pullID); first.IssueKey != nil {
				t.Fatalf("%s#%d before its binding is credited to %s, want nobody", bindingOld, number, *first.IssueKey)
			}
			r.bind(bindingOld, number, issue)
			got, want := r.record(bindingOld, number, 222, pullID), ""
			if tc.credited {
				want = issue
			}
			if creditedTo(got.IssueKey) != want || tc.credited && got.AttributionSource != string(sourceTaskBinding) {
				t.Fatalf("%s#%d under repository id 222, project %s recorded %d: credited to %q from %q, want %q",
					bindingOld, number, deliveryProject, tc.recorded, creditedTo(got.IssueKey), got.AttributionSource, want)
			}
		})
	}
}

// A title key holds its issue for a pull request only when the pull's GitHub repository id is the
// one the issue's project recorded for the issue's repository (project_repository_ids): ids on
// stored heads under the name stand for nothing, and a missing id on either side holds nothing.
func TestATitleKeyIsHeldOnlyByTheRepositoryIDItsProjectRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound int64      // the id the project recorded for its repository, 0 for none
		prior [][2]int64 // number and repository id recorded untitled under the issue's name first
		repo  string
		id    int64
		held  bool
	}{
		{"a rename keeps the repository id", 31, [][2]int64{{1, 31}}, bindingRenamed, 31, true},
		{"another repository under the issue's name", 31, [][2]int64{{1, 31}}, bindingOld, 41, false},
		{"the name's first observation is the pull itself", 0, nil, bindingOld, 31, false},
		{"a project without a recorded id, whatever its name's heads hold", 0, [][2]int64{{1, 31}}, bindingOld, 31, false},
		{"a name that saw two repository ids", 0, [][2]int64{{1, 31}, {2, 41}}, bindingOld, 31, false},
		{"a pull without ids against a name with ids", 31, [][2]int64{{1, 31}}, bindingOld, 0, false},
		{"no ids on either side", 0, nil, bindingOld, 0, false},
		{"control: another name with no recorded id", 0, nil, bindingRenamed, 31, false},
		{"control: the bound repository under its own name", 31, nil, bindingOld, 31, true},
		{"control: heads of another repository under the name leave the project's id", 31, [][2]int64{{1, 41}}, bindingOld, 31, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBindingIdentityRig(t)
			issue := seedHeadIssue(t, r.ctx, r.pool, 3590)
			seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, bindingOld, tc.bound)
			for _, p := range tc.prior {
				r.record(bindingOld, int(p[0]), p[1], testPullIDOf(p[1], int(p[0])))
			}
			got := r.recordTitled(tc.repo, 9, tc.id, testPullIDOf(tc.id, 9), issue+" the work")
			if want := map[bool]string{true: issue}[tc.held]; creditedTo(got.IssueKey) != want {
				t.Fatalf("%s#9 with repository id %d is attributed to %q, want %q", tc.repo, tc.id, creditedTo(got.IssueKey), want)
			}
		})
	}
}

// An issue held for no pull request by identity names why: its project recorded no id for its
// repository, the pull carries none, or the project recorded another repository's.
func TestAnUnheldIdentityNamesItsReason(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3591)
	for _, tc := range []struct {
		bound, pull int64
		want        string
	}{
		{0, 31, "project DLVY recorded no GitHub repository id for acme/widgets"},
		{31, 0, "the pull request carries no GitHub repository id"},
		{31, 41, "project DLVY recorded GitHub repository id 31 for acme/widgets"},
	} {
		seedProjectRepositoryID(t, ctx, pool, deliveryProject, bindingOld, tc.bound)
		got, err := unheldIdentityReasons(ctx, pool, tc.pull, []string{issue})
		if err != nil {
			t.Fatal(err)
		}
		if got[issue] != tc.want {
			t.Errorf("with recorded id %d and pull id %d the reason is %q, want %q", tc.bound, tc.pull, got[issue], tc.want)
		}
	}
}

// The verify pass records GitHub's id of each project's repository once, from GitHub's repository
// read: a later answer under the name (a repository that reuses it) leaves the recorded id, and a
// project that names the repository after the reuse records the id GitHub then answers.
func TestTheRepositoryReadRecordsEachProjectsRepositoryIDOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/bound"
	seedProjectRepository(t, ctx, pool, "BOUND", "Bound", repo)
	seedProjectRepositoryID(t, ctx, pool, "BOUND", repo, 0)
	fake := newFakeGitHub(t)
	var id atomic.Int64
	id.Store(31)
	fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, id.Load(), repo)
	})
	client, broker := fake.newTestClient(), events.NewBroker()
	recorded := func(project string, want int64) {
		t.Helper()
		if err := RefreshRepositoryBranches(ctx, pool, broker, client); err != nil {
			t.Fatal(err)
		}
		var got int64
		if err := pool.QueryRow(ctx, `select coalesce((select repository_id from project_repository_ids
			where project = $1 and repo = $2), 0)`, project, repo).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("project %s recorded repository id %d for %s, want %d", project, got, repo, want)
		}
	}
	recorded("BOUND", 31)
	id.Store(41)
	if _, err := pool.Exec(ctx, `update repository_default_branches set read_at = now() - interval '2 hours' where repo = $1`, repo); err != nil {
		t.Fatal(err)
	}
	recorded("BOUND", 31)
	seedProjectRepository(t, ctx, pool, "REUSE", "Reuse", repo)
	seedProjectRepositoryID(t, ctx, pool, "REUSE", repo, 0)
	recorded("REUSE", 41)
	recorded("BOUND", 31)
}

// seedProjectRepositoryID records id as the GitHub id of repo for project, and 0 removes any id
// recorded, so the project has none.
func seedProjectRepositoryID(t *testing.T, ctx context.Context, pool *store.Pool, project, repo string, id int64) {
	t.Helper()
	statement := `insert into project_repository_ids (project, repo, repository_id) values ($1, $2, $3)
		on conflict (project, repo) do update set repository_id = excluded.repository_id`
	if id == 0 {
		statement = `delete from project_repository_ids where project = $1 and repo = $2 and $3::bigint = 0`
	}
	if _, err := pool.Exec(ctx, statement, project, repo, id); err != nil {
		t.Fatalf("record repository id %d of %s for %s: %v", id, repo, project, err)
	}
}

func testPullIDOf(repositoryID int64, number int) int64 {
	if repositoryID == 0 {
		return 0
	}
	return repositoryID*10000 + int64(number)
}
