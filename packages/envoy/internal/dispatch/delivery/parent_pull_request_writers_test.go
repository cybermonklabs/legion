package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	writerRenamed  = "acme/omp"
	writerStranger = "stranger/widgets"
	writerOtherID  = int64(9999)
	writerBaseID   = int64(1111)
	writerOmpIssue = "OMP-1"
	writerStoredAt = "2026-12-01T00:00:00Z"
	writerReadAt   = "2026-12-10T05:13:17Z"
	writerLaterAt  = "2026-12-10T06:00:00Z"
)

var writerForkID = testRepositoryID(forkRepo)

type writerRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	fake   *fakeGitHub
	client *githubapp.Client
	issue  string

	mu          sync.Mutex
	pulls       map[string]writerPull
	commitPulls map[string][]writerPull
	commitReads map[string]*atomic.Int32
	commitToken map[string][]int64
}

type writerPull struct {
	repo     string
	number   int
	pullID   int64
	headRepo string
	headID   int64
	deleted  bool
	headRef  string
	baseRef  string
	title    string
	body     string
	commits  []string
	state    string
}

func (p writerPull) key() string { return fmt.Sprintf("%s#%d", p.repo, p.number) }

func (p writerPull) sha() string { return fmt.Sprintf("%040d", 4200000+p.number) }

func (p writerPull) githubID() int64 {
	return cmp.Or(p.pullID, testPullRequestID(p.repo, p.number))
}

func (p writerPull) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number)
}

func (p writerPull) json() map[string]any {
	var head any
	if !p.deleted {
		repo := map[string]any{"full_name": p.headRepo}
		if p.headID != 0 {
			repo["id"] = p.headID
		}
		head = repo
	}
	state := p.state
	if state == "" {
		state = "open"
	}
	return map[string]any{
		"id":     p.githubID(),
		"number": p.number, "title": p.title, "body": p.body, "html_url": p.url(),
		"state": state, "merged": false, "updated_at": writerReadAt,
		"head": map[string]any{"ref": p.headRef, "sha": p.sha(), "repo": head},
		"base": map[string]any{"ref": cmp.Or(p.baseRef, "main"), "repo": repositoryJSON(p.repo, testRepositoryID(p.repo))},
	}
}

func (p writerPull) envelope(withID bool) map[string]string {
	payload := map[string]string{
		"kind": "pr", "action": "edited", "repo": p.repo, "number": strconv.Itoa(p.number),
		"title": p.title, "body": p.body, "head_ref": p.headRef, "head_repo": p.headRepo,
		"head_sha": p.sha(), "base_ref": cmp.Or(p.baseRef, "main"), "state": "open", "merged": "false", "url": p.url(),
		"updated_at": writerReadAt,
	}
	if withID && p.headID != 0 {
		payload["head_repo_id"] = strconv.FormatInt(p.headID, 10)
	}
	return payload
}

func newWriterRig(t *testing.T, installed bool) *writerRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	r := &writerRig{
		t: t, ctx: ctx, pool: pool, fake: newFakeGitHub(t), issue: seedHeadIssue(t, ctx, pool, 3),
		pulls: map[string]writerPull{}, commitPulls: map[string][]writerPull{},
		commitReads: map[string]*atomic.Int32{}, commitToken: map[string][]int64{},
	}
	seedProjectRepository(t, ctx, pool, "OMP", "Omp", writerRenamed)
	seedProjectRepositoryID(t, ctx, pool, "OMP", writerRenamed, writerForkID)
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'OMP', 1, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1) on conflict do nothing
	`, writerOmpIssue); err != nil {
		t.Fatalf("seed %s: %v", writerOmpIssue, err)
	}
	if !installed {
		r.fake.answerInstallation(parentRepo, http.StatusNotFound)
	}
	for _, fork := range []string{forkRepo, writerRenamed, writerStranger} {
		serveForkOf(t, r.fake, fork, parentRepo)
	}
	for _, repo := range []string{parentRepo, forkRepo, writerRenamed, writerStranger} {
		r.fake.handle("GET /repos/"+repo+"/pulls/{number}", func(w http.ResponseWriter, req *http.Request) {
			r.mu.Lock()
			pull, served := r.pulls[repo+"#"+req.PathValue("number")]
			r.mu.Unlock()
			if !served {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			mustEncode(t, w, pull.json())
		})
		r.fake.handle("GET /repos/"+repo+"/pulls/{number}/commits", func(w http.ResponseWriter, req *http.Request) {
			key := repo + "#" + req.PathValue("number")
			r.mu.Lock()
			pull := r.pulls[key]
			reads := r.commitReads[key]
			if reads == nil {
				reads = &atomic.Int32{}
				r.commitReads[key] = reads
			}
			r.commitToken[key] = append(r.commitToken[key], installationIDFromToken(req))
			r.mu.Unlock()
			reads.Add(1)
			commits := []any{}
			messages := pull.commits
			if len(messages) == 0 {
				messages = []string{""}
			}
			for index, message := range messages {
				sha := fmt.Sprintf("%032x%08x", pull.number, index+1)
				if index == len(messages)-1 {
					sha = pull.sha()
				}
				commits = append(commits, map[string]any{"sha": sha, "commit": map[string]any{"message": message}})
			}
			mustEncode(t, w, commits)
		})
		r.fake.handle("GET /repos/"+repo+"/commits/{sha}/pulls", func(w http.ResponseWriter, req *http.Request) {
			r.mu.Lock()
			pulls := r.commitPulls[repo+"@"+req.PathValue("sha")]
			r.mu.Unlock()
			answer := []any{}
			for _, pull := range pulls {
				answer = append(answer, pull.json())
			}
			mustEncode(t, w, answer)
		})
	}
	r.client = r.fake.newTestClient()
	return r
}

func (r *writerRig) serve(p writerPull) writerPull {
	r.t.Helper()
	if p.repo == "" {
		p.repo = parentRepo
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pulls[p.key()] = p
	r.commitPulls[p.repo+"@"+p.sha()] = []writerPull{p}
	if p.headRepo != "" && p.headRepo != p.repo {
		r.commitPulls[p.headRepo+"@"+p.sha()] = []writerPull{p}
	}
	return p
}

func (r *writerRig) commitsRead(p writerPull) int32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reads := r.commitReads[p.key()]; reads != nil {
		return reads.Load()
	}
	return 0
}

type writerSeed struct {
	headRepo   string
	headRepoID int64
	pullRepoID int64
	readVia    string
	issue      string
	missing    bool
}

func (r *writerRig) seed(p writerPull, seed writerSeed) {
	r.t.Helper()
	if seed.missing {
		return
	}
	at, err := time.Parse(time.RFC3339, writerStoredAt)
	if err != nil {
		r.t.Fatal(err)
	}
	var issue *string
	source := string(sourceNone)
	if seed.issue != "" {
		issue, source = &seed.issue, string(sourceBranch)
	}
	if _, err := r.pool.Exec(r.ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			attribution_complete, title, url, event_at, checked_at, facts_at, attribution_rule, read_via, head_repo, head_repo_id, pull_repository_id)
		values ($1, $2, $3, $4, 'main', 'open', $5, $6, true, $7, $8, $9, $9, $9, $10, nullif($11, ''), nullif($12, ''), nullif($13::bigint, 0), nullif($14::bigint, 0))
	`, p.repo, p.number, p.sha(), p.headRef, issue, source, p.title, p.url(), at, AttributionRuleVersion,
		seed.readVia, seed.headRepo, seed.headRepoID, seed.pullRepoID); err != nil {
		r.t.Fatalf("seed (%s, %d): %v", p.repo, p.number, err)
	}
}

type writerRow struct {
	found      bool
	issue      string
	source     string
	headRepo   string
	headRepoID int64
	readVia    string
	complete   bool
	read       bool
}

func (r *writerRig) row(repo string, number int) writerRow {
	r.t.Helper()
	var row writerRow
	var issue, headRepo, readVia *string
	var headRepoID *int64
	var checkedAt *time.Time
	err := r.pool.QueryRow(r.ctx, `
		select issue_key, attribution_source, head_repo, head_repo_id, read_via, attribution_complete, checked_at
		from pull_request_heads where repo = $1 and number = $2
	`, repo, number).Scan(&issue, &row.source, &headRepo, &headRepoID, &readVia, &row.complete, &checkedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return writerRow{}
	}
	if err != nil {
		r.t.Fatalf("read (%s, %d): %v", repo, number, err)
	}
	row.found, row.issue, row.read = true, creditedTo(issue), checkedAt != nil
	if headRepo != nil {
		row.headRepo = *headRepo
	}
	if headRepoID != nil {
		row.headRepoID = *headRepoID
	}
	if readVia != nil {
		row.readVia = *readVia
	}
	return row
}

type writerWant struct {
	issue      string
	headRepo   string
	headRepoID int64
	readVia    string
	incomplete bool
	unread     bool
	commits    int32
}

func (r *writerRig) check(step string, p writerPull, want writerWant) {
	r.t.Helper()
	row := r.row(p.repo, p.number)
	complete := !want.incomplete
	read := complete && !want.unread
	if !row.found || row.issue != want.issue || row.headRepo != want.headRepo || row.headRepoID != want.headRepoID ||
		row.readVia != want.readVia || row.complete != complete || row.read != read {
		r.t.Errorf("%s: (%s, %d) = %+v; want issue %q, head_repo %q, head_repo_id %d, read_via %q, complete %v, read %v",
			step, p.repo, p.number, row, want.issue, want.headRepo, want.headRepoID, want.readVia, complete, read)
	}
	if reads := r.commitsRead(p); want.commits >= 0 && reads != want.commits {
		r.t.Errorf("%s: %s's commits were read %d times, want %d", step, p.key(), reads, want.commits)
	}
}

func (r *writerRig) refresh(p writerPull) error {
	return NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, events.NewBroker(), nil, p.repo, p.number, time.Now())
}

func (r *writerRig) event(p writerPull, withID bool) error {
	intake := newIntake(tuningFor(r.t), nil, r.pool, nil, r.client, events.NewBroker(), nil, NewAttributor())
	_, err := intake.recordPullRequestHead(r.ctx, p.envelope(withID), p.number)
	return err
}

func (r *writerRig) webhook(p writerPull, action, updatedAt string) {
	r.t.Helper()
	repositoryID := testRepositoryID(p.repo)
	pull := p.json()
	pull["updated_at"] = updatedAt
	payload := envelopePayload(r.t, map[string]any{
		"action":       action,
		"repository":   repositoryJSON(p.repo, repositoryID),
		"pull_request": pull,
	})
	if payload["pull_repository_id"] != strconv.FormatInt(repositoryID, 10) ||
		payload["pull_request_id"] != strconv.FormatInt(p.githubID(), 10) {
		r.t.Fatalf("%s event for %s omitted or changed the parent and pull request IDs: %v", action, p.key(), payload)
	}
	headID, hasHeadID := payload["head_repo_id"]
	_, hasHeadName := payload["head_repo"]
	deleted, hasDeleted := payload["head_repo_deleted"]
	if p.deleted {
		if deleted != "true" || hasHeadID || hasHeadName {
			r.t.Fatalf("%s event for %s with head.repo null: %v; want the deletion marker without a head name or ID", action, p.key(), payload)
		}
	} else if hasDeleted || payload["head_repo"] != p.headRepo || headID != strconv.FormatInt(p.headID, 10) {
		r.t.Fatalf("%s event for %s with a live fork: %v; want the fork name and ID", action, p.key(), payload)
	}
	intake := newIntake(tuningFor(r.t), nil, r.pool, nil, r.client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.pullRequestWriter().recordPullRequestHead(r.ctx, payload, p.number); err != nil {
		r.t.Fatalf("write the %s event for %s: %v", action, p.key(), err)
	}
}

// eventThrough is the parent's event of p sent at updatedAt, attributed with client's GitHub.
func (r *writerRig) eventThrough(client *githubapp.Client, p writerPull, withID bool, updatedAt string) error {
	intake := newIntake(tuningFor(r.t), nil, r.pool, nil, client, events.NewBroker(), nil, NewAttributor())
	envelope := p.envelope(withID)
	envelope["updated_at"] = updatedAt
	_, err := intake.recordPullRequestHead(r.ctx, envelope, p.number)
	return err
}

func (r *writerRig) readThrough(p writerPull) error {
	_, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), p.headRepo, p.sha(), time.Now())
	return err
}

