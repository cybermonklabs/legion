package verification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	wRepo  = mergewindowtest.Repo
	wApp   = int64(1)
	head1  = "1111111111111111111111111111111111111111"
	head2  = "2222222222222222222222222222222222222222"
	head3  = "3333333333333333333333333333333333333333"
	issue1 = "ACME-1"
	issue2 = "ACME-2"
	issue3 = "ACME-3"
	hidden = "PRIV-1"
)

var owner = model.Actor{Kind: "user", ID: "owner@example.com"}

type writerReader struct {
	mu      sync.Mutex
	steps   map[string][]workflowstore.StepRead
	checks  map[string][]Check
	fail    map[string]error
	reads   int
	onRead  map[int]func()
	base    *Base
	carries map[conflicts.ForwardMergePair]CarryAnswer
}

func newWriterReader() *writerReader {
	return &writerReader{steps: map[string][]workflowstore.StepRead{}, checks: map[string][]Check{}, fail: map[string]error{}, onRead: map[int]func(){}}
}

func pullKey(issue string, number int) string { return fmt.Sprintf("%s#%d", issue, number) }

func (r *writerReader) pass(issue string, number int, head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[pullKey(issue, number)] = []Check{agentPass("k1", head)}
	r.accept(issue, number, head)
}

func (r *writerReader) failCheck(issue string, number int, head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[pullKey(issue, number)] = []Check{{ID: "k1", State: "no", Reason: "failed"}}
	r.accept(issue, number, head)
}

func (r *writerReader) addCheck(issue string, number int, head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := pullKey(issue, number)
	r.checks[key] = append(r.checks[key], agentPass("k2", head))
}

func (r *writerReader) accept(issue string, number int, head string) {
	steps := slices.DeleteFunc(r.steps[issue], func(step workflowstore.StepRead) bool {
		return step.PullRequest != nil && step.PullRequest.Number == number
	})
	r.steps[issue] = append(steps, workflowstore.StepRead{Step: workflowstore.Step{
		ID: fmt.Sprintf("accept-%d", number), Kind: workflowstore.StepKindStep, Role: workflowstore.RoleAcceptance, Generation: 1,
		PullRequest: &workflowstore.StepPullRequest{Repo: wRepo, Number: number}, Result: workflowstore.ResultPassed,
		EndCommit: head, MadeBy: owner}})
}

func (r *writerReader) read(issue string) error {
	r.reads++
	if change := r.onRead[r.reads]; change != nil {
		delete(r.onRead, r.reads)
		change()
	}
	return r.fail[issue]
}

func (r *writerReader) DesignGateOpen(context.Context, string) (bool, error) { return true, nil }

func (r *writerReader) Checks(_ context.Context, issue string, pr PR) ([]Check, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.checks[pullKey(issue, pr.Number)]), nil
}

func (r *writerReader) Steps(_ context.Context, issue string) ([]workflowstore.StepRead, error) {
	r.mu.Lock()
	err := r.read(issue)
	steps := slices.Clone(r.steps[issue])
	r.mu.Unlock()
	return steps, err
}

func (r *writerReader) LegionPR(_ context.Context, issue string, pr PR, steps []workflowstore.StepRead) (bool, error) {
	return workflowstore.LegionPROf(steps, issue, pr.Repo, pr.Number, pr.HeadRef), nil
}

func (r *writerReader) Attestations(context.Context, string) ([]workflowstore.Attestation, error) {
	return nil, nil
}

func (r *writerReader) TaskWorkflow(context.Context, string) (*workflowstore.TaskWorkflow, error) {
	return &workflowstore.TaskWorkflow{}, nil
}

// CarryBase answers r.base, or no base where a test sets none: each of the writer's pull requests
// then passes at its head, so its decision reads no carry, and a record at an earlier head counts
// nothing.
func (r *writerReader) CarryBase(context.Context, PR) (Base, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.base != nil {
		return *r.base, nil
	}
	return Base{Unread: "the writer's test reads no base"}, nil
}

func (r *writerReader) Carries(_ context.Context, _, _ string, pairs []conflicts.ForwardMergePair) (map[conflicts.ForwardMergePair]CarryAnswer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers := make(map[conflicts.ForwardMergePair]CarryAnswer, len(pairs))
	for _, pair := range pairs {
		if answer, ok := r.carries[pair]; ok {
			answers[pair] = answer
		}
	}
	return answers, nil
}

