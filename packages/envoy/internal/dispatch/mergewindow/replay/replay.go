package replay

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Build is the build the replay's evaluator judges as (mergewindow.Evaluator.Build): one name,
// so a pass's completed input is the same in every run of one record.
const Build = "merge-window-replay"

// evaluatorGap is the least time between the starts of two of the evaluator's passes, as
// mergewindow.Run's woken loop holds them (duty.WokenLoop's MinGap).
const evaluatorGap = 2 * time.Second

// Options are a run's choices beyond its record.
type Options struct {
	// Plant, when set, wraps the snapshot each of the evaluator's passes loads before the
	// evaluator judges it: a test's planted fault.
	Plant func(mergewindow.Snapshot) mergewindow.Snapshot
	// Log takes the log lines of the Dispatch code the replay runs and the replay's own; nil
	// discards them.
	Log *slog.Logger
}

// Request is one request a fake served, or one the replay refused to send: when, on the replay's
// clock, its method, the host it was sent to and its path. Query names the GraphQL query of a
// request to the fake GitHub's /graphql: queue, search, direct (the read of numbered pull
// requests) or reviews (a further page of one's reviews).
type Request struct {
	At                 time.Time
	Method, Host, Path string
	Query              string
}

// Post is one check run the evaluator created (POST) or patched (PATCH) on the fake GitHub, at
// At on the replay's clock; a patch carries the conclusion of the run it patched. Verdict is the
// structured verdict the post published. A patch that keeps a queue stay's run (QueueStay)
// carries the verdict of its head as judged without the stay's queue places. Verdict is nil for a
// post the replay could not match (Result.Unmatched).
type Post struct {
	At                                       time.Time
	Head, Method, Conclusion, Title, Summary string
	RunID                                    int64
	Verdict                                  *mergewindow.HeadVerdict
	QueueStay                                bool
}

// Result is what a run did: every check run the evaluator posted, in order; the places in Posts
// of those whose verdict the replay could not find among the verdicts of the snapshot their pass
// loaded; every request the fake GitHub served and those it did not know; every request the fake
// worker served and the questions it found no answer for in the record; and every request a client
// of the replay tried to send to another host, which the replay refused.
type Result struct {
	Posts               []Post
	Unmatched           []int
	GitHub              []Request
	Unexpected          []Request
	Worker              []Request
	Unanswered          int
	UnansweredQuestions []string
	Foreign             []Request
}

// Run replays rec into st, a migrated database of its own, and answers what the evaluator posted.
//
// It runs Dispatch's own code as Dispatch runs it: the intake's record of each event
// (delivery.UpsertPullRequestHead for the head row, delivery.RecordWindowEnvelope for the window
// facts, as mergewindowtest.Harness.Deliver writes them), the window reconcile
// (delivery.WindowReconcile's Pass and Refresh) and the evaluator (mergewindow.Evaluator.Pass),
// against a fake GitHub and a fake conflict worker that answer from rec at the replay's clock, a
// clocktest fake. It first seeds st with the projects and issues at From and the pull requests open
// at From; then, in time order, it applies each event to what the fakes answer, delivers it and
// runs the refresh it asks for. A reconcile pass runs at From and every
// delivery.WindowReconcileInterval after, and the evaluator's pass after each batch of events at one
// time and each reconcile pass, at the due time each pass answers, and never sooner than
// evaluatorGap after the one before. Every post is matched to the verdict it published, rebuilt from
// the snapshot its pass loaded (judge); a post with no match is an error, so a drift between that
// rebuild and the evaluator shows.
func Run(ctx context.Context, st *store.Store, rec *Record, opt Options) (*Result, error) {
	return run(ctx, st, rec, opt, nil)
}