// storeTestCommitKeys stores the keys messages name on repo#number's row at head and base, as a
// read of the pull request's commit list stores them (storeCommitKeys). A row at another head or
// base stores nothing, and fails the test.
func storeTestCommitKeys(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, head, base string, messages ...string) {
	t.Helper()
	keys := readCommitKeys(commitHead{sha: head, base: base, baseRead: true}, messages)
	tag, err := pool.Exec(ctx, storeCommitKeys, repo, number, keys.head, keys.base, keys.keys, keys.trailerKeys, attributiontext.Version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the commit keys of %s#%d at %s on %s: %d rows, %v; want 1 row", repo, number, head, base, tag.RowsAffected(), err)
	}
}

func (r *writerRig) closeStep(p writerPull) error {
	_, _, err := NewAttributor().FreshPullRequestHead(r.ctx, r.pool, r.client, events.NewBroker(), p.repo, p.number, time.Now())
	return err
}

func (r *writerRig) windowRead(p writerPull) error {
	_, err := NewAttributor().freshPullRequestHead(r.ctx, clock.Real(), r.pool, r.client, events.NewBroker(), nil,
		p.repo, p.number, time.Now(), headReadMode{ownPullRequest: true})
	return err
}

type parentWriter struct {
	name  string
	event bool
	write func(r *writerRig, p writerPull) error
}

var githubReadWriters = []parentWriter{
	{name: "the refresh", write: (*writerRig).refresh},
	{name: "the close step", write: (*writerRig).closeStep},
	{name: "the merge window read", write: (*writerRig).windowRead},
}

var eventWriter = parentWriter{name: "the parent's event", event: true, write: func(r *writerRig, p writerPull) error { return r.event(p, true) }}

var readThroughWriter = parentWriter{name: "a read-through of the head's commit", write: (*writerRig).readThrough}

// TestEveryWriterOfAParentPullRequestHoldsItsCreditToTheHeadRepository runs rows A1, A9, A14, A22,
// A24, A25, A26 and A27 of the tables through every writer that can meet each, with the App
// installed on the parent and not. The parent's event of a fork's head whose commits could decide
// its issue, and whose head holds no stored commit keys, reads no commit (rows A14, A22 and A25,
// as main's event of a fork's head read none) and holds no issue (holdNone): complete where the
// event names the head repository (A14), and else incomplete and unread, keeping the row's issue
// for the reconcile's read (A22, A25).
// Mutant: M-EventReadsForkCommits, M-EventIgnoresStoredOnly.
func TestEveryWriterOfAParentPullRequestHoldsItsCreditToTheHeadRepository(t *testing.T) {
	t.Parallel()
	type row struct {
		row     string
		pull    writerPull
		seed    writerSeed
		writers []parentWriter
		want    writerWant
	}
	for _, installed := range []bool{true, false} {
		t.Run(fmt.Sprintf("installed %v", installed), func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, installed)
			number := 100
			next := func() int { number++; return number }
			readVia := ""
			if !installed {
				readVia = forkRepo
			}
			var rows []row
			forkWriters := append([]parentWriter{readThroughWriter}, githubReadWriters...)
			if installed {
				forkWriters = append(forkWriters, eventWriter)
			}
			deletedWriters := githubReadWriters
			if installed {
				deletedWriters = append(append([]parentWriter(nil), githubReadWriters...), eventWriter)
			}
			for _, w := range forkWriters {
				rows = append(rows, row{"A1", writerPull{number: next(), headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"},
					writerSeed{headRepo: forkRepo, headRepoID: writerForkID, readVia: readVia, issue: r.issue}, []parentWriter{w},
					writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, readVia: readVia, commits: 0}})
			}
			if installed {
				for _, w := range append([]parentWriter{readThroughWriter, eventWriter}, githubReadWriters...) {
					rows = append(rows, row{"A9 stranger/widgets with its own id", writerPull{number: next(), headRepo: writerStranger, headID: 5151, headRef: "fix", title: "Fix " + r.issue,
						commits: []string{"Dispatch: " + r.issue}}, writerSeed{missing: true}, []parentWriter{w},
						writerWant{headRepo: writerStranger, headRepoID: 5151, commits: 0}})
				}
				rows = append(rows, row{"A14 older listener, names nothing", writerPull{number: next(), headRepo: forkRepo, headID: writerForkID, headRef: "popup-fix", title: "Fix " + r.issue},
					writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue},
					[]parentWriter{{name: "an older listener's event", event: true, write: func(r *writerRig, p writerPull) error { return r.event(p, false) }}},
					writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: 0}})
			}
			for _, w := range deletedWriters {
				a22 := writerWant{headRepo: forkRepo, headRepoID: writerForkID, readVia: readVia, commits: -1}
				a24 := writerWant{headRepo: forkRepo, readVia: readVia, commits: 0}
				a25 := writerWant{headRepo: forkRepo, readVia: readVia, commits: -1}
				if w.event {
					a22 = writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, incomplete: true, commits: 0}
					a24 = writerWant{headRepo: forkRepo, incomplete: true, commits: 0}
					a25 = writerWant{issue: r.issue, headRepo: forkRepo, incomplete: true, commits: 0}
				}
				rows = append(rows,
					row{"A22 deleted fork, names nothing", writerPull{number: next(), deleted: true, headRef: "popup-fix", title: "Fix " + r.issue},
						writerSeed{headRepo: forkRepo, headRepoID: writerForkID, readVia: readVia, issue: r.issue}, []parentWriter{w}, a22},
					row{"A24 deleted fork, stored head_repo", writerPull{number: next(), deleted: true, headRef: "legion/" + r.issue, title: "Fix the popup"},
						writerSeed{headRepo: forkRepo, readVia: readVia}, []parentWriter{w},
						a24},
					row{"A25 deleted fork, stored head_repo, control", writerPull{number: next(), deleted: true, headRef: "popup-fix", title: "Fix " + r.issue},
						writerSeed{headRepo: forkRepo, readVia: readVia, issue: r.issue}, []parentWriter{w}, a25})
			}
			if installed {
				for _, w := range githubReadWriters {
					rows = append(rows, row{"A26 deleted fork, none stored, null-row title", writerPull{number: next(), deleted: true, headRef: "popup-fix", title: "Fix " + r.issue},
						writerSeed{issue: r.issue}, []parentWriter{w}, writerWant{commits: 0}})
				}
				rows = append(rows, row{"A27 deleted fork, event, none stored, null-row title", writerPull{number: next(), deleted: true, headRef: "popup-fix", title: "Fix " + r.issue},
					writerSeed{issue: r.issue}, []parentWriter{eventWriter}, writerWant{issue: r.issue, incomplete: true, commits: 0}})
			}
			for _, tc := range rows {
				p := r.serve(tc.pull)
				r.seed(p, tc.seed)
				for _, w := range tc.writers {
					if err := w.write(r, p); err != nil {
						t.Fatalf("%s, %s: %v", tc.row, w.name, err)
					}
					want := tc.want
					if w.event {
						want.readVia = ""
					}
					r.check(tc.row+", "+w.name, p, want)
				}
			}
		})
	}
}

// TestAForkPullRequestThatStopsNamingItsIssueCreditsNobody is row A2: the kept issue counts only
// while the pull request still names it. The refresh pages no commit list of the fork's head:
// main's refresh of a row keyed under the parent paged none.
func TestAForkPullRequestThatStopsNamingItsIssueCreditsNobody(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 201, headRepo: forkRepo, headID: writerForkID, headRef: "popup-fix", title: "Fix " + r.issue,
		commits: []string{"Tidy the popup"}})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A2", p, writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
}

func renamedFork(r *writerRig, number int, headRef string, commits ...string) writerPull {
	r.t.Helper()
	p := r.serve(writerPull{number: number, headRepo: writerRenamed, headID: writerForkID, headRef: headRef, title: "Fix the popup", commits: commits})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	return p
}

func TestARenamedForkNamedByItsBranchKeepsItsIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := renamedFork(r, 202, "legion/"+r.issue)
	for _, step := range []string{"A3 first read", "A3 second read"} {
		if err := r.refresh(p); err != nil {
			t.Fatal(err)
		}
		r.check(step, p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
	}
}

// TestARenamedForkNamedByACommitMentionKeepsItsIssue holds row A3 by a commit mention: the
// commit keys a read of the fork's commit list stored at the head credit the renamed fork's issue,
// and the refresh pages no commit list of its own.
func TestARenamedForkNamedByACommitMentionKeepsItsIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := renamedFork(r, 203, "popup-fix", "Tidy the popup for "+r.issue)
	storeTestCommitKeys(t, r.ctx, r.pool, p.repo, p.number, p.sha(), "main", p.commits...)
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A3 by a commit mention", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
}

func TestEveryWriterOfAParentPullRequestKeepsItsCreditByRepositoryId(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	t.Run("branch no longer names the issue", func(t *testing.T) {
		p := renamedFork(r, 204, "popup-fix", "Tidy the popup")
		if err := r.refresh(p); err != nil {
			t.Fatal(err)
		}
		r.check("A4", p, writerWant{headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
	})
	t.Run("row before the column", func(t *testing.T) {
		for _, seed := range []writerSeed{{headRepo: forkRepo, issue: r.issue}, {issue: r.issue}} {
			p := r.serve(writerPull{number: 205 + len(seed.headRepo), headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
			r.seed(p, seed)
			for _, w := range append([]parentWriter{eventWriter}, githubReadWriters...) {
				if err := w.write(r, p); err != nil {
					t.Fatal(err)
				}
				r.check("A8, "+w.name+", stored "+seed.headRepo, p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
			}
		}
	})
}

func (r *writerRig) overtake(p writerPull, change func(tx pgx.Tx), write func(*writerRig, writerPull) error) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(r.ctx))
	if err := LockPullRequestHead(r.ctx, tx, p.repo, p.number); err != nil {
		r.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write(r, p) }()
	storetest.WaitForLockWaiters(r.t, tx, 1)
	change(tx)
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	if err := <-done; err != nil {
		r.t.Fatalf("the overtaken write: %v", err)
	}
}

func setLocked(r *writerRig, p writerPull, headRepo string, headRepoID int64, issue string) func(pgx.Tx) {
	return func(tx pgx.Tx) {
		if _, err := tx.Exec(r.ctx, `
			update pull_request_heads set head_repo = nullif($3, ''), head_repo_id = nullif($4::bigint, 0), issue_key = nullif($5, '')
			where repo = $1 and number = $2`, p.repo, p.number, headRepo, headRepoID, issue); err != nil {
			r.t.Fatalf("change the locked row of %s: %v", p.key(), err)
		}
	}
}

// TestAWriteWhoseStoredIdChangedUnderTheLockIsOvertaken holds "The recheck" of the tables: a write
// whose stored name, id or issue changed under the row lock stands where the second call on the
// locked row agrees, and is overtaken where it does not (rows A5a to A34b).
func TestAWriteWhoseStoredIdChangedUnderTheLockIsOvertaken(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	refresh := (*writerRig).refresh
	event := func(r *writerRig, p writerPull) error { return r.event(p, false) }
	overtaken := func(locked writerSeed) writerWant {
		return writerWant{issue: locked.issue, headRepo: locked.headRepo, headRepoID: locked.headRepoID, incomplete: true, commits: -1}
	}
	moved := seedHeadIssue(r.t, r.ctx, r.pool, 5)
	for index, tc := range []struct {
		name   string
		pull   writerPull
		seed   writerSeed
		locked writerSeed
		write  func(*writerRig, writerPull) error
		want   writerWant
	}{
		{"two reads credit I to a row with an id and no issue (A5a)", writerPull{headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, refresh,
			writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: -1}},
		{"another id under the lock (A5b)", writerPull{headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerOtherID, issue: moved}, refresh,
			overtaken(writerSeed{headRepo: forkRepo, headRepoID: writerOtherID, issue: moved})},
		{"the fork's own id under the lock (A7)", writerPull{headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerOtherID}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: moved}, refresh,
			overtaken(writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: moved})},
		{"another id fills a row with none (A12b)", writerPull{headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo}, writerSeed{headRepo: forkRepo, headRepoID: writerOtherID}, refresh,
			overtaken(writerSeed{headRepo: forkRepo, headRepoID: writerOtherID})},
		{"no commits read and the locked row keeps an issue (A12b)", writerPull{headRepo: writerStranger, headID: 5151, headRef: "fix"},
			writerSeed{headRepo: writerStranger}, writerSeed{headRepo: writerStranger, headRepoID: 5151, issue: r.issue}, refresh,
			overtaken(writerSeed{headRepo: writerStranger, headRepoID: 5151, issue: r.issue})},
		{"agrees (A15a)", writerPull{headRepo: forkRepo, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: moved}, event,
			writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: -1}},
		{"a renamed locked row (A15b)", writerPull{headRepo: forkRepo, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, writerSeed{headRepo: writerRenamed, headRepoID: writerForkID, issue: moved}, event,
			overtaken(writerSeed{headRepo: writerRenamed, headRepoID: writerForkID, issue: moved})},
		{"no id, agrees (A19a)", writerPull{headRepo: forkRepo, headRef: "legion/" + r.issue},
			writerSeed{}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID}, event,
			writerWant{headRepo: forkRepo, headRepoID: writerForkID, unread: true, commits: -1}},
		{"no id, another name (A19b)", writerPull{headRepo: forkRepo, headRef: "legion/" + r.issue},
			writerSeed{}, writerSeed{headRepo: writerRenamed, issue: moved}, event,
			overtaken(writerSeed{headRepo: writerRenamed, issue: moved})},
		{"deleted fork, agrees (A23a)", writerPull{deleted: true, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: moved}, refresh,
			overtaken(writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: moved})},
		{"deleted fork, none locked (A23b)", writerPull{deleted: true, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, writerSeed{issue: moved}, refresh,
			overtaken(writerSeed{issue: moved})},
		{"deleted fork, no id, agrees (A34a)", writerPull{deleted: true, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID}, refresh,
			writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: -1}},
		{"deleted fork, no id (A34b)", writerPull{deleted: true, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo}, writerSeed{issue: moved}, refresh,
			overtaken(writerSeed{issue: moved})},
		{"base head stands (A33)", writerPull{repo: forkRepo, headRepo: forkRepo, headID: writerBaseID, headRef: "legion/" + r.issue},
			writerSeed{headRepo: forkRepo, headRepoID: writerBaseID, issue: r.issue}, writerSeed{headRepo: forkRepo, headRepoID: 5555, issue: r.issue}, refresh,
			writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerBaseID, commits: -1}},
	} {
		tc.pull.number, tc.pull.title = 300+index, "Fix the popup"
		p := r.serve(tc.pull)
		r.seed(p, tc.seed)
		r.overtake(p, setLocked(r, p, tc.locked.headRepo, tc.locked.headRepoID, tc.locked.issue), tc.write)
		r.check(tc.name, p, tc.want)
	}
}