type recordingPublisher struct {
	mu                     sync.Mutex
	real                   *mergewindow.CheckPublisher
	batches                [][]mergewindow.HeadPost
	before                 func(ctx context.Context, lease *pgxpool.Conn)
	completeWithoutWriting bool
}

func (p *recordingPublisher) Publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error) {
	p.mu.Lock()
	p.batches = append(p.batches, slices.Clone(posts))
	before := p.before
	p.mu.Unlock()
	if before != nil {
		before(ctx, lease)
	}
	if p.completeWithoutWriting {
		return mergewindow.PublishOutcome{Complete: true}, nil
	}
	return p.real.Publish(ctx, lease, repo, posts)
}

func (p *recordingPublisher) handed() []mergewindow.HeadPost {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []mergewindow.HeadPost
	for _, batch := range p.batches {
		all = append(all, batch...)
	}
	return all
}

type writerRig struct {
	t         *testing.T
	db        *store.Store
	github    *mergewindowtest.GitHub
	clock     *clocktest.Fake
	reader    *writerReader
	publisher *recordingPublisher
	writer    *Writer
	logs      *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newWriterRig(t *testing.T) *writerRig {
	t.Helper()
	db := storetest.Open(t)
	github, client := mergewindowtest.NewPublicationGitHub(t)
	c := clocktest.Held()
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	publisher := &recordingPublisher{real: &mergewindow.CheckPublisher{Pool: db.Pool, GitHub: client, CheckName: "Dispatch verification",
		Tables: mergewindow.CheckRunTables, Log: log, Clock: c}}
	reader := newWriterReader()
	r := &writerRig{t: t, db: db, github: github, clock: c, reader: reader, publisher: publisher, logs: logs,
		writer: &Writer{AppID: wApp, Reader: reader, Publisher: publisher, Repos: RepoEntries{{Repo: wRepo, Project: "ACME"}}, Log: log, Clock: c}}
	r.exec(`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	r.exec(`insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private')`)
	for _, key := range []string{issue1, issue2, issue3, hidden} {
		project, _, _ := strings.Cut(key, "-")
		r.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, $2, (select count(*) + 1 from issues where project_key = $2), $1, 'todo', '{"kind":"system","id":"test"}', $1)`, key, project)
	}
	return r
}

func (r *writerRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(r.t.Context(), query, args...); err != nil {
		r.t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
	}
}

func (r *writerRig) pull(number int, head, issue string) {
	r.t.Helper()
	var key *string
	if issue != "" {
		key = &issue
	}
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ($1, $2, $3, $4, 'main', 'open', $5)`, wRepo, number, head, fmt.Sprintf("feature/%d", number), key)
}

func (r *writerRig) claim(number int, inRepo bool) {
	r.t.Helper()
	r.exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
		select repo, number, head_sha, '', $3 from pull_request_heads where repo = $1 and number = $2
		on conflict (repo, number) do update set head_in_repo = excluded.head_in_repo`, wRepo, number, inRepo)
}

func (r *writerRig) clearMarks() { r.t.Helper(); r.exec(`delete from verification_owed`) }

func (r *writerRig) owe(issue string) { r.t.Helper(); r.exec(`select verification_owe($1)`, issue) }

func (r *writerRig) round() bool {
	r.t.Helper()
	return r.roundOf(r.writer)
}

func (r *writerRig) roundOf(w *Writer) bool {
	r.t.Helper()
	ctx := r.t.Context()
	lease, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer lease.Release()
	more, err := w.round(ctx, lease)
	if err != nil {
		r.t.Fatalf("round: %v", err)
	}
	return more
}

func (r *writerRig) catchUp(w *Writer) {
	r.t.Helper()
	ctx := r.t.Context()
	lease, err := r.db.Pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer lease.Release()
	if err := w.catchUp(ctx, lease); err != nil {
		r.t.Fatalf("catch up: %v", err)
	}
}

func (r *writerRig) scope(app int64, repos ...string) {
	r.t.Helper()
	r.exec(`insert into verification_writer_scope (app_id, repos) values ($1, $2::text[])
		on conflict (id) do update set app_id = excluded.app_id, repos = excluded.repos`, app, repos)
}

func (r *writerRig) runs() map[string]mergewindowtest.PostedCheckRun {
	runs := map[string]mergewindowtest.PostedCheckRun{}
	for _, posted := range r.github.Posted() {
		if posted.Conclusion == "" {
			posted.Conclusion = runs[posted.Head].Conclusion
		}
		runs[posted.Head] = posted
	}
	return runs
}

func (r *writerRig) conclusion(head string) string {
	r.t.Helper()
	run, ok := r.runs()[head]
	if !ok {
		return ""
	}
	return run.Conclusion
}

func (r *writerRig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.db.Pool.QueryRow(r.t.Context(), query, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (r *writerRig) decisions() int {
	return r.count(`select count(*) from verification_decisions`)
}
func (r *writerRig) decisionRevision(number int, head string) int64 {
	r.t.Helper()
	var revision int64
	if err := r.db.Pool.QueryRow(r.t.Context(), `select coalesce(max(revision), 0) from verification_decisions where number = $1 and head_sha = $2`,
		number, head).Scan(&revision); err != nil {
		r.t.Fatal(err)
	}
	return revision
}

func (r *writerRig) marks(issue string) int {
	return r.count(`select count(*) from verification_owed where issue_key = $1`, issue)
}

func TestTheWriterPostsTheDecisionOfEachOpenPullRequestOfAnOwedIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head2, issue1)
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ($1, 3, $2, 'feature/3', 'main', 'closed', $3)`, wRepo, head3, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue1, 2, head2)
	r.reader.pass(issue1, 3, head3)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run at #1's head = %q, want success", got)
	}
	if got := r.conclusion(head2); got != "failure" {
		t.Fatalf("run at #2's head = %q, want failure", got)
	}
	if got := r.conclusion(head3); got != "" {
		t.Fatalf("the closed #3 got a run %q, want none", got)
	}
	if n := r.decisions(); n != 2 {
		t.Fatalf("stored %d decisions, want one for each open pull request", n)
	}
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("%d marks left after a publish that answered in full, want none", n)
	}
}

