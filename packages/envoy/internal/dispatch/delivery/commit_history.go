package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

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

type historyReads struct {
	mu     sync.Mutex
	failed map[pullRequestKey]error
}

type historyReadsKey struct{}

func withHistoryReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, historyReadsKey{}, &historyReads{failed: map[pullRequestKey]error{}})
}

func historyReadKey(repoFull string, number int) pullRequestKey {
	return pullRequestKey{repo: strings.ToLower(repoFull), number: number}
}

func historyReadFailed(ctx context.Context, repoFull string, number int) error {
	reads, _ := ctx.Value(historyReadsKey{}).(*historyReads)
	if reads == nil {
		return nil
	}
	reads.mu.Lock()
	failed := reads.failed[historyReadKey(repoFull, number)]
	reads.mu.Unlock()
	if failed == nil || historyRefusedForGood(failed) {
		return failed
	}
	return fmt.Errorf("%w: %w", errHistoryDeferred, failed)
}

func noteHistoryReadFailed(ctx context.Context, repoFull string, number int, err error) {
	reads, _ := ctx.Value(historyReadsKey{}).(*historyReads)
	if reads == nil || err == nil {
		return
	}
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if key := historyReadKey(repoFull, number); reads.failed[key] == nil {
		reads.failed[key] = err
	}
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
	if err := historyReadFailed(ctx, owner+"/"+repo, number); err != nil {
		return nil, 0, err
	}
	messages, pages, err := walkWholeHistory(ctx, waits, client, token, owner, repo, number, pull, reserve)
	noteHistoryReadFailed(ctx, owner+"/"+repo, number, err)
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

func (a *Attributor) storeWholeHistory(ctx context.Context, pool *store.Pool, broker *events.Broker, repoFull string, payload pullRequestPayload, messages []string) error {
	if len(messages) < pullRequestCommitListCap {
		return storeHistoryKeys(ctx, pool, repoFull, payload.Number, historyOf(payload), messages)
	}
	facts := payloadFacts(repoFull, payload)
	facts.CommitMessages = messages
	headRepo := headRepositoryOf(payload, repoFull)
	attributed, err := a.headAttribution(ctx, silentLog, pool, facts, headRepo)
	if err != nil {
		return fmt.Errorf("attribute %s#%d from its whole history: %w", repoFull, payload.Number, err)
	}
	if headRepo == "" {
		attributed.complete = true
	}
	attributed.messages = messages
	now := time.Now()
	head := headRow(repoFull, "", payload, attributed, &now)
	head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: headRepo}
	head.wholeHistory = true
	return UpsertPullRequestHead(withoutDeliveryID(ctx), pool, broker, head)
}
