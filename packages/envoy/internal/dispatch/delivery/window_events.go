package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

var windowQueueEvents = map[string][2]string{
	"added_to_merge_queue":     {"ADDED_TO_MERGE_QUEUE_EVENT", "AddedToMergeQueueEvent"},
	"removed_from_merge_queue": {"REMOVED_FROM_MERGE_QUEUE_EVENT", "RemovedFromMergeQueueEvent"},
}

const windowQueueEventQuery = `query($owner:String!,$repo:String!,$number:Int!,$type:PullRequestTimelineItemsItemType!){repository(owner:$owner,name:$repo){pullRequest(number:$number){timelineItems(last:1,itemTypes:[$type]){nodes{__typename ... on AddedToMergeQueueEvent{createdAt} ... on RemovedFromMergeQueueEvent{createdAt}}}}}}`

type windowEvent struct {
	number         int
	head, kind, id string
	at             *time.Time
}

type legacyCheckRuns struct {
	outcome   legacyRunsOutcome
	completed map[uint64]*time.Time
}

type legacyRunsOutcome int

const (
	legacyRunsNoReader legacyRunsOutcome = iota
	legacyRunsEventServing
	legacyRunsRead
	legacyRunsIneligible
)

var errWindowLegacyUnread = errors.New("the merge window needs legacy CI completion times that were not read")

const legacyWindowCheckRunQuery = `
	select w.required_checks, w.required_check_apps from merge_window_repositories w
	join pull_request_window_facts f on f.repo = w.repo
	where w.repo = $1 and f.number = $2 and f.head_sha = $3
		and exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`

func windowJournal(ctx context.Context, db pgx.Tx, runs legacyCheckRuns, e windowEnvelope, formerBase string, queueAt *time.Time) ([]windowEvent, error) {
	switch e.p["kind"] {
	case "pr":
		return windowPullRequestEvents(e, formerBase, queueAt)
	case "review":
		return windowReviewEvents(e)
	case "checks":
		if runs.outcome == legacyRunsNoReader {
			return nil, nil
		}
		event, err := cievents.Serving(ctx, db)
		if err != nil || event {
			return nil, err
		}
		if runs.outcome == legacyRunsEventServing {
			return nil, errWindowLegacyUnread
		}
		return legacyWindowCheckRunEvents(ctx, db, runs, e)
	case "push":
		return windowMainPush(ctx, db, e)
	}
	return nil, nil
}

