package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HistoryCaller is the caller kind of the calls a delivery read of a pull request's whole history
// makes past GitHub's list of its commits: the read of the pull request for its count and base
// commit, and the pages of GitHub's comparison of its base and head (readWholeHistory).
const HistoryCaller = "commit_history"

const (
	pullRequestCommitListCap = 250
	comparePageSize          = 250
	maxHistoryCommits        = 10_000
)

const wholeHistoryKeysVersion = -attributiontext.Version

var errHistoryTooLong = githubapp.PageLimitError((maxHistoryCommits + comparePageSize - 1) / comparePageSize)

var errHistoryAtCap = errors.New("no read can show such a history whole")

var errCommitListIncomplete = errors.New("the pull request's commits do not add up to its whole history")

type commitListIncompleteError struct {
	Number     int
	Want, Got  int
	Base, Head string
	Final      bool
	Reason     string
}

func (e *commitListIncompleteError) Error() string {
	if e.Want < 0 {
		return fmt.Sprintf("the history of PR #%d at %s...%s is incomplete: %s (the read found %d)", e.Number, e.Base, e.Head, e.Reason, e.Got)
	}
	return fmt.Sprintf("the history of PR #%d at %s...%s is incomplete: %s (GitHub counts %d commits, the read found %d)",
		e.Number, e.Base, e.Head, e.Reason, e.Want, e.Got)
}

func (e *commitListIncompleteError) Unwrap() error { return errCommitListIncomplete }

func historyRefusedForGood(err error) bool {
	var incomplete *commitListIncompleteError
	return errors.As(err, &incomplete) && incomplete.Final || errors.Is(err, errHistoryTooLong) || errors.Is(err, errHistoryAtCap)
}

var errHistoryDeferred = errors.New("an earlier read of the pull request's history in this pass failed; a later pass reads it")

var errWholeReadNotApplied = errors.New("the pull request's whole history was read, but its write was not applied; a later pass reads it")

type wholeReadOutcome int

const (
	wholeReadCredited wholeReadOutcome = iota + 1
	wholeReadRefused
	wholeReadTransient
	wholeReadNotApplied
)

type wholeRead struct {
	outcome wholeReadOutcome
	err     error
	bodyCut bool
}

func (r wholeRead) deferral() error {
	switch r.outcome {
	case wholeReadRefused:
		return r.err
	case wholeReadTransient:
		return fmt.Errorf("%w: %w", errHistoryDeferred, r.err)
	case wholeReadNotApplied:
		return fmt.Errorf("%w: %w", errHistoryDeferred, errWholeReadNotApplied)
	}
	return nil
}

func (r wholeRead) failure() error {
	if r.outcome == wholeReadRefused || r.outcome == wholeReadTransient {
		return r.err
	}
	return nil
}

type wholeReads struct {
	mu     sync.Mutex
	read   map[pullRequestKey]wholeRead
	parent *wholeReads
}

type wholeReadsKey struct{}

func withWholeReads(ctx context.Context) context.Context {
	parent, _ := ctx.Value(wholeReadsKey{}).(*wholeReads)
	return context.WithValue(ctx, wholeReadsKey{}, &wholeReads{read: map[pullRequestKey]wholeRead{}, parent: parent})
}

func wholeReadKey(repoFull string, number int) pullRequestKey {
	return pullRequestKey{repo: strings.ToLower(repoFull), number: number}
}

func (reads *wholeReads) get(key pullRequestKey) wholeRead {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	return reads.read[key]
}

func (reads *wholeReads) note(key pullRequestKey, note func(read *wholeRead)) {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	read := reads.read[key]
	note(&read)
	reads.read[key] = read
}

func wholeReadOf(ctx context.Context, repoFull string, number int) wholeRead {
	scope, _ := ctx.Value(wholeReadsKey{}).(*wholeReads)
	if scope == nil {
		return wholeRead{}
	}
	root := scope
	for root.parent != nil {
		root = root.parent
	}
	key := wholeReadKey(repoFull, number)
	read := root.get(key)
	read.bodyCut = scope.get(key).bodyCut
	return read
}