// TestAnotherRepositoryUnderTheForksOldNameGetsNoCredit is row A6: a payload whose head repository
// id differs from the stored one is another repository, credited nobody, with no commit read, and
// the stored name and id stay.
func TestAnotherRepositoryUnderTheForksOldNameGetsNoCredit(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 401, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup",
		commits: []string{"Dispatch: " + r.issue}})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerOtherID, issue: r.issue})
	for _, step := range []string{"A6 first read", "A6 second read with the same id"} {
		if err := r.refresh(p); err != nil {
			t.Fatal(err)
		}
		r.check(step, p, writerWant{headRepo: forkRepo, headRepoID: writerOtherID, commits: 0})
	}
}

func TestAForkRenamedBeforeItsRowHeldAnIdIsJudgedByItsNewName(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 402, headRepo: writerRenamed, headID: writerForkID, headRef: "legion/" + writerOmpIssue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: forkRepo, issue: r.issue})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A10", p, writerWant{issue: writerOmpIssue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
}

func TestAForkRenamedBeforeItsRowHeldAnIdIsJudgedByTheReportedId(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		id      int64
		matches bool
	}{
		{"the project's repository ID", writerForkID, true},
		{"a different repository ID", writerOtherID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			p := r.serve(writerPull{number: 403, headRepo: writerRenamed, headID: tc.id, headRef: "legion/" + r.issue, title: "Fix the popup"})
			r.seed(p, writerSeed{headRepo: forkRepo, issue: r.issue})
			want := writerWant{headRepo: writerRenamed, headRepoID: tc.id, commits: -1}
			if tc.matches {
				want.issue = r.issue
			}
			for _, step := range []string{"A11 first read", "A11 second read"} {
				if err := r.refresh(p); err != nil {
					t.Fatal(err)
				}
				r.check(step, p, want)
			}
		})
	}
}

// TestTheTwoReadThroughsOfOneParentPullRequestLayTheSameRowInEitherOrder is row A12a: a results read
// that reads the parent's pull request through the fork's commit and through the parent's lays one
// row under the parent in either order, for the writer and for the read-only caller.
func TestTheTwoReadThroughsOfOneParentPullRequestLayTheSameRowInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{forkRepo, parentRepo}, {parentRepo, forkRepo}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			p := r.serve(writerPull{number: 404, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
			for _, asked := range order {
				pulls, err := NewAttributor().ReadCommitPulls(r.ctx, r.pool, r.client, nil, asked, p.sha(), time.Now())
				if err != nil || len(pulls.Heads) != 1 {
					t.Fatalf("the read-only read via %s answered %+v, %v; want one head", asked, pulls.Heads, err)
				}
				head := pulls.Heads[0]
				if head.Repo != parentRepo || head.HeadRepo != forkRepo || head.HeadRepoID != writerForkID || creditedTo(head.IssueKey) != r.issue || head.ReadVia != "" {
					t.Errorf("the read-only read via %s lays %+v, want (%s, 404) with head %s (id %d), %s, no read_via",
						asked, head, parentRepo, forkRepo, writerForkID, r.issue)
				}
			}
			if r.row(parentRepo, 404).found {
				t.Fatal("the read-only reads wrote a row")
			}
			for _, asked := range order {
				if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), asked, p.sha(), time.Now()); err != nil {
					t.Fatalf("the writer's read via %s: %v", asked, err)
				}
				r.check("A12a, the writer via "+asked, p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: -1})
			}
			if r.row(forkRepo, 404).found {
				t.Fatalf("a row is stored under the fork, want the parent's alone")
			}
		})
	}
}

func TestAnOlderListenerAfterARenameKeepsTheIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 405, headRepo: writerRenamed, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: writerRenamed, headRepoID: writerForkID, issue: r.issue})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	r.check("A13", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A13, the second read", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
}

func TestANameChangeWithNoIdChangesNothing(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 406, headRepo: writerRenamed, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	r.check("A16", p, writerWant{headRepo: forkRepo, headRepoID: writerForkID, unread: true, commits: 0})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A16, then the refresh with the id (A3)", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
}

// TestAParentsOwnEventCreditsTheIssueItsHeadsCommitsName holds rows A17 and A18: the parent's own
// event, in an envelope with no head_repo_id, credits the issue its head's commits name by the
// fork's head and not by its title (F2), from the commit keys the read-through of the fork's commit
// stored, paged from the parent with the parent's token, and reads no commit list of its own.
func TestAParentsOwnEventCreditsTheIssueItsHeadsCommitsName(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	t.Run("envelope with no head_repo_id", func(t *testing.T) {
		p := r.serve(writerPull{number: 407, headRepo: forkRepo, headID: writerForkID, headRef: "popup-fix", title: "Fix the popup", commits: []string{"Draw it\n\nDispatch: " + r.issue}})
		if err := r.readThrough(p); err != nil {
			t.Fatal(err)
		}
		if err := r.eventThrough(r.client, p, false, writerLaterAt); err != nil {
			t.Fatal(err)
		}
		r.check("A17", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 1})
	})
	t.Run("control", func(t *testing.T) {
		p := r.serve(writerPull{number: 408, headRepo: forkRepo, headID: writerForkID, headRef: "popup-fix", title: "Fix " + r.issue, commits: []string{"Draw it"}})
		if err := r.readThrough(p); err != nil {
			t.Fatal(err)
		}
		if err := r.eventThrough(r.client, p, false, writerLaterAt); err != nil {
			t.Fatal(err)
		}
		r.check("A18", p, writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: 1})
	})
}

func TestANameChangeWithNoIdOnARowWithNoIdChangesNothing(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 409, headRepo: writerRenamed, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: forkRepo, issue: r.issue})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	r.check("A20", p, writerWant{headRepo: forkRepo, unread: true, commits: 0})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A20, then a refresh with an id (A11)", p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: -1})
}

func TestARenamedThenDeletedForkKeepsTheIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 410, deleted: true, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: writerRenamed, headRepoID: writerForkID, issue: r.issue})
	for _, step := range []string{"A21 first read", "A21 second read"} {
		if err := r.refresh(p); err != nil {
			t.Fatal(err)
		}
		r.check(step, p, writerWant{issue: r.issue, headRepo: writerRenamed, headRepoID: writerForkID, commits: 0})
	}
}

func TestAnEditedPullRequestKeepsVerifiedCreditAfterItsForkIsDeleted(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	checkCredit := func(step string, p writerPull, want string) {
		t.Helper()
		var title string
		var issue *string
		if err := r.pool.QueryRow(r.ctx, `select title, issue_key from pull_request_heads where repo = $1 and number = $2`,
			p.repo, p.number).Scan(&title, &issue); err != nil {
			t.Fatalf("%s: read %s: %v", step, p.key(), err)
		}
		if title != p.title || creditedTo(issue) != want {
			t.Fatalf("%s: %s has title %q and issue credit %q, want title %q and credit %q",
				step, p.key(), title, creditedTo(issue), p.title, want)
		}
	}

	unverified := writerPull{repo: parentRepo, number: 1601, deleted: true, headRef: "legion/" + r.issue, title: "First seen after deletion"}
	r.webhook(unverified, "edited", writerLaterAt)
	checkCredit("edited event for a fork with no verified history", unverified, "")

	verified := writerPull{repo: parentRepo, number: 1602, headRepo: forkRepo, headID: writerForkID,
		headRef: "legion/" + r.issue, title: "Before the fork was deleted"}
	r.webhook(verified, "opened", writerStoredAt)
	checkCredit("opened event with a live fork", verified, r.issue)

	verified.deleted, verified.title = true, "After the fork was deleted"
	r.serve(verified)
	if err := r.refresh(verified); err != nil {
		t.Fatalf("refresh the deleted fork's pull request: %v", err)
	}
	checkCredit("refresh with a deleted fork", verified, r.issue)
	stored, err := storedHeadOf(r.ctx, r.pool, verified.repo, verified.number)
	if err != nil || stored.name != forkRepo || stored.id != writerForkID || stored.refusedID != 0 {
		t.Fatalf("after refresh %s has fork name %q, verified ID %d, refused ID %d, error %v; want %q, %d, 0",
			verified.key(), stored.name, stored.id, stored.refusedID, err, forkRepo, writerForkID)
	}

	verified.title = "Edited after the fork was deleted"
	r.webhook(verified, "edited", writerLaterAt)
	checkCredit("edited event with a deleted verified fork", verified, r.issue)
}

func TestADeletedForkEditKeepsCreditFromCommitTrailers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		repo       string
		baseRef    string
		credited   bool
		incomplete bool
	}{
		{name: "stored commit keys", repo: parentRepo, baseRef: "main", credited: true},
		{name: "missing commit keys for the new base", repo: parentRepo, baseRef: "release"},
		{name: "deletion without a verified fork clears credit", repo: forkRepo, baseRef: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWriterRig(t, true)
			p := r.serve(writerPull{repo: tc.repo, number: 1608, headRepo: forkRepo, headID: writerForkID,
				headRef: "popup-fix", title: "Fix the popup", commits: []string{"Draw it\n\nDispatch: " + r.issue}})
			read := r.refresh
			if p.repo != p.headRepo {
				read = r.readThrough
			}
			if err := read(p); err != nil {
				t.Fatalf("read the live head of %s: %v", p.key(), err)
			}
			requirePullProviderIDs(t, r.ctx, r.pool, p.repo, p.number, testRepositoryID(p.repo), p.githubID())
			if row := r.row(p.repo, p.number); row.issue != r.issue || row.source != string(sourceCommitMessage) ||
				row.headRepo != forkRepo || row.headRepoID != writerForkID || !row.read || !row.complete {
				t.Fatalf("after refresh, %s = %+v; want a complete read crediting %s by its commit trailer with repository ID %d", p.key(), row, r.issue, writerForkID)
			}
			keys, err := storedCommitKeys(r.ctx, r.pool, p.repo, p.number, p.sha(), "main", p.githubID())
			if err != nil || keys == nil || len(keys.trailerKeys) != 1 || keys.trailerKeys[0] != r.issue {
				t.Fatalf("after refresh, %s's stored commit keys for main = %+v, %v; want the trailer for %s", p.key(), keys, err, r.issue)
			}

			p.deleted, p.baseRef, p.title = true, tc.baseRef, "Describe the popup fix"
			r.serve(p)
			r.webhook(p, "edited", writerLaterAt)

			want := writerWant{headRepo: forkRepo, headRepoID: writerForkID, incomplete: tc.incomplete, commits: 1}
			source := sourceNone
			if tc.credited {
				want.issue = r.issue
				source = sourceCommitMessage
			}
			r.check("deleted head's edit", p, want)
			if row := readHead(t, r.ctx, r.pool, p.repo, p.number); row.BaseRef != tc.baseRef || row.AttributionSource != string(source) {
				t.Errorf("the deleted head's edit stored base %q and attribution source %q, want %q and %q",
					row.BaseRef, row.AttributionSource, tc.baseRef, source)
			}
		})
	}
}

