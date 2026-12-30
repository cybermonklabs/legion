package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	return errors.Is(err, githubapp.ErrCommitPageUndecodable) ||
		errors.As(err, &incomplete) && incomplete.Final || errors.Is(err, errHistoryTooLong) || errors.Is(err, errHistoryAtCap)
}

var errHistoryDeferred = errors.New("an earlier read of the pull request's history in this pass failed; a later pass reads it")

var errWholeReadNotApplied = errors.New("the pull request's whole history was read, but its write was not applied; a later pass reads it")

var errHistoryUnidentified = errors.New("GitHub's answer names another pull request")

var errHistoryUnread = errors.New("the pull request's whole history could not be read")

type historyReadFailure struct {
	cause       error
	prior       headCredit
	payload     pullRequestPayload
	unreadMarks int64
}

func (failure *historyReadFailure) Error() string { return failure.cause.Error() }

func (failure *historyReadFailure) Unwrap() error { return failure.cause }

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
	read    *verifiedHistory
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

func noteRefusalNotStored(ctx context.Context, repoFull string, number int, err error) {
	if wholeReadOf(ctx, repoFull, number).outcome == wholeReadRefused {
		noteWholeReadOutcome(ctx, repoFull, number, wholeReadNotApplied, err)
	}
}

type creditOrigin int16

const (
	creditDirect creditOrigin = iota + 1
	creditCut
	creditWhole
)

type headCredit struct {
	repo, head, base, state, version string
	eventAt                          *time.Time
	ids                              pullIdentity
	origin                           creditOrigin
	found                            bool
	issue                            *string
	source                           string
	complete                         bool
	inputs                           *string
	readVia                          string
}

const headCreditColumns = `repo, head_sha, base_ref, state, event_at, xmin::text,
	coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0),
	coalesce(held_repository_id, pull_repository_id, 0), coalesce(credit_origin, 0),
	issue_key, attribution_source, attribution_complete, read_inputs_digest, coalesce(read_via, '')`

func scanHeadCredit(row pgx.Row, extra ...any) (headCredit, error) {
	var held headCredit
	dest := []any{&held.repo, &held.head, &held.base, &held.state, &held.eventAt, &held.version,
		&held.ids.repositoryID, &held.ids.pullID, &held.ids.headRepositoryID, &held.origin,
		&held.issue, &held.source, &held.complete, &held.inputs, &held.readVia}
	err := row.Scan(append(dest, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return held, nil
	}
	if err != nil {
		return held, err
	}
	held.found = true
	held.ids.heldToHead = held.ids.headRepositoryID != held.ids.repositoryID
	return held, nil
}

func readHeadCredit(ctx context.Context, db store.Queryer, repo string, number int) (headCredit, error) {
	return scanHeadCredit(db.QueryRow(ctx, `select `+headCreditColumns+` from pull_request_heads
		where lower(repo) = lower($1) and number = $2 order by `+spellingOrder("repo", "$1")+` limit 1`, repo, number))
}

var certifyCreditOriginQuery = `update pull_request_heads set credit_origin = $3
	where repo = $1 and number = $2 and head_sha = $4 and base_ref = $5
		and coalesce(pull_repository_id, 0) = $6 and coalesce(pull_request_id, 0) = $7
		and coalesce(held_repository_id, pull_repository_id, 0) = $8
		and issue_key is not distinct from $9::text and attribution_source = $10 and attribution_complete`

func certifyCreditOrigin(ctx context.Context, tx pgx.Tx, number int, written headCredit, origin creditOrigin) error {
	tag, err := tx.Exec(ctx, certifyCreditOriginQuery, written.repo, number, int16(origin), written.head, written.base,
		written.ids.repositoryID, written.ids.pullID, written.ids.heldID(), written.issue, written.source)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errWholeReadNotApplied
	}
	return nil
}

type historySource int

const (
	historyList historySource = iota + 1
	historyCompared
	historyCached
)

