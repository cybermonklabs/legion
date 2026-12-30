package delivery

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
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type windowDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

var errWindowNotRecorded = errors.New("the merge window's write of the event did not commit")

var errWindowMalformed = errors.New("the event names too little for the merge window to record")

const (
	windowRepairMarker        = "marker"
	windowRepairMergeConflict = "merge_conflict"
	windowRepairHeadMoved     = "head_moved"
	windowRepairNotApplied    = "not_applied"
	windowRepairMalformed     = "malformed"
	windowRepairMergeable     = "mergeable"
)

const windowRepairOwedAgain = `on conflict (repo, number) do update set owed_at = merge_window_repairs.owed_at + interval '1 microsecond'`

type streamSeqKey struct{}

func withStreamSeq(ctx context.Context, seq uint64) context.Context {
	return context.WithValue(ctx, streamSeqKey{}, seq)
}

func streamSeqOf(ctx context.Context) uint64 {
	seq, _ := ctx.Value(streamSeqKey{}).(uint64)
	return seq
}

type windowSource struct {
	repo            string
	p               map[string]string
	fields          map[string]json.RawMessage
	owes            string
	number          int
	readinessStatus *windowReadinessStatus
	readinessPolicy *windowReadinessPolicy
}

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

var windowKinds = map[string]bool{"pr": true, "review": true, "checks": true, "merge_group": true, "push": true, "policy": true}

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

func windowMergeConflictOf(repos []string, subject string) (string, int, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) != 7 || tokens[4] != "stream" || tokens[6] != "merge_conflict" {
		return "", 0, false
	}
	repo, number, ok := windowSubjectOf(repos, subject)
	return repo, number, ok && number > 0
}

func windowTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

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

func windowPushFields(event githubbody.PushEvent) map[string]string {
	return map[string]string{
		"kind": "push", "repo": event.Repository.FullName, "ref": event.Ref, "before": event.Before, "after": event.After,
		"pushed_at": windowPushedAt(event.Repository.PushedAt), "code_owners_owed": strconv.FormatBool(windowPushOwesCodeOwners(event)),
		contracts.GithubPushForcedField: strconv.FormatBool(event.Forced),
	}
}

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

const windowPushCommitsWhole = 20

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

func windowCount(value string) *int64 {
	count, err := strconv.ParseInt(value, 10, 64)
	if err != nil || count < 0 {
		return nil
	}
	return &count
}

func (in *Intake) applyWindow(ctx context.Context, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) error {
	if len(in.windowRepos) == 0 {
		return nil
	}
	source, err := windowSourceOf(in.windowRepos, envelope, payload, fields)
	if errors.Is(err, errWindowMalformed) {
		_, err = in.parkWindowSource(ctx, source, windowRepairMalformed, err)
		return err
	}
	if source.repo == "" {
		return nil
	}
	if claimed, err := effectClaimed(ctx, in.pool, effectMergeWindow); err == nil && claimed {
		return nil
	}
	queueAt := windowQueueMoveAt(ctx, in.github, in.windowLog(), source)
	err = applyWindowSource(ctx, in.pool, in.windowCI, in.attributor.approvalCheck, in.windowLog(), source, queueAt)
	if errors.Is(err, errWindowMalformed) {
		_, err = in.parkWindowSource(ctx, source, windowRepairMalformed, err)
		return err
	}
	return err
}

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

func applyWindowSource(ctx context.Context, pool *store.Pool, ci CIRecords, check mergewindow.ApprovalCheck, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	err := applyWindowSourceTx(ctx, pool, ci, check, log, source, queueAt)
	if branch, moved := windowPushMovesBase(source.p); moved && source.p["kind"] == "push" && errors.Is(err, errWindowNotRecorded) {
		return &windowBaseMoveOwed{ref: branch, err: err}
	}
	return err
}

type windowBaseMoveOwed struct {
	ref string
	err error
}

func (e *windowBaseMoveOwed) Error() string { return e.err.Error() }

func (e *windowBaseMoveOwed) Unwrap() error { return e.err }