func TestADeletedForkCannotBorrowAnotherPullRequestsVerifiedFork(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"event", "refresh"} {
		t.Run(name, func(t *testing.T) {
			const originalID, replacementID = 17001, 17002
			r := newWriterRig(t, true)
			p := r.serve(writerPull{number: 1609, pullID: originalID, headRepo: forkRepo, headID: writerForkID,
				headRef: "popup-fix", title: "Original pull request"})
			if err := r.refresh(p); err != nil {
				t.Fatalf("refresh the original pull request at %s: %v", p.key(), err)
			}
			requirePullProviderIDs(t, r.ctx, r.pool, p.repo, p.number, testRepositoryID(p.repo), originalID)
			if row := r.row(p.repo, p.number); row.issue != "" || row.headRepo != forkRepo || row.headRepoID != writerForkID {
				t.Fatalf("original pull request %d at %s = %+v; want no credit and verified fork %s with ID %d",
					originalID, p.key(), row, forkRepo, writerForkID)
			}

			p.pullID, p.deleted, p.headRef, p.title = replacementID, true, "legion/"+r.issue, "Replacement pull request"
			r.serve(p)
			for _, step := range []string{"first", "repeat"} {
				if name == "event" {
					r.webhook(p, "edited", writerLaterAt)
				} else if err := r.refresh(p); err != nil {
					t.Fatalf("%s refresh of the replacement pull request at %s: %v", step, p.key(), err)
				}
				requirePullProviderIDs(t, r.ctx, r.pool, p.repo, p.number, testRepositoryID(p.repo), replacementID)
				if row := r.row(p.repo, p.number); row.issue != "" {
					t.Errorf("the %s %s credited replacement pull request %d at %s to %s using the original pull request %d's fork",
						step, name, replacementID, p.key(), row.issue, originalID)
				}
			}
		})
	}
}

func TestADeletedForkRefreshKeepsCreditWithOnlyAHeldRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, false)
	p := writerPull{repo: parentRepo, number: 1605, deleted: true, headRef: "legion/" + r.issue, title: "Before the fork was deleted"}
	r.seed(p, writerSeed{readVia: forkRepo, pullRepoID: testRepositoryID(parentRepo), issue: r.issue})
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set held_repository_id = $3, pull_request_id = $4
		where repo = $1 and number = $2`, p.repo, p.number, writerForkID, testPullRequestID(p.repo, p.number)); err != nil {
		t.Fatalf("seed the held-only fork ID of %s: %v", p.key(), err)
	}
	p.title = "After the fork was deleted"
	r.serve(p)
	if err := r.refresh(p); err != nil {
		t.Fatalf("refresh %s through its fork: %v", p.key(), err)
	}
	var title string
	var issue *string
	var heldID int64
	if err := r.pool.QueryRow(r.ctx, `
		select title, issue_key, coalesce(held_repository_id, 0)
		from pull_request_heads where repo = $1 and number = $2`, p.repo, p.number).Scan(&title, &issue, &heldID); err != nil {
		t.Fatalf("read the refreshed head of %s: %v", p.key(), err)
	}
	if title != p.title {
		t.Fatalf("refresh of %s stored title %q, want %q", p.key(), title, p.title)
	}
	if creditedTo(issue) != r.issue || heldID != writerForkID {
		t.Errorf("refresh of deleted fork %s left issue credit %q and held repository ID %d, want %q and %d",
			p.key(), creditedTo(issue), heldID, r.issue, writerForkID)
	}
}

// TestADeletedForkEditOfAHeadWaitingForItsProjectRepositoryIDGivesMainsVerdict: the edited event of a
// deleted fork's head that waited for its project's repository ID is a stored-only write, and gives
// main's verdict (holdNone): no credit and no wait, so recording the ID makes no read of it, as main
// made none (main's event credits a deleted fork's head to nobody). The unedited control keeps
// waiting, and the read once the ID is recorded credits it.
func TestADeletedForkEditOfAHeadWaitingForItsProjectRepositoryIDGivesMainsVerdict(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, 0)
	seedProjectRepositoryID(t, r.ctx, r.pool, "OMP", writerRenamed, 0)
	parentID := testRepositoryID(parentRepo)

	edited := writerPull{repo: parentRepo, number: 1606, deleted: true, headRef: "legion/" + r.issue, title: "Waiting for the project ID"}
	control := edited
	control.number = 1607
	seedWaiting := func(p writerPull, headID int64) {
		t.Helper()
		r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: headID, pullRepoID: parentID})
		if _, err := r.pool.Exec(r.ctx, `
			update pull_request_heads set held_repository_id = $3, pull_request_id = $4, attribution_rule = $5
			where repo = $1 and number = $2`, p.repo, p.number, writerForkID,
			testPullRequestID(p.repo, p.number), attributionRuleUncredited); err != nil {
			t.Fatalf("seed %s waiting for its project repository ID: %v", p.key(), err)
		}
	}
	seedWaiting(edited, 0)
	seedWaiting(control, writerForkID)
	if due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch); err != nil || len(due) != 0 {
		t.Fatalf("before the edit, heads due with no project repository ID = %+v, %v; want none", due, err)
	}

	edited.title = "Edited while waiting for the project ID"
	r.serve(edited)
	r.serve(control)
	payload := envelopePayload(t, map[string]any{
		"action":       "edited",
		"repository":   repositoryJSON(parentRepo, parentID),
		"pull_request": edited.json(),
	})
	_, hasHeadID := payload["head_repo_id"]
	_, hasHeadName := payload["head_repo"]
	if payload["head_repo_deleted"] != "true" || hasHeadID || hasHeadName ||
		payload["pull_repository_id"] != strconv.FormatInt(parentID, 10) ||
		payload["pull_request_id"] != strconv.FormatInt(testPullRequestID(edited.repo, edited.number), 10) {
		t.Fatalf("unexpected normalized edited event for a deleted fork: %v", payload)
	}
	intake := newIntake(tuningFor(t), nil, r.pool, nil, r.client, events.NewBroker(), nil, NewAttributor())
	if _, err := intake.pullRequestWriter().recordPullRequestHead(r.ctx, payload, edited.number); err != nil {
		t.Fatalf("write the deleted fork's edited event: %v", err)
	}
	var title string
	var issue *string
	var heldID int64
	var rule int
	if err := r.pool.QueryRow(r.ctx, `
		select title, issue_key, coalesce(held_repository_id, 0), attribution_rule
		from pull_request_heads where repo = $1 and number = $2`, edited.repo, edited.number).Scan(&title, &issue, &heldID, &rule); err != nil {
		t.Fatalf("read the edited head of %s: %v", edited.key(), err)
	}
	if title != edited.title {
		t.Fatalf("edited event for %s stored title %q, want %q", edited.key(), title, edited.title)
	}
	if issue != nil || heldID != writerForkID || rule != AttributionRuleVersion {
		t.Errorf("edited event for %s left issue credit %q, held repository ID %d and rule %d; want no credit, ID %d and rule %d (main's verdict, no wait)",
			edited.key(), creditedTo(issue), heldID, rule, writerForkID, AttributionRuleVersion)
	}
	if due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch); err != nil || len(due) != 0 {
		t.Errorf("after the edit, heads due with no project repository ID = %+v, %v; want none", due, err)
	}

	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, writerForkID)
	due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list heads after recording the project repository ID: %v", err)
	}
	offered := map[int]bool{}
	for _, head := range due {
		if head.Repo == parentRepo {
			offered[head.Number] = true
		}
	}
	if len(due) != 1 || offered[edited.number] || !offered[control.number] {
		t.Errorf("after recording the project repository ID, heads due = %v; want only the unedited %s",
			offered, control.key())
	}
	if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(r.ctx, time.Now()); err != nil {
		t.Fatalf("reconcile the heads after recording the project repository ID: %v", err)
	}
	if row := r.row(control.repo, control.number); !row.found || row.issue != r.issue {
		t.Errorf("after the scheduled refresh, %s has issue credit %q, want %q", control.key(), row.issue, r.issue)
	}
	if row := r.row(edited.repo, edited.number); !row.found || row.issue != "" {
		t.Errorf("after the scheduled refresh, %s has issue credit %q, want none (it was not read)", edited.key(), row.issue)
	}
}

// TestARepositorysOwnPullRequestWaitsForTheMovedIssuesRepositoryID holds rows A28 and A29.
// A pull request keeps its issue until the project's recorded repository ID confirms the move.
func TestARepositorysOwnPullRequestWaitsForTheMovedIssuesRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{repo: forkRepo, number: 411, headRepo: forkRepo, headID: writerBaseID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
		payload := p.json()
		payload["base"].(map[string]any)["sha"] = "7373737373737373737373737373737373737373"
		mustEncode(t, w, payload)
	})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerBaseID})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A28", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerBaseID, commits: 0})
	if _, err := r.pool.Exec(r.ctx, `update projects set default_repo = 'acme/elsewhere' where key = (select project_key from issues where key = $1)`,
		r.issue); err != nil {
		t.Fatalf("move %s's project to another repository: %v", r.issue, err)
	}
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A29, while the project's new repository ID is unknown", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerBaseID, commits: -1})
	if head := readHead(t, r.ctx, r.pool, p.repo, p.number); head.attributionRule != attributionRuleUnidentified {
		t.Errorf("while the destination ID is unknown, attribution rule = %d, want 0", head.attributionRule)
	}
	if due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch); err != nil || len(due) != 0 {
		t.Errorf("stale heads while the destination ID is unknown = %+v, %v, want none", due, err)
	}
	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, "acme/elsewhere", writerOtherID)
	if due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch); err != nil ||
		len(due) != 1 || due[0].Repo != p.repo || due[0].Number != p.number {
		t.Errorf("stale heads after recording a different destination ID = %+v, %v, want %s alone", due, err, p.key())
	}
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A29, after the project's new repository ID confirms the move", p, writerWant{headRepo: forkRepo, headRepoID: writerBaseID, commits: -1})
	if head := readHead(t, r.ctx, r.pool, p.repo, p.number); head.attributionRule != attributionRuleUncredited {
		t.Errorf("after a refresh with the different destination ID, attribution rule = %d, want -1", head.attributionRule)
	}
}

func TestARepositorysOwnPullRequestWithAnotherIdIsJudgedAsToday(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{repo: forkRepo, number: 412, headRepo: forkRepo, headID: writerBaseID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: 2222})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.check("A30", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerBaseID, commits: 0})
}

func TestAWriteNamingTheStoredNameWithNoIdKeepsTheId(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{repo: forkRepo, number: 413, headRepo: forkRepo, headID: writerBaseID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerBaseID})
	if err := r.event(p, false); err != nil {
		t.Fatal(err)
	}
	r.check("A31", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerBaseID, commits: 0})
}

// TestAForkHeadWhoseKeyIsOnlyInItsCommitsIsNotHeld is the head repository rule's limit: a fork of
// a project's repository whose issue key is only in its commit messages, with the App installed
// on the parent, is held to no issue by the parent's event, the reconcile's pass and a refresh,
// and none of them reads its commit list, as none did before the rule (holdNone). A read-through
// of the fork's commit reads that list, as it did before the rule, credits the trailer and
// stores its keys; a refresh at the same event time and the parent's next event are then credited
// from those keys, again with no read of the commits.
// Mutant: M-EventReadsForkCommits, M-EventIgnoresStoredOnly, M-RefreshReadsForkCommits,
// M-RefreshIgnoresStoredKeys.
func TestAForkHeadWhoseKeyIsOnlyInItsCommitsIsNotHeld(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	var requests atomic.Int64
	client := newAppClient(t, githubtest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: r.fake.mux.ServeHTTP})
	p := r.serve(writerPull{number: 414, headRepo: forkRepo, headID: writerForkID, headRef: "fix", title: "Fix the popup",
		commits: []string{"Draw it\n\nDispatch: " + r.issue}})
	if err := r.eventThrough(client, p, true, writerReadAt); err != nil {
		t.Fatal(err)
	}
	if sent := requests.Load(); sent != 0 {
		t.Errorf("the parent's event of a fork's head with no stored commit keys sent %d GitHub requests, want none", sent)
	}
	r.check("the cold event", p, writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
	if err := NewReconcile(r.pool, client, events.NewBroker(), NewAttributor()).reconcilePullRequestHeads(r.ctx, time.Now()); err != nil {
		t.Fatalf("the reconcile's head pass: %v", err)
	}
	if sent := requests.Load(); sent != 0 {
		t.Errorf("the reconcile's head pass after the event sent %d GitHub requests, want none: the event's write is complete", sent)
	}
	refresh := func() {
		t.Helper()
		if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, client, events.NewBroker(), nil, p.repo, p.number, time.Now()); err != nil {
			t.Fatalf("refresh %s: %v", p.key(), err)
		}
	}
	refresh()
	if requests.Load() == 0 {
		t.Fatal("control: the refresh sent GitHub no request, so it read nothing")
	}
	r.check("a refresh", p, writerWant{headRepo: forkRepo, headRepoID: writerForkID, commits: 0})
	if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, client, events.NewBroker(), forkRepo, p.sha(), time.Now()); err != nil {
		t.Fatalf("read through the fork's commit: %v", err)
	}
	r.check("a read-through of the fork's commit", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 1})
	refresh()
	r.check("a refresh after the read-through", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 1})
	read := requests.Load()
	if err := r.eventThrough(client, p, true, writerLaterAt); err != nil {
		t.Fatal(err)
	}
	if sent := requests.Load() - read; sent != 0 {
		t.Errorf("a later event of the head the read-through read sent %d GitHub requests, want none: the read stored its commit keys", sent)
	}
	r.check("a later event of the same head", p, writerWant{issue: r.issue, headRepo: forkRepo, headRepoID: writerForkID, commits: 1})
}

func (r *writerRig) storedPassRow(p writerPull, attributionHeadRepo *string, seed writerSeed, deliveryIssue *string) {
	r.t.Helper()
	r.seed(p, seed)
	if !seed.missing {
		if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`,
			p.repo, p.number, time.Now().Add(-time.Hour)); err != nil {
			r.t.Fatal(err)
		}
	}
	at := time.Now().Add(-time.Hour)
	inputs := attributionInputsFrom(attributionFacts{Repo: p.repo, URL: p.url(), Title: p.title, Body: p.body, HeadRef: p.headRef, CommitMessages: p.commits})
	inputs.HeadRepo = attributionHeadRepo
	if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
		Repo: p.repo, Number: p.number, Title: p.title, URL: p.url(), Author: "octocat", CreatedAt: &at, MergedAt: &at,
		IssueKey: deliveryIssue, Attribution: &inputs,
	}); err != nil {
		r.t.Fatalf("store the delivery row of %s: %v", p.key(), err)
	}
}