func run(ctx context.Context, st *store.Store, rec *Record, opt Options, miss *workerMiss) (*Result, error) {
	if err := rec.Validate(); err != nil {
		return nil, err
	}
	log := opt.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	clk := clocktest.New(rec.From)
	github := newFakeGitHub(rec, clk)
	gitHubServer := httptest.NewServer(github)
	defer gitHubServer.Close()
	worker := newFakeWorker(rec, clk)
	worker.miss = miss
	workerServer := httptest.NewServer(worker)
	defer workerServer.Close()
	guard := &guard{base: http.DefaultTransport, clock: clk, allowed: map[string]bool{hostOf(gitHubServer.URL): true, hostOf(workerServer.URL): true}}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("make the fake App's key: %w", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-window-replay", PEM: pemText}, gitHubServer.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: guard}))
	if err != nil {
		return nil, fmt.Errorf("make the fake App's client: %w", err)
	}
	rp := &replay{rec: rec, opt: opt, log: log, pool: st.Pool, clock: clk, github: github, worker: worker,
		attributed: map[int]*string{}, issues: map[string]bool{}, result: &Result{}}
	rp.reconcile = delivery.NewWindowReconcile(st.Pool, client, ciRecords{rec: rec, clock: clk}, []string{rec.Repo}, log)
	rp.evaluator = &mergewindow.Evaluator{
		Pool: st.Pool, Load: rp.load, GitHub: client, Repos: []string{rec.Repo}, Log: log, Clock: clk, Build: Build,
		Worker: conflicts.NewClient(workerServer.URL, &http.Client{Transport: guard, Timeout: 5 * time.Minute}),
	}
	runErr := rp.run(ctx)
	res := rp.result
	res.GitHub, res.Unexpected = github.served()
	res.Worker, res.Unanswered, res.UnansweredQuestions = worker.served()
	res.Foreign = guard.refused()
	if runErr != nil {
		return res, runErr
	}
	if len(res.Unmatched) > 0 {
		first := res.Posts[res.Unmatched[0]]
		return res, fmt.Errorf("%d of %d posts match no verdict of the snapshot their pass loaded, the first the %s at %s at %s (%s, %q)",
			len(res.Unmatched), len(res.Posts), first.Method, first.Head, stamp(first.At), first.Conclusion, first.Title)
	}
	return res, nil
}

// replay is one run of Run.
type replay struct {
	rec       *Record
	opt       Options
	log       *slog.Logger
	pool      *store.Pool
	clock     *clocktest.Fake
	github    *fakeGitHub
	worker    *fakeWorker
	reconcile *delivery.WindowReconcile
	evaluator *mergewindow.Evaluator
	// attributed is the issue Dispatch attributed each pull request to, as of the last change of
	// its attribution the replay applied ("" for none), nil until Dispatch attributed it; issues
	// is each issue whose row the replay wrote.
	attributed map[int]*string
	issues     map[string]bool
	// loaded is the snapshot the evaluator's current pass loaded, as Load handed it over.
	loaded *mergewindow.Snapshot
	result *Result
}

// load is the evaluator's Load: delivery.LoadWindowSnapshot, wrapped by Options.Plant. It keeps
// a copy of the snapshot it hands over, whose pull requests the evaluator's carry cannot reach.
func (rp *replay) load(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
	s, err := delivery.LoadWindowSnapshot(ctx, rp.pool, repo, now)
	if err != nil {
		return s, err
	}
	if rp.opt.Plant != nil {
		s = rp.opt.Plant(s)
	}
	kept := s
	kept.PullRequests = slices.Clone(s.PullRequests)
	rp.loaded = &kept
	return s, nil
}

// run seeds the store and replays every event of the window.
func (rp *replay) run(ctx context.Context) error {
	rec := rp.rec
	if err := rp.seed(ctx); err != nil {
		return err
	}
	if err := rp.reconcilePass(ctx, rec.From); err != nil {
		return err
	}
	events := rp.events()
	nextReconcile := rec.From.Add(delivery.WindowReconcileInterval)
	// The evaluator's loop: a pass is owed from owedAt, the last pass asked for one at due, and
	// none starts before notBefore. The boot pass is owed at From.
	owed, owedAt := true, rec.From
	var due, notBefore time.Time
	nextPass := func() (time.Time, bool) {
		switch {
		case owed:
			return latest(notBefore, owedAt), true
		case !due.IsZero():
			return latest(notBefore, due), true
		}
		return time.Time{}, false
	}
	for i := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := nextReconcile
		if i < len(events) && events[i].at.Before(next) {
			next = events[i].at
		}
		if at, ok := nextPass(); ok && at.Before(next) {
			next = at
		}
		if !next.Before(rec.To) {
			return nil
		}
		rp.clock.Set(next)
		woken := false
		for ; i < len(events) && events[i].at.Equal(next); i++ {
			wakes, err := rp.apply(ctx, events[i])
			if err != nil {
				return err
			}
			woken = woken || wakes
		}
		if nextReconcile.Equal(next) {
			if err := rp.reconcilePass(ctx, next); err != nil {
				return err
			}
			// A pass writes the window's rows, whose triggers wake the evaluator.
			woken = true
			nextReconcile = nextReconcile.Add(delivery.WindowReconcileInterval)
		}
		if woken && !owed {
			owed, owedAt = true, next
		}
		if at, ok := nextPass(); ok && !at.After(next) {
			rp.loaded = nil
			due = rp.evaluator.Pass(ctx)
			owed, notBefore = false, next.Add(evaluatorGap)
			rp.judge()
		}
	}
}