type verifiedHistory struct {
	repo        string
	number      int
	at          commitHead
	ids         pullIdentity
	keys        commitKeys
	messages    []string
	payload     *pullRequestPayload
	prior       headCredit
	source      historySource
	long        bool
	recover     bool
	deliveries  []DeliveryPullRequest
	unreadMarks int64
}

func newVerifiedHistory(repo string, number int, at commitHead, ids pullIdentity, payload *pullRequestPayload,
	messages []string, keys *commitKeys, source historySource, prior headCredit) (*verifiedHistory, error) {
	if payload != nil && (payload.Number != number || !strings.EqualFold(payload.Base.Repo.FullName, repo)) {
		return nil, fmt.Errorf("%w: the history read does not identify merged %s#%d", errWholeReadNotApplied, repo, number)
	}
	return newIdentifiedHistory(repo, number, at, ids, payload, messages, keys, source, prior, nil)
}

func newIdentifiedHistory(repo string, number int, at commitHead, ids pullIdentity, payload *pullRequestPayload,
	messages []string, keys *commitKeys, source historySource, prior headCredit, deliveries []DeliveryPullRequest) (*verifiedHistory, error) {
	if !at.merged || at.sha == "" || at.base == "" ||
		payload != nil && (!payload.Merged && payload.MergedAt == nil || payload.Head.SHA != at.sha || payload.Base.Ref != at.base ||
			payload.Base.Repo.ID != ids.repositoryID || payload.ID != ids.pullID) {
		return nil, fmt.Errorf("%w: the history read does not identify merged %s#%d", errWholeReadNotApplied, repo, number)
	}
	if payload != nil {
		at = payloadCommitHead(*payload)
	}
	read := &verifiedHistory{repo: repo, number: number, at: at, ids: ids, payload: payload,
		messages: messages, source: source, prior: prior, deliveries: deliveries}
	if payload != nil {
		read.unreadMarks = payload.unreadMarks
	}
	if keys != nil {
		read.keys = *keys
	} else {
		read.keys = commitKeys{keys: attributiontext.Keys(messages...), trailerKeys: commitTrailerKeys(messages)}
	}
	read.long = source == historyCompared || len(messages) >= pullRequestCommitListCap || payload != nil && payload.Commits != nil && *payload.Commits >= pullRequestCommitListCap
	if read.long && prior.found && prior.origin == 0 && prior.state == "merged" {
		missing := prior.ids.repositoryID <= 0 || prior.ids.pullID <= 0
		read.recover = payload != nil && at.sha == prior.head && at.base == prior.base &&
			(missing || samePullIdentity(ids, prior.ids)) &&
			(prior.eventAt == nil || payload.UpdatedAt != nil && !payload.UpdatedAt.Before(*prior.eventAt))
	}
	return read, nil
}

const storedPullIdentityQuery = `select
	(select bool_and(held.id = held.answered) from pull_request_heads h
		cross join lateral (values (h.pull_repository_id, $3::bigint), (h.pull_request_id, $4::bigint)) held(id, answered)
		where lower(h.repo) = lower($1) and h.number = $2 and held.id > 0),
	(select bool_and(repository_id = $7) from project_repository_ids
		where repo = lower($6) and repository_id is not null),
	(select coalesce(bool_and(head_sha = $5), false) from pull_request_heads
		where lower(repo) = lower($1) and number = $2)`