func (r *writerRig) storedPass() {
	r.t.Helper()
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		r.t.Fatalf("the stored pass: %v", err)
	}
}

func (r *writerRig) storedCredits(step string, p writerPull, wantHead, wantDelivery string) {
	r.t.Helper()
	head := r.row(p.repo, p.number).issue
	delivery := storedIssueKey(r.t, r.ctx, r.pool, p.repo, p.number)
	if delivery == "none" {
		delivery = ""
	}
	if head != wantHead || delivery != wantDelivery {
		r.t.Errorf("%s: after the stored pass %s's head row credits %q and its delivery row %q, want %q and %q",
			step, p.key(), head, delivery, wantHead, wantDelivery)
	}
}

func TestStoredForkInputsCannotBorrowThePullRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	seedProjectRepository(t, r.ctx, r.pool, "BASE", "Base", parentRepo)
	parentID := testRepositoryID(parentRepo)
	seedProjectRepositoryID(t, r.ctx, r.pool, "BASE", parentRepo, parentID)
	const issue = "BASE-1"
	if _, err := r.pool.Exec(r.ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'BASE', 1, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)
	`, issue); err != nil {
		t.Fatal(err)
	}
	legacy := writerPull{repo: parentRepo, number: 1501, headRef: "legion/" + issue}
	own := writerPull{repo: parentRepo, number: 1502, headRef: "legion/" + issue}
	r.storedPassRow(legacy, new(forkRepo), writerSeed{pullRepoID: parentID}, nil)
	r.storedPassRow(own, new(parentRepo), writerSeed{pullRepoID: parentID}, nil)

	r.storedPass()
	r.storedCredits("old fork, head identity unavailable", legacy, "", "")
	r.storedCredits("own repository control", own, issue, issue)
}

func TestStoredForkInputsDoNotRestoreCreditAfterADifferentRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{repo: parentRepo, number: 1503, headRepo: forkRepo, headRef: "legion/" + r.issue, state: "closed"})
	r.storedPassRow(p, new(forkRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, &r.issue)
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set held_repository_id = $3 where repo = $1 and number = $2`,
		p.repo, p.number, writerForkID); err != nil {
		t.Fatal(err)
	}
	r.storedCredits("before the replacement head", p, r.issue, r.issue)

	var observedID atomic.Int64
	observedID.Store(writerOtherID)
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
		read := p
		read.headID = observedID.Load()
		payload := read.json()
		payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
		mustEncode(t, w, payload)
	})
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.storedCredits("after the different repository ID", p, "", "")
	if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	var stale bool
	var headRepo string
	if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale, attribution_head_repo
		from delivery_pull_requests where repo = $1 and number = $2`, p.repo, p.number).Scan(&stale, &headRepo); err != nil || stale || headRepo != forkRepo {
		t.Fatalf("fresh fork inputs: repository %q, stale %v, error %v", headRepo, stale, err)
	}
	r.storedPass()
	r.storedCredits("after the stored pass", p, "", "")
	stored, err := storedHeadOf(r.ctx, r.pool, p.repo, p.number)
	if err != nil || stored.name != forkRepo || stored.id != writerForkID || stored.refusedID != writerOtherID {
		t.Fatalf("restarted reader: stored name %q, verified ID %d, refused ID %d, error %v", stored.name, stored.id, stored.refusedID, err)
	}

	observedID.Store(writerForkID)
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	r.storedCredits("after the original repository ID is observed again", p, r.issue, r.issue)
	stored, err = storedHeadOf(r.ctx, r.pool, p.repo, p.number)
	if err != nil || stored.name != forkRepo || stored.id != writerForkID || stored.refusedID != 0 {
		t.Fatalf("after the matching read: stored name %q, verified ID %d, refused ID %d, error %v", stored.name, stored.id, stored.refusedID, err)
	}
}

func TestTheStoredPassKeepsOwnCreditWithAnUnknownIDAndClearsARefusedParent(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	ownIssue := seedHeadIssue(t, r.ctx, r.pool, 78)
	own := writerPull{repo: forkRepo, number: 772, headRef: "legion/" + ownIssue, title: ownIssue + ": the work"}
	r.storedPassRow(own, &own.repo, writerSeed{headRepo: own.repo, issue: ownIssue}, &ownIssue)

	parent := r.serve(writerPull{number: 1504, headRepo: forkRepo, headID: writerOtherID, headRef: "legion/" + r.issue, state: "closed"})
	r.storedPassRow(parent, &parent.headRepo, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, &r.issue)
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", parent.repo, parent.number), func(w http.ResponseWriter, _ *http.Request) {
		payload := parent.json()
		payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, parent.sha()
		mustEncode(t, w, payload)
	})
	if err := ForgetAttributionInputs(r.ctx, r.pool, parent.repo, parent.number); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	client := newAppClient(t, githubtest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: r.fake.mux.ServeHTTP})
	if err := NewReconcile(r.pool, client, events.NewBroker(), NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatalf("refresh the parent's attribution inputs: %v", err)
	}
	before := requests.Load()
	if before == 0 {
		t.Fatal("the parent input refresh made no GitHub request")
	}
	stored, err := storedHeadOf(r.ctx, r.pool, parent.repo, parent.number)
	if err != nil || stored.name != forkRepo || stored.id != writerForkID || stored.refusedID != writerOtherID {
		t.Fatalf("the parent has head repository %q, verified ID %d, refused ID %d, error %v; want %q, %d, %d", stored.name, stored.id, stored.refusedID, err, forkRepo, writerForkID, writerOtherID)
	}
	var storedAttributionRepo string
	if err := r.pool.QueryRow(r.ctx, `
		update delivery_pull_requests set attribution_head_repo = $3
		where repo = $1 and number = $2 returning attribution_head_repo`,
		parent.repo, parent.number, parent.repo).Scan(&storedAttributionRepo); err != nil || storedAttributionRepo != parent.repo {
		t.Fatalf("the legacy delivery row names %q, error %v; want %s", storedAttributionRepo, err, parent.repo)
	}

	checkCredits := func(p writerPull, want *string, wantChecked bool) {
		t.Helper()
		var head, delivery *string
		var checked bool
		if err := r.pool.QueryRow(r.ctx, `
			select h.issue_key, d.issue_key, d.attribution_checked_at is not null
			from pull_request_heads h join delivery_pull_requests d using (repo, number)
			where h.repo = $1 and h.number = $2`, p.repo, p.number).Scan(&head, &delivery, &checked); err != nil {
			t.Fatalf("read both rows for %s: %v", p.key(), err)
		}
		if checked != wantChecked {
			t.Errorf("%s checked by the stored pass = %t, want %t", p.key(), checked, wantChecked)
		}
		if !sameText(head, want) || !sameText(delivery, want) {
			t.Errorf("%s (checked = %t) has head credit %q and delivery credit %q, want %q on both rows",
				p.key(), checked, creditedTo(head), creditedTo(delivery), creditedTo(want))
		}
	}
	checkCredits(own, &ownIssue, false)
	checkCredits(parent, &r.issue, false)

	r.storedPass()

	checkCredits(parent, nil, true)
	checkCredits(own, &ownIssue, true)
	if reads := requests.Load() - before; reads != 0 {
		t.Errorf("the stored pass made %d GitHub requests, want none", reads)
	}
}

func TestAnAttributionInputReadRecordsADifferentHeadRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{repo: parentRepo, number: 1504, headRepo: forkRepo, headRef: "legion/" + r.issue, state: "closed"})
	r.storedPassRow(p, new(forkRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, &r.issue)
	r.storedCredits("before the input refresh", p, r.issue, r.issue)

	var observed atomic.Int64
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
		read := p
		read.headID = observed.Load()
		payload := read.json()
		payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
		mustEncode(t, w, payload)
	})
	readInputs := func(id int64) {
		t.Helper()
		observed.Store(id)
		if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set attribution_inputs_stale = true
			where repo = $1 and number = $2`, p.repo, p.number); err != nil {
			t.Fatal(err)
		}
		if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
			t.Fatal(err)
		}
		var stale bool
		if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale from delivery_pull_requests
			where repo = $1 and number = $2`, p.repo, p.number).Scan(&stale); err != nil || stale {
			t.Fatalf("the input refresh for ID %d left stale %v, error %v", id, stale, err)
		}
	}
	wantRefusal := func(want int64) {
		t.Helper()
		stored, err := storedHeadOf(r.ctx, r.pool, p.repo, p.number)
		if err != nil || stored.name != forkRepo || stored.id != writerForkID || stored.refusedID != want {
			t.Errorf("stored head has name %q, verified ID %d, refused ID %d, error %v; want %s, %d, %d",
				stored.name, stored.id, stored.refusedID, err, forkRepo, writerForkID, want)
		}
	}
	readInputs(writerOtherID)
	wantRefusal(writerOtherID)
	r.storedPass()
	r.storedCredits("after the input refresh saw a different ID", p, "", "")

	readInputs(0)
	wantRefusal(writerOtherID)
	r.storedPass()
	r.storedCredits("after the input refresh saw only the name", p, "", "")

	readInputs(writerForkID)
	wantRefusal(0)
	r.storedPass()
	r.storedCredits("after the input refresh saw the verified ID", p, r.issue, r.issue)
}

func TestTheAttributionRefreshKeepsTheInputsOfTheOriginalPullRequest(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	replacementIssue := seedHeadIssue(t, r.ctx, r.pool, 4)
	original := writerPull{repo: parentRepo, number: 1505, pullID: 82011, headRepo: forkRepo, title: "Draw it for " + r.issue,
		headRef: "legion/" + r.issue, commits: []string{"Original work\n\nDispatch: " + r.issue}}
	r.storedPassRow(original, new(forkRepo), writerSeed{
		headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: writerBaseID, issue: r.issue,
	}, &r.issue)
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set pull_request_id = $3, held_repository_id = $4 where repo = $1 and number = $2;
	`, original.repo, original.number, original.pullID, writerForkID); err != nil {
		t.Fatal(err)
	}
	if err := ForgetAttributionInputs(r.ctx, r.pool, original.repo, original.number); err != nil {
		t.Fatal(err)
	}

	replacement := r.serve(writerPull{repo: parentRepo, number: original.number, pullID: 82022,
		headRepo: forkRepo, headID: writerOtherID, headRef: "legion/" + replacementIssue,
		commits: []string{"Replacement work\n\nDispatch: " + replacementIssue}})
	var reads atomic.Int64
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", replacement.repo, replacement.number), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		payload := replacement.json()
		payload["base"].(map[string]any)["repo"] = repositoryJSON(parentRepo, writerBaseID+1)
		mustEncode(t, w, payload)
	})
	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("the refresh read the replacement pull request %d times, want 1", got)
	}
	r.storedPass()
	r.storedCredits("after reading the recreated pull request", original, r.issue, r.issue)

	// The read settles the row: its own inputs stand, it is not stale, and its title-only keys
	// (which the forget cleared) come from its stored title. A later pass, past any back-off, asks
	// GitHub nothing; the gone back-off would list it again each day, and each read would find the
	// replacement again.
	var branchKeys, trailerKeys, titleOnlyKeys []string
	var stale bool
	if err := r.pool.QueryRow(r.ctx, `
		select attribution_branch_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_inputs_stale
		from delivery_pull_requests where repo = $1 and number = $2`,
		original.repo, original.number).Scan(&branchKeys, &trailerKeys, &titleOnlyKeys, &stale); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(branchKeys, trailerKeys, titleOnlyKeys, stale) != fmt.Sprint([]string{r.issue}, []string{r.issue}, []string{r.issue}, false) {
		t.Errorf("the original pull has branch keys %v, commit trailer keys %v, title-only keys %v, stale %t, want [%s], [%s], [%s], false",
			branchKeys, trailerKeys, titleOnlyKeys, stale, r.issue, r.issue, r.issue)
	}
	if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
		where repo = $1 and number = $2 and attribution_retry_after is not null`, original.repo, original.number); err != nil {
		t.Fatal(err)
	}
	if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("a later refresh read the replacement pull request again: %d reads in all, want 1", got)
	}
}

// A read that begins while the head row holds no pull request id reads the number's answer and its
// commit list, as main does. Where another write stores the original's id during that read, the
// store refuses the answer under the row lock (errAnotherPullRequest), and the refresh stores the
// row's own inputs back at once, as for an answer its fetch refuses. A later pass, past any back-off,
// asks GitHub nothing; the gone back-off would read the number again, one read more than main's.
func TestTheAttributionRefreshSettlesARowWhoseIDAnotherWriteStoresDuringTheRead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	replacementIssue := seedHeadIssue(t, r.ctx, r.pool, 4)
	original := writerPull{repo: parentRepo, number: 1507, pullID: 82011, headRepo: forkRepo, title: "Draw it for " + r.issue,
		headRef: "legion/" + r.issue, commits: []string{"Original work\n\nDispatch: " + r.issue}}
	r.storedPassRow(original, new(forkRepo), writerSeed{
		headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: writerBaseID, issue: r.issue,
	}, &r.issue)
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set pull_request_id = null, held_repository_id = $3 where repo = $1 and number = $2;
	`, original.repo, original.number, writerForkID); err != nil {
		t.Fatal(err)
	}
	if err := ForgetAttributionInputs(r.ctx, r.pool, original.repo, original.number); err != nil {
		t.Fatal(err)
	}

	replacement := r.serve(writerPull{repo: parentRepo, number: original.number, pullID: 82022,
		headRepo: forkRepo, headID: writerOtherID, headRef: "legion/" + replacementIssue,
		commits: []string{"Replacement work\n\nDispatch: " + replacementIssue}})
	var reads atomic.Int64
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", replacement.repo, replacement.number), func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set pull_request_id = $3 where repo = $1 and number = $2`,
			original.repo, original.number, original.pullID); err != nil {
			t.Error(err)
		}
		payload := replacement.json()
		payload["base"].(map[string]any)["repo"] = repositoryJSON(parentRepo, writerBaseID+1)
		mustEncode(t, w, payload)
	})
	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("the refresh read the replacement pull request %d times, want 1", got)
	}
	r.storedPass()
	r.storedCredits("after the read that another write's id refused", original, r.issue, r.issue)

	var branchKeys, titleOnlyKeys []string
	var stale bool
	if err := r.pool.QueryRow(r.ctx, `
		select attribution_branch_keys, attribution_title_only_keys, attribution_inputs_stale
		from delivery_pull_requests where repo = $1 and number = $2`,
		original.repo, original.number).Scan(&branchKeys, &titleOnlyKeys, &stale); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(branchKeys, titleOnlyKeys, stale) != fmt.Sprint([]string{r.issue}, []string{r.issue}, false) {
		t.Errorf("the original pull has branch keys %v, title-only keys %v, stale %t, want [%s], [%s], false",
			branchKeys, titleOnlyKeys, stale, r.issue, r.issue)
	}
	if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set attribution_retry_after = now() - interval '1 second'
		where repo = $1 and number = $2 and attribution_retry_after is not null`, original.repo, original.number); err != nil {
		t.Fatal(err)
	}
	if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("a later refresh read the replacement pull request again: %d reads in all, want 1", got)
	}
}

// StoreAttributionInputs stores a read's inputs only on the row of the pull request the read got.
// The refresh above never reaches it with a replacement whose id the row held, since its fetch
// refuses one first (fetchAttributionFacts); this test holds the store's own guards. A replacement
// of the number, whose pull request id is another, is refused as another pull request
// (errAnotherPullRequest, a gone error), whether the row held the original's id when the read began
// or another write stored that id during the read. A row whose id is unknown, or whose id another
// write stored as the read's own, takes the inputs.
func TestTheStoreKeepsAReplacementsInputsOffTheOriginalPullRequest(t *testing.T) {
	t.Parallel()
	const original, replacement = 82011, 82022
	for _, tc := range []struct {
		name             string
		held, live, read int64
		refused          bool
	}{
		{name: "the row held the original's id", held: original, live: original, read: replacement, refused: true},
		{name: "another write stored the original's id during the read", live: original, read: replacement, refused: true},
		{name: "another write stored the read's own id during the read", live: original, read: original},
		{name: "the row's id is unknown", read: replacement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, true)
			other := seedHeadIssue(t, r.ctx, r.pool, 4)
			pull := writerPull{repo: parentRepo, number: 1506, headRepo: forkRepo, headRef: "legion/" + r.issue,
				commits: []string{"Original work\n\nDispatch: " + r.issue}}
			r.storedPassRow(pull, new(forkRepo), writerSeed{
				headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: writerBaseID, issue: r.issue,
			}, &r.issue)
			storeID := func(id int64) {
				t.Helper()
				if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set pull_request_id = nullif($3::bigint, 0) where repo = $1 and number = $2`,
					pull.repo, pull.number, id); err != nil {
					t.Fatal(err)
				}
			}
			storeID(tc.held)
			held, err := storedHeadOf(r.ctx, r.pool, pull.repo, pull.number)
			if err != nil {
				t.Fatal(err)
			}
			storeID(tc.live)
			var listed time.Time
			if err := r.pool.QueryRow(r.ctx, `select updated_at from delivery_pull_requests where repo = $1 and number = $2`,
				pull.repo, pull.number).Scan(&listed); err != nil {
				t.Fatal(err)
			}
			in := identityIn{rowKey: pull.repo, pullRepo: parentRepo, headName: forkRepo, headID: writerForkID,
				pullID: tc.read, stored: held, source: identityGitHubRead}
			err = StoreAttributionInputs(r.ctx, r.pool, pull.repo, pull.number, listed,
				AttributionInputs{BranchKeys: []string{other}, HeadRepo: new(forkRepo)}, nil, in)
			var branchKeys []string
			if scanErr := r.pool.QueryRow(r.ctx, `select attribution_branch_keys from delivery_pull_requests where repo = $1 and number = $2`,
				pull.repo, pull.number).Scan(&branchKeys); scanErr != nil {
				t.Fatal(scanErr)
			}
			stored := slices.Equal(branchKeys, []string{other})
			if tc.refused && (!errors.Is(err, errAnotherPullRequest) || stored) {
				t.Errorf("the store of pull request %d's inputs answered %v and left branch keys %v, want errAnotherPullRequest and the original's keys", tc.read, err, branchKeys)
			}
			if !tc.refused && (err != nil || !stored) {
				t.Errorf("the store of pull request %d's inputs answered %v and left branch keys %v, want them stored: [%s]", tc.read, err, branchKeys, other)
			}
		})
	}
}

