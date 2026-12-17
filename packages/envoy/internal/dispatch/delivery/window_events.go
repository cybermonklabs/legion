package delivery

// The merge window's journal of GitHub's events (merge_window_events, source github): a row for
// each event of a window repository that can change a pull request's verdict, with GitHub's own
// time and identity where the payload carries them, written as the intake takes the envelope
// (Intake.route). The migration's triggers write the rows of Dispatch's own changes, and the
// window's passes fill each row's decision.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowCheckRenamed is the window's check run by the name its writer switch gives it, which a
// ruleset can require in place of mergewindow.CheckRunName.
const windowCheckRenamed = "Legion merge order"

// windowPullRequestKinds is the journal's kind of each pull_request action it records. A change of
// base branch is read from the base the envelope carries, whatever its action (windowFormerBase).
var windowPullRequestKinds = map[string]string{
	"opened":             "push",
	"synchronize":        "push",
	"closed":             "closed",
	"reopened":           "reopened",
	"converted_to_draft": "convert_to_draft",
	"ready_for_review":   "ready_for_review",
	"enqueued":           "added_to_merge_queue",
	"dequeued":           "removed_from_merge_queue",
	"labeled":            "labeled",
	"unlabeled":          "unlabeled",
}

// windowQueueEvents is, by the journal's kind of a queue move, the GitHub timeline item type whose
// event is that move and the GraphQL type GitHub names it by.
var windowQueueEvents = map[string][2]string{
	"added_to_merge_queue":     {"ADDED_TO_MERGE_QUEUE_EVENT", "AddedToMergeQueueEvent"},
	"removed_from_merge_queue": {"REMOVED_FROM_MERGE_QUEUE_EVENT", "RemovedFromMergeQueueEvent"},
}

// windowQueueEventQuery reads a pull request's newest timeline event of one type, the merge bot's
// queue timeline read (mergebotgithub.Reads.EntryRemoval) cut to its last event of that type.
const windowQueueEventQuery = `query($owner:String!,$repo:String!,$number:Int!,$type:PullRequestTimelineItemsItemType!){repository(owner:$owner,name:$repo){pullRequest(number:$number){timelineItems(last:1,itemTypes:[$type]){nodes{__typename ... on AddedToMergeQueueEvent{createdAt} ... on RemovedFromMergeQueueEvent{createdAt}}}}}}`

// windowEvent is one row of the journal: its pull request (0 for a push to the default branch),
// head, kind and source_id, and GitHub's time of the event, nil where the payload carries none.
type windowEvent struct {
	number         int
	head, kind, id string
	at             *time.Time
}

// RecordWindowEvents journals the GitHub events of one envelope of a repository in repos, p being
// the payload's string fields (flatPayload) and fields the payload as decoded, under the
// repository as repos names it:
//
//   - a pull_request action windowPullRequestKinds names, at the payload's head and
//     pull_request.updated_at, the head as source_id of a push (opened or synchronize); a queue
//     entry or exit instead at GitHub's time of the move, which github reads (windowQueueEventAt);
//   - base_ref_changed, at the same head and time, where the payload's base differs from
//     formerBase, the base the window's facts held before this envelope's (windowFormerBase);
//   - an approving review (approved) at its submitted_at, and a dismissal (review_dismissed), each
//     at the payload's head with the review id as source_id;
//   - a push to the default branch (main_push), as number 0, with the pushed sha as head and
//     source_id;
//   - each run of a checks settlement that has a conclusion, of a check the repository requires but
//     the bot's and the window's own, where the settlement's head is the open pull request's head
//     the window's facts hold (check_run, windowCheckRunEvents).
//
// A row the journal holds is not written again (writeWindowEvent).
func RecordWindowEvents(ctx context.Context, pool *store.Pool, github *githubapp.Client, ci CIRecords, repos []string, p map[string]string, fields map[string]json.RawMessage, formerBase string) error {
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok {
		return nil
	}
	e := windowEnvelope{repo: repo, p: p, fields: fields}
	var (
		journal []windowEvent
		err     error
	)
	switch p["kind"] {
	case "pr":
		journal, err = windowPullRequestEvents(ctx, github, e, formerBase)
	case "review":
		journal, err = windowReviewEvents(e)
	case "checks":
		journal, err = windowCheckRunEvents(ctx, pool, ci, e)
	case "push":
		journal, err = windowMainPush(ctx, pool, e)
	}
	for _, event := range journal {
		if writeErr := writeWindowEvent(ctx, pool, repo, event); writeErr != nil {
			return errors.Join(err, writeErr)
		}
	}
	return err
}