// The window reconcile stamps two values on the database's clock, which in a replay is the
// replay's wall clock and not the record's, and the window reads each against a later reading:
// the start of the last complete read (merge_window_repositories.read_at), which the evaluator
// judges against GitHubReadBound (mergewindow.BuildSnapshot), and the hold a failed read of the
// merge queue puts on the refreshes (pull_request_window_facts.queue_retry_at), WindowReconcileInterval
// past the failure, which a refresh compares with the database's now. A run whose speed set either
// would post what its speed decided, so the replay sets both on its own clock: read_at to the
// replay's time of the pass that completed the read, and a hold until the next complete pass, which
// comes within WindowReconcileInterval of the failure and decides as the hold's end would: it
// clears the hold where it reads the queue, and holds the refreshes another interval where its
// read fails too.

// reconcilePass runs one complete pass of the window reconcile at at, and sets the values it
// stamped on the database's clock on the replay's. A pass a read refused leaves read_at as it was,
// as in Dispatch.
func (rp *replay) reconcilePass(ctx context.Context, at time.Time) error {
	var before *time.Time
	err := rp.pool.QueryRow(ctx, `select read_at from merge_window_repositories where repo = $1`, rp.rec.Repo).Scan(&before)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the window's last complete read: %w", err)
	}
	if err := rp.reconcile.Pass(ctx); err != nil {
		rp.log.Warn("merge window replay: the reconcile's pass failed", "at", at, "error", err)
	}
	if _, err := rp.pool.Exec(ctx, `update merge_window_repositories set read_at = $2 where repo = $1 and read_at is distinct from $3::timestamptz`,
		rp.rec.Repo, at, before); err != nil {
		return fmt.Errorf("stamp the window's complete read with the replay's time: %w", err)
	}
	return rp.holdQueueRetries(ctx)
}

// refresh runs the window reconcile's refresh, as its runner does on the wake an event sends, and
// sets the hold a failed queue read puts on the replay's clock.
func (rp *replay) refresh(ctx context.Context) error {
	if err := rp.reconcile.Refresh(ctx); err != nil {
		rp.log.Warn("merge window replay: the reconcile's refresh failed", "at", rp.clock.Now(), "error", err)
	}
	return rp.holdQueueRetries(ctx)
}

// holdQueueRetries holds the refreshes' reads of the merge queue that a failed read held off
// until the next complete pass reads it.
func (rp *replay) holdQueueRetries(ctx context.Context) error {
	if _, err := rp.pool.Exec(ctx, `update pull_request_window_facts set queue_retry_at = 'infinity'
		where repo = $1 and queue_retry_at is not null and queue_retry_at <> 'infinity'`, rp.rec.Repo); err != nil {
		return fmt.Errorf("hold the refreshes' queue reads until the next complete pass: %w", err)
	}
	return nil
}

