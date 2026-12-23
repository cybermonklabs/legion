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
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

// historyCaller is the caller kind of each request a pull request's history read sends GitHub
// for its pages (githubrate.WithCaller): each try of its commit list's pages, of the read of the
// pull request it makes itself and of its comparison's pages, so those count apart from its
// caller's. The installation token its pages wait for is asked outside this kind
// (fetchCommitMessagesWithToken).
const historyCaller = accesslog.HistoryCaller

// errHistoryTooLong is a history read past the limit, which the same read meets again: a
// comparison past maxHistoryCommits (githubapp.CompareCommitList), and a history at
// githubCommitCap that counts more than maxHistoryCommits or needs its comparisons to list more
// than maxHistoryListed commits or more than maxGapDateQueries to read (readPastCap).
var errHistoryTooLong = githubapp.PageLimitError((maxHistoryCommits + comparePageSize - 1) / comparePageSize)

// githubCommitCap is where GitHub stops counting a history: a pull request's `commits` and a
// comparison's `total_commits` answer at most 10,000, and the comparison lists the newest 10,000 by
// committer date (`gh api repos/cybermonklabs/legion/pulls/12291` answered `commits: 10000` for a
// branch 10,844 commits ahead of its base). The comparison's `ahead_by` keeps the true count, and a
// history at the cap is whole only through a results read's read of the commits the comparison
// left out (comparisonPastCap, readPastCap); one whose `ahead_by` counts no history is refused
// (errNoCountPastCap).
const githubCommitCap = 10_000

// errCommitListIncomplete is what a commitListIncompleteError unwraps to.
var errCommitListIncomplete = errors.New("the pull request's commits do not add up to its whole history")

// commitListIncompleteError is a history read whose answers do not add up to pull request
// Number's whole history: Want is GitHub's count of its commits between Base and Head, -1 where
// the read judged by no count, and Got is what the read that did not agree found (Reason says
// which). Final is an answer the same read meets again: a pull request the read found not open,
// since a merged one's base and head do not move again, and a closed one's do not while it stays
// closed, until a reopen; and the gap read's count at GitHub's cap (readPastCap), since the
// comparisons of that merge base and head do not change, and a push makes a new head. A short
// commit list that ends at another head than the caller's is not final, since a later read of the
// pull request names its new head.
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

// historyRefusedForGood reports whether err is a history read GitHub's answers refuse for good:
// one that does not add up that the same read meets again (a *commitListIncompleteError that is
// Final), one past the limit (errHistoryTooLong), one at GitHub's cap that counts no history
// (errNoCountPastCap), or, for a reader with no results read's history deadline, one at GitHub's
// cap (errPastCapNeedsResultsRead), which no later read of that reader takes.
func historyRefusedForGood(err error) bool {
	var incomplete *commitListIncompleteError
	return errors.As(err, &incomplete) && incomplete.Final || errors.Is(err, errHistoryTooLong) || errors.Is(err, errNoCountPastCap) || errors.Is(err, errPastCapNeedsResultsRead)
}

// commitReadRefusedForGood reports whether err, a failed read of a pull request's history, is one
// of these lasting answers, which the same read meets again: a *githubapp.StatusError
// CheckResponse made of a page whose status is no outage (httpoutage.Is), a page past
// commitPageLimit (*githubapp.ResponseTooLargeError), a page that does not decode
// (githubapp.ErrCommitPageUndecodable), a repository the App cannot read (RepositoryUnreadable:
// githubapp.ErrNoInstallation or githubapp.ErrRepositoryUnreadable), one historyRefusedForGood
// refuses, or the process's hold of an earlier read's lasting failure at GitHub's cap
// (pastCapHeldError).
func commitReadRefusedForGood(err error) bool {
	var refused *githubapp.StatusError
	var tooLarge *githubapp.ResponseTooLargeError
	var held *pastCapHeldError
	switch {
	case RepositoryUnreadable(err), errors.Is(err, githubapp.ErrCommitPageUndecodable), errors.As(err, &tooLarge), historyRefusedForGood(err):
		return true
	case errors.As(err, &held):
		return held.lasting
	case errors.As(err, &refused):
		return !httpoutage.Is(refused.Status)
	}
	return false
}