func TestTwoWriterPassesWithOneDecisionAtOneHeadSendNoSecondPatch(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	r.owe(issue1)
	r.round()
	handed := r.publisher.handed()
	if len(handed) != 1 {
		t.Fatalf("the writer handed the publisher %d posts for one decision at one head, want 1 (the second pass resubmitted it)", len(handed))
	}
	if writes := r.github.Posted(); len(writes) != 1 {
		t.Fatalf("GitHub took %d writes, want one create", len(writes))
	}
	r.reader.addCheck(issue1, 1, head1)
	r.owe(issue1)
	r.round()
	handed = r.publisher.handed()
	if len(handed) != 2 || handed[1].Conclusion != "success" {
		t.Fatalf("a changed decision text was handed %d times in all (%+v), want once more with the same conclusion", len(handed), handed)
	}
	writes := r.github.Posted()
	if len(writes) != 2 || writes[1].Method != "PATCH" || writes[1].Conclusion != "" || writes[1].ID != writes[0].ID {
		t.Fatalf("want exactly one output-only patch of the same run, got %+v", writes)
	}
}

func TestTwoPullRequestsAtOneHeadPassOnlyWhenBothPass(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue2, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "failure" {
		t.Fatalf("run at a head where #2 fails = %q, want failure", got)
	}
	r.reader.pass(issue2, 2, head1)
	r.owe(issue2)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run at a head where both pass = %q, want success", got)
	}
}

func TestAForkPullRequestAtABaseBranchsHeadDecidesNothing(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.claim(1, true)
	r.claim(2, false)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue2, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.owe(issue2)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run at the branch's head = %q, want success: a fork's pull request at it decides nothing", got)
	}
}

func TestOnlyForksAtAHeadAllDecide(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.claim(1, false)
	r.claim(2, false)
	r.reader.pass(issue1, 1, head1)
	r.reader.failCheck(issue2, 2, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "failure" {
		t.Fatalf("run at a head of forks alone = %q, want failure: every fork decides", got)
	}
}

func TestAHeadWithADecidingPullRequestOfNoIssueGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, "")
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#2 has no issue") {
		t.Fatalf("run at a head where #2 has no issue = %q with summary %q, want failure naming #2", run.Conclusion, run.Summary)
	}
}

func TestAPullRequestLinkedFromAnIssueOfAnotherRepositoryIsDecidedForThatIssue(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(5, head1, "")
	r.exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue1, "https://github.com/"+wRepo+"/pull/5")
	r.reader.pass(issue1, 5, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run at #5's head = %q, want success decided for the issue that links it", got)
	}
	if n := r.count(`select count(*) from verification_decisions where issue_key = $1 and number = 5`, issue1); n != 1 {
		t.Fatalf("stored %d decisions of #5 for %s, want 1", n, issue1)
	}
}