// seed writes the store as Dispatch held it at From: each project an issue of the record is in,
// each issue that existed by then, and each pull request open then, delivered as its opening with
// its reviews, its head's settled checks and its queue place, then the refresh they ask for.
func (rp *replay) seed(ctx context.Context) error {
	rec := rp.rec
	for _, issue := range rec.Issues {
		if _, ok := rec.IssueAt(issue.Key, rec.From); ok {
			if err := rp.createIssue(ctx, &issue); err != nil {
				return err
			}
		}
	}
	for _, issue := range rec.Issues {
		if rp.issues[issue.Key] {
			if err := rp.writeIssue(ctx, issue.Key, rec.From); err != nil {
				return err
			}
		}
	}
	for i := range rec.Pulls {
		p := &rec.Pulls[i]
		s, ok := rec.PullAt(p.Number, rec.From)
		if !ok || s.State != "open" {
			continue
		}
		if issue, ok := rec.AttributionAt(p.Number, rec.From); ok {
			rp.attributed[p.Number] = &issue
		}
		if err := rp.deliverPull(ctx, p, rec.From, "opened"); err != nil {
			return err
		}
		type opinion struct {
			at        time.Time
			review    *Review
			dismissed bool
		}
		var opinions []opinion
		for k := range p.Reviews {
			v := &p.Reviews[k]
			if !v.SubmittedAt.After(rec.From) {
				opinions = append(opinions, opinion{v.SubmittedAt, v, false})
			}
			if v.DismissedAt != nil && !v.DismissedAt.After(rec.From) {
				opinions = append(opinions, opinion{*v.DismissedAt, v, true})
			}
		}
		slices.SortStableFunc(opinions, func(a, b opinion) int { return a.at.Compare(b.at) })
		for _, o := range opinions {
			if _, err := rp.deliver(ctx, reviewPayload(p.Number, o.review, o.dismissed, s.Head)); err != nil {
				return err
			}
		}
		if _, err := rp.settle(ctx, p.Number, s.Head, rec.From); err != nil {
			return err
		}
		if s.Queued {
			if err := rp.deliverPull(ctx, p, rec.From, "enqueued"); err != nil {
				return err
			}
		}
	}
	return rp.refresh(ctx)
}

// eventKind is what an event changes. Events of one time apply in kind order, then by number.
type eventKind int

const (
	kindOpen eventKind = iota
	kindPush
	kindBase
	kindDraft
	kindText
	kindReview
	kindCheck
	kindQueue
	kindClose
	kindReopen
	kindMerge // a pull request's merge, and a push of the default branch (number 0)
	kindStack
	kindIssue
	kindAttribution // a change of Dispatch's attribution, or of whether it is read
)

// event is one change of the record at one time. number is the pull request's, the issue's for
// an issue change, and 0 for a push of the default branch.
type event struct {
	at     time.Time
	kind   eventKind
	number int
	seq    int
	// review and dismissed are a review event's; head is a check event's head and a push's new
	// head, and before the head that push moved from; queued is a queue event's entry or exit;
	// draft a draft change's flag; issue an issue change's key.
	review    *Review
	dismissed bool
	head      string
	before    string
	queued    bool
	draft     bool
	issue     string
}

// events is every change of the record in (From, To), in the order the replay applies them.
func (rp *replay) events() []event {
	rec := rp.rec
	var events []event
	add := func(e event) {
		if e.at.After(rec.From) && e.at.Before(rec.To) {
			e.seq = len(events)
			events = append(events, e)
		}
	}
	for i := range rec.Pulls {
		p := &rec.Pulls[i]
		n := p.Number
		changed := func(at time.Time, kind eventKind) {
			if at.After(p.Opened) {
				add(event{at: at, kind: kind, number: n})
			}
		}
		add(event{at: p.Opened, kind: kindOpen, number: n})
		for _, h := range p.Heads {
			changed(h.At, kindPush)
		}
		for _, b := range p.Bases {
			changed(b.At, kindBase)
		}
		for _, d := range p.Drafts {
			if d.At.After(p.Opened) {
				add(event{at: d.At, kind: kindDraft, number: n, draft: d.Draft})
			}
		}
		for _, t := range slices.Concat(p.Titles, p.Bodies) {
			changed(t.At, kindText)
		}
		for k := range p.Reviews {
			v := &p.Reviews[k]
			add(event{at: v.SubmittedAt, kind: kindReview, number: n, review: v})
			if v.DismissedAt != nil {
				add(event{at: *v.DismissedAt, kind: kindReview, number: n, review: v, dismissed: true})
			}
		}
		for _, c := range p.Checks {
			if c.CompletedAt != nil {
				add(event{at: *c.CompletedAt, kind: kindCheck, number: n, head: c.Head})
			}
		}
		for _, q := range p.Queue {
			add(event{at: q.Entered, kind: kindQueue, number: n, queued: true})
			if q.Left != nil {
				add(event{at: *q.Left, kind: kindQueue, number: n})
			}
		}
		for _, s := range p.States {
			switch s.State {
			case "closed":
				changed(s.At, kindClose)
			case "open":
				changed(s.At, kindReopen)
			case "merged":
				changed(s.At, kindMerge)
			}
		}
		for _, s := range p.Stacks {
			changed(s.At, kindStack)
		}
		for _, a := range p.Attribution {
			add(event{at: a.At, kind: kindAttribution, number: n})
		}
	}
	for k := 1; k < len(rec.Main); k++ {
		add(event{at: rec.Main[k].At, kind: kindMerge, before: rec.Main[k-1].SHA, head: rec.Main[k].SHA})
	}
	for _, issue := range rec.Issues {
		for _, s := range issue.States {
			add(event{at: s.At, kind: kindIssue, number: issue.Number, issue: issue.Key})
		}
	}
	// Each bound of a span in which an attribution, or the issue it names, is unread writes the
	// head rows it covers again.
	for _, u := range rec.Unread {
		for _, at := range []time.Time{u.From, u.To} {
			switch u.Kind {
			case UnreadAttribution:
				add(event{at: at, kind: kindAttribution, number: u.Pull})
			case UnreadIssue:
				for _, p := range rec.Pulls {
					add(event{at: at, kind: kindAttribution, number: p.Number})
				}
			}
		}
	}
	slices.SortFunc(events, func(a, b event) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.kind, b.kind), cmp.Compare(a.number, b.number), cmp.Compare(a.seq, b.seq))
	})
	return events
}

