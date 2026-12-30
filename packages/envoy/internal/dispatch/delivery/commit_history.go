package delivery

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

const historyCaller = accesslog.HistoryCaller

var errHistoryTooLong = githubapp.PageLimitError((maxHistoryCommits + comparePageSize - 1) / comparePageSize)

var errHistoryAtCap = errors.New("no read can show such a history whole")

const githubCommitCap = 10_000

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

type pullHistory struct {
	commits    *int
	base, head string
	open       bool
}

func historyOf(payload pullRequestPayload) pullHistory {
	return pullHistory{commits: payload.Commits, base: payload.Base.SHA, head: payload.Head.SHA, open: payload.State == "open"}
}

type historyOptions struct {
	head    string
	base    string
	via     string
	pull    *pullHistory
	reads   *CommitMessageReads
	reserve func(pagesLeft int) error
	bound   func(context.Context) (context.Context, context.CancelFunc)
	memo    *CommitHistories
	fills   bool
	logger  *slog.Logger
	at      commitHead
	event   *headCommitRead
}

const historyReadMessage = "dispatch delivery: a pull request's history was read"

const commitHistoryMemoFloor = 64 << 20

const commitHistoryReadBytes = 16 << 20

const (
	commitHistoryEntryBytes  = 1 << 10
	commitMessageHeaderBytes = 16
)

// CommitHistories is the process's memo of whole histories: each one's messages, oldest first, by
// the repository, lowercased, and the base and head commits, which fix those messages. It holds
// answers and never a read under way, so no read waits on another's. It keeps no history past its
// bound on one history (commitHistoryReadBytes), and drops the history it kept longest ago first
// once it holds more than its bound. A nil memo holds nothing.
type CommitHistories struct {
	mu        sync.Mutex
	held      map[commitHistoryKey]*list.Element
	order     list.List
	size      int64
	bound     int64
	readBound int64
}

type commitHistoryKey struct {
	repo, base, head string
}

type commitHistory struct {
	key      commitHistoryKey
	messages []string
	size     int64
}

// NewCommitHistories is a memo of whole histories held to a share of the process's memory limit
// (memorybudget.Share), at least commitHistoryMemoFloor.
func NewCommitHistories() *CommitHistories {
	return newCommitHistories(memorybudget.Share(memorybudget.Limit(), commitHistoryMemoFloor, memorybudget.Ceiling), commitHistoryReadBytes)
}

func newCommitHistories(bound, readBound int64) *CommitHistories {
	return &CommitHistories{bound: bound, readBound: readBound}
}

func historyMemoSize(messages []string) int64 {
	size := int64(commitHistoryEntryBytes)
	for _, message := range messages {
		size += int64(len(message)) + commitMessageHeaderBytes
	}
	return size
}

func (m *CommitHistories) at(repoFull, base, head string) ([]string, bool) {
	if m == nil || base == "" || head == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	element, held := m.held[commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}]
	if !held {
		return nil, false
	}
	return slices.Clip(element.Value.(*commitHistory).messages), true
}

func (m *CommitHistories) keep(repoFull, base, head string, messages []string) {
	if m == nil || base == "" || head == "" {
		return
	}
	size := historyMemoSize(messages)
	if size-commitHistoryEntryBytes > m.readBound {
		return
	}
	key := commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, held := m.held[key]; held {
		m.size -= element.Value.(*commitHistory).size
		m.order.Remove(element)
	}
	if m.held == nil {
		m.held = map[commitHistoryKey]*list.Element{}
	}
	m.held[key] = m.order.PushBack(&commitHistory{key: key, messages: slices.Clip(messages), size: size})
	m.size += size
	for m.size > m.bound {
		oldest := m.order.Front()
		kept := oldest.Value.(*commitHistory)
		m.order.Remove(oldest)
		delete(m.held, kept.key)
		m.size -= kept.size
	}
}

// HistoryStop is what a history read a history deadline stopped had made (WithHistoryDeadline):
// the pull request it read, the head its caller held it at, the pages it counts (Calls,
// fetchCommitMessagesWithToken), the pages of its comparison it had not read, -1 where page 1 had
// not answered so none is known, and the time its tries waited on GitHub, summed.
type HistoryStop struct {
	Repo       string
	Number     int
	Head       string
	Calls      int
	PagesLeft  int
	GitHubWait time.Duration
}