// TestTheStoredPassJudgesAParentPullRequestByItsHeadRepository holds rows S1 to S4: the stored pass
// judges a parent's merged pull request by its head repository, and keeps the head row's issue where
// the head row holds the fork's id.
func TestTheStoredPassJudgesAParentPullRequestByItsHeadRepository(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	cases := []struct {
		row          string
		pull         writerPull
		seed         writerSeed
		want         string
		wantReason   bool
		deliveryWant string
	}{
		{"S1", writerPull{number: 501, headRef: "legion/" + r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, r.issue, false, r.issue},
		{"S2 control", writerPull{number: 502, headRef: "popup-fix", title: "Fix " + r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, "", true, ""},
		{"S3 no id", writerPull{number: 503, headRef: "legion/" + r.issue}, writerSeed{headRepo: forkRepo}, "", false, ""},
		{"S4 no id, control", writerPull{number: 504, headRef: "popup-fix", title: "Fix " + r.issue}, writerSeed{headRepo: forkRepo, issue: r.issue}, "", true, ""},
	}
	for index := range cases {
		cases[index].pull.repo = parentRepo
		r.storedPassRow(cases[index].pull, new(forkRepo), cases[index].seed, nil)
	}
	r.storedPass()
	for _, tc := range cases {
		r.storedCredits(tc.row, tc.pull, tc.want, tc.deliveryWant)
	}
	for _, event := range attributionEvents(t, r.ctx, r.pool, r.issue) {
		if event.Payload.Number == 503 {
			t.Errorf("S3: #503 has no verified head repository ID but appended a move")
		}
	}
	for _, event := range attributionEvents(t, r.ctx, r.pool, r.issue) {
		if event.Payload.Number == 502 && !strings.Contains(event.Payload.Reason, forkRepo) {
			t.Errorf("S2: the move of #502 gives the reason %q, want one that names the held fork %s", event.Payload.Reason, forkRepo)
		}
	}
}

// TestTheStoredPassKeepsVerifiedForkCreditWithAnUnknownProjectRepositoryID holds row S1 while the
// fork's project repository id is unknown: the stored pass alone keeps the verified fork's credit
// (the control, #1604), and a refresh of the parent's row, which pages no commit list and which no
// source it holds credits while the id is unknown, gives main's verdict: no issue, and no wait for
// the id (holdNone), so no read of the row follows once the id is recorded.
func TestTheStoredPassKeepsVerifiedForkCreditWithAnUnknownProjectRepositoryID(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, 0)
	p := r.serve(writerPull{number: 1603, headRepo: forkRepo, headID: writerForkID,
		headRef: "legion/" + r.issue, title: "Fix the popup", state: "closed"})
	seed := writerSeed{headRepo: forkRepo, headRepoID: writerForkID, pullRepoID: testRepositoryID(parentRepo), issue: r.issue}
	r.storedPassRow(p, &p.headRepo, seed, &r.issue)
	r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", p.repo, p.number), func(w http.ResponseWriter, _ *http.Request) {
		payload := p.json()
		payload["merged"], payload["merged_at"], payload["merge_commit_sha"] = true, writerReadAt, p.sha()
		mustEncode(t, w, payload)
	})
	control := p
	control.number = 1604
	r.storedPassRow(control, &control.headRepo, seed, &r.issue)
	r.storedCredits("S1 control before the stored pass with an unknown project repository ID", control, r.issue, r.issue)

	if err := r.refresh(p); err != nil {
		t.Fatalf("refresh S1 while the project repository ID is unknown: %v", err)
	}
	r.storedCredits("S1 after refresh with an unknown project repository ID", p, "", "")
	var rule int
	if err := r.pool.QueryRow(r.ctx, `select attribution_rule from pull_request_heads where repo = $1 and number = $2`, p.repo, p.number).Scan(&rule); err != nil {
		t.Fatalf("read the rule of %s: %v", p.key(), err)
	}
	if rule != AttributionRuleVersion {
		t.Errorf("S1 after refresh with an unknown project repository ID: rule %d, want %d (main's verdict, no wait for the id)", rule, AttributionRuleVersion)
	}

	r.storedPass()
	r.storedCredits("S1 after the stored pass with an unknown project repository ID", p, "", "")
	r.storedCredits("S1 control after the stored pass alone with an unknown project repository ID", control, r.issue, r.issue)

	seedProjectRepositoryID(t, r.ctx, r.pool, deliveryProject, forkRepo, writerOtherID)
	due, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list heads after recording a project repository ID: %v", err)
	}
	for _, head := range due {
		if head.Repo == p.repo && head.Number == p.number {
			t.Errorf("S1: recording a project repository ID offered %s to a read, want none: it waited for no id", p.key())
		}
	}
	if err := r.refresh(p); err != nil {
		t.Fatalf("refresh S1 after recording a different project repository ID: %v", err)
	}
	r.storedCredits("S1 after refresh with a different project repository ID", p, "", "")

	r.storedPass()
	r.storedCredits("S1 after the stored pass with a different project repository ID", p, "", "")
	r.storedCredits("S1 control after the stored pass alone with a different project repository ID", control, "", "")
}