// apply applies one event at its time, the clock already set there: it delivers the event
// through Dispatch's intake and runs the refresh it asks for. It answers whether the event wakes
// the evaluator, as the writes of the window's facts do (mergewindow.MergeWindowChannel): a review
// and a settlement of checks wake it only where the intake wrote a fact, which a COMMENTED review
// does not, nor a settlement the record holds unread or not all completed, nor one the window
// already holds; an issue change wakes none.
func (rp *replay) apply(ctx context.Context, e event) (bool, error) {
	rec := rp.rec
	switch e.kind {
	case kindIssue:
		if !rp.issues[e.issue] {
			issue, _ := rec.Issue(e.issue)
			if err := rp.createIssue(ctx, issue); err != nil {
				return false, err
			}
		}
		return false, rp.writeIssue(ctx, e.issue, e.at)
	case kindAttribution:
		if issue, ok := rec.AttributionAt(e.number, e.at); ok {
			rp.attributed[e.number] = &issue
		}
		return true, rp.writeHead(ctx, e.number, e.at)
	case kindMerge:
		if e.number == 0 {
			_, err := rp.deliver(ctx, map[string]any{"kind": "push", "ref": "refs/heads/" + rec.DefaultBranch, "before": e.before, "after": e.head})
			return true, err
		}
	}
	p, held := rec.Pull(e.number)
	s, opened := rec.PullAt(e.number, e.at)
	if !held || !opened {
		return false, nil
	}
	switch e.kind {
	case kindOpen:
		return true, rp.deliverPull(ctx, p, e.at, "opened")
	case kindPush, kindBase:
		action := "synchronize"
		if e.kind == kindBase {
			action = "edited"
		}
		if err := rp.deliverPull(ctx, p, e.at, action); err != nil {
			return false, err
		}
		return true, rp.refresh(ctx)
	case kindDraft:
		action := "ready_for_review"
		if e.draft {
			action = "converted_to_draft"
		}
		return true, rp.deliverPull(ctx, p, e.at, action)
	case kindText, kindStack:
		return true, rp.deliverPull(ctx, p, e.at, "edited")
	case kindReview:
		wrote, err := rp.deliver(ctx, reviewPayload(p.Number, e.review, e.dismissed, s.Head))
		if err != nil {
			return false, err
		}
		if !e.dismissed && e.review.State == "APPROVED" {
			return wrote, rp.refresh(ctx)
		}
		return wrote, nil
	case kindCheck:
		return rp.settle(ctx, p.Number, e.head, e.at)
	case kindQueue:
		action := "dequeued"
		if e.queued {
			action = "enqueued"
		}
		if err := rp.deliverPull(ctx, p, e.at, action); err != nil {
			return false, err
		}
		return true, rp.refresh(ctx)
	case kindClose, kindMerge:
		return true, rp.deliverPull(ctx, p, e.at, "closed")
	case kindReopen:
		return true, rp.deliverPull(ctx, p, e.at, "reopened")
	}
	return true, nil
}