// windowRepoOf is repo as repos names it, compared without case as GitHub compares names, and
// whether repos names it.
func windowRepoOf(repos []string, repo string) (string, bool) {
	i := slices.IndexFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) })
	if i < 0 {
		return "", false
	}
	return repos[i], true
}

// windowFormerBase is the base branch the window's facts hold for the pull request a pr envelope of
// a repository in repos names, read before recordWindowFields writes the envelope's base over it.
// It is "" for any other envelope, where no facts row is, and where the envelope is older than the
// newest event or read the row applied, by the rule recordWindowPullRequestEvent applies an
// envelope by: such an envelope's base is no change, and the facts keep the newer one. A payload
// with no number answers "" too, and RecordWindowEvents reports it.
func windowFormerBase(ctx context.Context, pool *store.Pool, repos []string, p map[string]string) (string, error) {
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok || p["kind"] != "pr" {
		return "", nil
	}
	number, err := windowEnvelope{p: p}.number()
	if err != nil {
		return "", nil
	}
	var base string
	err = pool.QueryRow(ctx, `
		select stack_base from pull_request_window_facts
		where repo = $1 and number = $2 and ($3::timestamptz is null or event_at is null or $3 >= event_at)`,
		repo, number, envelopeTime(p["updated_at"])).Scan(&base)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return base, err
}

// windowPullRequestEvents is the journal's rows of a pr envelope. A queue move's payload carries
// no time of the move, so its row takes the createdAt of the pull request's newest timeline event of
// that move, read from github as the envelope arrives. Where that read fails no row is written,
// and the error is answered: no other clock passes as GitHub's.
func windowPullRequestEvents(ctx context.Context, github *githubapp.Client, e windowEnvelope, formerBase string) ([]windowEvent, error) {
	number, err := e.number()
	if err != nil {
		return nil, err
	}
	head, at := e.p["head_sha"], envelopeTime(e.p["updated_at"])
	var journal []windowEvent
	if kind, ok := windowPullRequestKinds[e.p["action"]]; ok {
		event := windowEvent{number: number, head: head, kind: kind, at: at}
		if kind == "push" {
			event.id = head
		}
		if move, queue := windowQueueEvents[kind]; queue {
			moved, readErr := windowQueueEventAt(ctx, github, e.repo, number, move[0], move[1])
			event.at, err = &moved, readErr
		}
		if err == nil {
			journal = append(journal, event)
		}
	}
	if base := e.p["base_ref"]; base != "" && formerBase != "" && base != formerBase {
		journal = append(journal, windowEvent{number: number, head: head, kind: "base_ref_changed", at: at})
	}
	return journal, err
}