// RecordWindowEvents journals an envelope without writing facts or claiming delivery.
// Intake writes all three in one transaction. When event CI serves, required checks
// are journalled by the CI intake, not from legacy settlements.
func RecordWindowEvents(ctx context.Context, pool *store.Pool, github *githubapp.Client, repos []string, p map[string]string, fields map[string]json.RawMessage, formerBase string, legacy ...CIRecords) error {
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok {
		return nil
	}
	queueAt := windowQueueMoveAt(ctx, github, slog.Default(), windowSource{repo: repo, p: p, fields: fields})
	var ci CIRecords
	if len(legacy) > 0 {
		ci = legacy[0]
	}
	runs, err := windowLegacyCheckRuns(ctx, pool, repo, ci, slog.Default(), p, fields)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	journal, err := windowJournal(ctx, tx, runs, windowEnvelope{repo: repo, p: p, fields: fields}, formerBase, queueAt)
	if err != nil {
		return err
	}
	for _, event := range journal {
		if err := writeWindowEvent(ctx, tx, repo, event); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func windowLegacyCheckRuns(ctx context.Context, q store.Queryer, windowRepo string, ci CIRecords, log *slog.Logger, p map[string]string, fields map[string]json.RawMessage) (legacyCheckRuns, error) {
	if ci == nil || p["kind"] != "checks" {
		return legacyCheckRuns{outcome: legacyRunsNoReader}, nil
	}
	event, err := cievents.Serving(ctx, q)
	if err != nil {
		return legacyCheckRuns{}, err
	}
	if event {
		return legacyCheckRuns{outcome: legacyRunsEventServing}, nil
	}
	number, err := (windowEnvelope{p: p}).number()
	if err != nil {
		return legacyCheckRuns{}, err
	}
	if _, err := decodeLegacyWindowSettlement(fields); err != nil {
		return legacyCheckRuns{outcome: legacyRunsRead}, nil
	}
	var eligible bool
	if err := q.QueryRow(ctx, "select exists ("+legacyWindowCheckRunQuery+")", windowRepo, number, p["sha"]).Scan(&eligible); err != nil {
		return legacyCheckRuns{}, err
	}
	if !eligible {
		return legacyCheckRuns{outcome: legacyRunsIneligible}, nil
	}
	owner, repo, err := refs.SplitGitHubRepo(p["repo"])
	if err != nil {
		return legacyCheckRuns{}, err
	}
	state, readErr := readWindowCIRecord(ctx, log, ci, owner, repo, p["number"], p["sha"])
	if readErr != nil {
		log.Error("dispatch delivery: journal the merge window's GitHub events", "kind", "checks", "error", readErr)
	}
	completed := make(map[uint64]*time.Time)
	for _, run := range state.Checks {
		if run.Status == "completed" {
			completed[uint64(run.CheckRunID)] = envelopeTime(run.ObservedAt)
		}
	}
	for _, apps := range state.ChecksByApp {
		for _, run := range apps {
			if run.Status == "completed" {
				completed[uint64(run.CheckRunID)] = envelopeTime(run.ObservedAt)
			}
		}
	}
	return legacyCheckRuns{outcome: legacyRunsRead, completed: completed}, nil
}

func legacyWindowCheckRunEvents(ctx context.Context, db pgx.Tx, runs legacyCheckRuns, e windowEnvelope) ([]windowEvent, error) {
	number, err := e.number()
	if err != nil {
		return nil, err
	}
	view, err := decodeLegacyWindowSettlement(e.fields)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errWindowMalformed, err)
	}
	var required []string
	var apps map[string][]int64
	head := e.p["sha"]
	if err := db.QueryRow(ctx, legacyWindowCheckRunQuery, e.repo, number, head).Scan(&required, &apps); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if runs.outcome != legacyRunsRead {
		return nil, errWindowLegacyUnread
	}
	var journal []windowEvent
	for _, run := range windowAppRuns(view) {
		if run.Conclusion != "" && slices.Contains(required, run.Name) && !mergewindow.IsMergeOutputRun(run.Name, int64(run.AppID), apps[run.Name]) {
			journal = append(journal, windowEvent{number: number, head: head, kind: "check_run", id: strconv.FormatUint(run.ID, 10), at: runs.completed[run.ID]})
		}
	}
	return journal, nil
}

func windowRepoOf(repos []string, repo string) (string, bool) {
	i := slices.IndexFunc(repos, func(r string) bool { return strings.EqualFold(r, repo) })
	if i < 0 {
		return "", false
	}
	return repos[i], true
}

func windowFormerBase(ctx context.Context, db windowDB, repos []string, p map[string]string) (string, error) {
	repo, ok := windowRepoOf(repos, p["repo"])
	if !ok || p["kind"] != "pr" {
		return "", nil
	}
	number, err := windowEnvelope{p: p}.number()
	if err != nil {
		return "", nil
	}
	var base string
	err = db.QueryRow(ctx, `
		select stack_base from pull_request_window_facts
		where repo = $1 and number = $2 and ($3::timestamptz is null or event_at is null or $3 >= event_at)`,
		repo, number, envelopeTime(p["updated_at"])).Scan(&base)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return base, err
}

func windowPullRequestEvents(e windowEnvelope, formerBase string, queueAt *time.Time) ([]windowEvent, error) {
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
		if _, queue := windowQueueEvents[kind]; queue {
			event.at = queueAt
		}
		journal = append(journal, event)
	}
	if base := e.p["base_ref"]; base != "" && formerBase != "" && base != formerBase {
		journal = append(journal, windowEvent{number: number, head: head, kind: "base_ref_changed", at: at})
	}
	return journal, nil
}

func windowQueueEventAt(ctx context.Context, github *githubapp.Client, repo string, number int, itemType, typename string) (time.Time, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return time.Time{}, err
	}
	token, err := github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time of %s#%d's %s: %w", repo, number, typename, err)
	}
	body, status, header, err := github.GraphQL(ctx, token, windowQueueEventQuery, windowQueueEventVariables{Number: number, Owner: owner, Repo: name, Type: itemType})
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

var windowReviewKinds = map[string]string{
	"approved":          "approved",
	"changes_requested": "changes_requested",
}