func applyWindowSourceTx(ctx context.Context, pool *store.Pool, ci CIRecords, check mergewindow.ApprovalCheck, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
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
	if _, err := recordWindowFields(ctx, tx, repos, source.p, source.fields, check); err != nil {
		return err
	}
	e := windowEnvelope{repo: source.repo, p: source.p, fields: source.fields}
	created, err := lockChecksFacts(ctx, tx, e)
	if err != nil {
		return err
	}
	if err := invalidateWindowReadiness(ctx, tx, source); err != nil {
		return err
	}
	var journal []windowEvent
	if !created {
		if journal, err = windowJournal(ctx, tx, ci, log, e, formerBase, queueAt); err != nil {
			return err
		}
	}
	for _, event := range journal {
		if err := writeWindowEvent(ctx, tx, source.repo, event); err != nil {
			return err
		}
	}
	if err := oweWindowMergeable(ctx, tx, e); err != nil {
		return err
	}
	return oweWindowOverdue(ctx, tx, e, created)
}

func lockChecksFacts(ctx context.Context, tx pgx.Tx, e windowEnvelope) (bool, error) {
	number, err := strconv.Atoi(e.p["number"])
	if e.p["kind"] != "checks" || err != nil || number <= 0 || e.p["sha"] == "" {
		return false, nil
	}
	err = tx.QueryRow(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at)
		values ($1, $2, $3, $4, clock_timestamp())
		on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false
		returning true`,
		e.repo, number, e.p["sha"], windowNames(mergewindow.UnreadState)).Scan(new(bool))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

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
		`+windowRepairOwedAgain,
		e.repo, number, windowRepairMergeable)
	return err
}