// deliver records one envelope payload of the record's repository as the intake does
// (delivery.RecordWindowEnvelope), and answers whether it wrote a fact of the window.
func (rp *replay) deliver(ctx context.Context, payload map[string]any) (bool, error) {
	payload["repo"] = rp.rec.Repo
	encoded, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	wrote, err := delivery.RecordWindowEnvelope(ctx, rp.pool, []string{rp.rec.Repo}, string(encoded))
	if err != nil {
		// A push names no action and no pull request, and a settlement of checks no action.
		what := fmt.Sprint(payload["kind"])
		if action, ok := payload["action"]; ok {
			what += " " + fmt.Sprint(action)
		}
		what += " event"
		if number, ok := payload["number"]; ok {
			what += fmt.Sprintf(" of #%v", number)
		}
		return false, fmt.Errorf("record the %s at %s: %w", what, stamp(rp.clock.Now()), err)
	}
	return wrote, nil
}

// deliverPull delivers a pr event of pull request p at at with action, as the intake records one:
// its head row first, then its window facts. The payload carries the pull request as GitHub held
// it then, and its stack as the listener reads it with every event, but where the record holds
// its stack unread.
func (rp *replay) deliverPull(ctx context.Context, p *Pull, at time.Time, action string) error {
	s, ok := rp.rec.PullAt(p.Number, at)
	if !ok {
		return nil
	}
	if err := rp.writeHead(ctx, p.Number, at); err != nil {
		return err
	}
	state := "open"
	if s.State != "open" {
		state = "closed"
	}
	payload := map[string]any{"kind": "pr", "action": action, "number": strconv.Itoa(p.Number), "head_sha": s.Head, "head_ref": p.HeadRef,
		"base_ref": s.Base, "draft": strconv.FormatBool(s.Draft), "title": s.Title, "body": s.Body, "url": p.URL, "state": state,
		"updated_at": s.UpdatedAt.UTC().Format(time.RFC3339)}
	if p.HeadRepo != "" {
		payload["head_repo"] = p.HeadRepo
	}
	if s.State == "merged" {
		payload["merged"], payload["merge_commit_sha"], payload["merged_at"] = "true", p.MergeCommit, s.MergedAt.UTC().Format(time.RFC3339)
	}
	if _, unread := rp.rec.UnreadAt(UnreadStack, at, func(u Unread) bool { return u.Pull == p.Number }); !unread {
		payload["stack_read"] = "true"
		if s.Stack != nil && s.Stack.Number != nil {
			payload["stack_number"], payload["stack_base_ref"] = strconv.Itoa(*s.Stack.Number), s.Stack.Trunk
		}
	}
	_, err := rp.deliver(ctx, payload)
	return err
}

// writeHead writes pull request n's head row as it stands at at, as mergewindowtest.Harness.Deliver
// writes one: a complete attribution, read at at, of the issue Dispatch attributed it to. Where
// Dispatch had attributed it to nothing yet, or the record holds its attribution or that issue
// unread, the row names no issue and no read, which the window takes as the Dispatch issue of #n
// not read.
func (rp *replay) writeHead(ctx context.Context, n int, at time.Time) error {
	p, held := rp.rec.Pull(n)
	s, opened := rp.rec.PullAt(n, at)
	if !held || !opened {
		return nil
	}
	head := delivery.PullRequestHead{Repo: rp.rec.Repo, Number: n, HeadSHA: s.Head, HeadRef: p.HeadRef, BaseRef: s.Base, State: s.State,
		AttributionComplete: true, Title: s.Title, URL: p.URL}
	if s.State == "merged" {
		merged := s.MergedAt
		head.MergeCommitSHA, head.MergedAt = p.MergeCommit, &merged
	}
	if issue := rp.attributed[n]; issue != nil && !rp.attributionUnread(n, *issue, at) {
		checked := at
		head.CheckedAt = &checked
		if *issue != "" {
			head.IssueKey = new(*issue)
		}
	}
	if err := delivery.UpsertPullRequestHead(ctx, rp.pool, nil, head); err != nil {
		return fmt.Errorf("write the head row of #%d at %s: %w", n, stamp(at), err)
	}
	return nil
}

