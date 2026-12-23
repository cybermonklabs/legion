package delivery

// The merge window's apply of one GitHub event (dispatch://INFRA-7964, t-window-events; INFRA-3663's
// design, section 5.7): the window keeps its state from GitHub's events, and its repair pass
// (WindowReconcile.Repair) reads only what an event leaves owed.
//
// The delivery intake routes every window envelope here (Intake.route), after the delivery
// handler, so the head row the window reads is this event's. The window takes GitHub's body where
// the envelope carries one (githubbody.Of, and the kind views PullRequestOf, ReviewOf and PushOf)
// and the capped payload where it carries none (a listener before bodies, or with them off). A
// marker, the stand-in for a body too large for one message, builds no fact: it owes one read of the
// pull request it names (merge_window_repairs), and a push's marker moves the base from the heads it
// names and owes the CODEOWNERS file a read. A merge_conflict of GitHub's Event Streams owes one read
// of the pull request it names, whose mergeable answer the read takes.
//
// One transaction holds the whole apply (rule 4): the (delivery, merge_window) row of
// applied_deliveries, the facts, the journal's rows, what the event owes, and the repository's
// stream position (merge_window_event_positions). The intake acknowledges the message only after it
// commits: a write that fails is route's error, errWindowNotRecorded, and the envelope comes back,
// under the head write's cap; past it, it is parked with its reason, its pull request owing one
// read, and only then acknowledged (Intake.deliver). A malformed event, which no delivery can
// apply, is parked at once.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowDB is what the window's event writes run on: the pool, or the transaction of one event's
// apply, in which each write's own transaction is a savepoint.
type windowDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// errWindowNotRecorded is route's error for a window event whose write did not commit: deliver
// hands the envelope back, under the head write's cap, and parks it past that cap.
var errWindowNotRecorded = errors.New("the merge window's write of the event did not commit")

// errWindowMalformed is a window event that names too little for the window to record, which no
// delivery of it can: it is parked at once as a gap of its repository (parkWindowEvent), which owes
// that repository a complete read.
var errWindowMalformed = errors.New("the event names too little for the merge window to record")

// The reasons a pull request owes the repair pass one read (merge_window_repairs).
const (
	windowRepairMarker        = "marker"
	windowRepairMergeConflict = "merge_conflict"
	windowRepairHeadMoved     = "head_moved"
	windowRepairNotApplied    = "not_applied"
	windowRepairMalformed     = "malformed"
	windowRepairMergeable     = "mergeable"
)

type streamSeqKey struct{}

// withStreamSeq is ctx carrying the stream sequence of the message whose envelope the intake
// handles (Intake.deliver), which the window's apply records as its repository's position.
func withStreamSeq(ctx context.Context, seq uint64) context.Context {
	return context.WithValue(ctx, streamSeqKey{}, seq)
}

// streamSeqOf is the stream sequence ctx carries, 0 for none.
func streamSeqOf(ctx context.Context) uint64 {
	seq, _ := ctx.Value(streamSeqKey{}).(uint64)
	return seq
}

// windowSource is one envelope as the window reads it: the repository as the setting names it ("",
// for an envelope that is none of the window's), the flat fields its writers read (from the body,
// windowPullRequestFields and its siblings, or the payload), the payload as decoded (nil from a
// body), and, for a marker or a merge_conflict, the kind and the pull request it names.
type windowSource struct {
	repo            string
	p               map[string]string
	fields          map[string]json.RawMessage
	owes            string
	number          int
	readinessStatus *windowReadinessStatus
	readinessPolicy *windowReadinessPolicy
}