func identifiesPullRequest(ctx context.Context, db store.Queryer, heldTo, repo string, number int, payload pullRequestPayload) (bool, error) {
	if payload.Number != number {
		return false, nil
	}
	if strings.EqualFold(payload.Base.Repo.FullName, repo) {
		return true, nil
	}
	ids := heldIdentity(heldTo, repo, payload)
	var heldIDsMatch, recordedIDMatches *bool
	var headCommitMatches bool
	if err := db.QueryRow(ctx, storedPullIdentityQuery, repo, number, ids.repositoryID, ids.pullID, payload.Head.SHA, heldTo, ids.heldID()).
		Scan(&heldIDsMatch, &recordedIDMatches, &headCommitMatches); err != nil {
		return false, fmt.Errorf("read the GitHub ids stored for %s#%d: %w", repo, number, err)
	}
	if heldIDsMatch != nil {
		return *heldIDsMatch, nil
	}
	if recordedIDMatches != nil && (!ids.heldToHead || !*recordedIDMatches) {
		return *recordedIDMatches, nil
	}
	deliveries, err := historyDeliveryRows(ctx, db, repo, number)
	if err != nil {
		return false, err
	}
	if len(deliveries) == 0 || ids.heldToHead {
		return headCommitMatches, nil
	}
	return !slices.ContainsFunc(deliveries, func(row DeliveryPullRequest) bool {
		return !sameMerge(row, payload)
	}), nil
}

func sameMerge(row DeliveryPullRequest, payload pullRequestPayload) bool {
	if row.MergeCommitSHA != nil && *row.MergeCommitSHA != "" {
		return payload.MergeCommitSHA != nil && *payload.MergeCommitSHA == *row.MergeCommitSHA
	}
	return row.CreatedAt != nil && row.MergedAt != nil && !payload.CreatedAt.IsZero() && payload.MergedAt != nil &&
		row.CreatedAt.Equal(payload.CreatedAt) && row.MergedAt.Equal(*payload.MergedAt)
}

func anotherMerge(row DeliveryPullRequest, payload pullRequestPayload) bool {
	return row.MergeCommitSHA != nil && *row.MergeCommitSHA != "" && payload.MergeCommitSHA != nil &&
		*payload.MergeCommitSHA != "" && *payload.MergeCommitSHA != *row.MergeCommitSHA &&
		row.MergedAt != nil && payload.MergedAt != nil && !row.MergedAt.Equal(*payload.MergedAt)
}

func identifiedPullRequest(ctx context.Context, db store.Queryer, repo string, number int, payload pullRequestPayload) (headCredit, []DeliveryPullRequest, error) {
	prior, err := readHeadCredit(ctx, db, repo, number)
	if err != nil {
		return headCredit{}, nil, err
	}
	deliveries, err := historyDeliveryRows(ctx, db, repo, number)
	if err != nil {
		return headCredit{}, nil, err
	}
	identified, err := identifiesPullRequest(ctx, db, repo, repo, number, payload)
	if err != nil {
		return headCredit{}, nil, err
	}
	answered := heldIdentity(repo, repo, payload)
	refreshed := prior.state == "merged" && prior.readVia == "" && !prior.ids.heldToHead
	switch {
	case !identified || refreshed:
	case prior.ids.contradicts(answered):
		identified = false
	case !prior.ids.sharesID(answered):
		identified = !slices.ContainsFunc(deliveries, func(row DeliveryPullRequest) bool { return anotherMerge(row, payload) })
	}
	if !identified {
		return headCredit{}, nil, fmt.Errorf("%w: GitHub did not return the merged delivery pull %s#%d", errHistoryUnidentified, repo, number)
	}
	return prior, deliveries, nil
}

func (p pullIdentity) contradicts(other pullIdentity) bool {
	differ := func(left, right int64) bool { return left > 0 && right > 0 && left != right }
	return differ(p.repositoryID, other.repositoryID) || differ(p.pullID, other.pullID)
}

func (p pullIdentity) sharesID(other pullIdentity) bool {
	return p.repositoryID > 0 && p.repositoryID == other.repositoryID || p.pullID > 0 && p.pullID == other.pullID
}

func samePullIdentity(left, right pullIdentity) bool {
	return left.repositoryID == right.repositoryID && left.pullID == right.pullID &&
		left.heldToHead == right.heldToHead && left.heldID() == right.heldID()
}