// attributionUnread is whether the record holds pull request n's attribution, or issue, the issue
// it names, unread at at.
func (rp *replay) attributionUnread(n int, issue string, at time.Time) bool {
	if _, unread := rp.rec.UnreadAt(UnreadAttribution, at, func(u Unread) bool { return u.Pull == n }); unread {
		return true
	}
	_, unread := rp.rec.UnreadAt(UnreadIssue, at, func(u Unread) bool { return issue != "" && u.Issue == issue })
	return unread
}

// createIssue writes issue's row, and its project's where none is, as a new issue: its fields are
// written by writeIssue.
func (rp *replay) createIssue(ctx context.Context, issue *Issue) error {
	if _, err := rp.pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'merge-window-replay') on conflict do nothing`,
		issue.Project); err != nil {
		return fmt.Errorf("write the project %s: %w", issue.Project, err)
	}
	if _, err := rp.pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, $2, $3, $1, 'todo', '{"kind":"system","id":"merge-window-replay"}', '')`, issue.Key, issue.Project, issue.Number); err != nil {
		return fmt.Errorf("write the issue %s: %w", issue.Key, err)
	}
	rp.issues[issue.Key] = true
	return nil
}

// writeIssue writes issue key's own fields as they stand at at: its priority, its board rank,
// its parent and its status.
func (rp *replay) writeIssue(ctx context.Context, key string, at time.Time) error {
	s, ok := rp.rec.IssueAt(key, at)
	if !ok {
		return nil
	}
	if _, err := rp.pool.Exec(ctx, `update issues set priority = $2, rank = $3, parent_key = nullif($4, ''), status = coalesce(nullif($5, ''), status) where key = $1`,
		key, s.Priority, s.Rank, s.Parent, s.Status); err != nil {
		return fmt.Errorf("write the issue %s at %s: %w", key, stamp(at), err)
	}
	return nil
}

// settle delivers the listener's settlement of pull request n's checks at head as they stand at
// at, where every check of the record there has completed and the record holds them read, and
// answers whether the intake wrote it: a settlement the window already holds writes nothing.
func (rp *replay) settle(ctx context.Context, n int, head string, at time.Time) (bool, error) {
	if rp.rec.checksUnread(n, head, at) {
		return false, nil
	}
	state, present, settled, err := rp.rec.ciState(n, head, at)
	if err != nil || !present || !settled {
		return false, err
	}
	raw, err := json.Marshal(cistore.SummaryOf(state))
	if err != nil {
		return false, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, err
	}
	return rp.deliver(ctx, payload)
}

// reviewPayload is the review event of pull request n's review v, its dismissal where dismissed,
// at head, the pull request's head then.
func reviewPayload(n int, v *Review, dismissed bool, head string) map[string]any {
	payload := map[string]any{"kind": "review", "action": "submitted", "number": strconv.Itoa(n), "author": v.Author,
		"review_id": strconv.FormatInt(v.ID, 10), "state": strings.ToLower(v.State), "commit_id": v.Commit, "head_sha": head,
		"submitted_at": v.SubmittedAt.UTC().Format(time.RFC3339Nano)}
	if dismissed {
		payload["action"], payload["state"] = "dismissed", "dismissed"
	}
	return payload
}

