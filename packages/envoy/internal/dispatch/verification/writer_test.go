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

// writerReader answers each issue's step records and each pull request's checks as the test sets
// them, so each pull request's decision is the test's. A pull request passes with a passing check
// k1 and its assignee's acceptance at its head.
type writerReader struct {
	mu     sync.Mutex
	steps  map[string][]workflowstore.StepRead
	checks map[string][]Check
	fail   map[string]error
	reads  int
	// onRead runs before the read numbered reads, once; a test moves the evidence between two reads.
	onRead map[int]func()
	base    *Base
	carries map[conflicts.ForwardMergePair]CarryAnswer
}

func newWriterReader() *writerReader {
	return &writerReader{steps: map[string][]workflowstore.StepRead{}, checks: map[string][]Check{}, fail: map[string]error{}, onRead: map[int]func(){}}
}

func pullKey(issue string, number int) string { return fmt.Sprintf("%s#%d", issue, number) }

// pass makes number of issue pass at head: a passing check k1 and the assignee's acceptance there.
func (r *writerReader) pass(issue string, number int, head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[pullKey(issue, number)] = []Check{agentPass("k1", head)}
	r.accept(issue, number, head)
}

// failCheck makes number's check k1 read no at head, with its acceptance standing.
func (r *writerReader) failCheck(issue string, number int, head string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[pullKey(issue, number)] = []Check{{ID: "k1", State: "no", Reason: "failed"}}
	r.accept(issue, number, head)
}

// addCheck adds a second passing check k2 to number, which changes its decision's text and keeps
// its conclusion.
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

// recordingPublisher wraps the real publisher and keeps each batch the writer hands it. before,
// where set, runs before the real publisher posts.
type recordingPublisher struct {
	mu      sync.Mutex
	real    *mergewindow.CheckPublisher
	batches [][]mergewindow.HeadPost
	before  func(ctx context.Context, lease *pgxpool.Conn)
}