func TestTheWriterPostsNothingWhileNoRepositoryIsConfigured(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.writer.Repos = nil
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.catchUp(r.writer)
	r.round()
	if writes := r.github.Posted(); len(writes) != 0 {
		t.Fatalf("a writer with no repository posted %+v", writes)
	}
	if n := r.decisions(); n != 0 {
		t.Fatalf("a writer with no repository stored %d decisions", n)
	}
}

func TestTheWriterLeavesAReadFailureOwedForLater(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.reader.fail[issue1] = errors.New("the step records are unreadable")
	r.clearMarks()
	r.owe(issue1)
	before := r.clock.Now()
	r.round()
	if writes := r.github.Posted(); len(writes) != 0 {
		t.Fatalf("a failed read posted %+v", writes)
	}
	var due time.Time
	var failures int
	if err := r.db.Pool.QueryRow(t.Context(), `select due_at, failures from verification_owed where issue_key = $1`, issue1).Scan(&due, &failures); err != nil {
		t.Fatalf("the failed read's mark: %v", err)
	}
	if failures != 1 || !due.After(before) {
		t.Fatalf("mark after a failed read: due %s (round at %s), failures %d; want a later due time and 1 failure", due, before, failures)
	}
}

// TestTheWriterLeavesACarryReadThatFailedForNowOwed decides a pull request whose acceptance sits at
// an earlier head: the carry of that acceptance is a read that failed for now, so the writer stores
// no decision, posts nothing and keeps the issue owed with a backoff, as for any failed read (spec
// R27). The control answers the carry with a read that no retry changes, no conflict worker: the
// writer then stores and posts the failing decision.
func TestTheWriterLeavesACarryReadThatFailedForNowOwed(t *testing.T) {
	for name, c := range map[string]struct {
		answer CarryAnswer
		posts  bool
	}{
		"a failed worker call": {answer: CarryAnswer{Unread: "the conflict worker did not answer", Retry: true}},
		"no conflict worker":   {answer: CarryAnswer{Unread: "Dispatch has no conflict worker"}, posts: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWriterRig(t)
			r.pull(1, head1, issue1)
			r.reader.pass(issue1, 1, head2)
			r.reader.checks[pullKey(issue1, 1)] = []Check{agentPass("k1", head1)}
			r.reader.base = &Base{Ref: "main", SHA: head3}
			r.reader.carries = map[conflicts.ForwardMergePair]CarryAnswer{{From: head2, To: head1}: c.answer}
			r.clearMarks()
			r.owe(issue1)
			before := r.clock.Now()
			r.round()
			if !c.posts {
				if writes := r.github.Posted(); len(writes) != 0 || r.decisions() != 0 {
					t.Fatalf("a carry read that failed for now posted %+v and stored %d decisions; want neither", writes, r.decisions())
				}
				var due time.Time
				var failures int
				if err := r.db.Pool.QueryRow(t.Context(), `select due_at, failures from verification_owed where issue_key = $1`, issue1).Scan(&due, &failures); err != nil {
					t.Fatalf("the mark of a carry read that failed for now: %v", err)
				}
				if failures != 1 || !due.After(before) {
					t.Fatalf("mark after a carry read that failed for now: due %s (round at %s), failures %d; want a later due time and 1 failure", due, before, failures)
				}
				return
			}
			if run := r.runs()[head1]; r.decisions() != 1 || run.Conclusion != "failure" || r.count(`select count(*) from verification_owed`) != 0 {
				t.Fatalf("with no conflict worker the writer stored %d decisions, posted %+v and left %d marks; want one failing decision posted and no mark",
					r.decisions(), run, r.count(`select count(*) from verification_owed`))
			}
		})
	}
}

