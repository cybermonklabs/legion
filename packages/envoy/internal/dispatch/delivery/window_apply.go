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

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	windowRepairReadFailed    = "read_failed"
)

// The repair reasons of the merge bot's owed reads (OweWindowReads). The window holds a pull
// request's stack as its last read of the pull request answered it.
const (
	// WindowRepairStackMade is the reason of a pull request the merge bot named in a call that made
	// a GitHub stack or added layers to one.
	WindowRepairStackMade = "stack_made"
	// WindowRepairStackSeen is the reason of a pull request the merge bot read in a GitHub stack
	// that the window's snapshot does not hold.
	WindowRepairStackSeen = "stack_seen"
)

const windowRepairOwedAgain = `on conflict (repo, number) do update set
	owed_at = case when not merge_window_repairs.read_owed and merge_window_repairs.reason = 'mergeable' then excluded.owed_at
		else merge_window_repairs.owed_at + interval '1 microsecond' end,
	reason = case when not merge_window_repairs.read_owed and merge_window_repairs.reason = 'mergeable' then excluded.reason
		else merge_window_repairs.reason end,
	read_owed = true`

const windowRepairOwed = `insert into merge_window_repairs (repo, number, reason, owed_at, read_owed)
	values ($1, $2, $3, clock_timestamp(), true) ` + windowRepairOwedAgain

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
	// wakes names the repositories whose decisions a ruleset delivery starts (windowRulesetSource).
	wakes []string
	// delivery is the GUID of a ruleset delivery, which keys the wake's journal entries
	// (writeRulesetWake).
	delivery string
}

func windowSourceOf(repos []string, envelope *contracts.Envelope, payload map[string]string, fields map[string]json.RawMessage) (windowSource, error) {
	readinessTopic := strings.HasSuffix(envelope.Topic, "."+contracts.GithubReadinessKind)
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
	// The listener of the release before this one (legion-envoy-v67.4.1) sends a ruleset delivery as
	// kind policy, which names the repository as this build's kind ruleset does. While the two
	// releases run, this build takes it as the same wake, whether it carries GitHub's body or the
	// marker of an omitted body, before the reads of a body below, which would drop both.
	if payload["kind"] == "ruleset" || payload["kind"] == "policy" {
		if !readinessTopic {
			return windowSource{}, nil
		}
		source := windowRulesetSource(repos, envelope.Topic, payload)
		source.delivery = envelope.SourceEventID
		return source, nil
	}
	if repo, number, ok := windowMergeConflictOf(repos, envelope.Topic); ok {
		return windowSource{repo: repo, owes: windowRepairMergeConflict, number: number}, nil
	}
	switch envelope.GithubEvent {
	case "issues", "issue_comment", "pull_request_review_comment", "sub_issues":
		// The window reads no issue, comment or sub-issue change, so the body or marker the listener
		// adds to one for ctx-memory is not decoded: the envelope is taken as one with no body, and a
		// body the window could not decode records no gap, which would owe a read from GitHub.
		return windowPayloadSource(repos, payload, fields), nil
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
		if body.Event == "push" {
			ref := marker.ObjectName
			p := map[string]string{"kind": "push", "repo": repo, "ref": ref, "before": marker.Before, "after": marker.HeadSha, "code_owners_owed": "true"}
			if windowPushMarkerFields(repos, repo, ref, marker, payload) {
				p["after"] = payload["after"]
				if forced := payload[contracts.GithubPushForcedField]; forced == "true" || forced == "false" {
					p[contracts.GithubPushForcedField] = forced
				}
				if pushedAt := envelopeTime(payload["pushed_at"]); pushedAt != nil && pushedAt.Unix() > 0 {
					p["pushed_at"] = payload["pushed_at"]
				}
			}
			return windowSource{repo: repo, p: p}, nil
		}
		number, _ := strconv.Atoi(marker.Number)
		if number <= 0 {
			return windowSource{}, nil
		}
		return windowSource{repo: repo, owes: windowRepairMarker, number: number}, nil
	}
	var p map[string]string
	switch body.Event {
	case "pull_request":
		event, err := githubbody.PullRequestOf(body)
		if err != nil {
			return malformed(err)
		}
		p = windowPullRequestFields(event, payload)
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
	default:
		return windowPayloadSource(repos, payload, fields), nil
	}
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok {
		return windowSource{}, nil
	}
	return windowSource{repo: repo, p: p}, nil
}