func windowReviewEvents(e windowEnvelope) ([]windowEvent, error) {
	action := e.p["action"]
	kind := ""
	if action == "submitted" {
		kind = windowReviewKinds[strings.ToLower(e.p["state"])]
	}
	if kind == "" && action != "dismissed" {
		return nil, nil
	}
	number, err := e.number()
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(e.p["review_id"], 10, 64)
	if err != nil || id <= 0 {
		return nil, fmt.Errorf("%w: window review has no review id", errWindowMalformed)
	}
	event := windowEvent{number: number, head: e.p["head_sha"], kind: "review_dismissed", id: strconv.FormatInt(id, 10)}
	if kind != "" {
		at, err := time.Parse(time.RFC3339Nano, e.p["submitted_at"])
		if err != nil {
			return nil, fmt.Errorf("%w: window review submitted_at: %w", errWindowMalformed, err)
		}
		event.kind, event.at = kind, &at
	}
	return []windowEvent{event}, nil
}

func windowMainPush(ctx context.Context, db windowDB, e windowEnvelope) ([]windowEvent, error) {
	var onDefault bool
	if err := db.QueryRow(ctx, `
		select exists (select from merge_window_repositories where repo = $1 and 'refs/heads/' || default_branch = $2)`,
		e.repo, e.p["ref"]).Scan(&onDefault); err != nil || !onDefault {
		return nil, err
	}
	after := e.p["after"]
	return []windowEvent{{head: after, kind: "main_push", id: after, at: envelopeTime(e.p["pushed_at"])}}, nil
}

func journalWindowCheckRuns(ctx context.Context, pool *store.Pool, repo string, number int, head string, record cievents.Head) error {
	events, err := windowCheckRunEvents(pool.QueryRow(ctx, requiredWindowChecks, repo, number, head), number, head, record)
	if err != nil {
		return err
	}
	for _, event := range events {
		if err := writeWindowEvent(ctx, pool, repo, event); err != nil {
			return err
		}
	}
	return nil
}

const requiredWindowChecks = `
	select w.required_checks, w.required_check_apps from merge_window_repositories w
	join pull_request_window_facts f on f.repo = w.repo
	where w.repo = $1 and f.number = $2 and f.head_sha = $3
		and exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`

func windowCheckRunEvents(rules pgx.Row, number int, head string, record cievents.Head) ([]windowEvent, error) {
	var required []string
	var apps map[string][]int64
	err := rules.Scan(&required, &apps)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type appRun struct {
		name string
		app  int64
	}
	newest := map[appRun]cievidence.CheckRun{}
	for _, run := range record.Runs {
		k := appRun{run.Name, run.AppID}
		if held, found := newest[k]; !found || run.ID > held.ID {
			newest[k] = run
		}
	}
	keys := slices.SortedFunc(maps.Keys(newest), func(a, b appRun) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.app, b.app))
	})
	var events []windowEvent
	for _, k := range keys {
		run := newest[k]
		if run.Status != cievidence.RunCompleted || run.Conclusion == "" || !slices.Contains(required, run.Name) || mergewindow.IsMergeOutputRun(run.Name, run.AppID, apps[run.Name]) {
			continue
		}
		event := windowEvent{number: number, head: head, kind: "check_run", id: strconv.FormatInt(run.ID, 10)}
		if !run.CompletedAt.IsZero() {
			at := run.CompletedAt
			event.at = &at
		}
		events = append(events, event)
	}
	return events, nil
}

const insertWindowEvent = `
	with stamp as materialized (select clock_timestamp() as at)
	insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
	select $1::text, $2::integer, $3::text, $4::text, 'github', $5::text, coalesce($6::timestamptz, stamp.at), stamp.at
	from stamp
	where not ($7::boolean and exists (select from merge_window_events e
		where e.repo = $1 and e.source = 'github' and e.kind = $4 and e.number = $2 and e.head = $3 and e.source_id = $5))
	on conflict do nothing`

func windowEventRow(repo string, event windowEvent) []any {
	oncePerHead := event.kind == "check_run" || event.at == nil && event.id != ""
	return []any{repo, event.number, event.head, event.kind, event.id, event.at, oncePerHead}
}

func writeWindowEvent(ctx context.Context, db windowDB, repo string, event windowEvent) error {
	_, err := db.Exec(ctx, insertWindowEvent, windowEventRow(repo, event)...)
	return err
}