func TestEachChangedDecisionIsStoredWithItsRevision(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.failCheck(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	r.reader.pass(issue1, 1, head1)
	r.owe(issue1)
	r.round()
	rows, err := r.db.Pool.Query(t.Context(), `select revision, pass from verification_decisions order by revision`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var revisions []int64
	var passes []bool
	for rows.Next() {
		var revision int64
		var pass bool
		if err := rows.Scan(&revision, &pass); err != nil {
			t.Fatal(err)
		}
		revisions, passes = append(revisions, revision), append(passes, pass)
	}
	if len(revisions) != 2 || revisions[1] <= revisions[0] || passes[0] || !passes[1] {
		t.Fatalf("stored revisions %v with passes %v, want a failing decision then a passing one of a higher revision", revisions, passes)
	}
	run := r.runs()[head1]
	if !strings.Contains(run.Summary, fmt.Sprintf("--revision %d", revisions[1])) {
		t.Fatalf("the run's summary %q names no decision %d", run.Summary, revisions[1])
	}
}

func TestAnUnchangedDecisionStoresNoNewRevision(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	r.owe(issue1)
	r.round()
	if n := r.decisions(); n != 1 {
		t.Fatalf("two rounds of one decision stored %d revisions, want 1", n)
	}
}

func TestASupersededSuccessIsNotPosted(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
			values ($1, 1, $2, $3, false, false, '[]', '[{"kind":"check","detail":"k1 reads no"}]')`, wRepo, head1, issue1); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted a success whose decision a newer one superseded")
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("a superseded success left %s unmarked, want it owed again", issue1)
	}
}

func TestTwoIssuesThatCountOnePullRequestStoreOneDecisionAndNoLoop(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue2, "https://github.com/"+wRepo+"/pull/1")
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.owe(issue2)
	r.round()
	if n := r.count(`select count(*) from verification_decisions where issue_key = $1`, issue1); n != 1 {
		t.Fatalf("stored %d decisions of %s, want 1", n, issue1)
	}
	if n := r.count(`select count(*) from verification_decisions where issue_key = $1`, issue2); n != 0 {
		t.Fatalf("stored %d decisions of %s, which only links #1, want none", n, issue2)
	}
	r.round()
	if n := r.decisions(); n != 1 {
		t.Fatalf("a second round stored %d decisions in all, want still 1", n)
	}
	if n := r.count(`select count(*) from verification_owed`); n != 0 {
		t.Fatalf("%d marks left after the rounds, want none (a loop)", n)
	}
}

func TestALostBasisUpdatesTheRunsConclusionInPlace(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	r.reader.failCheck(issue1, 1, head1)
	r.owe(issue1)
	r.round()
	writes := r.github.Posted()
	if len(writes) != 2 || writes[0].Conclusion != "success" || writes[1].Conclusion != "failure" || writes[1].ID != writes[0].ID || writes[1].Method != "PATCH" {
		t.Fatalf("want a success then a conclusion update of the same run, got %+v", writes)
	}
}

type postedLine struct {
	Msg        string `json:"msg"`
	Repository string `json:"repository"`
	PR         int    `json:"pr"`
	Head       string `json:"head"`
	CheckRunID int64  `json:"check_run_id"`
	Conclusion string `json:"conclusion"`
	Revision   int64  `json:"revision"`
}

func (r *writerRig) postedLines() []postedLine {
	var lines []postedLine
	for line := range strings.Lines(r.logs.String()) {
		var parsed postedLine
		if json.Unmarshal([]byte(line), &parsed) == nil && parsed.Msg == "dispatch: verification: posted the check run" {
			lines = append(lines, parsed)
		}
	}
	return lines
}

func TestTheWriterLogsEachPostedCheckRun(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	writes := r.github.Posted()
	if len(writes) != 1 {
		t.Fatalf("want one post, got %+v", writes)
	}
	var revision int64
	if err := r.db.Pool.QueryRow(t.Context(), `select max(revision) from verification_decisions`).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	want := postedLine{Msg: "dispatch: verification: posted the check run", Repository: wRepo, PR: 1, Head: head1,
		CheckRunID: writes[0].ID, Conclusion: "success", Revision: revision}
	if lines := r.postedLines(); len(lines) != 1 || lines[0] != want {
		t.Fatalf("posted lines %+v, want exactly %+v", lines, want)
	}
	r.owe(issue1)
	r.round()
	if lines := r.postedLines(); len(lines) != 1 {
		t.Fatalf("a round that posted nothing logged a post: %+v", lines)
	}
}

func TestEvidenceChangedBetweenTheTwoReadsPostsNothingUntilAStableRetry(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.reader.onRead[2] = func() {
		r.reader.steps[issue1] = nil
	}
	r.round()
	if writes := r.github.Posted(); len(writes) != 0 {
		t.Fatalf("a head whose two reads disagree got %+v", writes)
	}
	if n := r.decisions(); n != 0 {
		t.Fatalf("a head whose two reads disagree stored %d decisions", n)
	}
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("a head whose two reads disagree left %d marks, want its mark kept", n)
	}
	r.clock.Advance(time.Minute)
	r.round()
	if got := r.conclusion(head1); got != "failure" {
		t.Fatalf("the stable retry posted %q, want failure (the acceptance is gone)", got)
	}
}

// TestABootCatchUpOfAnUnchangedScopeMarksOnlyUndecidedHeads: with the scope recorded as its own, a
// writer's first catch-up marks the issue of a head that has no stored decision alone, and deletes
// no mark: the mark of an issue that owns no open pull request stays for a round to serve. A later
// catch-up of the same writer marks nothing.
func TestABootCatchUpOfAnUnchangedScopeMarksOnlyUndecidedHeads(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head2, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head2)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	r.clearMarks()
	r.owe(issue3)
	r.scope(wApp, wRepo)
	r.catchUp(r.writer)
	var marks []string
	rows, err := r.db.Pool.Query(t.Context(), `select issue_key from verification_owed order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var mark string
		if err := rows.Scan(&mark); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, mark)
	}
	rows.Close()
	if want := []string{issue2, issue3}; !slices.Equal(marks, want) {
		t.Fatalf("marks after the catch-up %q, want %q: the undecided head's issue, and the mark that stood before", marks, want)
	}
	r.clearMarks()
	r.catchUp(r.writer)
	if n := r.count(`select count(*) from verification_owed`); n != 0 {
		t.Fatalf("the writer's second catch-up left %d marks, want none: only its first catch-up repairs", n)
	}
}