type historyDeadlineKey struct{}

type historyDeadline struct {
	stop   context.Context
	report func(HistoryStop)
}

// WithHistoryDeadline is ctx carrying a deadline for its history reads alone
// (fetchCommitMessagesWithToken), a delivery value as the call slots are (WithCallSlots): each
// history read on it stops once stop ends, with stop's cause, which its error unwraps to, and tells
// report what it had made (HistoryStop) where report is not nil. Every other read on ctx goes on
// as it would. A read that stops this way while its caller still waits answers a
// historyStoppedError.
func WithHistoryDeadline(ctx, stop context.Context, report func(HistoryStop)) context.Context {
	return context.WithValue(ctx, historyDeadlineKey{}, &historyDeadline{stop: stop, report: report})
}

func (d *historyDeadline) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	unhook := context.AfterFunc(d.stop, func() { cancel(context.Cause(d.stop)) })
	return bounded, func() {
		unhook()
		cancel(context.Canceled)
	}
}

type historyStoppedError struct {
	stop  HistoryStop
	cause error
}

func (e *historyStoppedError) Error() string {
	return fmt.Sprintf("the history read of %s PR #%d stopped at its deadline after %d pages: %v", e.stop.Repo, e.stop.Number, e.stop.Calls, e.cause)
}

func (e *historyStoppedError) Unwrap() error { return e.cause }

type historyMeterKey struct{}

type historyMeter struct {
	waited atomic.Int64
}

func historyMeterOf(ctx context.Context) *historyMeter {
	meter, _ := ctx.Value(historyMeterKey{}).(*historyMeter)
	return meter
}

func (m *historyMeter) add(spent time.Duration) {
	if m != nil {
		m.waited.Add(int64(spent))
	}
}

func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int, options historyOptions) ([]string, error) {
	token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
	return messages, err
}

func comparePagesWide(ctx context.Context) int {
	if slots, carries := ctx.Value(callSlotsKey{}).(callSlots); carries {
		return cap(slots.limit)
	}
	if width, carries := ctx.Value(historyWidthKey{}).(int); carries {
		return width
	}
	return 1
}