// windowSourceOf is envelope as the window reads it, payload and fields being its decoded payload
// (nil for one that carries none). A body names its repository, which githubbody.Of holds to the
// subject's; a body of another repository than its subject's, a renamed repository's former-name
// copy, is none of the window's, since the original carries the same event. A body of a kind the
// window has no view of (a merge group's, an authority event's) is read from the payload, as is an
// envelope with no body. A body that does not decode, whole or in its kind's view, is malformed,
// and its source names the repository and pull request its subject names, so the park records the
// gap of that repository (parkWindowSource).
func windowSourceOf(repos []string, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) (windowSource, error) {
	readinessTopic := strings.HasSuffix(envelope.Topic, "."+contracts.GithubReadinessKind)
	if (payload["kind"] == "policy" || envelope.GithubEvent == "repository_ruleset") && !readinessTopic {
		return windowSource{}, nil
	}
	if payload["kind"] == "readiness_status" || payload["kind"] == "readiness_check_run" {
		event := "status"
		if payload["kind"] == "readiness_check_run" {
			event = "check_run"
		}
		if !readinessTopic || (envelope.GithubEvent != "" && envelope.GithubEvent != event) {
			return windowSource{}, nil
		}
		repo, _, ok := windowSubjectOf(repos, envelope.Topic)
		if !ok {
			return windowSource{}, nil
		}
		s := windowReadinessStatus{SHA: payload["sha"], Context: payload["context"], State: payload["state"]}
		if event == "check_run" {
			s.Run, _ = strconv.ParseInt(payload["run"], 10, 64)
			s.App, _ = strconv.ParseInt(payload["app"], 10, 64)
			s.Conclusion = payload["conclusion"]
			s.Rerequested = payload["action"] == "rerequested"
			if s.Run <= 0 || s.App <= 0 {
				return windowSource{repo: repo}, errWindowMalformed
			}
		}
		if s.SHA == "" || s.Context == "" || s.State == "" || !strings.EqualFold(payload["repo"], repo) {
			return windowSource{repo: repo}, errWindowMalformed
		}
		if at := envelopeTime(payload["created_at"]); at != nil {
			s.At = *at
		}
		return windowSource{repo: repo, readinessStatus: &s}, nil
	}
	if repo, number, ok := windowMergeConflictOf(repos, envelope.Topic); ok {
		return windowSource{repo: repo, owes: windowRepairMergeConflict, number: number}, nil
	}
	malformed := func(err error) (windowSource, error) {
		repo, number, _ := windowSubjectOf(repos, envelope.Topic)
		return windowSource{repo: repo, number: number}, fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	body, err := githubbody.Of(*envelope)
	switch {
	case errors.Is(err, githubbody.ErrNone):
		return windowPayloadSource(repos, payload, fields), nil
	case errors.Is(err, githubbody.ErrOtherObject):
		return windowSource{}, nil
	case err != nil:
		return malformed(err)
	}
	if marker := body.Omitted; marker != nil {
		repo, ok := windowRepoOf(repos, marker.Repository)
		if !ok {
			return windowSource{}, nil
		}
		if body.Event == "repository_ruleset" && payload["kind"] == "policy" {
			return windowPayloadSource(repos, payload, fields), nil
		}
		if body.Event == "push" {
			return windowSource{repo: repo, p: map[string]string{"kind": "push", "repo": repo, "ref": "refs/heads/" + strings.TrimPrefix(marker.ObjectName, "refs/heads/"),
				"before": marker.Before, "after": marker.HeadSha, "code_owners_owed": "true"}}, nil
		}
		number, _ := strconv.Atoi(marker.Number)
		if number <= 0 {
			return windowSource{}, nil
		}
		return windowSource{repo: repo, owes: windowRepairMarker, number: number}, nil
	}
	var p map[string]string
	var policy *windowReadinessPolicy
	switch body.Event {
	case "pull_request":
		event, err := githubbody.PullRequestOf(body)
		if err != nil {
			return malformed(err)
		}
		p = windowPullRequestFields(event)
	case "pull_request_review":
		event, err := githubbody.ReviewOf(body)
		if err != nil {
			return malformed(err)
		}
		p = windowReviewFields(event)
	case "push":
		event, err := githubbody.PushOf(body)
		if err != nil {
			return malformed(err)
		}
		p = windowPushFields(event)
	case "repository_ruleset":
		var event struct {
			Action     string `json:"action"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
			Ruleset githubapp.BranchRulesetSnapshot `json:"repository_ruleset"`
		}
		if err := json.Unmarshal(body.Raw, &event); err != nil || event.Ruleset.ID <= 0 {
			return malformed(errors.New("a ruleset delivery names no ruleset"))
		}
		if event.Ruleset.Target != "branch" {
			return windowSource{}, nil
		}
		p = map[string]string{"kind": "policy", "repo": event.Repository.FullName, "action": event.Action}
		policy = &windowReadinessPolicy{Action: event.Action, BranchRulesetSnapshot: event.Ruleset}
	default:
		return windowPayloadSource(repos, payload, fields), nil
	}
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok {
		return windowSource{}, nil
	}
	return windowSource{repo: repo, p: p, readinessPolicy: policy}, nil
}

// windowPayloadSource is a payload's envelope as the window reads it: none where it carries no
// payload, names a repository outside repos, or is of a kind the window records nothing of
// (windowKinds).
func windowPayloadSource(repos []string, payload map[string]string, fields map[string]json.RawMessage) windowSource {
	if payload == nil || !windowKinds[payload["kind"]] {
		return windowSource{}
	}
	repo, ok := windowRepoOf(repos, payload["repo"])
	if !ok {
		return windowSource{}
	}
	return windowSource{repo: repo, p: payload, fields: fields}
}

// windowKinds are the payload kinds the window records (recordWindowFields).
var windowKinds = map[string]bool{"pr": true, "review": true, "checks": true, "merge_group": true, "push": true, "policy": true}

// windowSubjectOf is the repository of repos that a subject of GitHub's lane names
// (notifications.github.<owner>.<repo>...), each name made a subject token as the listener makes
// it and compared without case, and the pull request it names after pr or stream, 0 for none.
func windowSubjectOf(repos []string, subject string) (string, int, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 5 || tokens[0]+"."+tokens[1]+"." != contracts.GithubTopicPrefix {
		return "", 0, false
	}
	i := slices.IndexFunc(repos, func(repo string) bool {
		owner, name, _ := strings.Cut(repo, "/")
		return strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2]) &&
			strings.EqualFold(contracts.SanitizeSubjectSegment(name), tokens[3])
	})
	if i < 0 {
		return "", 0, false
	}
	number := 0
	if len(tokens) >= 6 && (tokens[4] == "pr" || tokens[4] == "stream") {
		number, _ = strconv.Atoi(tokens[5])
	}
	return repos[i], number, true
}

// windowMergeConflictOf is the repository of repos and the pull request a merge_conflict subject of
// GitHub's Event Streams names (notifications.github.<owner>.<repo>.stream.<number>.merge_conflict).
func windowMergeConflictOf(repos []string, subject string) (string, int, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) != 7 || tokens[4] != "stream" || tokens[6] != "merge_conflict" {
		return "", 0, false
	}
	repo, number, ok := windowSubjectOf(repos, subject)
	return repo, number, ok && number > 0
}

// windowTime is t as the payload writes GitHub's times, "" for none.
func windowTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// windowPullRequestFields is a pull_request body's fields as the window's writers read a payload's
// (contracts' githubPayload, kind pr), with GitHub's counts of the change beside them, which no
// payload carries.
func windowPullRequestFields(event githubbody.PullRequestEvent) map[string]string {
	pr := event.PullRequest
	number := pr.Number
	if number == 0 {
		number = event.Number
	}
	repo := event.Repository.FullName
	if repo == "" {
		repo = pr.Base.Repo.FullName
	}
	p := map[string]string{
		"kind": "pr", "action": event.Action, "repo": repo, "number": strconv.FormatInt(number, 10),
		"head_sha": pr.Head.SHA, "head_ref": pr.Head.Ref, "base_ref": pr.Base.Ref, "state": pr.State,
		"draft": strconv.FormatBool(pr.Draft), "stack_read": "true", "merged": strconv.FormatBool(pr.Merged),
		"before": event.Before, "sender": event.Sender.Login, "reason": event.Reason, "updated_at": windowTime(pr.UpdatedAt),
	}
	if pr.Head.Repo != nil {
		p["head_repo"] = pr.Head.Repo.FullName
	}
	if pr.Stack != nil && pr.Stack.Number > 0 {
		p["stack_number"] = strconv.FormatInt(pr.Stack.Number, 10)
		p["stack_base_ref"] = pr.Stack.Base.Ref
	}
	for key, count := range map[string]*int{"changed_files": pr.ChangedFiles, "additions": pr.Additions, "deletions": pr.Deletions} {
		if count != nil {
			p[key] = strconv.Itoa(*count)
		}
	}
	return p
}

// windowReviewFields is a pull_request_review body's fields as the window's writers read a
// payload's (kind review).
func windowReviewFields(event githubbody.ReviewEvent) map[string]string {
	review := event.Review
	return map[string]string{
		"kind": "review", "action": event.Action, "repo": event.Repository.FullName,
		"number": strconv.FormatInt(event.PullRequest.Number, 10), "author": review.User.Login, "state": review.State,
		"review_id": strconv.FormatInt(review.ID, 10), "submitted_at": windowTime(review.SubmittedAt),
		"review_node_id":        review.NodeID,
		"review_author_node_id": review.User.NodeID,
		"commit_id":             review.CommitID, "head_sha": event.PullRequest.Head.SHA,
	}
}

// windowPushFields is a push body's fields as the window's writers read a payload's (kind push,
// with its forced flag, contracts.GithubPushForcedField), with whether the push owes the CODEOWNERS
// file a read (windowPushOwesCodeOwners), "true" or "false": a payload, which names no paths, owes
// one (recordWindowPush).
func windowPushFields(event githubbody.PushEvent) map[string]string {
	return map[string]string{
		"kind": "push", "repo": event.Repository.FullName, "ref": event.Ref, "before": event.Before, "after": event.After,
		"pushed_at": windowPushedAt(event.Repository.PushedAt), "code_owners_owed": strconv.FormatBool(windowPushOwesCodeOwners(event)),
		contracts.GithubPushForcedField: strconv.FormatBool(event.Forced),
	}
}

// windowPushedAt is a push body's repository.pushed_at, a number of seconds, as RFC 3339, or a
// string as it stands; "" for neither.
func windowPushedAt(raw json.RawMessage) string {
	var seconds int64
	if json.Unmarshal(raw, &seconds) == nil && seconds > 0 {
		return time.Unix(seconds, 0).UTC().Format(time.RFC3339)
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return ""
}

// windowPushCommitsWhole is the most commits a push body lists of which the window takes the list
// for whole: GitHub cuts a push's commits short past it, so a body that lists this many may list
// fewer commits than the push made.
const windowPushCommitsWhole = 20

// windowPushOwesCodeOwners is whether a push owes the CODEOWNERS file a read: one of its commits
// added, removed or changed a path GitHub reads the file at (windowCodeOwnersPaths), or the body
// says too little to tell: a forced push, a push that created or deleted the branch, one that lists
// no commit or as many as GitHub lists at most (windowPushCommitsWhole), and a commit that names
// none of its paths.
func windowPushOwesCodeOwners(event githubbody.PushEvent) bool {
	if event.Forced || event.Created || event.Deleted || len(event.Commits) == 0 || len(event.Commits) >= windowPushCommitsWhole {
		return true
	}
	for _, raw := range event.Commits {
		var commit struct {
			Added, Removed, Modified *[]string
		}
		if json.Unmarshal(raw, &commit) != nil || commit.Added == nil || commit.Removed == nil || commit.Modified == nil {
			return true
		}
		for _, paths := range [][]string{*commit.Added, *commit.Removed, *commit.Modified} {
			if slices.ContainsFunc(paths, func(path string) bool { return slices.Contains(windowCodeOwnersPaths[:], path) }) {
				return true
			}
		}
	}
	return false
}

// windowCount is a count field of the window's fields, nil where it holds none.
func windowCount(value string) *int64 {
	count, err := strconv.ParseInt(value, 10, 64)
	if err != nil || count < 0 {
		return nil
	}
	return &count
}

// applyWindow records envelope for the merge window, payload and fields being its decoded payload
// (nil where it carries none): nothing where the window has no repositories or the envelope is none
// of theirs. GitHub's time of a queue move is read first, outside the apply's transaction
// (windowQueueMoveAt). A malformed event is parked at once (parkWindowSource); any other failure is
// errWindowNotRecorded, which deliver hands back.
func (in *Intake) applyWindow(ctx context.Context, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) error {
	if len(in.windowRepos) == 0 {
		return nil
	}
	source, err := windowSourceOf(in.windowRepos, envelope, payload, fields)
	if errors.Is(err, errWindowMalformed) {
		return in.parkWindowSource(ctx, source, windowRepairMalformed, err)
	}
	if source.repo == "" {
		return nil
	}
	// A delivery whose window write committed before reads nothing of GitHub again: its claim's row
	// says so (effectClaimed). A read that fails leaves the claim in the apply's transaction to say.
	if claimed, err := effectClaimed(ctx, in.pool, effectMergeWindow); err == nil && claimed {
		return nil
	}
	queueAt := windowQueueMoveAt(ctx, in.github, in.windowLog(), source)
	err = applyWindowSource(ctx, in.pool, in.windowCI, in.attributor.approvalCheck, in.windowLog(), source, queueAt)
	if errors.Is(err, errWindowMalformed) {
		return in.parkWindowSource(ctx, source, windowRepairMalformed, err)
	}
	return err
}

// windowQueueMoveAt is GitHub's time of the queue move source's pull request event reports, read
// from the pull request's timeline (windowQueueEventAt), nil for any other event. A read that fails
// is logged and answers nil: the journal then holds no row of the move, since no other clock passes
// as GitHub's, and the window's facts apply as they would.
func windowQueueMoveAt(ctx context.Context, github *githubapp.Client, log *slog.Logger, source windowSource) *time.Time {
	if source.p["kind"] != "pr" || github == nil {
		return nil
	}
	move, queue := windowQueueEvents[windowPullRequestKinds[source.p["action"]]]
	if !queue {
		return nil
	}
	number, err := strconv.Atoi(source.p["number"])
	if err != nil || number <= 0 {
		return nil
	}
	at, err := windowQueueEventAt(ctx, github, source.repo, number, move[0], move[1])
	if err != nil {
		log.Error("dispatch delivery: journal the merge window's GitHub events", "kind", "pr", "error", err)
		return nil
	}
	return &at
}

// applyWindowSource applies source in one transaction on pool (applyWindowSourceTx). A push whose
// write did not commit and that moves a branch's base (windowPushMovesBase) answers its branch with
// the error (windowBaseMoveOwed), so a park past the delivery cap keeps the branch owed its file
// lists' invalidation (parkWindowSource).
func applyWindowSource(ctx context.Context, pool *store.Pool, ci CIRecords, check mergewindow.ApprovalCheck, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	err := applyWindowSourceTx(ctx, pool, ci, check, log, source, queueAt)
	if branch, moved := windowPushMovesBase(source.p); moved && source.p["kind"] == "push" && errors.Is(err, errWindowNotRecorded) {
		return &windowBaseMoveOwed{ref: branch, err: err}
	}
	return err
}

// windowBaseMoveOwed is a push's apply that did not commit (errWindowNotRecorded), with the branch
// whose base the push moved.
type windowBaseMoveOwed struct {
	ref string
	err error
}

func (e *windowBaseMoveOwed) Error() string { return e.err.Error() }

func (e *windowBaseMoveOwed) Unwrap() error { return e.err }

// applyWindowSourceTx applies source in one transaction on pool: the (delivery, merge_window)
// claim, then, unless the delivery applied it before, its facts and journal rows
// (writeWindowSource), and the repository's stream position. A malformed event's error is
// errWindowMalformed, which the caller parks; any other failure is errWindowNotRecorded.
func applyWindowSourceTx(ctx context.Context, pool *store.Pool, ci CIRecords, check mergewindow.ApprovalCheck, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	claimed, err := claimEffect(ctx, tx, effectMergeWindow)
	if err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	if !claimed {
		return nil
	}
	if err := writeWindowSource(ctx, tx, ci, check, log, source, queueAt); err != nil {
		if errors.Is(err, errWindowMalformed) {
			return err
		}
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	if err := recordWindowPosition(ctx, tx, source.repo); err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	return nil
}

// writeWindowSource writes source's effects on tx: what a marker or a merge_conflict owes, or the
// facts (recordWindowFields), the journal's rows (windowJournal) and what the event shows the
// window owes beside them (oweWindowOverdue).
func writeWindowSource(ctx context.Context, tx pgx.Tx, ci CIRecords, check mergewindow.ApprovalCheck, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	if source.owes != "" || source.readinessStatus != nil || source.p["kind"] == "policy" {
		if err := invalidateWindowReadiness(ctx, tx, source); err != nil {
			return err
		}
		if source.owes != "" {
			return oweWindowRepair(ctx, tx, source.repo, source.number, source.owes)
		}
		return nil
	}
	repos := []string{source.repo}
	formerBase, err := windowFormerBase(ctx, tx, repos, source.p)
	if err != nil {
		return err
	}
	if _, err := recordWindowFields(ctx, tx, repos, check, source.p, source.fields); err != nil {
		return err
	}
	if err := invalidateWindowReadiness(ctx, tx, source); err != nil {
		return err
	}
	e := windowEnvelope{repo: source.repo, p: source.p, fields: source.fields}
	journal, err := windowJournal(ctx, tx, ci, log, e, formerBase, queueAt)
	if err != nil {
		return err
	}
	for _, event := range journal {
		if err := writeWindowEvent(ctx, tx, source.repo, event); err != nil {
			return err
		}
	}
	if p := source.p; p["kind"] == "pr" && (p["action"] == "labeled" || p["action"] == "unlabeled") {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, source.repo); err != nil {
			return err
		}
	}
	if err := oweWindowMergeable(ctx, tx, e); err != nil {
		return err
	}
	return oweWindowOverdue(ctx, tx, e)
}

// oweWindowMergeable owes a read of the pull request an open pull_request event names, where the
// window holds no mergeable answer at the head and base branch its facts hold after the event: a
// push to it (synchronize), its opening, a retarget, or any event of one no read has answered. The
// merge bot takes a pull request only where GitHub reads it mergeable at its head (mergebot.Ready),
// and no event carries that answer, so the read comes at the next repair pass, with the other reads
// owed (windowRepairsDue). A read that answers UNKNOWN, while GitHub computes, ends nothing: the
// pull request is read again at the next pass (endWindowRepairs).
func oweWindowMergeable(ctx context.Context, tx pgx.Tx, e windowEnvelope) error {
	if e.p["kind"] != "pr" || e.p["state"] != "open" {
		return nil
	}
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 {
		return nil
	}
	_, err = tx.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at)
		select f.repo, f.number, $3, clock_timestamp() from pull_request_window_facts f
		where f.repo = $1 and f.number = $2
			and not (f.mergeable_head is not distinct from f.head_sha and f.mergeable_base_ref is not distinct from f.stack_base)
			and not (f.conflicting_head is not distinct from f.head_sha and f.conflicting_base_ref is not distinct from f.stack_base)
		on conflict (repo, number) do nothing`,
		e.repo, number, windowRepairMergeable)
	return err
}

// oweWindowOverdue owes a read of the pull request an event shows the window is behind on, by one
// event it never applied: a review of the pull request at a head its facts do not hold, or a
// settlement of its checks at a head neither its facts nor its open head row holds, nor the head
// that row's last push moved from. A settlement of a pull request no facts or head row names at all
// owes one too: its opened is lost. A settlement of a pull request whose head row is closed owes
// nothing: a closed pull request's checks go on settling.
func oweWindowOverdue(ctx context.Context, tx pgx.Tx, e windowEnvelope) error {
	var head string
	switch e.p["kind"] {
	case "review":
		head = e.p["head_sha"]
	case "checks":
		head = e.p["sha"]
	default:
		return nil
	}
	number, err := strconv.Atoi(e.p["number"])
	if err != nil || number <= 0 || head == "" {
		return nil
	}
	_, err = tx.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at)
		select $1, $2, $4, clock_timestamp()
		where not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = $2 and f.head_sha = $3)
			and not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2
				and (h.state <> 'open' or h.head_sha = $3 or ($5 and h.head_before_sha = $3)))
		on conflict (repo, number) do nothing`,
		e.repo, number, head, windowRepairHeadMoved, e.p["kind"] == "checks")
	return err
}

// oweWindowRepair records on db that repo's pull request number owes the repair pass one read for
// reason, unless it owes one already.
func oweWindowRepair(ctx context.Context, db windowDB, repo string, number int, reason string) error {
	_, err := db.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at) values ($1, $2, $3, clock_timestamp())
		on conflict (repo, number) do nothing`, repo, number, reason)
	return err
}