func TestTheCatchUpMarksAHeadWhoseRunIsOfAnotherApp(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed, decision_revision, app_id)
		values ($1, $2, 'Dispatch verification', 77, 'success', 't', '', now(), true, 1, 5341305)`, wRepo, head1)
	r.scope(5341240, wRepo)
	w := *r.writer
	w.AppID = 5341240
	r.catchUp(&w)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("the catch-up of App 5341240 left %d marks for a head whose run is App 5341305's, want 1", n)
	}
}

// TestARevertedAppSwitchLeavesNoMarkThatHoldsAMerge: a writer of another App recorded its scope
// and left a mark, and the writer of this App returns. Its catch-up marks every open pull request of
// its scope through the upsert, so the mark that stood stays one row, and its round serves them all:
// after the round no mark holds a merge, and the run at each head reads posted.
func TestARevertedAppSwitchLeavesNoMarkThatHoldsAMerge(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head2, issue2)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head2)
	r.clearMarks()
	r.owe(issue1)
	r.owe(issue2)
	r.round()
	r.scope(otherApp, wRepo)
	r.owe(issue2)
	stood := r.markOf(issue2)
	r.catchUp(r.writer)
	if got := r.markOf(issue2); got.rows != 1 || got.id != stood.id {
		t.Fatalf("the returning App's catch-up left %s's mark at %+v, want the row that stood, %d", issue2, got, stood.id)
	}
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("the returning App's catch-up left %d marks of %s, want 1", n, issue1)
	}
	if r.postedAt(wRepo, head1) {
		t.Fatalf("#1's head reads posted while its issue is owed after the switch back")
	}
	r.round()
	for _, head := range []string{head1, head2} {
		if !r.postedAt(wRepo, head) {
			t.Fatalf("after the returning App's round the run at %s reads not posted: a mark holds the merge", head)
		}
	}
	if n := r.count(`select count(*) from verification_owed`); n != 0 {
		t.Fatalf("the returning App's round left %d marks, want none", n)
	}
}

// TestTheCatchUpKeepsTheNewestMarkARunningRoundHasNotRead: while a round posts, an input write and
// the catch-up of another lease holder move the mark the round read to later generations. The
// round's settlement names the generation it read, so it leaves the newest one owed.
func TestTheCatchUpKeepsTheNewestMarkARunningRoundHasNotRead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	read := r.markOf(issue1)
	var during owedRow
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		r.owe(issue1)
		r.catchUp(r.writerOf(wApp, wRepo))
		during = r.markOf(issue1)
	}
	r.round()
	r.publisher.before = nil
	if during.rows != 1 || during.id != read.id || during.gen <= read.gen {
		t.Fatalf("during the round %s's mark reads %+v, want the row the round read, %+v, at a later generation", issue1, during, read)
	}
	if after := r.markOf(issue1); after.rows != 1 || after.gen != during.gen || !after.due {
		t.Fatalf("the round left %s's mark at %+v, want the newest generation %d owed", issue1, after, during.gen)
	}
}

func TestTheWriterServesMarksInRoundsOfTwoHundred(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.clearMarks()
	r.exec(`insert into verification_owed (issue_key) select 'ACME-' || (1000 + g) from generate_series(1, 201) g`)
	if more := r.round(); !more {
		t.Fatalf("a round of 200 of 201 marks says no more is due")
	}
	if more := r.round(); more {
		t.Fatalf("the round of the last mark says more is due")
	}
	if n := r.count(`select count(*) from verification_owed`); n != 0 {
		t.Fatalf("%d marks left, want none", n)
	}
}

// TestClosingTheBasePullRequestAtAHeadRedecidesTheForksThere holds a pull request of the repository
// and two forks at one head: the forks decide nothing while #1 is open there, so the run is #1's
// success. When #1 closes, the forks decide, and #3 fails. The close alone marks them: no test mark.
func TestClosingTheBasePullRequestAtAHeadRedecidesTheForksThere(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.pull(3, head1, issue3)
	r.claim(1, true)
	r.claim(2, false)
	r.claim(3, false)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.reader.failCheck(issue3, 3, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run while #1 of the repository is open at the head = %q, want success: the forks decide nothing", got)
	}
	r.clearMarks()
	r.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo)
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#3") {
		t.Fatalf("run after #1 closed = %q with summary %q, want failure naming the fork #3", run.Conclusion, run.Summary)
	}
}

func TestClosingTheOnlyOwnerRedecidesTheUnownedForkAtItsHead(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, "")
	r.claim(1, true)
	r.claim(2, false)
	r.reader.pass(issue1, 1, head1)
	r.round()
	r.wantConclusion(head1, "success", "only the owned base pull request decided")
	if got := r.decisionRevision(2, head1); got != 0 {
		t.Fatalf("the excluded fork had a decision at revision %d", got)
	}

	r.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = 1`, wRepo)
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#2 has no issue") {
		t.Fatalf("after the base pull request closed, the run was %q with summary %q, want failure naming the unowned fork",
			run.Conclusion, run.Summary)
	}
}