// pullHistory is what one read of a pull request (`GET /repos/{o}/{r}/pulls/{n}`) says of its
// history: GitHub's count of its commits (nil where the answer names none), the base and head
// commits they are counted between, and whether it is open.
type pullHistory struct {
	commits    *int
	base, head string
	open       bool
}

// historyOf is what payload, GitHub's answer for one pull request, says of its history.
func historyOf(payload pullRequestPayload) pullHistory {
	return pullHistory{commits: payload.Commits, base: payload.Base.SHA, head: payload.Head.SHA, open: payload.State == "open"}
}

// historyOptions is what a caller of a history read (fetchCommitMessagesWithToken) holds and
// asks of it.
type historyOptions struct {
	// head is the head commit the caller holds the pull request at, "" where it holds none: part
	// of the key the request's memo keeps the read under (historyKey), the head a commit list
	// under pullRequestCommitListCap must end at, and the head a read of the pull request must
	// still answer.
	head string
	// base is the base commit the caller holds the pull request at, "" where it holds none: with
	// head, the key the process's memo of whole histories answers the read under before any page
	// (CommitHistories).
	base string
	// pull is what the caller's own read of the pull request (`GET pulls/{n}`) says of its history
	// (historyOf), nil where it made none: then the read reads the pull request where it needs it.
	pull *pullHistory
	// reads is the request's memo, through which a history read that needs the pull request and
	// holds no pull reads it once for the request (CommitMessageReads.pullRequest); nil reads it
	// for this read alone.
	reads *CommitMessageReads
	// reserve, where set, is told the comparison's pages left once page 1 names a total that
	// matches the pull request's count; an error it answers ends the read.
	reserve func(pagesLeft int) error
	// bound, where set, is the deadline of the read's own (the intake's, intakeTuning.historyTimeout).
	bound func(context.Context) (context.Context, context.CancelFunc)
	// memo is the process's memo of whole histories (Attributor.WithCommitHistories), nil where
	// the Attributor holds none: then no memo of whole histories answers the read.
	memo *CommitHistories
	// fills is whether the read hands memo a whole history it validates through a comparison
	// (CommitHistories.keep).
	fills bool
	// logger, where set, is where the read writes one line of the pages it counts
	// (historyReadMessage; fetchCommitMessagesWithToken says what it counts).
	logger *slog.Logger
}

// historyReadMessage is the line a history read writes where its caller gives it a logger
// (historyOptions.logger), whoever answers the read, GitHub, the process's memo or a memo of earlier
// reads (CommitMessageReads.read): it names the repository, the number, the pages the read counts
// as calls (fetchCommitMessagesWithToken: a page once however many tries) and whether the history
// is whole.
const historyReadMessage = "dispatch delivery: a pull request's history was read"

// commitHistoryMemoFloor is the least the process's memo of whole histories holds, and its bound
// where the process's memory is not known: about 64 MiB. A measured history of 4,205 commits took
// 1.9 MB as a decoded []string, 451 bytes a commit, so the floor holds 21 histories of #10241's
// 6,829 commits, 14 of githubCommitCap's 10,000 and 7 of maxHistoryCommits' 20,000. A process holds
// a share of its memory between this and memorybudget.Ceiling (NewCommitHistories).
const commitHistoryMemoFloor = 64 << 20

// commitHistoryReadBytes bounds one history the memo keeps: a history whose messages and their
// string headers pass it is not kept, so no later read takes it from the memo. At 451 bytes a
// commit, as measured, a history of maxHistoryCommits takes 9 MB, so the memo keeps every history
// of that measured size; one whose messages average more than about 800 bytes a commit at
// maxHistoryCommits, or that holds 256 messages at GitHub's 65,536-character cut, passes it.
const commitHistoryReadBytes = 16 << 20

// commitHistoryEntryBytes is what one kept history costs beside its messages (its key, the map's
// slot and the list's element), and commitMessageHeaderBytes what each message costs beside its
// bytes, its string header.
const (
	commitHistoryEntryBytes  = 1 << 10
	commitMessageHeaderBytes = 16
)