// windowRulesetSource is the wake-up of a ruleset delivery (contracts.GithubReadinessEnvelope): each
// window repository that the changed ruleset can reach, the repository it names, or each of the
// organization's. The delivery carries no rules: each decision it starts reads them from GitHub
// (mergewindow.Evaluator.Rules), so a lost delivery only delays a decision.
func windowRulesetSource(repos []string, topic string, payload map[string]string) windowSource {
	var wakes []string
	// The payload names the repository; the subject must be that repository's. Two repositories
	// whose names differ only where the subject's segment sanitizes them (acme/a.b, acme/a_b) share
	// a subject, so the subject alone cannot choose between them.
	if repo, ok := windowRepoOf(repos, payload["repo"]); ok && windowSubjectNames(topic, repo) {
		wakes = []string{repo}
	} else if org := payload["org"]; org != "" && strings.HasSuffix(topic, "."+contracts.GithubOrganizationSegment+"."+contracts.GithubReadinessKind) {
		for _, repo := range repos {
			if owner, _, ok := strings.Cut(repo, "/"); ok && strings.EqualFold(owner, org) {
				wakes = append(wakes, repo)
			}
		}
	}
	if len(wakes) == 0 {
		return windowSource{}
	}
	// Each delivery records the positions of its repositories in one order, so two wake-ups of
	// one organization never wait on each other's positions.
	slices.Sort(wakes)
	return windowSource{repo: wakes[0], p: map[string]string{"kind": "ruleset"}, wakes: wakes}
}

// windowSubjectNames reports whether subject is a GitHub subject of repo (owner/name).
func windowSubjectNames(subject, repo string) bool {
	_, _, ok := windowSubjectOf([]string{repo}, subject)
	return ok
}