// TestAPullRequestMovingOffAHeadRedecidesTheForksLeftThere holds a pull request of the repository
// and two forks at one head, so the run is #1's success, and then pushes #1 to another head. The
// forks left at the first head now decide, and #3 fails there. Only the mark of the head #1 left
// reaches #2 and #3: #1's own mark names the head it moved to.
func TestAPullRequestMovingOffAHeadRedecidesTheForksLeftThere(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head1, issue2)
	r.pull(3, head1, issue3)
	r.claim(1, true)
	r.claim(2, false)
	r.claim(3, false)
	r.reader.pass(issue1, 1, head1)
	r.reader.pass(issue2, 2, head1)
	r.reader.failCheck(issue3, 3, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run while #1 of the repository is open at the head = %q, want success: the forks decide nothing", got)
	}
	r.clearMarks()
	r.exec(`update pull_request_heads set head_sha = $2 where repo = $1 and number = 1`, wRepo, head2)
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#3") {
		t.Fatalf("run at the head #1 left = %q with summary %q, want failure naming the fork #3", run.Conclusion, run.Summary)
	}
}

// TestAPullRequestOfNoIssueOpeningAtAPassingHeadTurnsItToFailure opens #2, which no issue owns, at
// the head of a passing #1. No issue's own mark reaches the head; the row alone marks #1's issue.
func TestAPullRequestOfNoIssueOpeningAtAPassingHeadTurnsItToFailure(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.round()
	if got := r.conclusion(head1); got != "success" {
		t.Fatalf("run at #1's head = %q, want success", got)
	}
	r.clearMarks()
	r.pull(2, head1, "")
	r.round()
	run := r.runs()[head1]
	if run.Conclusion != "failure" || !strings.Contains(run.Summary, "#2 has no issue") {
		t.Fatalf("run after #2 of no issue opened at the head = %q with summary %q, want failure naming #2", run.Conclusion, run.Summary)
	}
}

// TestACatchUpOfANewAppPostsADecisionTheOldAppNeverPosted stores a decision whose post never went
// out under App 5341305, whose scope stands recorded, with no mark. A boot under App 5341240 must
// mark the head for itself: no run of 5341240 carries the decision.
func TestACatchUpOfANewAppPostsADecisionTheOldAppNeverPosted(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.scope(5341305, wRepo)
	w := *r.writer
	w.AppID = 5341240
	r.catchUp(&w)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("the catch-up of App 5341240 left %d marks for a head whose decision no run of it carries, want 1", n)
	}
}

// TestACatchUpMarksAHeadWhoseRunCarriesAnOlderDecision stores two decisions at a head whose
// confirmed run of this App carries the first: the second's post never went out.
func TestACatchUpMarksAHeadWhoseRunCarriesAnOlderDecision(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, false, false, '[]', '[{"kind":"check","detail":"k1 reads no"}]')`, wRepo, head1, issue1)
	r.exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed, decision_revision, app_id)
		values ($1, $2, 'Dispatch verification', 77, 'failure', 't', '', now(), true, (select max(revision) from verification_decisions), $3)`, wRepo, head1, wApp)
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.catchUp(r.writer)
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("the catch-up left %d marks for a head whose run carries an older decision than the newest, want 1", n)
	}
}