func (read *verifiedHistory) legacyRecovery(held headCredit, refresh bool) (recover, due bool) {
	if !read.long || !held.found || held.origin != 0 || held.state != "merged" {
		return false, false
	}
	recover = read.recover && read.prior.found && read.prior.version == held.version &&
		(refresh || held.ids.repositoryID > 0 && held.ids.pullID > 0)
	return recover, !recover
}

func noteVerifiedHistory(ctx context.Context, read *verifiedHistory) {
	scope, _ := ctx.Value(wholeReadsKey{}).(*wholeReads)
	for ; scope != nil; scope = scope.parent {
		scope.note(wholeReadKey(read.repo, read.number), func(outcome *wholeRead) {
			if old := outcome.read; old != nil && old.source != historyCached && read.source == historyCached &&
				old.at.sha == read.at.sha && old.at.base == read.at.base && samePullIdentity(old.ids, read.ids) {
				return
			}
			outcome.read = read
		})
	}
}

func (read *verifiedHistory) matches(repo string, number int, payload pullRequestPayload) bool {
	return read != nil && strings.EqualFold(read.repo, repo) && read.number == number &&
		payload.Number == number &&
		(payload.Merged || payload.MergedAt != nil) && read.at.sha == payload.Head.SHA && read.at.base == payload.Base.Ref &&
		read.ids.repositoryID == payload.Base.Repo.ID && read.ids.pullID == payload.ID &&
		samePullIdentity(read.ids, heldIdentity(repo, repo, payload)) &&
		(read.at.baseSHA == "" || read.at.baseSHA == payload.Base.SHA)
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

func readHeadHistory(ctx context.Context, waits pageClock, logger *slog.Logger, db store.Queryer, client *githubapp.Client, token func() (string, error), heldTo, keysRepo, owner, repo string, number int, at commitHead, ids pullIdentity, prior headCredit, list githubapp.CommitList, payload *pullRequestPayload, unreadMarks int64) (read *verifiedHistory, err error) {
	historyCalls := 0
	defer func() { logHistoryRead(logger, owner+"/"+repo, number, list.Pages, historyCalls, err) }()
	if payload == nil {
		current, err := token()
		if err != nil {
			return nil, err
		}
		historyCalls++
		fetched, err := fetchPullRequestPayload(githubrate.WithCaller(ctx, HistoryCaller), waits, client, current, owner, repo, number)
		if err != nil {
			return nil, err
		}
		payload = &fetched
		payload.unreadMarks = unreadMarks
	}
	if payload.Number != number || !strings.EqualFold(payload.Base.Repo.FullName, owner+"/"+repo) {
		identified, err := identifiesPullRequest(ctx, db, heldTo, keysRepo, number, *payload)
		if err != nil {
			return nil, err
		}
		if !identified {
			return nil, fmt.Errorf("%w: the history read does not identify merged %s/%s#%d", errWholeReadNotApplied, owner, repo, number)
		}
	}
	messages, compared, err := historyBeyondList(ctx, waits, client, token, owner, repo, number, historyOf(*payload), list, nil)
	historyCalls += compared
	if err != nil {
		return nil, err
	}
	return newIdentifiedHistory(owner+"/"+repo, number, at, ids, payload, messages, nil, historyCompared, prior, nil)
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

func (a *Attributor) prepareHistory(ctx context.Context, waits pageClock, logger *slog.Logger, pool *store.Pool, client *githubapp.Client, repo string, number int, payload pullRequestPayload, reserve func(int) error) (*verifiedHistory, int, error) {
	memo := wholeReadOf(ctx, repo, number)
	local := scopeWholeRead(ctx, repo, number)
	reuseLocal := local.read.matches(repo, number, payload) &&
		local.read.source != historyCached && local.failure() == nil
	var refusal error
	if reuseLocal {
		memo = local
	} else if err := memo.deferral(); historyRefusedForGood(err) {
		refusal = err
	} else if err != nil {
		return nil, 0, err
	}
	prior, deliveries, err := identifiedPullRequest(ctx, pool, repo, number, payload)
	if err != nil {
		return nil, 0, err
	}
	failed := func(cause error) *historyReadFailure {
		return &historyReadFailure{cause: cause, prior: prior, payload: payload, unreadMarks: payload.unreadMarks}
	}
	if refusal != nil {
		return nil, 0, failed(refusal)
	}
	if memo.read.matches(repo, number, payload) && memo.read.source != historyCached {
		read, err := newIdentifiedHistory(repo, number, payloadCommitHead(payload), heldIdentity(repo, repo, payload),
			&payload, memo.read.messages, &memo.read.keys, memo.read.source, prior, deliveries)
		if err == nil {
			read.unreadMarks = memo.read.unreadMarks
		}
		return read, 0, err
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, 0, err
	}
	messages, calls, err := readPullRequestHistory(ctx, waits, logger, client,
		func() (string, error) { return client.RepositoryToken(ctx, owner, name) }, owner, name, number, historyOf(payload), reserve)
	if err != nil {
		err = failed(errors.Join(errHistoryUnread, err))
		noteWholeReadFailed(ctx, repo, number, err)
		return nil, calls, err
	}
	read, err := newIdentifiedHistory(repo, number, payloadCommitHead(payload), heldIdentity(repo, repo, payload),
		&payload, messages, nil, historyList, prior, deliveries)
	if err != nil {
		noteWholeReadOutcome(ctx, repo, number, wholeReadNotApplied, err)
		return nil, calls, err
	}
	noteVerifiedHistory(ctx, read)
	return read, calls, nil
}

func markWholeKeys(ctx context.Context, tx pgx.Tx, repos []string, read *verifiedHistory) error {
	if _, err := tx.Exec(ctx, `update delivery_pull_requests
		set attribution_keys_head = $3, attribution_keys_base = $4, attribution_keys_version = $5
		where repo = any($1::text[]) and number = $2`, repos, read.number, read.at.sha, read.at.base, wholeHistoryKeysVersion); err != nil {
		return fmt.Errorf("mark the winning whole-history rows of %s#%d: %w", read.repo, read.number, err)
	}
	if _, err := tx.Exec(ctx, `update delivery_pull_requests
		set attribution_keys_repository_id = nullif($3::bigint, 0), attribution_keys_pull_request_id = nullif($4::bigint, 0),
			attribution_keys_held_repository_id = nullif($5::bigint, 0)
		where repo = any($1::text[]) and number = $2`, repos, read.number, read.ids.repositoryID, read.ids.pullID, read.ids.heldID()); err != nil {
		return fmt.Errorf("mark the winning whole-history identity of %s#%d: %w", read.repo, read.number, err)
	}
	return nil
}

const deliveredCommitKeysQuery = `
	select attribution_commit_keys, attribution_commit_trailer_keys from delivery_pull_requests
	where lower(repo) = lower($1) and number = $2 and attribution_keys_head = $3 and attribution_keys_base = $4
		and attribution_keys_version = $5 and attribution_commit_keys is not null and attribution_commit_trailer_keys is not null
		and coalesce(attribution_keys_repository_id, 0) = $6 and coalesce(attribution_keys_pull_request_id, 0) = $7
	order by repo limit 1`

func deliveredCommitKeys(ctx context.Context, db store.Queryer, repoFull string, number int, head, base string, ids pullIdentity) (*commitKeys, error) {
	var keys commitKeys
	err := db.QueryRow(ctx, deliveredCommitKeysQuery, repoFull, number, head, base, wholeHistoryKeysVersion, ids.repositoryID, ids.pullID).Scan(&keys.keys, &keys.trailerKeys)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the whole history's commit keys %s#%d's delivery row holds at %s: %w", repoFull, number, head, err)
	}
	return &keys, nil
}