// CommitHistories is the process's memo of whole histories: each one's messages, oldest first, by
// the repository, lowercased, and the base and head commits, which fix those messages. It holds
// answers and never a read under way, so no read waits on another's, but for a read at GitHub's
// cap, which waits for the process's one such read (takePastCap) and then takes the history from
// the memo where that read kept it. It keeps no history past its bound on one history
// (commitHistoryReadBytes), and drops the history it kept longest ago first once it holds more
// than its bound. It also holds, for CommitPullSettledFor, each failure of a read at GitHub's cap
// that could change only on another full read (holdPastCap), keyed as a history is. A nil memo
// holds nothing.
type CommitHistories struct {
	mu          sync.Mutex
	held        map[commitHistoryKey]*list.Element
	order       list.List // of *commitHistory, the history kept longest ago first
	size        int64
	bound       int64
	readBound   int64
	pastCap     chan struct{}
	pastCapHeld map[commitHistoryKey]*pastCapHeldError
}

// commitHistoryKey is the key CommitHistories keeps a history under.
type commitHistoryKey struct {
	repo, base, head string
}

// commitHistory is one history CommitHistories keeps, with what it counts it at (historyMemoSize).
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

// newCommitHistories is a memo of whole histories that holds bound bytes in all, and none past
// readBound on one history.
func newCommitHistories(bound, readBound int64) *CommitHistories {
	return &CommitHistories{bound: bound, readBound: readBound, pastCap: make(chan struct{}, 1)}
}

// historyMemoSize is what CommitHistories counts a history of messages at: each message's bytes and
// its string header, and commitHistoryEntryBytes beside them.
func historyMemoSize(messages []string) int64 {
	size := int64(commitHistoryEntryBytes)
	for _, message := range messages {
		size += int64(len(message)) + commitMessageHeaderBytes
	}
	return size
}

// at is the history m keeps of repoFull between base and head, and whether it keeps one. A nil m,
// and a caller that holds no base or no head, are answered nothing.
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
	// Clipped, so a caller that appends to the messages it is handed copies them.
	return slices.Clip(element.Value.(*commitHistory).messages), true
}

// keep records messages as the whole history of repoFull between base and head, and drops the
// histories kept longest ago until m holds no more than its bound. A history past m's bound on one
// history is not kept.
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

// historyDeadlineKey is the key of the history deadline a context carries (WithHistoryDeadline).
type historyDeadlineKey struct{}

// historyDeadline is the deadline a context carries for its history reads: stop, which ends at it
// with its cause, at, the moment the read reads at, and report, told what each read it stops had
// made.
type historyDeadline struct {
	stop   context.Context
	at     time.Time
	report func(HistoryStop)
}

// WithHistoryDeadline is ctx carrying a deadline for its history reads alone
// (fetchCommitMessagesWithToken), a delivery value as the call slots are (WithCallSlots): each
// history read on it stops once stop ends, with stop's cause, which its error unwraps to, and tells
// report what it had made (HistoryStop) where report is not nil. Every other read on ctx goes on
// as it would. A read that stops this way while its caller still waits answers a
// historyStoppedError. at is the moment its reads read at, the results read's clock, which the
// process's holds of failed reads at GitHub's cap are judged and made at
// (CommitHistories.holdPastCap).
func WithHistoryDeadline(ctx, stop context.Context, at time.Time, report func(HistoryStop)) context.Context {
	return context.WithValue(ctx, historyDeadlineKey{}, &historyDeadline{stop: stop, at: at, report: report})
}

// bound is ctx ending when d's stop does, with its cause, and the release of that hold.
func (d *historyDeadline) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithCancelCause(ctx)
	unhook := context.AfterFunc(d.stop, func() { cancel(context.Cause(d.stop)) })
	return bounded, func() {
		unhook()
		cancel(context.Canceled)
	}
}

// historyStoppedError is a history read a history deadline stopped (WithHistoryDeadline): what it
// had made, and the deadline's cause, which it unwraps to.
type historyStoppedError struct {
	stop  HistoryStop
	cause error
}

func (e *historyStoppedError) Error() string {
	return fmt.Sprintf("the history read of %s PR #%d stopped at its deadline after %d pages: %v", e.stop.Repo, e.stop.Number, e.stop.Calls, e.cause)
}