// TestTheStoredPassMovesNothingForAnUnknownHeadRepository is row S5: a delivery row naming another
// head repository than its head row, with no id to tell a rename, moves nothing on the head row; the
// delivery row follows the head row's issue.
func TestTheStoredPassMovesNothingForAnUnknownHeadRepository(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 505, headRef: "popup-fix", title: "Fix the popup"}
	r.storedPassRow(p, new(writerRenamed), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, nil)
	moves := len(attributionEvents(t, r.ctx, r.pool, r.issue))
	r.storedPass()
	r.storedCredits("S5", p, r.issue, r.issue)
	if after := len(attributionEvents(t, r.ctx, r.pool, r.issue)); after != moves {
		t.Errorf("S5: the stored pass appended %d moves, want none", after-moves)
	}
	var stale bool
	if err := r.pool.QueryRow(r.ctx, `select attribution_inputs_stale from delivery_pull_requests where repo = $1 and number = $2`,
		p.repo, p.number).Scan(&stale); err != nil || stale {
		t.Errorf("S5: the delivery row's inputs are stale %v (%v), want not stale", stale, err)
	}
}

func TestTheStoredPassOfADeletedForkHoldsTheStoredHead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	cases := []struct {
		row  string
		pull writerPull
		seed writerSeed
		want string
	}{
		{"S6", writerPull{number: 506, headRef: "legion/" + r.issue}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, r.issue},
		{"S6 control", writerPull{number: 507, headRef: "popup-fix"}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, ""},
		{"S7", writerPull{number: 508, headRef: "legion/" + r.issue}, writerSeed{headRepo: forkRepo}, ""},
		{"S7 control", writerPull{number: 509, headRef: "popup-fix"}, writerSeed{headRepo: forkRepo, issue: r.issue}, ""},
		{"nothing recorded (S8)", writerPull{number: 510, headRef: "legion/" + r.issue}, writerSeed{issue: r.issue}, ""},
	}
	for index := range cases {
		cases[index].pull.repo = parentRepo
		r.storedPassRow(cases[index].pull, new(""), cases[index].seed, nil)
	}
	r.storedPass()
	for _, tc := range cases {
		r.storedCredits(tc.row, tc.pull, tc.want, tc.want)
	}
}

// TestTheStoredPassReadsAGoneForkRowByItsHeadRow is row S11: a delivery row that names its own
// repository, as goneHeadRepository of the release before stored it, beside a head row that records
// a fork, is judged by the head row's fork.
func TestTheStoredPassReadsAGoneForkRowByItsHeadRow(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	withID := writerPull{repo: parentRepo, number: 511, headRef: "legion/" + r.issue}
	noID := writerPull{repo: parentRepo, number: 512, headRef: "legion/" + r.issue}
	control := writerPull{repo: parentRepo, number: 513, headRef: "popup-fix"}
	r.storedPassRow(withID, new(parentRepo), writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, nil)
	r.storedPassRow(noID, new(parentRepo), writerSeed{headRepo: forkRepo}, nil)
	r.storedPassRow(control, new(parentRepo), writerSeed{headRepo: forkRepo, issue: r.issue}, nil)
	r.storedPass()
	r.storedCredits("S11, the head row holds the id", withID, r.issue, r.issue)
	r.storedCredits("S11, no id", noID, "", "")
	r.storedCredits("S11, control", control, "", "")
}

// TestTheGoneHeadRepositoryIsTheHeadRowsHeadRepository is red-team finding 2: where GitHub answers a
// pull request gone, the delivery row's head repository is the head row's recorded fork, not the
// row's own repository. Controls: a head row with nothing recorded keeps today's answer, and a head
// row that credits nobody stores none, as main's gone read does (TestAGoneRowStoredBeforeTheMigrationIsReadOnce).
func TestTheGoneHeadRepositoryIsTheHeadRowsHeadRepository(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	for _, tc := range []struct {
		pull writerPull
		seed writerSeed
		want string
	}{
		{writerPull{repo: parentRepo, number: 521}, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue}, forkRepo},
		{writerPull{repo: parentRepo, number: 522}, writerSeed{readVia: forkRepo, issue: r.issue}, forkRepo},
		{writerPull{repo: parentRepo, number: 523}, writerSeed{issue: r.issue}, parentRepo},
		{writerPull{repo: parentRepo, number: 524}, writerSeed{headRepo: forkRepo}, ""},
	} {
		r.seed(tc.pull, tc.seed)
		got, err := goneHeadRepository(r.ctx, r.pool, tc.pull.repo, tc.pull.number)
		if err != nil || got != tc.want {
			t.Errorf("goneHeadRepository(%s) = %q, %v; want %q", tc.pull.key(), got, err, tc.want)
		}
	}
}

// TestAParentWriteEndsTheForksCommitPullHold is red-team finding 10: a write of a parent's row at a
// fork's commit ends the fork's hold of that commit. Control: another repository's hold stays.
func TestAParentWriteEndsTheForksCommitPullHold(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := r.serve(writerPull{number: 531, headRepo: forkRepo, headID: writerForkID, headRef: "legion/" + r.issue, title: "Fix the popup"})
	for _, repo := range []string{forkRepo, "acme/third"} {
		if _, err := r.pool.Exec(r.ctx, `
			insert into commit_pull_reads (repo, sha, not_before) values ($1, $2, now() + interval '1 hour')`, repo, p.sha()); err != nil {
			t.Fatalf("hold %s at %s: %v", repo, p.sha(), err)
		}
	}
	if err := r.refresh(p); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]int{forkRepo: 0, "acme/third": 1} {
		var held int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`, repo, p.sha()).Scan(&held); err != nil || held != want {
			t.Errorf("%s holds %d reads of %s after the parent's write (%v), want %d", repo, held, p.sha(), err, want)
		}
	}
}

// TestTheMoveIntoASurvivorThatCreditsNobodyRecordsNoMove keeps the dropped row's credit
// until the surviving parent row has been read again.
func TestTheMoveIntoASurvivorThatCreditsNobodyRecordsNoMove(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, false)
	const number = 541
	readAt, err := time.Parse(time.RFC3339, writerStoredAt)
	if err != nil {
		t.Fatal(err)
	}
	survivor := writerPull{repo: parentRepo, number: number, headRepo: forkRepo, headID: writerForkID,
		headRef: "legion/work", title: "The work", commits: []string{"Do the work"}}
	storeForkKeyedRow(t, r.ctx, r.pool, number, survivor.url(), "open", r.issue, readAt)
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set head_sha = $3, title = $4, attribution_source = 'title_body'
		where repo = $1 and number = $2`, forkRepo, number, survivor.sha(), r.issue+": The work"); err != nil {
		t.Fatalf("store the fork-keyed row's old title: %v", err)
	}
	r.seed(survivor, writerSeed{headRepo: forkRepo, headRepoID: writerForkID})
	r.serve(survivor)
	client, sent := recordedClient(t, r.fake)
	reconcile := NewReconcile(r.pool, client, events.NewBroker(), NewAttributor())
	if err := reconcile.ReadParentPullRequests(r.ctx, readAt.Add(time.Second)); err != nil {
		t.Fatalf("the parent pass with a freshly checked survivor: %v", err)
	}
	want := []string{
		"GET /repos/" + parentRepo + "/installation",
		"GET /repos/" + forkRepo + "/installation",
		"POST /app/installations/1/access_tokens",
		fmt.Sprintf("GET /repos/%s/pulls/%d", parentRepo, number),
		"GET /repos/" + forkRepo,
	}
	if got := sent(); !slices.Equal(got, want) {
		t.Errorf("the parent pass sent %q, want only the requests for the move guard %q", got, want)
	}
	if after := len(attributionEvents(t, r.ctx, r.pool, r.issue)); after != 0 {
		t.Errorf("the move recorded %d attribution events, want zero before refresh", after)
	}
	row, held := readParentRow(t, r.ctx, r.pool, parentRepo, number)
	if !held || row.checkedAt == nil || !row.checkedAt.Equal(readAt) || creditedTo(row.issueKey) != r.issue ||
		row.source != string(sourceTitleBody) || row.readViaText() != forkRepo {
		t.Errorf("after the move, %s = %+v (held %t), want checked at %s and credited to %s from the old title, read via %s",
			survivor.key(), row, held, readAt, r.issue, forkRepo)
	}
	if r.row(forkRepo, number).found {
		t.Error("the fork-keyed row is still stored")
	}

	due, err := listDueParentPullRequests(r.ctx, r.pool, readAt.Add(ParentPullRequestReadEvery-time.Second), ParentPullRequestReadEvery, ParentPullRequestBatch)
	if err != nil || len(due) != 0 {
		t.Fatalf("parent heads due immediately after the move = %+v, %v; want none", due, err)
	}
	due, err = listDueParentPullRequests(r.ctx, r.pool, readAt.Add(ParentPullRequestReadEvery), ParentPullRequestReadEvery, ParentPullRequestBatch)
	if err != nil || len(due) != 1 || due[0].Repo != parentRepo || due[0].Number != number {
		t.Fatalf("parent heads due at the next read period = %+v, %v; want only %s", due, err, survivor.key())
	}
	if err := r.refresh(survivor); err != nil {
		t.Fatalf("refresh the surviving parent row: %v", err)
	}
	r.check("after refresh of the survivor", survivor, writerWant{
		headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, commits: 1,
	})
	history := attributionEvents(t, r.ctx, r.pool, r.issue)
	if len(history) != 1 {
		t.Fatalf("the refresh left %d attribution events, want one loss of %s", len(history), r.issue)
	}
	loss := history[0].Payload
	if loss.Repo != parentRepo || loss.Number != number || loss.URL != survivor.url() ||
		creditedTo(loss.From) != r.issue || loss.To != nil || loss.Source != string(sourceNone) {
		t.Errorf("after refresh, attribution event = %+v; want %s losing %s", loss, r.issue, survivor.key())
	}
}

// TestAHeadRepositoryChangeOwesTheIssuesCheckStates is red-team finding 8: a change of a row's
// head_repo owes its issue's check states. Control: an update of its title owes nothing.
func TestAHeadRepositoryChangeOwesTheIssuesCheckStates(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 551, headRef: "legion/" + r.issue}
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	owed := func() int {
		var count int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from check_states_owed where issue_key = $1`, r.issue).Scan(&count); err != nil {
			t.Fatalf("count the check states owed: %v", err)
		}
		return count
	}
	if _, err := r.pool.Exec(r.ctx, `delete from check_states_owed where issue_key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set title = 'another title' where repo = $1 and number = $2`, p.repo, p.number); err != nil {
		t.Fatal(err)
	}
	if got := owed(); got != 0 {
		t.Fatalf("control: a title update owes %d check states of %s, want none", got, r.issue)
	}
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set head_repo = $3 where repo = $1 and number = $2`, p.repo, p.number, writerRenamed); err != nil {
		t.Fatal(err)
	}
	if got := owed(); got == 0 {
		t.Fatalf("a head_repo change owes no check state of %s, want its issue owed", r.issue)
	}
}

// TestAForkHeadWithNoClaimIsNotInRepo is red-team finding 1: pull_request_head_in_repo answers false
// for a row Dispatch records as a fork's head, with no claim and no window fact. Control: a row of
// the repository's own head answers true.
func TestAForkHeadWithNoClaimIsNotInRepo(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	fork := writerPull{repo: parentRepo, number: 561, headRef: "fix"}
	r.seed(fork, writerSeed{headRepo: forkRepo, headRepoID: writerForkID})
	legacy := writerPull{repo: parentRepo, number: 562, headRef: "fix"}
	r.seed(legacy, writerSeed{readVia: forkRepo})
	own := writerPull{repo: parentRepo, number: 563, headRef: "fix"}
	r.seed(own, writerSeed{headRepo: parentRepo})
	for _, tc := range []struct {
		pull writerPull
		want bool
	}{{fork, false}, {legacy, false}, {own, true}} {
		var inRepo bool
		if err := r.pool.QueryRow(r.ctx, `select pull_request_head_in_repo($1, $2)`, tc.pull.repo, tc.pull.number).Scan(&inRepo); err != nil || inRepo != tc.want {
			t.Errorf("pull_request_head_in_repo(%s) = %v (%v), want %v", tc.pull.key(), inRepo, err, tc.want)
		}
	}
}