func windowPushMarkerFields(repos []string, repo, ref string, marker *contracts.EnvelopeGithubBodyOmitted, payload map[string]string) bool {
	fieldsRepo, ok := windowRepoOf(repos, payload["repo"])
	if !ok || fieldsRepo != repo || payload["kind"] != "push" || payload["ref"] != ref || marker.Before == "" || payload["before"] != marker.Before {
		return false
	}
	after := payload["after"]
	if marker.HeadSha == "" {
		return commitid.Zero(after) && len(after) == len(marker.Before)
	}
	return after == marker.HeadSha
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

var windowKinds = map[string]bool{"pr": true, "review": true, "checks": true, "merge_group": true, "push": true}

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

func windowPullRequestFields(event githubbody.PullRequestEvent, payload map[string]string) map[string]string {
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
	flatAt := envelopeTime(payload["updated_at"])
	sameEvent := flatAt == nil && pr.UpdatedAt == nil ||
		flatAt != nil && pr.UpdatedAt != nil && flatAt.Equal(*pr.UpdatedAt)
	if payload["kind"] == "pr" && strings.EqualFold(payload["repo"], repo) && payload["number"] == p["number"] &&
		payload["head_sha"] == p["head_sha"] && strings.EqualFold(payload["head_repo"], p["head_repo"]) && sameEvent {
		p["pull_repository_id"], p["pull_request_id"] = payload["pull_repository_id"], payload["pull_request_id"]
		p["updated_at"] = payload["updated_at"]
		if pr.Head.Repo == nil {
			p["head_repo_deleted"] = payload["head_repo_deleted"]
		}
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
	if source.repo == "" {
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
	queueAt := windowQueueMoveAt(ctx, in.github, in.windowLog(), source)
	return applyWindowSource(withWindowReadAt(ctx, in.readTime()), in.pool, in.windowCI, in.windowLog(), source, queueAt)
}

// ApplyWindowEnvelope applies envelope to the merge window's record of repos as the intake applies a
// delivery it took from the bus (Intake.applyWindow), with no CI record and no GitHub reads: a
// test's delivery of an event whose record needs neither, such as a ruleset's wake-up.
func ApplyWindowEnvelope(ctx context.Context, pool *store.Pool, repos []string, envelope contracts.Envelope) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	in := &Intake{pool: pool, windowRepos: repos}
	return in.applyWindow(ctx, &envelope, flatPayload(fields), fields)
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
		log.Warn("dispatch delivery: the time of a merge queue move could not be read, so its journal row takes the time recorded",
			"repo", source.repo, "number", number, "action", source.p["action"], "error", githubapp.ShownErr(err))
		return nil
	}
	return &at
}

func applyWindowSource(ctx context.Context, pool *store.Pool, ci CIRecords, log *slog.Logger, source windowSource, queueAt *time.Time) error {
	runs, err := windowLegacyCheckRuns(ctx, pool, source.repo, ci, log, source.p, source.fields)
	switch {
	case errors.Is(err, errWindowMalformed):
	case err != nil:
		err = fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	default:
		err = applyWindowSourceTx(ctx, pool, runs, source, queueAt)
	}
	if branch, moved, uncertain := windowPushMovesBase(source.p); moved && source.p["kind"] == "push" && errors.Is(err, errWindowNotRecorded) {
		return &windowBaseMoveOwed{ref: branch, uncertain: uncertain, pushedAt: windowPushTime(source.p["pushed_at"], receivedAt(ctx)), err: err}
	}
	return err
}

type windowBaseMoveOwed struct {
	ref       string
	uncertain bool
	pushedAt  *time.Time
	err       error
}

func (e *windowBaseMoveOwed) Error() string { return e.err.Error() }

func (e *windowBaseMoveOwed) Unwrap() error { return e.err }

func applyWindowSourceTx(ctx context.Context, pool *store.Pool, runs legacyCheckRuns, source windowSource, queueAt *time.Time) error {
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
	if err := writeWindowSource(ctx, tx, runs, source, queueAt); err != nil {
		if errors.Is(err, errWindowMalformed) {
			return err
		}
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	positions := source.wakes
	if len(positions) == 0 {
		positions = []string{source.repo}
	}
	for _, repo := range positions {
		if err := recordWindowPosition(ctx, tx, repo); err != nil {
			return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: %w", errWindowNotRecorded, err)
	}
	return nil
}

func writeWindowSource(ctx context.Context, tx pgx.Tx, runs legacyCheckRuns, source windowSource, queueAt *time.Time) error {
	if len(source.wakes) > 0 {
		return writeRulesetWake(ctx, tx, source)
	}
	if source.owes != "" || source.readinessStatus != nil {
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
		if journal, err = windowJournal(ctx, tx, runs, e, formerBase, queueAt); err != nil {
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
	return holdWindowFacts(ctx, tx, e.repo, number, e.p["sha"], false)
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
		insert into merge_window_repairs (repo, number, reason, owed_at, read_owed)
		select $1, $2, $4, clock_timestamp(), true
		where ($6 or not exists (select from pull_request_window_facts f where f.repo = $1 and f.number = $2 and f.head_sha = $3))
			and not exists (select from pull_request_heads h where lower(h.repo) = lower($1) and h.number = $2
				and (h.state <> 'open' or h.head_sha = $3 or ($5 and h.head_before_sha = $3)))
		`+windowRepairOwedAgain,
		e.repo, number, head, windowRepairHeadMoved, e.p["kind"] == "checks", created)
	return err
}

type windowExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func oweWindowRepair(ctx context.Context, db windowExecer, repo string, number int, reason string) error {
	_, err := db.Exec(ctx, windowRepairOwed, repo, number, reason)
	return err
}

// OweWindowReads records that the merge window owes a read of each of numbers in repo, with
// reason, as an event the window could not apply owes one: the window's next repair pass reads
// each pull request whole from GitHub and ends the repair once that read is stored. A repair
// already owed keeps its time and its reason. repo is matched in lower case, as the window holds
// each repository (merge_window_repairs.repo).
func OweWindowReads(ctx context.Context, db windowExecer, repo string, numbers []int, reason string) error {
	repo = strings.ToLower(repo)
	for _, number := range numbers {
		if err := oweWindowRepair(ctx, db, repo, number, reason); err != nil {
			return fmt.Errorf("owe the merge window a read of %s#%d: %w", repo, number, err)
		}
	}
	return nil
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

func (in *Intake) windowLog() *slog.Logger {
	if in.tuning == nil || in.tuning.log == nil {
		return slog.Default()
	}
	return in.tuning.log
}

func parkWindowEvent(ctx context.Context, pool *store.Pool, repo string, number int, reason string, cause error, move *windowBaseMoveOwed) (alreadyRecorded bool, err error) {
	return parkWindowEvents(ctx, pool, []string{repo}, number, reason, cause, move)
}

// parkWindowEvents records, in one transaction that claims the delivery, what a parked delivery
// leaves owed in each repository it names, repos in the order their positions lock (an
// organization's ruleset wake names each repository of the organization the window reads).
func parkWindowEvents(ctx context.Context, pool *store.Pool, repos []string, number int, reason string, cause error, move *windowBaseMoveOwed) (alreadyRecorded bool, err error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if claimed, err := claimEffect(ctx, tx, effectMergeWindow); err != nil || !claimed {
		return err == nil, err
	}
	newest := func(owed, parked string) string {
		return `case when ` + owed + ` = '-infinity' or ` + parked + ` = '-infinity' then '-infinity'::timestamptz else greatest(` + owed + `, ` + parked + `) end`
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
		if move != nil {
			if _, err := tx.Exec(ctx, `
				insert into merge_window_base_moves_owed as owed (repo, base_ref, owed_at, uncertain, uncertain_pushed_at, rewrite_pushed_at, pushed_owed_at)
				select $1, $2, parked_at, $3::boolean, case when $3 then pushed end, case when not $3 then pushed end, parked_at
				from (select clock_timestamp() as parked_at, coalesce($4::timestamptz, '-infinity') as pushed) clock
				on conflict (repo, base_ref) do update set owed_at = excluded.owed_at, uncertain = owed.uncertain and excluded.uncertain,
					uncertain_pushed_at = `+newest(`(case when owed.pushed_owed_at = owed.owed_at then owed.uncertain_pushed_at
						when owed.uncertain then '-infinity'::timestamptz end)`, "excluded.uncertain_pushed_at")+`,
					rewrite_pushed_at = `+newest(`(case when owed.pushed_owed_at = owed.owed_at then owed.rewrite_pushed_at
						when not owed.uncertain then '-infinity'::timestamptz end)`, "excluded.rewrite_pushed_at")+`,
					pushed_owed_at = excluded.owed_at`,
				repo, move.ref, move.uncertain, move.pushedAt); err != nil {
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

func (in *Intake) parkPastCap(ctx context.Context, subject string, window *windowDeliveryError) (parked bool, err error) {
	source := window.source
	reason := windowRepairNotApplied
	if errors.Is(window.err, errWindowMalformed) {
		reason = windowRepairMalformed
	} else {
		_, source.number, _ = windowSubjectOf(in.windowRepos, subject)
	}
	var owed *windowBaseMoveOwed
	errors.As(window.err, &owed)
	repos := source.wakes
	if len(repos) == 0 {
		repos = []string{source.repo}
	}
	alreadyRecorded, err := parkWindowEvents(ctx, in.pool, repos, source.number, reason, window.err, owed)
	return err == nil && !alreadyRecorded, err
}

func (in *Intake) windowUndecodable(ctx context.Context, subject string, cause error) error {
	repo, _, ok := windowSubjectOf(in.windowRepos, subject)
	if !ok {
		return nil
	}
	return recordWindowGap(ctx, in.pool, repo, fmt.Sprintf("an envelope on %s did not decode: %v", subject, cause))
}