func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func(context.Context) (string, error), owner, repo string, number int, options historyOptions) (messages []string, calls int, err error) {
	repoFull := owner + "/" + repo
	if options.logger != nil {
		defer func() {
			options.logger.Info(historyReadMessage, "repo", repoFull, "number", number, "calls", calls, "whole", err == nil)
		}()
	}
	if remembered, held := options.memo.at(repoFull, options.base, options.head); held {
		return remembered, 0, nil
	}
	ctx = githubrate.WithCaller(ctx, historyCaller)
	if options.bound != nil {
		var cancel context.CancelFunc
		ctx, cancel = options.bound(ctx)
		defer cancel()
	}
	firstLeft := -1
	var compared atomic.Int64
	if deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline); deadline != nil {
		caller, meter := ctx, &historyMeter{}
		var release context.CancelFunc
		ctx, release = deadline.bound(context.WithValue(ctx, historyMeterKey{}, meter))
		defer release()
		defer func() {
			if err == nil || caller.Err() != nil || deadline.stop.Err() == nil {
				return
			}
			left := -1
			if firstLeft >= 0 {
				left = firstLeft - int(compared.Load()-1)
			}
			stopped := HistoryStop{Repo: repoFull, Number: number, Head: options.head, Calls: calls, PagesLeft: left, GitHubWait: time.Duration(meter.waited.Load())}
			messages, err = nil, &historyStoppedError{stop: stopped, cause: context.Cause(deadline.stop)}
			if deadline.report != nil {
				deadline.report(stopped)
			}
		}()
	}
	pageToken := func() (string, error) { return token(ctx) }
	listed, err := client.PullRequestCommits(ctx, owner, repo, number, maxCommitPages, commitPageLimit, pageToken, pageRetry(waits))
	list, calls := listed.Commits, listed.Pages
	capped := errors.Is(err, githubapp.PageLimitError(maxCommitPages))
	if err != nil && !capped {
		return nil, calls, err
	}
	short := !capped && len(list) < pullRequestCommitListCap
	pinned := options.at.sha != ""
	if short && (!pinned || options.at.proves(listed)) {
		if options.head != "" && listed.Last != options.head {
			return nil, calls, &commitListIncompleteError{Number: number, Want: -1, Got: len(list), Base: options.base, Head: options.head,
				Reason: "the commit list does not end at the head"}
		}
		return listed.Messages, calls, nil
	}
	pull := options.pull
	if short && pinned && pull == nil {
		pull = &pullHistory{base: options.base, head: options.at.sha, open: !options.at.merged}
	}
	if pull == nil {
		payload, read, err := options.reads.pullRequest(ctx, waits, client, token, owner, repo, number, options.via)
		calls += read
		if err != nil {
			return nil, calls, err
		}
		history := historyOf(payload)
		pull = &history
	}
	want := -1
	if pull.commits != nil {
		want = *pull.commits
	}
	incomplete := func(got int, reason string) error {
		return &commitListIncompleteError{Number: number, Want: want, Got: got, Base: pull.base, Head: pull.head, Final: !pull.open, Reason: reason}
	}
	if pull.commits == nil && !short {
		return nil, calls, incomplete(len(list), "GitHub's answer for the pull request names no count of its commits")
	}
	if options.head != "" && pull.head != options.head {
		return nil, calls, incomplete(len(list), "the pull request's head is "+pull.head+", not "+options.head)
	}
	if !short && (len(list) == 0 || listed.Last != pull.head) {
		return nil, calls, incomplete(len(list), "the commit list does not end at the head")
	}
	if !capped && want == len(list) && (!pinned || options.at.proves(listed)) {
		return listed.Messages, calls, nil
	}
	if remembered, held := options.memo.at(repoFull, pull.base, pull.head); held {
		return remembered, calls, nil
	}
	retry := pageRetry(waits)
	countedRetry := func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
		body, status, header, err := retry(ctx, ask)
		if err == nil && status == http.StatusOK {
			compared.Add(1)
		}
		return body, status, header, err
	}
	base := pull.base
	if base == "" {
		base = options.at.base
	}
	if base == "" || pull.head == "" {
		return nil, calls, errCommitsOfNoHead
	}
	comparison, err := client.CompareCommits(ctx, owner, repo, base, pull.head, comparePageSize, maxHistoryCommits, comparePagesWide(ctx), commitPageLimit,
		pageToken, countedRetry, func(total, pagesLeft int) error {
			if total >= githubCommitCap {
				return fmt.Errorf("the history of PR #%d at %s...%s may be cut: its comparison counts %d commits, and GitHub counts none past its cap of %d: %w",
					number, base, pull.head, total, githubCommitCap, errHistoryAtCap)
			}
			if want >= 0 && total != want {
				return incomplete(total, "the comparison counts another number of commits")
			}
			firstLeft = pagesLeft
			if options.reserve != nil {
				return options.reserve(pagesLeft)
			}
			return nil
		})
	calls += comparison.Pages
	if err != nil {
		return nil, calls, err
	}
	commits := comparison.Commits
	if len(commits) == 0 || commits[len(commits)-1].SHA != pull.head {
		return nil, calls, incomplete(len(commits), "the comparison does not end at the head")
	}
	held := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		held[commit.SHA] = struct{}{}
	}
	if !short || listed.Last == pull.head {
		for _, commit := range list {
			if _, ok := held[commit.SHA]; !ok {
				return nil, calls, incomplete(len(commits), "the comparison lacks the listed commit "+commit.SHA)
			}
		}
	}
	messages = comparison.Messages
	if options.fills {
		options.memo.keep(repoFull, pull.base, pull.head, messages)
	}
	return messages, calls, nil
}

type historyKey struct {
	repo   string
	number int
	head   string
	base   string
	via    string
	at     commitHead
}

// CommitMessageReads is a memo of the history reads its holder's attributions make (attributeHead):
// what each read of a pull request's history answered, its messages or its error, by the
// repository, lowercased, the pull request's number and its caller's head and base, and what
// each read of a pull request through it answered (pullRequest), by the repository and the number.
// A later caller of a key takes the first's answer, whether it read the messages or failed, waiting
// for it while it is under way, but for a read whose own ctx ended under it, which is no answer of
// its key: a caller waiting on it reads the history again on its own context. A push between two
// reads is a new head and so a new key, but the memo keeps its read of the pull request by the
// repository and the number alone (pullRequest): a history read at the new head that holds no read
// of the pull request of its own (historyOptions.pull) and whose commit list reaches
// pullRequestCommitListCap takes that read, which names the old head, and reads incomplete. A read
// a history deadline stopped (WithHistoryDeadline) is its key's answer, an incomplete one. Nil
// holds nothing and reads every time.
type CommitMessageReads struct {
	Writer         bool
	Logger         *slog.Logger
	mu             sync.Mutex
	reads          map[historyKey]*commitMessageRead
	pulls          map[historyKey]*pullRequestRead
	historySources map[historyKey]string
	pullSources    map[pullRequestKey][]historyKey
}