func scopeWholeRead(ctx context.Context, repoFull string, number int) wholeRead {
	scope, _ := ctx.Value(wholeReadsKey{}).(*wholeReads)
	if scope == nil {
		return wholeRead{}
	}
	return scope.get(wholeReadKey(repoFull, number))
}

func noteBodyCut(ctx context.Context, repoFull string, number int) {
	if scope, _ := ctx.Value(wholeReadsKey{}).(*wholeReads); scope != nil {
		scope.note(wholeReadKey(repoFull, number), func(read *wholeRead) { read.bodyCut = true })
	}
}

func noteWholeReadOutcome(ctx context.Context, repoFull string, number int, outcome wholeReadOutcome, err error) {
	scope, _ := ctx.Value(wholeReadsKey{}).(*wholeReads)
	key := wholeReadKey(repoFull, number)
	for ; scope != nil; scope = scope.parent {
		scope.note(key, func(read *wholeRead) { read.outcome, read.err = outcome, err })
	}
}

func noteWholeReadFailed(ctx context.Context, repoFull string, number int, err error) {
	if err == nil {
		return
	}
	outcome := wholeReadTransient
	if historyRefusedForGood(err) {
		outcome = wholeReadRefused
	}
	noteWholeReadOutcome(ctx, repoFull, number, outcome, err)
}

type pullHistory struct {
	commits             *int
	base, baseRef, head string
	open                bool
}

func historyOf(payload pullRequestPayload) pullHistory {
	return pullHistory{commits: payload.Commits, base: payload.Base.SHA, baseRef: payload.Base.Ref, head: payload.Head.SHA, open: payload.State == "open"}
}

const historyReadMessage = "dispatch delivery: a pull request's history was read"

func logHistoryRead(logger *slog.Logger, repoFull string, number, listPages, historyCalls int, err error) {
	logger.Info(historyReadMessage, "repo", repoFull, "number", number, "list_pages", listPages,
		"history_calls", historyCalls, "whole", err == nil, "error", err)
}

func mergedListMayBeCut(listed int) bool {
	return listed >= pullRequestCommitListCap
}

func readPullRequestHistory(ctx context.Context, waits pageClock, logger *slog.Logger, client *githubapp.Client, token func() (string, error), owner, repo string, number int, pull pullHistory, reserve func(pagesLeft int) error) (messages []string, calls int, err error) {
	list, err := fetchCommitList(ctx, waits, client, token, owner, repo, number)
	historyCalls := 0
	defer func() { logHistoryRead(logger, owner+"/"+repo, number, list.Pages, historyCalls, err) }()
	if err != nil {
		return nil, list.Pages, err
	}
	messages, historyCalls, err = historyBeyondList(ctx, waits, client, token, owner, repo, number, pull, list, reserve)
	return messages, list.Pages + historyCalls, err
}

func readHeadHistory(ctx context.Context, waits pageClock, logger *slog.Logger, client *githubapp.Client, token func() (string, error), owner, repo string, number int, at commitHead, list githubapp.CommitList) (messages []string, err error) {
	historyCalls := 0
	defer func() { logHistoryRead(logger, owner+"/"+repo, number, list.Pages, historyCalls, err) }()
	pull := pullHistory{commits: at.commits, base: at.baseSHA, baseRef: at.base, head: at.sha}
	if pull.commits == nil {
		current, err := token()
		if err != nil {
			return nil, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
		}
		historyCalls++
		payload, err := fetchPullRequestPayload(githubrate.WithCaller(ctx, HistoryCaller), waits, client, current, owner, repo, number)
		if err != nil {
			return nil, err
		}
		pull = historyOf(payload)
		if pull.head != at.sha {
			return nil, &commitListIncompleteError{Number: number, Want: -1, Got: len(list.Messages), Base: pull.base, Head: at.sha, Final: !pull.open,
				Reason: "the pull request's head is " + pull.head}
		}
		if !payload.Merged && payload.MergedAt == nil || pull.baseRef != at.base {
			return nil, &commitListIncompleteError{Number: number, Want: -1, Got: len(list.Messages), Base: pull.base, Head: at.sha,
				Reason: "GitHub's answer for the pull request is not its merge into " + at.base}
		}
	}
	messages, compared, err := historyBeyondList(ctx, waits, client, token, owner, repo, number, pull, list, nil)
	historyCalls += compared
	return messages, err
}