// TestAHeadAPullRequestLeftDuringTheRoundGetsNoSuccess moves #1's head after the round decided it
// and before the publisher posts: the displaced commit is no longer #1's head, so its success is
// not posted, and the issue is owed again for the new head.
func TestAHeadAPullRequestLeftDuringTheRoundGetsNoSuccess(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if _, err := lease.Exec(ctx, `update pull_request_heads set head_sha = $2 where repo = $1 and number = 1`, wRepo, head2); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if got := r.conclusion(head1); got == "success" {
		t.Fatalf("the writer posted a success at %s after #1 moved off it", head1)
	}
	if n := r.marks(issue1); n == 0 {
		t.Fatalf("no mark of %s is left after its head moved, want it owed for the new head", issue1)
	}
}

func TestReturningToAnEarlierHeadStoresANewDefaultDecision(t *testing.T) {
	t.Parallel()
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.round()
	first := r.decisionRevision(1, head1)
	r.exec(`update pull_request_heads set head_sha = $2 where repo = $1 and number = 1`, wRepo, head2)
	r.reader.pass(issue1, 1, head2)
	r.round()
	second := r.decisionRevision(1, head2)
	if first == 0 || second <= first {
		t.Fatalf("fixture revisions = %d, %d, want an initial decision and a newer one at the second head", first, second)
	}
	r.exec(`update pull_request_heads set head_sha = $2 where repo = $1 and number = 1`, wRepo, head1)
	r.reader.pass(issue1, 1, head1)
	r.round()
	var revision int64
	var head string
	if err := r.db.Pool.QueryRow(t.Context(), `select revision, head_sha from verification_decisions
		where lower(repo) = $1 and number = 1 order by revision desc limit 1`, wRepo).Scan(&revision, &head); err != nil {
		t.Fatal(err)
	}
	if head != head1 || revision <= second {
		t.Fatalf("the default decision is revision %d at %s, want a revision newer than %d at the returning head", revision, head, second)
	}
}

func TestUnchangedScopeCatchUpUsesTheCurrentPublication(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, decision                                       string
		app                                                  int64
		confirmed, older, unresolved, excludedFork, wantMark bool
	}{
		{name: "no decision", wantMark: true},
		{name: "unconfirmed run", decision: issue1, app: wApp, wantMark: true},
		{name: "another App", decision: issue1, app: otherApp, confirmed: true, wantMark: true},
		{name: "older revision", decision: issue1, app: wApp, confirmed: true, older: true, wantMark: true},
		{name: "unresolved attempt", decision: issue1, app: wApp, confirmed: true, unresolved: true, wantMark: true},
		{name: "former owner's only decision", decision: issue2, app: wApp, confirmed: true, wantMark: true},
		{name: "healthy with an excluded fork", decision: issue1, app: wApp, confirmed: true, excludedFork: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newWriterRig(t)
			r.pull(1, head1, issue1)
			if test.excludedFork {
				r.pull(2, head1, issue2)
				r.claim(1, true)
				r.claim(2, false)
			}
			var revision int64
			if test.decision != "" {
				if err := r.db.Pool.QueryRow(t.Context(), `insert into verification_decisions
					(repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
					values ($1, 1, $2, $3, true, false, '[]', '[]') returning revision`,
					wRepo, head1, test.decision).Scan(&revision); err != nil {
					t.Fatal(err)
				}
				if test.older {
					revision--
				}
				r.exec(`insert into check_run_verdicts
					(repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed, decision_revision, app_id)
					values ($1, $2, 'Dispatch verification', 77, 'success', 'title', '', now(), $3, $4, $5)`,
					wRepo, head1, test.confirmed, revision, test.app)
			}
			if test.unresolved {
				r.exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved)
					values ('installation:1', now(), $1, $2, 'Dispatch verification', true)`, wRepo, head1)
			}
			r.clearMarks()
			r.scope(wApp, wRepo)
			r.catchUp(r.writer)
			if got := r.marks(issue1) != 0; got != test.wantMark {
				t.Errorf("the current owner was marked = %t, want %t", got, test.wantMark)
			}
			if r.marks(issue2) != 0 {
				t.Error("catch-up marked an issue with no deciding pull request")
			}
		})
	}
}
