package cireconcile

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// unreadHead is one open pull request's head an event left unread for CI, as pull_request_heads
// stores it: the repository under the row's name, the pull request's number, and the head commit.
// The row's name is canonical but lower-cased where a rename pair maps it, while every CI record
// is keyed by the name GitHub gives the repository, in GitHub's case (cistore.Key does not
// lower-case); so the pass keys records by GitHub's name, which a head's read answers (githubName).
type unreadHead struct {
	repo   string
	number int
	sha    string
}

// unreadHeadsQuery reads the open heads no pass has taken up since an event moved them: a row
// whose ci_read_sha is not its head_sha. Every write of a row's head -- the `pull_request` event's,
// the delivery reconcile's read, a read-through -- moves head_sha and leaves ci_read_sha where it
// was, so a new head commit is unread with no writer having to say so, and a write that does not
// move the head leaves a head the pass took up as it is. A head is taken up only once its event is
// $1 seconds old (UnreadGrace), so its own check runs' webhooks have reached the listener first.
// The heads the pass waits on (waits.go), named by the arrays $3, $4 and $5, are left out, so a
// head waiting holds no place of the $2 a pass takes up. The oldest are taken first. The partial
// index of migration 20261130021129, pull_request_heads_ci_unread, holds exactly the rows this
// reads from, so the read never touches a head a pass has taken up, nor a closed or merged pull
// request.
const unreadHeadsQuery = `
	select h.repo, h.number, h.head_sha from pull_request_heads h
	where h.state = 'open' and h.head_sha <> '' and h.ci_read_sha is distinct from h.head_sha
	  and (h.event_at is null or h.event_at <= now() - make_interval(secs => $1))
	  and not exists (
		select 1 from unnest($3::text[], $4::bigint[], $5::text[]) as w(repo, number, sha)
		where w.repo = h.repo and w.number = h.number and w.sha = h.head_sha)
	order by h.event_at nulls first, h.repo, h.number
	limit $2`

// unreadHeads reads at most limit open heads an event left unread for CI, whose event is at least
// grace old, leaving out the heads the pass waits on at now (unreadHeadsQuery), and answers how
// many it left out.
func (r *Reconciler) unreadHeads(ctx context.Context, grace time.Duration, limit int, now time.Time) ([]unreadHead, int, error) {
	repos, numbers, shas := r.waitingHeads(now)
	rows, err := r.Pool.Query(ctx, unreadHeadsQuery, grace.Seconds(), limit, repos, numbers, shas)
	if err != nil {
		return nil, len(repos), err
	}
	defer rows.Close()
	var heads []unreadHead
	for rows.Next() {
		var head unreadHead
		if err := rows.Scan(&head.repo, &head.number, &head.sha); err != nil {
			return nil, len(repos), err
		}
		heads = append(heads, head)
	}
	return heads, len(repos), rows.Err()
}