func (e *historyStoppedError) Unwrap() error { return e.cause }

type historyMeterKey struct{}

// historyMeter is the time the tries of one history read waited on GitHub, for its HistoryStop.
type historyMeter struct {
	waited atomic.Int64
}

// historyMeterOf is the meter ctx carries, nil for none.
func historyMeterOf(ctx context.Context) *historyMeter {
	meter, _ := ctx.Value(historyMeterKey{}).(*historyMeter)
	return meter
}

// add counts one try's time; a nil meter counts nothing.
func (m *historyMeter) add(spent time.Duration) {
	if m != nil {
		m.waited.Add(int64(spent))
	}
}

// fetchCommitMessages reads a pull request's whole history (fetchCommitMessagesWithToken) asking
// the App for a token before each page.
func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int, options historyOptions) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
	return messages, err
}

// comparePagesWide is how many of a comparison's pages after page 1 a history read on ctx asks at
// once at most: the cap of the call slots ctx carries (WithCallSlots), past which a page would only
// wait for one of its read's own calls; else the width ctx carries (withHistoryWidth); else one.
func comparePagesWide(ctx context.Context) int {
	if slots, carries := ctx.Value(callSlotsKey{}).(callSlots); carries {
		return cap(slots.limit)
	}
	if width, carries := ctx.Value(historyWidthKey{}).(int); carries {
		return width
	}
	return 1
}