func (p *recordingPublisher) Publish(ctx context.Context, lease *pgxpool.Conn, repo string, posts []mergewindow.HeadPost) (mergewindow.PublishOutcome, error) {
	p.mu.Lock()
	p.batches = append(p.batches, slices.Clone(posts))
	before := p.before
	p.mu.Unlock()
	if before != nil {
		before(ctx, lease)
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
	t.Parallel()
	db := storetest.Open(t)
	github, client := mergewindowtest.NewPublicationGitHub(t)
	c := clocktest.Held()
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	publisher := &recordingPublisher{real: &mergewindow.CheckPublisher{Pool: db.Pool, GitHub: client, CheckName: "Dispatch verification",
		Tables: mergewindow.CheckRunTables, Log: log, Clock: c}}
	reader := newWriterReader()
	r := &writerRig{t: t, db: db, github: github, clock: c, reader: reader, publisher: publisher, logs: logs,
		writer: &Writer{AppID: wApp, Pool: db.Pool, Reader: reader, Publisher: publisher, Repos: RepoEntries{{Repo: wRepo, Project: "ACME"}}, Log: log, Clock: c}}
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

// pull writes an open head row of number at head for issue ("" for none).
func (r *writerRig) pull(number int, head, issue string) {
	r.t.Helper()
	var key *string
	if issue != "" {
		key = &issue
	}
	r.exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ($1, $2, $3, $4, 'main', 'open', $5)`, wRepo, number, head, fmt.Sprintf("feature/%d", number), key)
}

// claim records the merge bot's claim of number at its head, which says whether its head branch is
// in the repository itself: the fact pull_request_head_in_repo reads first.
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
	if err := w.CatchUp(r.t.Context()); err != nil {
		r.t.Fatalf("catch up: %v", err)
	}
}

// runs answers each head's run as the fake GitHub holds it now. An output-only patch sends no
// conclusion, so the run keeps the newest conclusion a write sent, with the newest title and summary.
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

func (r *writerRig) marks(issue string) int {
	return r.count(`select count(*) from verification_owed where issue_key = $1`, issue)
}

func TestTheWriterPostsTheDecisionOfEachOpenPullRequestOfAnOwedIssue(t *testing.T) {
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

// postedLine is the writer's log line of one post.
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
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	// The first read of the round decides a pass; the acceptance is withdrawn before the second.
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

func TestTheCatchUpMarksOnlyUndecidedHeadsAndDropsStaleMarks(t *testing.T) {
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
	r.catchUp(r.writer)
	var marks []string
	rows, err := r.db.Pool.Query(t.Context(), `select issue_key || ' ' || coalesce(app_id::text, 'none') from verification_owed order by 1`)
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
	if want := []string{issue2 + " 1"}; !slices.Equal(marks, want) {
		t.Fatalf("marks after the catch-up %q, want %q: the undecided head alone, and no mark of an issue with no open pull request", marks, want)
	}
	r.clearMarks()
	handed := len(r.publisher.handed())
	r.round()
	if n := r.count(`select count(*) from verification_owed`); n != 0 || len(r.publisher.handed()) != handed {
		t.Fatalf("a round after the catch-up left %d marks and handed %d posts while no mark was owed, want none: only the boot catches up",
			n, len(r.publisher.handed())-handed)
	}
}

func TestTheCatchUpMarksAHeadWhoseRunIsOfAnotherApp(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed, decision_revision, app_id)
		values ($1, $2, 'Dispatch verification', 77, 'success', 't', '', now(), true, 1, 5341305)`, wRepo, head1)
	w := *r.writer
	w.AppID = 5341240
	r.catchUp(&w)
	if n := r.count(`select count(*) from verification_owed where issue_key = $1 and app_id = 5341240`, issue1); n != 1 {
		t.Fatalf("the catch-up of App 5341240 left %d marks naming it for a head whose run is App 5341305's, want 1", n)
	}
}

func TestARevertedAppSwitchLeavesNoMarkThatHoldsAMerge(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.pull(2, head2, issue2)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed, decision_revision, app_id)
		values ($1, $2, 'Dispatch verification', 77, 'success', 't', '', now(), true, (select max(revision) from verification_decisions), 5341305)`, wRepo, head1)
	r.exec(`insert into verification_owed (issue_key) values ($1)`, issue2)
	r.exec(`insert into verification_owed (issue_key, app_id) values ($1, 5341240)`, issue1)
	w := *r.writer
	w.AppID = 5341305
	r.catchUp(&w)
	_, _, posted, err := Published(t.Context(), r.db.Pool, wRepo, head1)
	if err != nil {
		t.Fatal(err)
	}
	if !posted {
		t.Fatalf("a head with a stored decision and a confirmed run of App 5341305 reads not posted after the reverted switch: a mark of App 5341240 holds it")
	}
	if n := r.count(`select count(*) from verification_owed where issue_key = $1 and app_id is null`, issue2); n != 1 {
		t.Fatalf("the older untagged mark of %s: %d left, want it kept for a round", issue2, n)
	}
}

func TestAnOldAppWriterLeavesTheNewAppsMarks(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.exec(`insert into verification_owed (issue_key, app_id) values ($1, 5341240)`, issue1)
	old := *r.writer
	old.AppID = 5341305
	r.roundOf(&old)
	if handed := r.publisher.handed(); len(handed) != 0 {
		t.Fatalf("the old App's writer decided the new App's mark: %+v", handed)
	}
	if n := r.marks(issue1); n != 1 {
		t.Fatalf("the old App's round left %d marks of the new App, want 1", n)
	}
	fresh := *r.writer
	fresh.AppID = 5341240
	r.roundOf(&fresh)
	if handed := r.publisher.handed(); len(handed) != 1 || handed[0].Head != head1 {
		t.Fatalf("the new App's writer handed %+v, want a run at #1's head", handed)
	}
}

func TestTheCatchUpKeepsTheNewestMarkARunningRoundHasNotRead(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.reader.pass(issue1, 1, head1)
	r.clearMarks()
	r.owe(issue1)
	var second int64
	r.publisher.before = func(ctx context.Context, lease *pgxpool.Conn) {
		if err := r.db.Pool.QueryRow(ctx, `insert into verification_owed (issue_key) values ($1) returning id`, issue1).Scan(&second); err != nil {
			t.Error(err)
			return
		}
		if err := r.writer.CatchUp(ctx); err != nil {
			t.Error(err)
		}
	}
	r.round()
	if n := r.count(`select count(*) from verification_owed where id = $1`, second); n != 1 {
		t.Fatalf("the mark written while the round ran is gone, want it kept: the round read only the first")
	}
}

func TestTheWriterServesMarksInRoundsOfTwoHundred(t *testing.T) {
	r := newWriterRig(t)
	r.clearMarks()
	r.exec(`insert into verification_owed (issue_key) select $1 from generate_series(1, 201)`, issue1)
	if more := r.round(); !more {
		t.Fatalf("a round of 200 of 201 marks says no more is due")
	}
	if more := r.round(); more {
		t.Fatalf("the round of the last mark says more is due")
	}
	if n := r.marks(issue1); n != 0 {
		t.Fatalf("%d marks left, want none", n)
	}
}

// TestClosingTheBasePullRequestAtAHeadRedecidesTheForksThere holds a pull request of the repository
// and two forks at one head: the forks decide nothing while #1 is open there, so the run is #1's
// success. When #1 closes, the forks decide, and #3 fails. The close alone marks them: no test mark.
func TestClosingTheBasePullRequestAtAHeadRedecidesTheForksThere(t *testing.T) {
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

// TestAPullRequestMovingOffAHeadRedecidesTheForksLeftThere holds a pull request of the repository
// and two forks at one head, so the run is #1's success, and then pushes #1 to another head. The
// forks left at the first head now decide, and #3 fails there. Only the mark of the head #1 left
// reaches #2 and #3: #1's own mark names the head it moved to.
func TestAPullRequestMovingOffAHeadRedecidesTheForksLeftThere(t *testing.T) {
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
// out under App 5341305, whose mark stands. A boot under App 5341240 deletes that App's mark, so it
// must mark the head again for itself: no run of 5341240 carries the decision.
func TestACatchUpOfANewAppPostsADecisionTheOldAppNeverPosted(t *testing.T) {
	r := newWriterRig(t)
	r.pull(1, head1, issue1)
	r.clearMarks()
	r.exec(`insert into verification_decisions (repo, number, head_sha, issue_key, pass, legion_pr, counted, missing)
		values ($1, 1, $2, $3, true, false, '[]', '[]')`, wRepo, head1, issue1)
	r.exec(`insert into verification_owed (issue_key, app_id) values ($1, 5341305)`, issue1)
	w := *r.writer
	w.AppID = 5341240
	r.catchUp(&w)
	if n := r.count(`select count(*) from verification_owed where issue_key = $1 and app_id = 5341240`, issue1); n != 1 {
		t.Fatalf("the catch-up of App 5341240 left %d marks naming it for a head whose decision no run carries, want 1", n)
	}
}

// TestACatchUpMarksAHeadWhoseRunCarriesAnOlderDecision stores two decisions at a head whose
// confirmed run of this App carries the first: the second's post never went out.
func TestACatchUpMarksAHeadWhoseRunCarriesAnOlderDecision(t *testing.T) {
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