// stampRead marks head taken up: its row's ci_read_sha becomes the head it was taken up at, and
// only where the row still holds that head, so a head an event moved since the pass read the row
// stays unread for the next pass. The pass forgets any wait of the head. A stamp that fails is
// logged, and the head comes back to the next pass, which finds its record and stamps it then.
func (r *Reconciler) stampRead(ctx context.Context, head unreadHead) {
	delete(r.headWaits, head.key())
	if _, err := r.Pool.Exec(ctx, `
		update pull_request_heads set ci_read_sha = $3
		where repo = $1 and number = $2 and head_sha = $3
	`, head.repo, head.number, head.sha); err != nil {
		r.Logger.Warn("ci reconcile did not stamp a head it took up", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
	}
}

// Pass runs one reconcile pass within ctx and logs exactly one INFO line for it: the pass line
// (report), or, for a pass that could not bind the CI record writer, the line saying so. It also
// records the pass in ci_reconcile_passes (passes.go), and how the pass ended, which the line
// does not say, since a pass its caller cancelled logs the line a pass that finished logs.
//
// The pass takes up the open heads an event left unread for CI (unreadHeads), oldest first, and
// for each asks the CI bucket whether the head's record carries it on by itself (cistore's
// CarriesHead): a record a webhook marked (cistore's State.Webhook) that holds a check run, whose
// head settles or whose unfinished run the listener asks Dispatch to read, or GitHub Actions'
// suite waiting for a person to approve its run, which holds the head and has the listener ask for
// reads too. Such a head is stamped read with no GitHub call. One with no record, or whose record
// carries nothing, is read from GitHub whole (readWhole) and recorded by the record's own rules
// (record), under the name GitHub gives the repository. So a pass costs GitHub the heads whose
// record no webhook has marked and nothing for the rest.
//
// A head whose record a webhook marked is stamped after its read. A head whose record no webhook
// has marked is never stamped while that lasts: a fork's head, whose webhooks name no pull request,
// a head whose every delivery was lost, and a head whose record was last written by a writer that
// does not know the mark -- every record in the bucket when this release is deployed -- until a
// webhook of the head marks it. The pass cannot tell such a record from one only Dispatch's reads
// change, so it reads the head again after a wait that doubles from 10 minutes to 6 hours, for as
// long as the pull request is open at that commit (waits.go), and a rerun, a reopen, a
// workflow_run chain or a late App's check reaches the record at the next read. A head whose read
// failed is left unread and read again after the verify loop's wait, 1 minute doubled to 8; one
// whose read no later read mends (permanentVerifyFailure) is stamped and named at WARN.
//
// A pass that took up its heads with no rate limit ending it then reads each CI-results run an
// event missed (readCIResultsRuns): the completed runs of the two CI-results workflows of each
// repository a project defaults to, created since the listing's watermark, or once each
// CIResultsSweepInterval since CIResultsSweepReach ago, the longest a run can hold a fresh report,
// resumed from the sweep's own position where a pass cut it short (readRunsOf), whose latest
// attempt no read is recorded of, at most CIResultsReadsPerPass of them, each read with the reader
// of CI-results runs (CIResults) under the same bound, pace and limits as the heads. Its counts are
// on the pass's one line (report).
//
// The pass's loop belongs to its caller, which runs it under Lease every Interval. PassTimeout is
// that same interval, and the pass is bound at it: a pass too big for one interval ends on that
// bound, and the heads and the runs it did not reach stay for the next.
//
// Each pass is one attempt at reading GitHub (githubreads), recorded through GitHubReads when it
// ends: the GitHub client notes on it each request and each failure no caller takes as data, and
// the pass notes each head it gave up and a rate limit that ends the pass. A read the pass's own
// ending killed is none of those (cutShort), and a pass its caller cancelled, which is this
// process shutting down, records nothing. Begin also names the read as the caller kind its calls
// to GitHub are counted under, for the rate reading.
func (r *Reconciler) Pass(ctx context.Context) {
	started := time.Now()
	c := counts{paced: true}
	// The context the caller handed this pass, kept before the pass's own bound goes on it. Its
	// cancellation is the process shutting down, which the row records apart from the bound
	// (passOutcome). It is what the attempt is recorded on, so a pass cut by its own bound is
	// recorded and one cut by the shutdown is not.
	caller := ctx
	ctx, attempt := githubreads.Begin(ctx, githubreads.CIReconcile)
	defer githubreads.Finish(caller, attempt, r.GitHubReads, r.Logger)
	if r.PassTimeout > 0 {
		bounded, done := r.deadlineClock().WithTimeout(ctx, r.PassTimeout)
		defer done()
		ctx = bounded
	}
	// The row this pass leaves behind, opened before it reads anything and closed on every way
	// out below, on a context detached from the pass's own (duty.LeaseCall).
	var at *stop
	record := r.beginPass()
	defer func() { r.endPass(record, &c, at, caller.Err() != nil) }()
	// A limit in force ends the pass before it binds anything or reads GitHub: the App's budget is
	// shared, and a process that waits out a limit another met is why it is recorded at all.
	if at = r.limited(ctx, githubapp.AppScope); at != nil {
		githubreads.NoteFailure(ctx, at.ended("before it took up any head"))
		r.report(&c, at, time.Since(started))
		return
	}
	// The writer is bound for this pass alone, never kept for the next: when nats.go gives up on
	// a connection the bus dials a replacement and installs it under the client, and a writer
	// held from before that would write through the connection nats.go gave up on.
	writer, err := r.Open()
	if err != nil {
		// The listener makes the CI bucket and Dispatch's NATS connects in the background, and
		// every pass binds the writer afresh, so a pass before either, or one while NATS is down,
		// is no fault: it takes up nothing, logs no pass line, and a later pass binds the writer
		// again. Its row is closed as complete with every count at zero.
		r.Logger.Info("ci reconcile pass bound no CI record writer", "error", err)
		return
	}
	r.checkApp(ctx)
	var where string
	at, where = r.takeUp(ctx, writer, &c)
	if at == nil {
		at, where = r.readCIResultsRuns(ctx, &c)
	}
	if at != nil {
		// A limit GitHub answered is noted already by the client, and stays the cause; a limit
		// the pass read from the shared ledger is noted here alone.
		githubreads.NoteFailure(ctx, at.ended("at "+where))
	}
	r.report(&c, at, time.Since(started))
}

// takeUp takes up the unread heads of one pass in turn (takeUpHead), until the last of them, the
// pass's own bound or a rate limit, and answers the limit that ended it with the head it ended at.
func (r *Reconciler) takeUp(ctx context.Context, writer Writer, c *counts) (*stop, string) {
	heads, held, err := r.unreadHeads(ctx, UnreadGrace, UnreadPerPass, r.clock())
	c.held = held
	if err != nil {
		if !r.cutShort(ctx, c) {
			r.Logger.Warn("ci reconcile read no unread heads", "error", err)
		}
		return nil, ""
	}
	for _, head := range heads {
		if r.cutShort(ctx, c) {
			return nil, ""
		}
		c.unread++
		if at := r.takeUpHead(ctx, writer, head, c); at != nil {
			return at, head.repo + "#" + strconv.Itoa(head.number)
		}
	}
	return nil, ""
}

// takeUpHead takes up one unread head: it stamps a head whose record carries it on by itself, and
// reads and records one whose record does not, or that has none (Pass). It answers the rate limit
// that ended the pass at this head, which leaves the head unread, and nil for every other outcome.
func (r *Reconciler) takeUpHead(ctx context.Context, writer Writer, head unreadHead, c *counts) *stop {
	owner, name, err := refs.SplitGitHubRepo(r.githubName(head.repo))
	if err != nil {
		// A name GitHub does not allow can name no record and no repository a read reaches.
		c.gaveUp++
		r.Logger.Warn("ci reconcile gave up a head whose repository name GitHub does not allow", "repository", head.repo, "pr", head.number, "error", err)
		r.stampRead(ctx, head)
		return nil
	}
	number := strconv.Itoa(head.number)
	carried, err := writer.CarriesHead(owner, name, number, head.sha)
	if err != nil {
		c.failed++
		r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read whether a head's CI record carries it", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return nil
	}
	if carried {
		c.recorded++
		r.stampRead(ctx, head)
		return nil
	}
	if at := r.limited(ctx, githubapp.AppScope); at != nil {
		return at
	}
	fail := func(err error) {
		githubreads.NoteFailure(ctx, err)
		if permanentVerifyFailure(err) {
			c.gaveUp++
			r.Logger.Warn("ci reconcile gave up a head: no later read of it mends its failure",
				"repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
			r.stampRead(ctx, head)
			return
		}
		c.failed++
		retry := r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read a head", "repository", head.repo, "pr", head.number, "sha", head.sha,
			"retry_in", retry.String(), "error", err)
	}
	token, statuses, err := r.GitHub.RepositoryTokenWithStatuses(ctx, owner, name)
	if at := stopAt(err, githubapp.AppScope); at != nil {
		return at
	}
	if err != nil {
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		return at
	}
	pull := pullHead{token: token, scope: scope, owner: owner, repo: name, number: number, sha: head.sha, statuses: statuses}
	answer, err := r.readWhole(ctx, pull, c)
	if err != nil {
		if at := stopAt(err, scope); at != nil {
			return at
		}
		if !r.cutShort(ctx, c) {
			fail(err)
		}
		return nil
	}
	// The record is keyed by the name GitHub gave the repository in its answer, the name the
	// listener's webhook records are keyed by, which the row may spell in another case.
	if gitHubOwner, gitHubName, ok := r.learnGitHubName(head.repo, answer.suites); ok {
		pull.owner, pull.repo = gitHubOwner, gitHubName
	}
	changed, ok := r.record(ctx, writer, pull, answer)
	c.heads++
	c.mark(pull)
	if changed {
		c.records++
	}
	if !ok {
		// A write that a later read might make land did not: the head stays unread, and a pass
		// after the wait, finding no record or one without what GitHub holds, reads it again.
		c.failed++
		r.headFailed(head, r.clock())
		return nil
	}
	// The head is stamped once its record carries it on by itself (cistore's CarriesHead), which
	// the record decides and keeps across a restart. A head whose record no webhook has marked, or
	// that holds no check run at all, is left unread for a read after a wait: nothing else reads
	// it again.
	carried, err = writer.CarriesHead(pull.owner, pull.repo, number, head.sha)
	if err != nil {
		c.failed++
		r.headFailed(head, r.clock())
		r.Logger.Warn("ci reconcile did not read whether a head's CI record carries it", "repository", head.repo, "pr", head.number, "sha", head.sha, "error", err)
		return nil
	}
	if !carried {
		c.waiting++
		retry := r.headUnrecorded(head, r.clock())
		r.Logger.Info("ci reconcile reads a head again later: its record carries nothing on by itself",
			"repository", head.repo, "pr", head.number, "sha", head.sha, "retry_in", retry.String())
		return nil
	}
	r.stampRead(ctx, head)
	return nil
}

// githubName is the name GitHub gives the repository a row names, as a head's read last answered
// it (learnGitHubName), and the row's own name before any read has.
func (r *Reconciler) githubName(row string) string {
	if known, ok := r.githubNames[row]; ok {
		return known
	}
	return row
}

// learnGitHubName takes the name GitHub gives a row's repository from the check suites of a
// head's read -- each carries its repository's full_name, in GitHub's case -- remembers it for
// the row's later heads, and answers it split into owner and name. A read that answered no suite
// names nothing, and the row's own name stands.
func (r *Reconciler) learnGitHubName(row string, suites []object) (owner, name string, ok bool) {
	for _, suite := range suites {
		repository, _ := suite["repository"].(map[string]any)
		fullName, _ := repository["full_name"].(string)
		owner, name, err := refs.SplitGitHubRepo(fullName)
		if err != nil {
			continue
		}
		remember(&r.githubNames, row, fullName)
		return owner, name, true
	}
	return "", "", false
}

// cutShort reports whether the pass's time is up: its own bound (PassTimeout) has passed, or the
// caller whose loop runs it cancelled it. The pass ends where it stands on either, and logs the
// one line every pass logs. It is also what tells a failed read that is the pass's own ending from
// one that is the head's own fault: a request the ending killed is named at no WARN, and the head
// stays unread.
func (r *Reconciler) cutShort(ctx context.Context, c *counts) bool {
	if ctx.Err() == nil {
		return false
	}
	// Only the pass's own bound is the deadline the line reports: a cancelled caller is the
	// process going down, which is not a pass that ran out of its interval.
	c.deadline = c.deadline || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return true
}