// fetchCommitMessagesWithToken reads pull request number's commit messages, oldest first, whole,
// or no messages and an error. Each page asks token for its installation token, by
// readGitHubPage's rule, and waits between its tries on waits.
//
// It also answers how many pages it set out to read, of the list, the pull request and the
// comparison, so a caller can count what a read cost (reconcileAttributionInputs' call budget):
// each page once its token is in hand, however many tries it then takes, a page that failed and
// one cut before its first try among them, and neither a page whose token mint failed nor a read
// of the pull request another caller's read answered (CommitMessageReads.pullRequest). Its line
// (historyReadMessage) and HistoryStop count the same.
//
// Each try of its pages runs under historyCaller, under options.bound where it is set, and under
// the history deadline ctx carries where it carries one (WithHistoryDeadline). The installation
// token each page waits for is asked through token, outside all three.
//
// GitHub's REST documentation says its list of a pull request's commits holds 250 at most, so a
// list under pullRequestCommitListCap from a walk that maxCommitPages did not cap is whole where
// it ends at the caller's head (options.head), or the caller holds none, and a
// *commitListIncompleteError that is not Final where the caller holds a head it does not end at.
// A longer or capped list takes the pull request's count, base and head (options.pull, or a read
// of the pull request through options.reads), and an uncapped list as long as that count, ending
// at that head, is whole. Past that, the history is the comparison of base...head, its pages after
// page 1 asked comparePagesWide at a time, accepted only where page 1's total is the count
// (checked before any other page, so it costs one page), every page holds that total, the commits
// read are that total, the last is the head and every listed commit is among them. A miss of the
// count, of the head or of a listed commit is a *commitListIncompleteError, and so is a read of the
// pull request whose head is not the caller's (options.head). A later page whose total is not page
// 1's, and pages whose commits do not add up to it, fail with CompareCommitList's own errors; a
// comparison past maxHistoryCommits is errHistoryTooLong.
//
// A comparison at GitHub's cap whose ahead_by is smaller than its total, or absent, counts no
// history, and is refused (errNoCountPastCap). Any other comparison at the cap
// (comparisonPastCap) is read further only on a results read's history deadline: a read with none
// fails with errPastCapNeedsResultsRead, refused for good for that reader. A results read first
// waits, after its page 1, for the process's one read of such a history
// (CommitHistories.takePastCap), which it holds until it returns, and then reads the commits the
// comparison left out through readPastCap; the commits its comparisons list count against
// maxHistoryListed with the head's. A read that does not get the process's read fails with a
// *pastCapBusyError, or with the stop's error where its history deadline ends the wait. The gap
// read's own counts that do not add up are Final, which the same head's read meets again. Every
// failure after page 1 found the cap is a *pastCapError. One while the read waited for the
// process's read, or after its caller left, leaves the history to a later results read
// (leftForResultsRead). The process's memo holds every other for CommitPullSettledFor
// (CommitHistories.holdPastCap), and a read on a history deadline of that history within the hold,
// before any page or once it takes the process's read, answers the held failure, a
// *pastCapHeldError, and asks GitHub nothing more for it.
//
// The process's memo of whole histories (options.memo) is asked twice: before any page, at the
// caller's base and head (options.base, options.head); and just before the comparison's page 1,
// at the pull request's base and head, once every check above has passed. A history it holds at
// either answers the read, and so does one it holds once a read at the cap has taken the
// process's read of one with pastCapLeastLeft of its deadline still left. Where options.fills is set, the read hands it each history it validates
// through the comparison (CommitHistories.keep).
func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, options historyOptions) (messages []string, calls int, err error) {
	repoFull := owner + "/" + repo
	if options.logger != nil {
		defer func() {
			options.logger.Info(historyReadMessage, "repo", repoFull, "number", number, "calls", calls, "whole", err == nil)
		}()
	}
	if remembered, held := options.memo.at(repoFull, options.base, options.head); held {
		return remembered, 0, nil
	}
	deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline)
	heldFailure := func(base, head string) (*pastCapHeldError, bool) {
		if deadline == nil {
			return nil, false
		}
		return options.memo.heldPastCap(repoFull, base, head, deadline.at)
	}
	if failed, held := heldFailure(options.base, options.head); held {
		return nil, 0, failed
	}
	ctx = githubrate.WithCaller(ctx, historyCaller)
	if options.bound != nil {
		var cancel context.CancelFunc
		ctx, cancel = options.bound(ctx)
		defer cancel()
	}
	// firstLeft is the comparison's pages after page 1, once page 1 names its total, and compared
	// the pages of it GitHub answered, which a read its deadline stops counts its pages left by.
	firstLeft := -1
	var compared atomic.Int64
	// atCap is whether page 1 found the history at GitHub's cap (comparisonPastCap), at base and
	// head, waiting whether the read is waiting for the process's read of such a history
	// (takePastCap), turnLeft how much of its deadline it had left when it took that read, and
	// release that read's release. This defer runs after the history deadline's below, so a read
	// that deadline stopped is marked too, and it holds a failure before it lets the process's read
	// go, so a read that waited for it meets the hold.
	var (
		atCap, waiting bool
		base, head     string
		turnLeft       = pastCapHeldLeast
		release        = func() {}
	)
	caller := ctx
	defer func() {
		defer release()
		var held *pastCapHeldError
		if err == nil || !atCap || errors.As(err, &held) {
			return
		}
		var stopped *historyStoppedError
		short := errors.As(err, &stopped) && turnLeft < pastCapHeldLeast
		atCapErr := &pastCapError{err: err, left: waiting || caller.Err() != nil || short}
		err = atCapErr
		if !atCapErr.left && deadline != nil {
			options.memo.holdPastCap(repoFull, base, head, ReadIDOf(caller), err, deadline.at)
		}
	}()
	if deadline != nil {
		meter := &historyMeter{}
		var unbind context.CancelFunc
		ctx, unbind = deadline.bound(context.WithValue(ctx, historyMeterKey{}, meter))
		defer unbind()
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
	list, calls, err := client.PullRequestCommitList(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
	capped := errors.Is(err, githubapp.PageLimitError(maxCommitPages))
	if err != nil && !capped {
		return nil, calls, err
	}
	if !capped && len(list) < pullRequestCommitListCap {
		if options.head != "" && (len(list) == 0 || list[len(list)-1].SHA != options.head) {
			return nil, calls, &commitListIncompleteError{Number: number, Want: -1, Got: len(list), Base: options.base, Head: options.head,
				Reason: "the commit list does not end at the head"}
		}
		return commitMessagesOf(list), calls, nil
	}
	pull := options.pull
	if pull == nil {
		payload, read, err := options.reads.pullRequest(ctx, waits, client, token, owner, repo, number)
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
	if pull.commits == nil {
		return nil, calls, incomplete(len(list), "GitHub's answer for the pull request names no count of its commits")
	}
	if options.head != "" && pull.head != options.head {
		return nil, calls, incomplete(len(list), "the pull request's head is "+pull.head+", not "+options.head)
	}
	if len(list) == 0 || list[len(list)-1].SHA != pull.head {
		return nil, calls, incomplete(len(list), "the commit list does not end at the head")
	}
	if !capped && want == len(list) {
		return commitMessagesOf(list), calls, nil
	}
	if remembered, held := options.memo.at(repoFull, pull.base, pull.head); held {
		return remembered, calls, nil
	}
	if failed, held := heldFailure(pull.base, pull.head); held {
		return nil, calls, failed
	}
	retry := pageRetry(waits)
	countedRetry := func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
		body, status, header, err := retry(ctx, ask)
		if err == nil && status == http.StatusOK {
			compared.Add(1)
		}
		return body, status, header, err
	}
	var (
		first      githubapp.ComparisonHead
		pastCap    bool
		remembered []string
		heldBy     *pastCapHeldError
	)
	commits, pages, err := client.CompareCommitList(ctx, owner, repo, pull.base, pull.head, comparePageSize, maxHistoryCommits, comparePagesWide(ctx), commitPageLimit,
		token, countedRetry, func(page1 githubapp.ComparisonHead, pagesLeft int) error {
			first = page1
			var err error
			if pastCap, err = comparisonPastCap(first); err != nil {
				return fmt.Errorf("the history of PR #%d at %s...%s may be cut: %w", number, pull.base, pull.head, err)
			}
			atCap, base, head = pastCap, pull.base, pull.head
			if first.Total != want {
				return incomplete(first.Total, "the comparison counts another number of commits")
			}
			firstLeft = pagesLeft
			if pastCap {
				waiting = true
				if release, err = options.memo.takePastCap(ctx); err != nil {
					release = func() {}
					return err
				}
				waiting = false
				if due, set := deadline.stop.Deadline(); set {
					turnLeft = time.Until(due)
				}
				if held, ok := options.memo.at(repoFull, pull.base, pull.head); ok {
					remembered = held
					return errRememberedPastCap
				}
				if failed, ok := heldFailure(pull.base, pull.head); ok {
					heldBy = failed
					return errRememberedPastCap
				}
			}
			if options.reserve != nil {
				return options.reserve(pagesLeft)
			}
			return nil
		})
	calls += pages
	if errors.Is(err, errRememberedPastCap) {
		if heldBy != nil {
			return nil, calls, heldBy
		}
		return remembered, calls, nil
	}
	if err != nil {
		return nil, calls, err
	}
	if len(commits) == 0 || commits[len(commits)-1].SHA != pull.head {
		return nil, calls, incomplete(len(commits), "the comparison does not end at the head")
	}
	if pastCap {
		lasting := func(got int, reason string) error {
			return &commitListIncompleteError{Number: number, Want: want, Got: got, Base: pull.base, Head: pull.head, Final: true, Reason: reason}
		}
		var read int
		commits, read, err = readPastCap(ctx, waits, client, token, retry, owner, repo, first, commits, lasting)
		calls += read
		if err != nil {
			return nil, calls, err
		}
	}
	held := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		held[commit.SHA] = struct{}{}
	}
	for _, commit := range list {
		if _, ok := held[commit.SHA]; !ok {
			return nil, calls, incomplete(len(commits), "the comparison lacks the listed commit "+commit.SHA)
		}
	}
	messages = make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.Message
	}
	if options.fills {
		options.memo.keep(repoFull, pull.base, pull.head, messages)
	}
	return messages, calls, nil
}