type commitMessageRead struct {
	done        chan struct{}
	messages    []string
	err         error
	abandoned   bool
	baseOmitted bool
}

type pullRequestRead struct {
	done      chan struct{}
	payload   pullRequestPayload
	err       error
	abandoned bool
}

func (m *CommitMessageReads) logger() *slog.Logger {
	if m == nil || m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func(context.Context) (string, error), owner, repo string, number int, options historyOptions) ([]string, error) {
	if m == nil {
		messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
		return messages, err
	}
	options.reads, options.fills = m, m.Writer
	key := historyKey{repo: strings.ToLower(owner + "/" + repo), number: number, head: options.head, base: options.base,
		via: historyReadVia(owner+"/"+repo, options.via), at: options.at}
	if key.base == "" {
		key.base = options.at.base
	}
	for {
		m.mu.Lock()
		key = m.resolvedHistoryKey(key, options)
		held, found := m.reads[key]
		if !found {
			if m.reads == nil {
				m.reads = map[historyKey]*commitMessageRead{}
			}
			held = &commitMessageRead{done: make(chan struct{}), baseOmitted: options.base == ""}
			m.reads[key] = held
		}
		m.mu.Unlock()
		if !found {
			held.messages, _, held.err = fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
			if ctx.Err() != nil {
				m.forget(func() {
					for alias, answer := range m.reads {
						if answer == held {
							delete(m.reads, alias)
						}
					}
				}, func() bool { return m.reads[key] == held })
				held.abandoned = true
			}
			close(held.done)
			return slices.Clip(held.messages), held.err
		}
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if held.abandoned {
			continue
		}
		if options.logger != nil {
			options.logger.Info(historyReadMessage, "repo", owner+"/"+repo, "number", number, "calls", 0, "whole", held.err == nil)
		}
		return slices.Clip(held.messages), held.err
	}
}

func (m *CommitMessageReads) resolvedHistoryKey(key historyKey, options historyOptions) historyKey {
	if options.base != "" || options.at.base == "" {
		return key
	}
	if pull := m.pulls[historyKey{repo: key.repo, number: key.number, via: key.via}]; pull != nil {
		select {
		case <-pull.done:
			if !pull.abandoned && pull.err == nil && pull.payload.Head.SHA == options.head && payloadCommitHead(pull.payload) == options.at {
				if base := pull.payload.Base.SHA; base != "" {
					key.base = base
				}
			}
		default:
		}
	}
	return key
}

func (m *CommitMessageReads) bindPullHistories(key historyKey, payload pullRequestPayload) {
	if payload.Base.SHA == "" {
		return
	}
	at := payloadCommitHead(payload)
	for read, held := range m.reads {
		if !held.baseOmitted || read.repo != key.repo || read.number != key.number || read.via != key.via ||
			read.head != payload.Head.SHA || read.at != at || read.base != at.base {
			continue
		}
		read.base = payload.Base.SHA
		if m.reads[read] == nil {
			m.reads[read] = held
		}
	}
}

// ReadError is the error of a read m holds of pull request number of repoFull's history, at any
// head, that ended and failed, and nil where none did: a read whose caller went away is no answer,
// and one still under way has none yet.
func (m *CommitMessageReads) ReadError(repoFull string, number int) error {
	if m == nil {
		return nil
	}
	repo := strings.ToLower(repoFull)
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, held := range m.reads {
		if key.repo != repo || key.number != number {
			continue
		}
		if err := held.failed(); err != nil {
			return err
		}
	}
	return nil
}

// ReadErrorAt is ReadError of the one read m holds of pull request number of repoFull's history at
// head, the key the read is held by (CommitMessageReads): repoFull is the pull request's own
// repository, which for a parent's pull request learned through a fork is the parent.
func (m *CommitMessageReads) ReadErrorAt(repoFull string, number int, head string) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readErrorAt(strings.ToLower(repoFull), number, head)
}