// judge matches each post of the pass that just ran to the verdict it published. The verdicts are
// rebuilt from the snapshot the pass loaded as the evaluator judges it: its approval carries from
// the record's forward-merge answers (carry), then mergewindow.Evaluate with the record's answers
// at the snapshot's base to the questions mergewindow.Needed asks. A create matches the verdict of
// its head with its conclusion, title and summary; a patch the one with its title and summary. A
// patch at a head where a pull request's queue place is a stay (mergewindow.PullRequest.QueueStay)
// keeps the run published there, with a summary of the evaluator's own wording around the verdict:
// it is kept as a queue stay with its head's verdict.
func (rp *replay) judge() {
	posts := rp.github.takePosts()
	if len(posts) == 0 {
		return
	}
	var verdicts []mergewindow.HeadVerdict
	stays := map[string]bool{}
	if rp.loaded != nil {
		s := carry(rp.worker, *rp.loaded)
		verdicts = mergewindow.Evaluate(s, answersOf(rp.worker, s))
		for _, p := range s.PullRequests {
			if p.QueueStay {
				stays[p.Head] = true
			}
		}
	}
	for _, post := range posts {
		k := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool {
			return v.Head == post.Head && v.Title == post.Title && v.Summary == post.Summary &&
				(post.Method == http.MethodPatch || v.Conclusion == post.Conclusion)
		})
		// A post keeps a copy of its verdict, so the pass's other verdicts are not kept with it.
		switch {
		case k >= 0:
			post.Verdict = new(verdicts[k])
		case post.Method == http.MethodPatch && stays[post.Head]:
			post.QueueStay = true
			if k := slices.IndexFunc(verdicts, func(v mergewindow.HeadVerdict) bool { return v.Head == post.Head }); k >= 0 {
				post.Verdict = new(verdicts[k])
			}
		default:
			rp.result.Unmatched = append(rp.result.Unmatched, len(rp.result.Posts))
		}
		rp.result.Posts = append(rp.result.Posts, post)
	}
}

// carry is s with the evaluator's approval carries filled in, as (*mergewindow.Evaluator).carry
// fills them from the worker: a pull request that is not queued with its queue place read and has
// no approval at its head carries each approved commit the record answers forward-merged to its
// head (CarriedFrom), and its approval carry is unread where a pair has no answer and no answered
// pair carries. With no base read the worker is asked nothing, so every carry is unread.
func carry(w *fakeWorker, s mergewindow.Snapshot) mergewindow.Snapshot {
	s.PullRequests = slices.Clone(s.PullRequests)
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		queued := p.Queued && !slices.Contains(p.Unread, mergewindow.UnreadQueue)
		if queued || slices.ContainsFunc(p.Approvals, func(a mergewindow.Approval) bool { return a.Commit == p.Head }) {
			continue
		}
		standing, unanswered := false, false
		for _, a := range p.Approvals {
			answer, ok := conflicts.ForwardMergeAnswer{}, false
			if s.BaseSHA != "" {
				answer, ok = w.forwardMergeAt(s.BaseSHA, conflicts.ForwardMergePair{From: a.Commit, To: p.Head})
			}
			if !ok || answer.Error != "" {
				unanswered = true
				continue
			}
			p.CarriedFrom = maps.Clone(p.CarriedFrom)
			if p.CarriedFrom == nil {
				p.CarriedFrom = map[string]bool{}
			}
			p.CarriedFrom[a.Commit] = answer.ForwardMergeOnly
			standing = standing || answer.ForwardMergeOnly
		}
		if unanswered && !standing && !slices.Contains(p.Unread, mergewindow.UnreadCarry) {
			p.Unread = append(slices.Clone(p.Unread), mergewindow.UnreadCarry)
		}
	}
	return s
}

// answersOf is the record's answers at s's base to every question the verdicts of s ask, as the
// evaluator gets them from the worker; a question the record holds no answer for is left out. A
// repository whose GitHub facts are unread asks nothing.
func answersOf(w *fakeWorker, s mergewindow.Snapshot) mergewindow.Answers {
	answers := mergewindow.Answers{}
	if s.Unread != "" {
		return answers
	}
	for _, q := range mergewindow.Needed(s) {
		if a, ok := w.answerAt(s.BaseSHA, q); ok {
			answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = a
		}
	}
	return answers
}

// guard is the transport of every client the replay builds: it sends a request to one of the two
// fakes through base, and refuses, without sending it, and keeps any request to another host.
type guard struct {
	base    http.RoundTripper
	clock   clock.Clock
	allowed map[string]bool

	mu      sync.Mutex
	foreign []Request
}

func (g *guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.allowed[r.URL.Host] {
		return g.base.RoundTrip(r)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	g.mu.Lock()
	g.foreign = append(g.foreign, Request{At: g.clock.Now(), Method: r.Method, Host: r.URL.Host, Path: r.URL.Path})
	g.mu.Unlock()
	return nil, fmt.Errorf("the replay sends no request to %s", r.URL.Host)
}

// refused is every request the guard refused, in order.
func (g *guard) refused() []Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.foreign)
}

// hostOf is the host and port of a server's URL.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Host
}