func commitMessagesOf(commits []githubapp.Commit) []string {
	messages := make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.Message
	}
	return messages
}

// historyKey is the key a request's memo keeps one history read under (CommitMessageReads): the
// repository, lowercased, the pull request's number and the head its caller holds it at, "" where
// it holds none.
type historyKey struct {
	repo   string
	number int
	head   string
}

// CommitMessageReads is a memo of the history reads its holder's attributions make (attributeHead):
// what each read of a pull request's history answered, its messages or its error, by the
// repository, lowercased, the pull request's number and the head its caller holds it at, and what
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
	// Writer is the fills option of each history read through the memo (historyOptions.fills).
	Writer bool
	// Logger is where the attributions that read through the memo write their lines (logger); nil
	// writes them to slog.Default().
	Logger *slog.Logger
	mu     sync.Mutex
	reads  map[historyKey]*commitMessageRead
	pulls  map[pullRequestKey]*pullRequestRead
}

// commitMessageRead is one history read CommitMessageReads holds: done is closed once messages
// and err hold its answer, and abandoned says, by then, that its caller went away, so it is no
// answer of its key.
type commitMessageRead struct {
	done      chan struct{}
	messages  []string
	err       error
	abandoned bool
}

// pullRequestRead is one read of a pull request CommitMessageReads holds: done is closed once
// payload and err hold its answer, and abandoned says, by then, that its caller went away, so it
// is no answer of its key.
type pullRequestRead struct {
	done      chan struct{}
	payload   pullRequestPayload
	err       error
	abandoned bool
}