// recordWindowPosition records on tx the stream sequence ctx carries (streamSeqOf) as the greatest
// one repo's window state holds; a ctx with none, a caller outside the intake's delivery, records
// nothing.
func recordWindowPosition(ctx context.Context, tx pgx.Tx, repo string) error {
	seq := streamSeqOf(ctx)
	if seq == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into merge_window_event_positions (repo, stream_seq, applied_at) values ($1, $2, clock_timestamp())
		on conflict (repo) do update set stream_seq = greatest(merge_window_event_positions.stream_seq, excluded.stream_seq),
			applied_at = excluded.applied_at`, repo, int64(seq))
	return err
}

// parkWindowSource parks source, whose apply cannot be made for cause, with reason: in one
// transaction with the (delivery, merge_window) claim and the repository's position, the pull
// request it names owes the repair pass one read; an event that names no pull request records a
// gap of the window's stream instead, which owes its repository a cold start. It logs the park at
// ERROR. A park that fails is errWindowNotRecorded, so the envelope comes back rather than being
// acknowledged with nothing recorded.
func (in *Intake) parkWindowSource(ctx context.Context, source windowSource, reason string, cause error) error {
	if source.repo == "" {
		in.windowLog().Error("dispatch delivery: a merge window event names no repository of the window; acknowledged with nothing recorded", "error", cause)
		return nil
	}
	baseRef := ""
	var owed *windowBaseMoveOwed
	if errors.As(cause, &owed) {
		baseRef = owed.ref
	}
	err := parkWindowEvent(ctx, in.pool, source.repo, source.number, reason, cause, baseRef)
	if err != nil {
		return fmt.Errorf("%w: park the event: %w", errWindowNotRecorded, errors.Join(cause, err))
	}
	in.windowLog().Error("dispatch delivery: parked a merge window event; the repair pass reads what it names",
		"repo", source.repo, "number", source.number, "base_ref", baseRef, "reason", reason, "error", cause)
	return nil
}

// windowLog is the logger the window's apply writes to: the intake's tuning's, or the default
// logger for an intake a caller built with none.
func (in *Intake) windowLog() *slog.Logger {
	if in.tuning == nil || in.tuning.log == nil {
		return slog.Default()
	}
	return in.tuning.log
}

// parkWindowEvent is parkWindowSource's transaction on pool: the claim and the position, and
// either a debt of one read of the pull request the event names, for an event that decoded whole
// whose write did not commit (windowRepairNotApplied), or, for a malformed event and one that names
// no pull request, a gap of repo, which owes it a cold start: what such an event moved is unknown.
// A push that moved baseRef's base leaves that branch owed its file lists' invalidation
// (merge_window_base_moves_owed), which the next repair pass writes (markWindowOwedBaseMoves).
func parkWindowEvent(ctx context.Context, pool *store.Pool, repo string, number int, reason string, cause error, baseRef string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectMergeWindow); err != nil || !claimed {
		return err
	}
	if number > 0 && reason != windowRepairMalformed {
		err = oweWindowRepair(ctx, tx, repo, number, reason)
	} else {
		err = recordWindowGap(ctx, tx, repo, fmt.Sprintf("a %s event of %s#%d was parked: %v", reason, repo, number, cause))
	}
	if err != nil {
		return err
	}
	if baseRef != "" {
		if _, err := tx.Exec(ctx, `
			insert into merge_window_base_moves_owed (repo, base_ref, owed_at) values ($1, $2, clock_timestamp())
			on conflict (repo, base_ref) do update set owed_at = excluded.owed_at`, repo, baseRef); err != nil {
			return err
		}
	}
	if err := recordWindowPosition(ctx, tx, repo); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recordWindowGap records on db that events of the window's stream may have been lost before the
// window applied them, for reason: repo, or each repository where repo is "", owes a cold start
// where its last complete read began before it (WindowReconcile.Repair).
func recordWindowGap(ctx context.Context, db windowDB, repo, reason string) error {
	_, err := db.Exec(ctx, `insert into merge_window_event_gaps (repo, reason, recorded_at) values (nullif($1, ''), $2, clock_timestamp())`, repo, reason)
	return err
}

// windowParkWait bounds the park of an event past the deliveries allowed (windowNotRecorded), on a
// context of its own: the message's may have ended with the write that failed.
const windowParkWait = 5 * time.Second

// windowNotRecorded answers whether deliver hands back msg, whose window write did not commit
// (errWindowNotRecorded, err): while the deliveries the head write allows remain
// (headWriteMaxDeliveries), yes; past them, the event is parked (parkWindowSource), its pull request
// owing one read, on a context of its own bounded by windowParkWait, and acknowledged. A park that
// fails too is logged at ERROR and the event acknowledged all the same, as the head write's other
// capped failures are: handed back without end, it would hold one of the durable's few in-flight
// places for ever, and the slow reconcile (windowColdReadAge) still reads its pull request.
func (in *Intake) windowNotRecorded(ctx context.Context, msg *natsgo.Msg, err error) bool {
	delivered, spent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	if !spent {
		in.tuning.log.Warn("dispatch delivery: the merge window's write of an event did not commit; handing the envelope back",
			"subject", msg.Subject, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries, "error", err)
		return true
	}
	in.parkPastCap(ctx, msg.Subject, err)
	return false
}

// parkPastCap parks the event on subject whose window write failed with cause in every delivery
// allowed, on a context of its own bounded by windowParkWait: the message's may have ended with
// the write that failed. A park that fails too is logged at ERROR, and the caller acknowledges the
// event all the same (windowNotRecorded).
func (in *Intake) parkPastCap(ctx context.Context, subject string, cause error) {
	parkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), windowParkWait)
	defer cancel()
	repo, number, _ := windowSubjectOf(in.windowRepos, subject)
	if parkErr := in.parkWindowSource(parkCtx, windowSource{repo: repo, number: number}, windowRepairNotApplied, cause); parkErr != nil {
		in.windowLog().Error("dispatch delivery: a merge window event past its deliveries could not be parked; acknowledged, the slow reconcile reads it",
			"subject", subject, "error", parkErr)
	}
}

// windowUndecodable answers whether deliver hands back a message on subject whose envelope or
// payload does not decode (cause): where subject names a repository of the window, its gap is
// recorded, which owes it a cold start, and a failed record hands the message back; any other
// subject is acknowledged, as before.
func (in *Intake) windowUndecodable(ctx context.Context, subject string, cause error) bool {
	repo, _, ok := windowSubjectOf(in.windowRepos, subject)
	if !ok {
		return false
	}
	if err := recordWindowGap(ctx, in.pool, repo, fmt.Sprintf("an envelope on %s did not decode: %v", subject, cause)); err != nil {
		in.tuning.log.Error("dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back", "subject", subject, "error", err)
		return true
	}
	in.tuning.log.Error("dispatch delivery: an envelope of the merge window did not decode; its repository owes a cold start", "subject", subject, "repo", repo, "error", cause)
	return false
}