func historyBeyondList(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, pull pullHistory, list githubapp.CommitList, reserve func(pagesLeft int) error) ([]string, int, error) {
	listed := len(list.Messages)
	if listed < pullRequestCommitListCap {
		if pull.head != "" && list.Last != pull.head {
			return nil, 0, &commitListIncompleteError{Number: number, Want: -1, Got: listed, Base: pull.base, Head: pull.head,
				Reason: "the commit list does not end at the head"}
		}
		return list.Messages, 0, nil
	}
	if pull.commits != nil && *pull.commits == listed && list.Last == pull.head {
		return list.Messages, 0, nil
	}
	return readWholeHistory(ctx, waits, client, token, owner, repo, number, pull, reserve)
}

func readWholeHistory(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, pull pullHistory, reserve func(pagesLeft int) error) ([]string, int, error) {
	if err := wholeReadOf(ctx, owner+"/"+repo, number).deferral(); err != nil {
		return nil, 0, err
	}
	messages, pages, err := walkWholeHistory(ctx, waits, client, token, owner, repo, number, pull, reserve)
	noteWholeReadFailed(ctx, owner+"/"+repo, number, err)
	return messages, pages, err
}

func walkWholeHistory(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, pull pullHistory, reserve func(pagesLeft int) error) ([]string, int, error) {
	want := -1
	if pull.commits != nil {
		want = *pull.commits
	}
	incomplete := func(got int, reason string) error {
		return &commitListIncompleteError{Number: number, Want: want, Got: got, Base: pull.base, Head: pull.head, Final: !pull.open, Reason: reason}
	}
	if pull.commits == nil || pull.base == "" {
		return nil, 0, incomplete(0, "GitHub's answer for the pull request names no count of its commits or no base commit")
	}
	list, err := client.CompareCommitList(githubrate.WithCaller(ctx, HistoryCaller), owner, repo, pull.base, pull.head, comparePageSize, maxHistoryCommits, commitPageLimit,
		token, pageRetry(waits), func(total, pagesLeft int) error {
			if total >= maxHistoryCommits {
				return fmt.Errorf("the history of PR #%d at %s...%s may be cut: its comparison counts %d commits, and GitHub counts none past its cap of %d: %w",
					number, pull.base, pull.head, total, maxHistoryCommits, errHistoryAtCap)
			}
			if total != want {
				return incomplete(total, "the comparison counts another number of commits")
			}
			if reserve != nil {
				return reserve(pagesLeft)
			}
			return nil
		})
	if err != nil {
		return nil, list.Pages, err
	}
	if list.Last != pull.head {
		return nil, list.Pages, incomplete(len(list.Messages), "the comparison does not end at the head")
	}
	return list.Messages, list.Pages, nil
}

const fileHistoryKeys = `
	update pull_request_heads set commit_keys_head = $3, commit_keys_base = $4, commit_keys = $5, commit_trailer_keys = $6,
		commit_keys_version = $7
	where lower(repo) = lower($1) and number = $2 and head_sha = $3 and base_ref = $4`

func storeHistoryKeys(ctx context.Context, pool *store.Pool, repoFull string, number int, pull pullHistory, messages []string) error {
	keys := readCommitKeys(commitHead{sha: pull.head, base: pull.baseRef, merged: true}, messages)
	if keys == nil {
		return nil
	}
	if _, err := pool.Exec(ctx, fileHistoryKeys, repoFull, number, keys.head, keys.base, keys.keys, keys.trailerKeys, wholeHistoryKeysVersion); err != nil {
		return fmt.Errorf("file the commit keys of %s#%d's whole history at %s: %w", repoFull, number, pull.head, err)
	}
	return nil
}