// windowQueueEventAt is the createdAt of pull request number's newest timeline event of itemType,
// which GitHub names typename, read through github's installation token for repo. An answer that
// names no such event is an error.
func windowQueueEventAt(ctx context.Context, github *githubapp.Client, repo string, number int, itemType, typename string) (time.Time, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return time.Time{}, err
	}
	token, err := github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: %w", repo, number, typename, err)
	}
	body, status, header, err := github.GraphQL(ctx, token, windowQueueEventQuery, map[string]any{"owner": owner, "repo": name, "number": number, "type": itemType})
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: %w", repo, number, typename, err)
	}
	var answer struct {
		Data *struct {
			Repository *struct {
				PullRequest *struct {
					Timeline *struct {
						Nodes []struct {
							Type      string    `json:"__typename"`
							CreatedAt time.Time `json:"createdAt"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []windowGraphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: %w", repo, number, typename, err)
	}
	if len(answer.Errors) > 0 {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: %w", repo, number, typename, windowGraphQLRefusal(answer.Errors[0]))
	}
	if answer.Data == nil || answer.Data.Repository == nil || answer.Data.Repository.PullRequest == nil || answer.Data.Repository.PullRequest.Timeline == nil {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: GitHub answered no timeline", repo, number, typename)
	}
	nodes := answer.Data.Repository.PullRequest.Timeline.Nodes
	if len(nodes) != 1 || nodes[0].Type != typename || nodes[0].CreatedAt.IsZero() {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: GitHub's timeline holds no such event", repo, number, typename)
	}
	return nodes[0].CreatedAt.UTC(), nil
}

// windowReviewEvents is the journal's row of a review envelope: an approving review submitted, or
// a review dismissed. A dismissal's payload carries the dismissed review's submitted_at, not when
// it was dismissed, which can be days before, so its row takes the time it is written.
func windowReviewEvents(e windowEnvelope) ([]windowEvent, error) {
	action := e.p["action"]
	approved := action == "submitted" && strings.EqualFold(e.p["state"], "approved")
	if !approved && action != "dismissed" {
		return nil, nil
	}
	number, err := e.number()
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(e.p["review_id"], 10, 64)
	if err != nil || id <= 0 {
		return nil, errors.New("window review has no review id")
	}
	event := windowEvent{number: number, head: e.p["head_sha"], kind: "review_dismissed", id: strconv.FormatInt(id, 10)}
	if approved {
		submitted, err := time.Parse(time.RFC3339Nano, e.p["submitted_at"])
		if err != nil {
			return nil, fmt.Errorf("window review submitted_at: %w", err)
		}
		event.kind, event.at = "approved", &submitted
	}
	return []windowEvent{event}, nil
}

// windowMainPush is the journal's row of a push to the repository's default branch, as the
// reconcile's last complete read recorded it (merge_window_repositories); before that read the
// default branch is unknown, and no push is one. It takes GitHub's time of the push, the payload's
// pushed_at; a payload of a listener that forwards none takes the time the row is written.
func windowMainPush(ctx context.Context, pool *store.Pool, e windowEnvelope) ([]windowEvent, error) {
	var onDefault bool
	if err := pool.QueryRow(ctx, `
		select exists (select from merge_window_repositories where repo = $1 and 'refs/heads/' || default_branch = $2)`,
		e.repo, e.p["ref"]).Scan(&onDefault); err != nil || !onDefault {
		return nil, err
	}
	after := e.p["after"]
	return []windowEvent{{head: after, kind: "main_push", id: after, at: envelopeTime(e.p["pushed_at"])}}, nil
}

// windowCheckRunEvents is the journal's rows of a checks settlement: each run that has a
// conclusion, of a check the repository requires (merge_window_repositories.required_checks) that
// is not windowOwnCheck, where the settlement's head is the head the pull request's facts hold and
// its head row is open. A run's row takes GitHub's completed_at as the listener's CI record of the
// head holds it (windowRunsCompleted). Where the bucket holds no record of the head, or the read
// fails, Dispatch holds no other copy of that time short of a GitHub call, so the row takes the
// time it is written, and a read that failed is answered beside the rows.
func windowCheckRunEvents(ctx context.Context, pool *store.Pool, ci CIRecords, e windowEnvelope) ([]windowEvent, error) {
	number, err := e.number()
	if err != nil {
		return nil, err
	}
	settlement, err := decodeWindowSettlement(e.fields)
	if err != nil {
		return nil, err
	}
	head := e.p["sha"]
	var required []string
	err = pool.QueryRow(ctx, `
		select w.required_checks from merge_window_repositories w
		join pull_request_window_facts f on f.repo = w.repo
		where w.repo = $1 and f.number = $2 and f.head_sha = $3
			and exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		e.repo, number, head).Scan(&required)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var runs []cistore.CheckRunRef
	for _, run := range settlement.CheckRuns {
		if run.Conclusion != "" && slices.Contains(required, run.Name) && !windowOwnCheck(run.Name) {
			runs = append(runs, run)
		}
	}
	if len(runs) == 0 {
		return nil, nil
	}
	completed, err := windowRunsCompleted(ctx, ci, e.p["repo"], e.p["number"], head)
	journal := make([]windowEvent, 0, len(runs))
	for _, run := range runs {
		event := windowEvent{number: number, head: head, kind: "check_run", id: strconv.FormatUint(run.ID, 10)}
		if at, ok := completed[run.ID]; ok {
			event.at = &at
		}
		journal = append(journal, event)
	}
	return journal, err
}

// windowOwnCheck is whether name is the bot's check or the window's own, by either name: neither
// is a fact of a verdict, and requiring either would make readiness circular.
func windowOwnCheck(name string) bool {
	return name == mergewindow.BotCheckRunName || name == mergewindow.CheckRunName || name == windowCheckRenamed
}

// windowRunsCompleted is GitHub's completed_at of each completed run the listener's CI record of
// repo's pull request number at head holds, by run id. The record's ObservedAt of a run holds its
// completed_at once it has completed, from the webhook (contracts.GithubCIObservation) and from the
// CI reconcile's read of GitHub alike. repo and number are the settlement's, which name the
// record's key. An absent record answers none.
func windowRunsCompleted(ctx context.Context, ci CIRecords, repo, number, head string) (map[uint64]time.Time, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, err
	}
	state, _, err := ci.Head(ctx, owner, name, number, head)
	if err != nil {
		return nil, fmt.Errorf("read the CI record of %s#%s at %s, so its runs are journalled at the time written: %w", repo, number, head, err)
	}
	completed := map[uint64]time.Time{}
	for _, check := range state.Checks {
		if at := envelopeTime(check.ObservedAt); check.Status == "completed" && at != nil {
			completed[uint64(check.CheckRunID)] = *at
		}
	}
	return completed, nil
}

// writeWindowEvent writes one row of the journal for repo, which notifies the window's evaluator
// (merge_window_events_notify). A row merge_window_events_once holds is not written again. A row
// whose event carries no GitHub time takes the time it is written as its event_at, the instant of
// its recorded_at, and the same event delivered again would take another time, so it is written
// only where no row of its identity (kind, pull request, head and source_id) is held. So is a
// check run whatever its time: each settlement of a head names its latest runs again, and a run
// journalled at the time written, while its record could not be read, is no second event once a
// later settlement reads its completed_at.
func writeWindowEvent(ctx context.Context, pool *store.Pool, repo string, event windowEvent) error {
	_, err := pool.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as at)
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		select $1::text, $2::integer, $3::text, $4::text, 'github', $5::text, coalesce($6::timestamptz, stamp.at), stamp.at
		from stamp
		where not ($7::boolean and exists (select from merge_window_events e
			where e.repo = $1 and e.source = 'github' and e.kind = $4 and e.number = $2 and e.head = $3 and e.source_id = $5))
		on conflict do nothing`,
		repo, event.number, event.head, event.kind, event.id, event.at, event.at == nil || event.kind == "check_run")
	return err
}

// busCIRecords reads the listener's CI record bucket over client's current connection, binding a
// reader (cistore.OpenReader) for each read: the intake reads a record only for a settlement that
// names a run the journal writes, and keeps no reader between those reads.
type busCIRecords struct {
	client *bus.Client
}

func (r busCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	if !r.client.Connected() {
		return cistore.State{}, false, errors.New("NATS is not connected, so the CI record bucket cannot be read")
	}
	reader, err := cistore.OpenReader(r.client.Connection(), r.client.JS())
	if err != nil {
		return cistore.State{}, false, err
	}
	return reader.Head(ctx, owner, repo, number, sha)
}
