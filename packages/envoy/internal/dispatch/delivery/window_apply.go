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

type windowDeliveryError struct {
	source windowSource
	err    error
}

func (e *windowDeliveryError) Error() string { return e.err.Error() }

func (e *windowDeliveryError) Unwrap() error { return e.err }

const (
	windowRepairMarker        = "marker"
	windowRepairMergeConflict = "merge_conflict"
	windowRepairHeadMoved     = "head_moved"
	windowRepairNotApplied    = "not_applied"
	windowRepairMalformed     = "malformed"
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
	// orgRepos are the window's repositories of the organization whose own ruleset a
	// repository_ruleset event names (windowOrganizationSource); repo is empty then.
	orgRepos []string
	// owesRulesRead is whether writing the source owes its repository's copy of the rulesets a read
	// (oweWindowRulesRead): an organization's ruleset event, other than a deletion.
	owesRulesRead bool
}

// each is the sources that a delivery of s writes: s, or, for an event of an organization's ruleset,
// one event of that ruleset for each of the organization's repositories, which owes that
// repository's copy a read unless it is a deletion.
func (s windowSource) each() []windowSource {
	if s.orgRepos == nil {
		return []windowSource{s}
	}
	each := make([]windowSource, len(s.orgRepos))
	for i, repo := range s.orgRepos {
		each[i] = windowSource{repo: repo, p: map[string]string{"kind": "policy", "repo": repo, "action": s.p["action"]},
			readinessPolicy: s.readinessPolicy, owesRulesRead: s.p["action"] != "deleted"}
	}
	return each
}

func windowSourceOf(repos []string, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) (windowSource, error) {
	readinessTopic := strings.HasSuffix(envelope.Topic, "."+contracts.GithubReadinessKind)
	if (payload["kind"] == "policy" || envelope.GithubEvent == "repository_ruleset") && !readinessTopic {
		return windowSource{}, nil
	}
	if org, owned, ok := windowOrganizationOf(repos, envelope.Topic); ok {
		return windowOrganizationSource(org, owned, payload)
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
		source := windowSource{repo: repo, number: number}
		if envelope.GithubEvent == "repository_ruleset" || payload["kind"] == "policy" {
			source.p = map[string]string{"kind": "policy"} // its park owes the copy a read (parkWindowEvent)
		}
		return source, fmt.Errorf("%w: %w", errWindowMalformed, err)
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

// windowOrganizationOf reads subject as an organization's readiness subject
// (contracts.GithubOrganizationToken). It answers the organization as the subject spells it and the
// repositories of repos that it owns, in the order of repos, where it owns any.
func windowOrganizationOf(repos []string, subject string) (string, []string, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) != 5 || tokens[0]+"."+tokens[1]+"." != contracts.GithubTopicPrefix ||
		tokens[3] != contracts.GithubOrganizationToken || tokens[4] != contracts.GithubReadinessKind {
		return "", nil, false
	}
	var owned []string
	for _, repo := range repos {
		if owner, _, _ := strings.Cut(repo, "/"); strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2]) {
			owned = append(owned, repo)
		}
	}
	return tokens[2], owned, owned != nil
}

// windowOrganizationSource is the source of a repository_ruleset event of an organization's own
// ruleset, delivered on the organization's readiness subject, for owned, the window's repositories of
// that organization. GitHub's event does not say which of them the ruleset applies to: its
// conditions can name repositories by name or by property, which the copy does not read. So each
// repository's copy takes the ruleset's id alone and owes a read (oweWindowRulesRead), which leaves
// the copy unable to say what the rules require until a read that began after the event lists that
// repository's rulesets again, those of its organization included (readRulesOnce). The debt holds
// where the id alone cannot replace the copy's ruleset, as at the revision the copy holds. A deletion
// is written as it is and owes nothing, since a deleted ruleset applies nowhere. A malformed delivery
// is a policy source too, so that its park owes the reads.
func windowOrganizationSource(org string, owned []string, payload map[string]string) (windowSource, error) {
	source := windowSource{orgRepos: owned, p: map[string]string{"kind": "policy"}}
	id, err := strconv.ParseInt(payload["ruleset_id"], 10, 64)
	if payload["kind"] != "policy" || !strings.EqualFold(contracts.SanitizeSubjectSegment(payload["org"]), org) || err != nil || id <= 0 {
		return source, fmt.Errorf("%w: the delivery on the readiness subject of organization %s names no ruleset of it", errWindowMalformed, org)
	}
	witness := windowReadinessPolicy{Action: payload["action"], BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{ID: id}}
	if at := envelopeTime(payload["ruleset_updated_at"]); at != nil {
		witness.UpdatedAt = *at
	}
	source.p, source.readinessPolicy = map[string]string{"kind": "policy", "action": payload["action"]}, &witness
	return source, nil
}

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