func (a *Attributor) storeWholeHistory(ctx context.Context, pool *store.Pool, broker *events.Broker, repoFull string, payload pullRequestPayload, messages []string) (bool, error) {
	if len(messages) < pullRequestCommitListCap {
		return true, storeHistoryKeys(ctx, pool, repoFull, payload.Number, historyOf(payload), messages)
	}
	facts := payloadFacts(repoFull, payload)
	facts.CommitMessages = messages
	headRepo := headRepositoryOf(payload, repoFull)
	attributed, err := a.headAttribution(ctx, silentLog, pool, facts, headRepo)
	if err != nil {
		return false, fmt.Errorf("attribute %s#%d from its whole history: %w", repoFull, payload.Number, err)
	}
	if headRepo == "" {
		attributed.complete = true
	}
	attributed.messages = messages
	now := time.Now()
	head := headRow(repoFull, "", payload, attributed, &now)
	head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo}
	head.wholeHistory = true
	written, err := upsertPullRequestHead(withoutDeliveryID(ctx), pool, broker, head)
	return written.applied || written.absent, err
}

type wholeKeysMark struct {
	head, base string
	ids        pullIdentity
}

func wholeKeysMarkOf(repoFull string, number int, payload pullRequestPayload) *wholeKeysMark {
	if !payload.Merged && payload.MergedAt == nil || payload.Number != number ||
		!strings.EqualFold(payload.Base.Repo.FullName, repoFull) {
		return nil
	}
	return &wholeKeysMark{
		head: payload.Head.SHA, base: payload.Base.Ref,
		ids: heldIdentity(repoFull, repoFull, payload),
	}
}

const markWholeKeysQuery = `
	update delivery_pull_requests set attribution_keys_head = $3, attribution_keys_base = $4, attribution_keys_version = $5
	where lower(repo) = lower($1) and number = $2 and attribution_commit_keys = $6 and attribution_commit_trailer_keys = $7`

func markWholeKeys(ctx context.Context, tx pgx.Tx, repoFull string, number int, mark wholeKeysMark, keys, trailerKeys []string) error {
	if _, err := tx.Exec(ctx, markWholeKeysQuery, repoFull, number, mark.head, mark.base, wholeHistoryKeysVersion,
		nonNil(keys), nonNil(trailerKeys)); err != nil {
		return fmt.Errorf("mark the commit keys of %s#%d's delivery rows as its whole history's at %s: %w", repoFull, number, mark.head, err)
	}
	if _, err := tx.Exec(ctx, `update delivery_pull_requests
		set attribution_keys_repository_id = nullif($8::bigint, 0), attribution_keys_pull_request_id = nullif($9::bigint, 0),
			attribution_keys_held_repository_id = nullif($10::bigint, 0)
		where lower(repo) = lower($1) and number = $2 and attribution_keys_head = $3 and attribution_keys_base = $4
			and attribution_keys_version = $5 and attribution_commit_keys = $6 and attribution_commit_trailer_keys = $7`,
		repoFull, number, mark.head, mark.base, wholeHistoryKeysVersion, nonNil(keys), nonNil(trailerKeys),
		mark.ids.repositoryID, mark.ids.pullID, mark.ids.heldID()); err != nil {
		return fmt.Errorf("mark the whole history's identity of %s#%d: %w", repoFull, number, err)
	}
	return nil
}

const deliveredCommitKeysQuery = `
	select attribution_commit_keys, attribution_commit_trailer_keys from delivery_pull_requests
	where lower(repo) = lower($1) and number = $2 and attribution_keys_head = $3 and attribution_keys_base = $4
		and attribution_keys_version = $5 and attribution_commit_keys is not null and attribution_commit_trailer_keys is not null
	order by repo limit 1`

func deliveredCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string) (*commitKeys, error) {
	var keys commitKeys
	err := db.QueryRow(ctx, deliveredCommitKeysQuery, repoFull, number, head, base, wholeHistoryKeysVersion).Scan(&keys.keys, &keys.trailerKeys)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the whole history's commit keys %s#%d's delivery row holds at %s: %w", repoFull, number, head, err)
	}
	return &keys, nil
}