func oweWindowOverdue(ctx context.Context, tx pgx.Tx, e windowEnvelope, created bool) error {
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
		where ($6 or not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = $2 and f.head_sha = $3))
			and not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2
				and (h.state <> 'open' or h.head_sha = $3 or ($5 and h.head_before_sha = $3)))
		`+windowRepairOwedAgain,
		e.repo, number, head, windowRepairHeadMoved, e.p["kind"] == "checks", created)
	return err
}

func oweWindowRepair(ctx context.Context, db windowDB, repo string, number int, reason string) error {
	_, err := db.Exec(ctx, `
		insert into merge_window_repairs (repo, number, reason, owed_at) values ($1, $2, $3, clock_timestamp())
		`+windowRepairOwedAgain, repo, number, reason)
	return err
}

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

func (in *Intake) parkWindowSource(ctx context.Context, source windowSource, reason string, cause error) (alreadyRecorded bool, err error) {
	if source.repo == "" {
		in.windowLog().Error("dispatch delivery: a merge window event names no repository of the window; acknowledged with nothing recorded", "error", cause)
		return false, nil
	}
	baseRef := ""
	var owed *windowBaseMoveOwed
	if errors.As(cause, &owed) {
		baseRef = owed.ref
	}
	alreadyRecorded, err = parkWindowEvent(ctx, in.pool, source.repo, source.number, reason, cause, baseRef)
	if err != nil {
		return false, fmt.Errorf("%w: park the event: %w", errWindowNotRecorded, errors.Join(cause, err))
	}
	in.windowLog().Error("dispatch delivery: parked a merge window event; the repair pass reads what it names",
		"repo", source.repo, "number", source.number, "base_ref", baseRef, "reason", reason, "error", cause)
	return alreadyRecorded, nil
}

func (in *Intake) windowLog() *slog.Logger {
	if in.tuning == nil || in.tuning.log == nil {
		return slog.Default()
	}
	return in.tuning.log
}

func parkWindowEvent(ctx context.Context, pool *store.Pool, repo string, number int, reason string, cause error, baseRef string) (alreadyRecorded bool, err error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectMergeWindow); err != nil || !claimed {
		return err == nil, err
	}
	if number > 0 && reason != windowRepairMalformed {
		err = oweWindowRepair(ctx, tx, repo, number, reason)
	} else {
		err = recordWindowGap(ctx, tx, repo, fmt.Sprintf("a %s event of %s#%d was parked: %v", reason, repo, number, cause))
	}
	if err != nil {
		return false, err
	}
	if baseRef != "" {
		if _, err := tx.Exec(ctx, `
			insert into merge_window_base_moves_owed (repo, base_ref, owed_at) values ($1, $2, clock_timestamp())
			on conflict (repo, base_ref) do update set owed_at = excluded.owed_at`, repo, baseRef); err != nil {
			return false, err
		}
	}
	if err := recordWindowPosition(ctx, tx, repo); err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}

func recordWindowGap(ctx context.Context, db windowDB, repo, reason string) error {
	_, err := db.Exec(ctx, `insert into merge_window_event_gaps (repo, reason, recorded_at) values (nullif($1, ''), $2, clock_timestamp())`, repo, reason)
	return err
}

const windowParkWait = 5 * time.Second

func (in *Intake) windowNotRecorded(ctx context.Context, msg *natsgo.Msg, err error) deliverEnd {
	delivered, spent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	if !spent {
		in.tuning.log.Warn("dispatch delivery: the merge window's write of an event did not commit; handing the envelope back",
			"subject", msg.Subject, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries, "error", err)
		return deliverHandBack
	}
	if in.parkPastCap(ctx, msg.Subject, err) {
		return deliverAcknowledge
	}
	return deliverGiveUp
}

func (in *Intake) parkPastCap(ctx context.Context, subject string, cause error) (alreadyRecorded bool) {
	parkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), windowParkWait)
	defer cancel()
	repo, number, _ := windowSubjectOf(in.windowRepos, subject)
	alreadyRecorded, parkErr := in.parkWindowSource(parkCtx, windowSource{repo: repo, number: number}, windowRepairNotApplied, cause)
	if parkErr != nil && !errors.Is(parkErr, duty.ErrFenced) {
		in.windowLog().Error("dispatch delivery: a merge window event past its deliveries could not be parked; acknowledged, the slow reconcile reads it",
			"subject", subject, "error", parkErr)
	}
	return alreadyRecorded
}

// windowUndecodable records the gap an envelope of a merge window repository that did not decode
// leaves, so the repository owes a cold start (windowColdStartOwed), and has the envelope
// acknowledged. envelope is the decoded envelope whose payload did not decode, or nil when the
// envelope itself did not. While the gap cannot be recorded, it hands the envelope back as long as
// the envelope's age, the time since the stream stored it, is below envelopeParkAge, or unknown
// (pastParkAge). The first such delivery at or past that age has the envelope acknowledged with no
// gap, logged at ERROR, so the durable's ack floor does not wait on it: the window event the
// envelope carried is lost. That delivery can come later than envelopeParkAge, as a park of an
// authority envelope can (githubAuthorityHandBack). Once the floor is past the envelope, the window
// reconcile's repair takes the durable as caught up (caughtUp) and reads nothing for it; the slow
// reconcile owes the repository a whole read once its last complete read is windowColdReadAge old,
// or after windowColdReadPeriods repair passes (windowColdStartOwed), and makes it on a later pass
// whose reads succeed. A refusal of the gap write longer than envelopeParkAge loses such an event
// in this way.
func (in *Intake) windowUndecodable(ctx context.Context, subject string, envelope *contracts.Envelope, cause error) deliverEnd {
	repo, _, ok := windowSubjectOf(in.windowRepos, subject)
	if !ok {
		return deliverAcknowledge
	}
	err := recordWindowGap(ctx, in.pool, repo, fmt.Sprintf("an envelope on %s did not decode: %v", subject, cause))
	if err == nil {
		in.tuning.log.Error("dispatch delivery: an envelope of the merge window did not decode; its repository owes a cold start", "subject", subject, "repo", repo, "error", cause)
		return deliverAcknowledge
	}
	age, past, ageErr := in.pastParkAge(ctx, envelope)
	if ageErr != nil {
		in.tuning.log.Error("dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back",
			"subject", subject, "error", err, "age_error", ageErr)
		return deliverHandBack
	}
	if !past {
		in.tuning.log.Error("dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back",
			"subject", subject, "age", age, "park_age", in.tuning.envelopeParkAge, "error", err)
		return deliverHandBack
	}
	in.tuning.log.Error("dispatch delivery: an envelope of the merge window that did not decode reached the park age, and its gap could not be recorded; acknowledging it: the window event it carried is lost, and the slow reconcile owes the repository a whole read once its last complete read is an hour old",
		"subject", subject, "repo", repo, "age", age, "error", cause, "gap_error", err)
	return deliverGiveUp
}