func (in *Intake) applyWindow(ctx context.Context, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) (err error) {
	if len(in.windowRepos) == 0 {
		return nil
	}
	source, err := windowSourceOf(in.windowRepos, envelope, payload, fields)
	if source.repo == "" && source.orgRepos == nil {
		return nil
	}
	defer func() {
		if err != nil {
			err = &windowDeliveryError{source: source, err: err}
		}
	}()
	if err != nil {
		return err
	}
	if claimed, err := effectClaimed(ctx, in.pool, effectMergeWindow); err == nil && claimed {
		return nil
	}
	if source.p["kind"] == "policy" && source.repo != "" {
		source = in.fillRulesetWitness(ctx, source)
	}
	queueAt := windowQueueMoveAt(ctx, in.github, in.windowLog(), source)
	return applyWindowSource(ctx, in.pool, in.windowCI, in.windowLog(), source, queueAt)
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

func applyWindowSource(ctx context.Context, pool *store.Pool, ci CIRecords, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	err := applyWindowSourceTx(ctx, pool, ci, log, source, queueAt)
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

func applyWindowSourceTx(ctx context.Context, pool *store.Pool, ci CIRecords, log *slog.Logger, source windowSource, queueAt *time.Time) error {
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
	for _, s := range source.each() {
		if err := writeWindowSource(ctx, tx, ci, log, s, queueAt); err != nil {
			if errors.Is(err, errWindowMalformed) {
				return err
			}
			return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
		}
		if err := recordWindowPosition(ctx, tx, s.repo); err != nil {
			return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	return nil
}

func writeWindowSource(ctx context.Context, tx pgx.Tx, ci CIRecords, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	if source.owes != "" || source.readinessStatus != nil || source.p["kind"] == "policy" {
		if err := invalidateWindowReadiness(ctx, tx, source); err != nil {
			return err
		}
		if source.owes != "" {
			return oweWindowRepair(ctx, tx, source.repo, source.number, source.owes)
		}
		if source.owesRulesRead {
			return oweWindowRulesRead(ctx, tx, source.repo)
		}
		return nil
	}
	repos := []string{source.repo}
	formerBase, err := windowFormerBase(ctx, tx, repos, source.p)
	if err != nil {
		return err
	}
	e := windowEnvelope{repo: source.repo, p: source.p, fields: source.fields}
	if _, err := recordWindowFields(ctx, tx, e); err != nil {
		return err
	}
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
	baseRef := ""
	var owed *windowBaseMoveOwed
	if errors.As(cause, &owed) {
		baseRef = owed.ref
	}
	repos := []string{source.repo}
	if source.orgRepos != nil {
		repos = source.orgRepos
	}
	rules := source.p["kind"] == "policy"
	alreadyRecorded, err = parkWindowEvent(ctx, in.pool, repos, source.number, reason, cause, baseRef, rules)
	if err != nil {
		return false, fmt.Errorf("%w: park the event: %w", errWindowNotRecorded, errors.Join(cause, err))
	}
	in.windowLog().Error("dispatch delivery: parked a merge window event; the repair pass reads what it names",
		"repos", repos, "number", source.number, "base_ref", baseRef, "reason", reason, "rules_read_owed", rules, "error", cause)
	return alreadyRecorded, nil
}

func (in *Intake) windowLog() *slog.Logger {
	if in.tuning == nil || in.tuning.log == nil {
		return slog.Default()
	}
	return in.tuning.log
}

// parkWindowEvent records, for each of repos, that an event of it was not applied: the repair it
// owes, or a gap. Where the event named a ruleset (rules), each repository's copy of its rulesets owes
// a read (oweWindowRulesRead).
func parkWindowEvent(ctx context.Context, pool *store.Pool, repos []string, number int, reason string, cause error, baseRef string, rules bool) (alreadyRecorded bool, err error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectMergeWindow); err != nil || !claimed {
		return err == nil, err
	}
	for _, repo := range repos {
		if number > 0 && reason != windowRepairMalformed {
			err = oweWindowRepair(ctx, tx, repo, number, reason)
		} else {
			err = recordWindowGap(ctx, tx, repo, fmt.Sprintf("a %s event of %s#%d was parked: %v", reason, repo, number, cause))
		}
		if err != nil {
			return false, err
		}
		if rules && repo != "" {
			if err := oweWindowRulesRead(ctx, tx, repo); err != nil {
				return false, err
			}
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
	}
	return false, tx.Commit(ctx)
}

func recordWindowGap(ctx context.Context, db windowDB, repo, reason string) error {
	_, err := db.Exec(ctx, `insert into merge_window_event_gaps (repo, reason, recorded_at) values (nullif($1, ''), $2, clock_timestamp())`, repo, reason)
	return err
}

const windowParkWait = 5 * time.Second

func (in *Intake) windowNotRecorded(msg *natsgo.Msg, err error) deliverEnd {
	delivered, spent := headWriteDeliveriesSpent(in.tuning.log, msg, in.tuning.headWriteMaxDeliveries)
	if spent {
		return deliverAcknowledge
	}
	in.tuning.log.Warn("dispatch delivery: the merge window's write of an event did not commit; handing the envelope back",
		"subject", msg.Subject, "delivery", delivered, "deliveries_allowed", in.tuning.headWriteMaxDeliveries, "error", err)
	return deliverHandBack
}

func (in *Intake) parkPastCap(ctx context.Context, subject string, window *windowDeliveryError) (alreadyRecorded bool, err error) {
	parkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), windowParkWait)
	defer cancel()
	source := window.source
	reason := windowRepairNotApplied
	if errors.Is(window.err, errWindowMalformed) {
		reason = windowRepairMalformed
	} else {
		_, source.number, _ = windowSubjectOf(in.windowRepos, subject)
	}
	return in.parkWindowSource(parkCtx, source, reason, window.err)
}

// windowUndecodable records a gap for each window repository that subject names, where its envelope
// did not decode; on a readiness subject, which carries ruleset events, each one's copy of its
// rulesets owes a read too (oweWindowRulesRead). It reports whether the envelope goes back.
func (in *Intake) windowUndecodable(ctx context.Context, subject string, cause error) bool {
	var repos []string
	if repo, _, ok := windowSubjectOf(in.windowRepos, subject); ok {
		repos = []string{repo}
	} else if _, owned, ok := windowOrganizationOf(in.windowRepos, subject); ok {
		repos = owned
	} else {
		return false
	}
	rules := strings.HasSuffix(subject, "."+contracts.GithubReadinessKind)
	if err := recordWindowGaps(ctx, in.pool, repos, rules, fmt.Sprintf("an envelope on %s did not decode: %v", subject, cause)); err != nil {
		in.tuning.log.Error("dispatch delivery: record the merge window's gap for an envelope that did not decode; handing it back", "subject", subject, "error", err)
		return true
	}
	in.tuning.log.Error("dispatch delivery: an envelope of the merge window did not decode; its repositories owe a cold start", "subject", subject,
		"repos", repos, "rules_read_owed", rules, "error", cause)
	return false
}

// recordWindowGaps records a gap for each of repos, with reason, and where rules, that each one's
// copy of its rulesets owes a read.
func recordWindowGaps(ctx context.Context, pool *store.Pool, repos []string, rules bool, reason string) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	for _, repo := range repos {
		if err := recordWindowGap(ctx, tx, repo, reason); err != nil {
			return err
		}
		if rules {
			if err := oweWindowRulesRead(ctx, tx, repo); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