func (m *CommitMessageReads) noteHistoryRepository(rowRepo string, number int, head, sourceRepo string) {
	if m == nil || sourceRepo == "" || strings.EqualFold(rowRepo, sourceRepo) {
		return
	}
	key := historyKey{repo: strings.ToLower(rowRepo), number: number, head: head}
	pull := pullRequestKey{repo: key.repo, number: number}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.historySources == nil {
		m.historySources = map[historyKey]string{}
	}
	if _, held := m.historySources[key]; !held {
		if m.pullSources == nil {
			m.pullSources = map[pullRequestKey][]historyKey{}
		}
		m.pullSources[pull] = append(m.pullSources[pull], key)
	}
	m.historySources[key] = sourceRepo
}

// HistoryReadError returns the actual history repository and completed, non-abandoned error of a
// history read associated with pull request number of rowRepo. With a non-empty head it resolves
// that head directly through any recorded source alias without scanning other heads; with an empty
// head it returns the first completed failure associated with rowRepo and number at any head.
func (m *CommitMessageReads) HistoryReadError(rowRepo string, number int, head string) (sourceRepo string, err error) {
	if m == nil {
		return rowRepo, nil
	}
	row := strings.ToLower(rowRepo)
	m.mu.Lock()
	defer m.mu.Unlock()
	if head != "" {
		key := historyKey{repo: row, number: number, head: head}
		if source, routed := m.historySources[key]; routed {
			if err := m.readErrorAt(strings.ToLower(source), number, head); err != nil {
				return source, err
			}
			return source, nil
		}
		return rowRepo, m.readErrorAt(row, number, head)
	}
	for _, key := range m.pullSources[pullRequestKey{repo: row, number: number}] {
		source := m.historySources[key]
		if err := m.readErrorAt(strings.ToLower(source), number, key.head); err != nil {
			return source, err
		}
	}
	for key, held := range m.reads {
		if key.repo != row || key.number != number {
			continue
		}
		if err := held.failed(); err != nil {
			return rowRepo, err
		}
	}
	return rowRepo, nil
}

func (m *CommitMessageReads) readErrorAt(repo string, number int, head string) error {
	for key, held := range m.reads {
		if key.repo == repo && key.number == number && key.head == head {
			if err := held.failed(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *commitMessageRead) failed() error {
	if r == nil {
		return nil
	}
	select {
	case <-r.done:
		if !r.abandoned {
			return r.err
		}
	default:
	}
	return nil
}

func (m *CommitMessageReads) forget(drop func(), still func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if still() {
		drop()
	}
}

func (m *CommitMessageReads) pullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, token func(context.Context) (string, error), owner, repo string, number int, via string) (pullRequestPayload, int, error) {
	fetch := func() (pullRequestPayload, int, error) {
		current, err := token(ctx)
		if err != nil {
			return pullRequestPayload{}, 0, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
		}
		payload, err := fetchPullRequestPayload(ctx, waits, client, current, owner, repo, number)
		return payload, 1, err
	}
	if m == nil {
		return fetch()
	}
	key := historyKey{repo: strings.ToLower(owner + "/" + repo), number: number, via: historyReadVia(owner+"/"+repo, via)}
	for {
		m.mu.Lock()
		held, found := m.pulls[key]
		if !found {
			if m.pulls == nil {
				m.pulls = map[historyKey]*pullRequestRead{}
			}
			held = &pullRequestRead{done: make(chan struct{})}
			m.pulls[key] = held
		}
		m.mu.Unlock()
		if !found {
			var calls int
			held.payload, calls, held.err = fetch()
			if ctx.Err() != nil {
				m.forget(func() { delete(m.pulls, key) }, func() bool { return m.pulls[key] == held })
				held.abandoned = true
			}
			if !held.abandoned && held.err == nil {
				m.mu.Lock()
				m.bindPullHistories(key, held.payload)
				close(held.done)
				m.mu.Unlock()
				return held.payload, calls, held.err
			}
			close(held.done)
			return held.payload, calls, held.err
		}
		select {
		case <-held.done:
		case <-ctx.Done():
			return pullRequestPayload{}, 0, ctx.Err()
		}
		if !held.abandoned {
			return held.payload, 0, held.err
		}
	}
}

func historyReadVia(repo, via string) string {
	if strings.EqualFold(repo, via) {
		return ""
	}
	return strings.ToLower(via)
}