// logger is Logger, or slog.Default() for a nil m and for one that carries none, read at each call,
// as slog.Info is.
func (m *CommitMessageReads) logger() *slog.Logger {
	if m == nil || m.Logger == nil {
		return slog.Default()
	}
	return m.Logger
}

// read is pull request number's history at options.head and the error of its read
// (fetchCommitMessagesWithToken), read once for each key of m: a later caller of the key takes the
// first's answer, waiting for it while it is under way, and gives up when its own ctx ends first.
// A read whose own ctx ended under it is no answer: m forgets it, and a caller that waited on it
// reads the history again on its own ctx. A nil m reads every time.
// Where options.logger is set, a caller m answers with no read writes its line too, of no page.
func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, options historyOptions) ([]string, error) {
	if m == nil {
		messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
		return messages, err
	}
	options.reads, options.fills = m, m.Writer
	key := historyKey{repo: strings.ToLower(owner + "/" + repo), number: number, head: options.head}
	for {
		m.mu.Lock()
		held, found := m.reads[key]
		if !found {
			if m.reads == nil {
				m.reads = map[historyKey]*commitMessageRead{}
			}
			held = &commitMessageRead{done: make(chan struct{})}
			m.reads[key] = held
		}
		m.mu.Unlock()
		if !found {
			held.messages, _, held.err = fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
			if ctx.Err() != nil {
				m.forget(func() { delete(m.reads, key) }, func() bool { return m.reads[key] == held })
				held.abandoned = true
			}
			close(held.done)
			// Clipped, so a caller that appends to its messages copies them rather than writing
			// into another caller's.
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
		select {
		case <-held.done:
			if held.err != nil && !held.abandoned {
				return held.err
			}
		default:
		}
	}
	return nil
}

// forget runs drop under m's lock where still says the read it drops is still the one m holds.
func (m *CommitMessageReads) forget(drop func(), still func() bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if still() {
		drop()
	}
}

// pullRequest is pull request number of owner/repo as GitHub answers it (fetchPullRequestPayload,
// under a token token answers) and the pages it counts: 1 where it read the pull request, however
// many tries that took, and 0 where its token mint failed or another caller's read answered it.
// It is read once for each key of m as read reads a history: a later caller takes the first's
// answer, a read whose ctx ended under it is forgotten and read again by a caller that waited on
// it, and a nil m reads every time.
func (m *CommitMessageReads) pullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (pullRequestPayload, int, error) {
	fetch := func() (pullRequestPayload, int, error) {
		current, err := token()
		if err != nil {
			return pullRequestPayload{}, 0, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
		}
		payload, err := fetchPullRequestPayload(ctx, waits, client, current, owner, repo, number)
		return payload, 1, err
	}
	if m == nil {
		return fetch()
	}
	key := pullRequestKey{repo: strings.ToLower(owner + "/" + repo), number: number}
	for {
		m.mu.Lock()
		held, found := m.pulls[key]
		if !found {
			if m.pulls == nil {
				m.pulls = map[pullRequestKey]*pullRequestRead{}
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