// TestAParentRowIsStoredAtItsHeadRepositorysCommit: HeadStoredAt of the fork at its commit reaches
// an installed parent's row stored under the parent: a row whose attribution is incomplete and
// credits no issue is unattributed for the issue asking, so the results read reads the fork's
// commit through past it, though no parent's row counts as stored there. Control: another
// repository finds none.
func TestAParentRowIsStoredAtItsHeadRepositorysCommit(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 571, headRef: "fix"}
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID})
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set attribution_complete = false where repo = $1 and number = $2`, p.repo, p.number); err != nil {
		t.Fatalf("leave the attribution of %s incomplete: %v", p.key(), err)
	}
	if stored, unattributed, err := HeadStoredAt(r.ctx, r.pool, forkRepo, p.sha(), r.issue, HeadAnswers{}); err != nil || stored || !unattributed {
		t.Errorf("HeadStoredAt(%s, %s) asked for %s = %t, %t, %v; want #571's row unattributed and nothing stored",
			forkRepo, p.sha(), r.issue, stored, unattributed, err)
	}
	if stored, unattributed, err := HeadStoredAt(r.ctx, r.pool, "acme/other", p.sha(), r.issue, HeadAnswers{}); err != nil || stored || unattributed {
		t.Errorf("control: HeadStoredAt(acme/other, %s) = %t, %t, %v; want none", p.sha(), stored, unattributed, err)
	}
}

// TestAParentRowIsStoredAtItsHeadRepositorysCommitForNoIssue is finding 7 of the review of 3f81c926
// and blocker 3 of the review of e0b41e8b: HeadStoredAt of the fork at its commit counts no parent's
// row whose head is that commit as stored, whatever issue the row credits. A complete parent row, of
// an uninstalled parent (read_via the fork) or an installed one, stored or laid by a read-only
// caller's request, says nothing of the fork's own pull requests at that commit, not even to the
// issue it credits: where the row applies to that issue's check, the results read stands at it and
// asks HeadStoredAt nothing (api/results_comparison.go, resultBasisAt before each read through), and
// where it does not, the read reads the fork's commit as it does where no row heads it.
//
// Controls: under the parent's own key HeadStoredAt finds each parent row, stored or laid, so the
// rows the fork's lookup passes over are there, complete and open; and a row of the fork's own
// credited to another issue still counts, whatever issue asks.
//
// Mutants: HeadStoredAt counts a parent's row whose head is the fork's commit whatever issue it
// credits (M-ParentRowOfAnyIssue), or where it credits the issue asking (M-ParentRowOfItsIssue,
// e0b41e8b's headStoredAtQuery); it counts the fork's own row only for the issue that row credits,
// so the fork's own row stops holding the read off (M-OwnRowOnlyForItsIssue, which the last case
// catches).
func TestAParentRowIsStoredAtItsHeadRepositorysCommitForNoIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	uninstalled := writerPull{repo: parentRepo, number: 572, headRef: "fix"}
	r.seed(uninstalled, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, readVia: forkRepo, issue: writerOmpIssue})
	installed := writerPull{repo: parentRepo, number: 573, headRef: "fix"}
	r.seed(installed, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: writerOmpIssue})
	own := writerPull{repo: forkRepo, number: 574, headRef: "fix"}
	r.seed(own, writerSeed{issue: writerOmpIssue})
	laid := writerPull{repo: parentRepo, number: 575, headRef: "fix"}
	answer := timed(credited(foldHead(parentRepo, laid.number, laid.sha()), writerOmpIssue), at(1), read(1))
	answer.HeadRepo, answer.HeadRepoID, answer.ReadVia = forkRepo, writerForkID, forkRepo
	var answers HeadAnswers
	answers.Add(CommitPulls{Heads: []PullRequestHead{answer}})
	for _, tc := range []struct {
		name    string
		pull    writerPull
		answers HeadAnswers
		want    bool
	}{
		{"an uninstalled parent's stored row", uninstalled, HeadAnswers{}, false},
		{"an installed parent's stored row", installed, HeadAnswers{}, false},
		{"a parent's row a read-only caller's request laid", laid, answers, false},
		{"the fork's own stored row", own, HeadAnswers{}, true},
	} {
		if stored, _, err := HeadStoredAt(r.ctx, r.pool, tc.pull.repo, tc.pull.sha(), writerOmpIssue, tc.answers); err != nil || !stored {
			t.Errorf("control: %s: HeadStoredAt(%s, %s) asked for %s = %t, %v; want %s under its own key",
				tc.name, tc.pull.repo, tc.pull.sha(), writerOmpIssue, stored, err, tc.pull.key())
		}
		for _, issue := range []string{writerOmpIssue, r.issue} {
			stored, unattributed, err := HeadStoredAt(r.ctx, r.pool, forkRepo, tc.pull.sha(), issue, tc.answers)
			if err != nil || stored != tc.want || unattributed {
				t.Errorf("%s: HeadStoredAt(%s, %s) asked for %s = %t, %t, %v; want stored %t and nothing unattributed: %s credits %s",
					tc.name, forkRepo, tc.pull.sha(), issue, stored, unattributed, err, tc.want, tc.pull.key(), writerOmpIssue)
			}
		}
	}
}

func TestTheMoveTakesAnInstalledParentsRowFromTheForkKey(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 3)
	readAt := time.Now().Add(-time.Hour)
	storeForkKeyedRow(t, ctx, pool, 35, parentURL(35), "open", issue, readAt)
	storeMatchingParentMoveHead(t, ctx, pool, 35, readAt)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	client, sent := recordedClient(t, fake)
	reconcile := NewReconcile(pool, client, events.NewBroker(), NewAttributor())
	moved, _, err := reconcile.moveParentPullRequests(ctx)
	if err != nil || moved != 1 {
		t.Fatalf("the move answered %d, %v; want 1", moved, err)
	}
	want := "GET /repos/" + parentRepo + "/installation"
	if requests := sent(); len(requests) != 1 || requests[0] != want {
		t.Errorf("the move asked GitHub %q, want only %q", requests, want)
	}
	row, held := readParentRow(t, ctx, pool, parentRepo, 35)
	if !held || row.readVia != nil || creditedTo(row.issueKey) != issue {
		t.Fatalf("(%s, 35) = %+v (held %v), want no read_via and %s", parentRepo, row, held, issue)
	}
	var headRepo *string
	var headRepoID *int64
	if err := pool.QueryRow(ctx, `select head_repo, head_repo_id from pull_request_heads where repo = $1 and number = 35`, parentRepo).Scan(&headRepo, &headRepoID); err != nil ||
		headRepo == nil || *headRepo != forkRepo || headRepoID == nil || *headRepoID != writerForkID {
		t.Fatalf("(%s, 35) holds head_repo %v, head_repo_id %v (%v); want %s, %d", parentRepo, headRepo, headRepoID, err, forkRepo, writerForkID)
	}
	if _, held := readParentRow(t, ctx, pool, forkRepo, 35); held {
		t.Fatal("a row is still stored under the fork")
	}
}

// TestTheFirstUniformPassOwesTheParentRowsIssues: the first parent pull requests pass of a process
// that finds the fleet serving one build owes each open row with a read_via once. Control: a fleet of
// two builds owes nothing.
func TestTheFirstUniformPassOwesTheParentRowsIssues(t *testing.T) {
	t.Parallel()
	for _, uniform := range []bool{true, false} {
		t.Run(fmt.Sprintf("uniform %v", uniform), func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t, false)
			p := writerPull{repo: parentRepo, number: 581, headRef: "legion/" + r.issue}
			r.seed(p, writerSeed{readVia: forkRepo, issue: r.issue})
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			if !uniform {
				registerLiveProcess(t, r.ctx, r.pool, "another-build")
			}
			owed := func() int {
				var count int
				if err := r.pool.QueryRow(r.ctx, `select count(*) from check_states_owed where issue_key = $1`, r.issue).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			for pass := range 2 {
				if _, err := r.pool.Exec(r.ctx, `delete from check_states_owed where issue_key = $1`, r.issue); err != nil {
					t.Fatal(err)
				}
				if err := reconcile.ReadParentPullRequests(r.ctx, time.Now().Add(-2*time.Hour)); err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
				want := 0
				if uniform && pass == 0 {
					want = 1
				}
				if got := owed(); (got > 0) != (want > 0) {
					t.Errorf("pass %d owes %d check states of %s, want %d", pass, got, r.issue, want)
				}
			}
		})
	}
}

// TestAForksCIMapChangeOwesTheParentPullRequestsIssue: a change of the fork's CI map owes the issue of
// an open parent row whose head is the fork. Control: a map of another repository owes nothing.
func TestAForksCIMapChangeOwesTheParentPullRequestsIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 591, headRef: "fix"}
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	owedAfter := func(repo string) int {
		if _, err := r.pool.Exec(r.ctx, `delete from check_states_owed where issue_key = $1`, r.issue); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.ctx, `
			with version as (
				insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values (lower($1), 'c1', 'b1', '{}'::jsonb) returning id
			)
			insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			select lower($1), version.id, 'c1', nextval('ci_check_map_read_seq') from version`, repo); err != nil {
			t.Fatalf("write the CI map of %s: %v", repo, err)
		}
		var count int
		if err := r.pool.QueryRow(r.ctx, `select count(*) from check_states_owed where issue_key = $1`, r.issue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := owedAfter("acme/third"); got != 0 {
		t.Fatalf("control: acme/third's map owes %d check states of %s, want none", got, r.issue)
	}
	if got := owedAfter(forkRepo); got == 0 {
		t.Fatalf("the fork's map owes no check state of %s, want it owed", r.issue)
	}
}

// TestTheForksCIRepairNeedsListAParentsHead: ci_repair_needs lists the fork's record at an open
// parent row's head. Control: a row with no head repository lists only its own key.
func TestTheForksCIRepairNeedsListAParentsHead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	p := writerPull{repo: parentRepo, number: 592, headRef: "fix"}
	r.seed(p, writerSeed{headRepo: forkRepo, headRepoID: writerForkID, issue: r.issue})
	control := writerPull{repo: parentRepo, number: 593, headRef: "fix"}
	r.seed(control, writerSeed{issue: r.issue})
	marked := time.Now().Add(-time.Hour)
	for _, sha := range []string{p.sha(), control.sha()} {
		if _, err := r.pool.Exec(r.ctx, `
			insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
				last_message_at, stream_seq, stream_epoch, delivery) values ($1, 7, $2, 'ci/marked', true, $3, $3, $3, 1, 1, 'marker')`,
			forkRepo, sha, marked); err != nil {
			t.Fatalf("mark the fork's status at %s: %v", sha, err)
		}
	}
	listed := func(repo, sha string) bool {
		var found bool
		if err := r.pool.QueryRow(r.ctx, `select exists (select from ci_repair_needs where lower(repo) = lower($1) and head_sha = $2 and need = 5)`, repo, sha).Scan(&found); err != nil {
			t.Fatalf("read ci_repair_needs: %v", err)
		}
		return found
	}
	if !listed(forkRepo, p.sha()) {
		t.Errorf("ci_repair_needs lists no (%s, %s), want the fork's record at the parent's head", forkRepo, p.sha())
	}
	if listed(forkRepo, control.sha()) {
		t.Errorf("control: ci_repair_needs lists (%s, %s), a row whose head is its own", forkRepo, control.sha())
	}
}

// TestAForkBranchIsNoLandingOfTheParentsBranch: a merged parent row whose head branch is the fork's
// is no landing of the parent's branch of the same name. Control: the parent's own merged row is.
func TestAForkBranchIsNoLandingOfTheParentsBranch(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t, true)
	fork := writerPull{repo: parentRepo, number: 594, headRef: "release"}
	r.seed(fork, writerSeed{headRepo: forkRepo, headRepoID: writerForkID})
	own := writerPull{repo: parentRepo, number: 595, headRef: "release"}
	r.seed(own, writerSeed{headRepo: parentRepo})
	if _, err := r.pool.Exec(r.ctx, `
		update pull_request_heads set state = 'merged', merged_at = now(), merge_commit_sha = repeat('a', 40)
		where repo = $1 and number in (594, 595)`, parentRepo); err != nil {
		t.Fatal(err)
	}
	landed, err := LandingOf(r.ctx, r.pool, store.RepositoryWalk{Source: parentRepo}, "release", HeadAnswers{})
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	for _, merged := range landed {
		numbers = append(numbers, merged.Number)
	}
	if fmt.Sprint(numbers) != "[595]" {
		t.Errorf("LandingOf(%s, release) = %v, want [595]: the fork's branch of the same name is no landing", parentRepo, numbers)
	}
}
