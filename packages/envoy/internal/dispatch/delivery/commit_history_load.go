package delivery

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// A history at GitHub's 10,000-commit cap is read by the process, not by the read that meets it:
// one load of it per repository, base and head (CommitHistories.historyAtCap), which a writer's
// results read starts and every results read of that history joins. The load runs on its server's
// lifetime with a GitHub deadline, a read id and a page width of its own (HistoryLoads), so how a
// reader's own read ends, its caller leaving or its deadline passing, says nothing of the
// history, and only the load's own outcome is kept or held. The load, the hold of its failure and
// what it kept of GitHub's answers live in the process's memo (CommitHistories), so each process
// loads such a history once for itself.

// historyLoadMessage is the line a load of a history at GitHub's cap writes as it ends
// (CommitHistories.runLoad), through its server's logger (HistoryLoads.Log).
const historyLoadMessage = "dispatch delivery: a load of a history at GitHub's commit cap ended"

// HistoryLoads is what a server gives the loads its results reads start of histories at GitHub's
// cap (WithHistoryDeadline, CommitHistories.historyAtCap).
type HistoryLoads struct {
	// Lifetime is the server's: it ends each load the server started, waiting for its turn or
	// reading, and such a load holds nothing.
	Lifetime context.Context
	// Go runs a load on a goroutine of its own among the work the server's close waits for.
	Go func(func())
	// Deadline is ctx bounded by a load's own GitHub deadline, armed as the load takes its turn.
	Deadline func(ctx context.Context) (context.Context, context.CancelFunc)
	// Now is the server's results clock: the moment a load's failure is held from, and the one a
	// hold is judged at for a read on the server's history deadline. Nil is the real clock.
	Now func() time.Time
	// Calls is the server's pool of results calls, of which a load's pages take at most Width at
	// once (WithCallSlots).
	Calls chan struct{}
	Width int
	// Log is where each load writes its line (historyLoadMessage); nil writes it to slog.Default().
	Log *slog.Logger
}

// now is l's results clock (Now), the real clock for a nil l or one that names none.
func (l *HistoryLoads) now() time.Time {
	if l == nil || l.Now == nil {
		return time.Now()
	}
	return l.Now()
}

// log is l's logger (Log), slog.Default() where it names none.
func (l *HistoryLoads) log() *slog.Logger {
	if l.Log == nil {
		return slog.Default()
	}
	return l.Log
}

// The reasons a historyLoadError names.
const (
	loadBeingRead  = "the process's load of it is still reading it"
	loadRanOut     = "the process's load of it ran out of its GitHub deadline, keeping what it read for the next load"
	loadStopped    = "the process's load of it stopped with its server"
	loadReplaced   = "a load of another head of its pull request started while the process's load of it waited for its turn"
	loadNotStarted = "no load of it runs, and only a writer's results read starts one"
)

// historyLoadError is a history at GitHub's cap that the read answering it did not get, for a
// reason that says nothing of the history (HistoryNotReadYet): the load the read waited on was
// not done by the read's own deadline or before its caller left (loadBeingRead), the load ran out
// of its own GitHub deadline or stopped with its server, keeping what it read (loadRanOut,
// loadStopped), a load of another head of its pull request started before its turn, as a push
// does (loadReplaced), or no load runs for a read that starts none (loadNotStarted). by is the
// load's id, "" where there is none, and cause, which it unwraps to, is what ended the wait or the
// load. No hold is made of it.
type historyLoadError struct {
	by, reason string
	cause      error
}

func (e *historyLoadError) Error() string {
	text := "the history is at GitHub's commit cap, and " + e.reason
	if e.by != "" {
		text += fmt.Sprintf(" (load %q)", e.by)
	}
	if e.cause != nil {
		text += ": " + e.cause.Error()
	}
	return text
}

func (e *historyLoadError) Unwrap() error { return e.cause }

// HistoryNotReadYet reports whether err, a failed history read, is a history at GitHub's cap the
// reader did not get for a reason that says nothing of the history: a load not done for it
// (historyLoadError), or a reader that reads no such history (errPastCapNeedsResultsRead). A
// stamp resting on it names no moment (headAttributionResult.incompleteRead), and a results read
// ends the claim it rests on as one its deadline cut.
func HistoryNotReadYet(err error) bool {
	var load *historyLoadError
	return errors.As(err, &load) || errors.Is(err, errPastCapNeedsResultsRead)
}

// loadAnswer is err, a reader's answer from the load by, as the error naming that load
// (EarlierReadError), at, the moment of the load's held failure, zero for none.
func loadAnswer(err error, by string, at time.Time) error {
	return &EarlierReadError{Err: err, Read: EarlierRead{By: by, At: at, Cause: causeText(err)}}
}

// heldAnswer is held, the process's hold of a load's failure, as a reader's answer naming that
// load.
func heldAnswer(held *pastCapHeldError) error {
	return loadAnswer(held, held.by, held.at)
}

// capRead is what a read that found a pull request's history at GitHub's cap holds of it, which a
// load it starts reads with (readWholeAtCap): the client and the clock its pages wait on, the
// repository, the pull request's number, its base and head commits, its count of commits (want),
// the commits its commit list named, each of which the history holds, and whether it is open.
type capRead struct {
	client      *githubapp.Client
	waits       pageClock
	owner, repo string
	number      int
	base, head  string
	want        int
	listed      []string
	open        bool
}

// historyLoad is one load of a history at GitHub's cap: its key, its pull request's number, its
// id (ReadIDOf), and, once done is closed, its messages or its error, as a reader is answered.
// replaced and turned are under the memo's lock: replaced is set where a load of another head of the
// same pull request starts before this one takes its turn, and turned once it takes it.
type historyLoad struct {
	key              commitHistoryKey
	number           int
	id               string
	done             chan struct{}
	messages         []string
	err              error
	replaced, turned bool
}

// wait is l's answer for a reader on ctx: l's own once it is done, and else, where ctx ends first,
// as the reader's deadline passes or its caller leaves, a historyLoadError that l is being read,
// naming l and unwrapping to ctx's cause.
func (l *historyLoad) wait(ctx context.Context) ([]string, error) {
	select {
	case <-l.done:
		return slices.Clip(l.messages), l.err
	case <-ctx.Done():
	}
	select {
	case <-l.done:
		return slices.Clip(l.messages), l.err
	default:
	}
	return nil, loadAnswer(&historyLoadError{by: l.id, reason: loadBeingRead, cause: context.Cause(ctx)}, l.id, time.Time{})
}

// capAnswer is an answer for a history the process's memo gave (answerAtCap): the history's
// messages or the error, and by, the id of the load or held failure it came from, "" for none.
type capAnswer struct {
	messages []string
	by       string
	err      error
}

// answerAtCap is m's answer, before any page of a read on ctx, for the history of repoFull at
// base...head, and whether it has one: the history m keeps; the failure it holds of a load of it
// (holdPastCap), judged at the clock of ctx's history deadline, else the real one; or, for a read
// on a history deadline, the answer of a load of it under way, waited for within ctx (wait). It
// starts no load.
func (m *CommitHistories) answerAtCap(ctx context.Context, repoFull, base, head string) (capAnswer, bool) {
	deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline)
	if messages, held := m.at(repoFull, base, head); held {
		return capAnswer{messages: messages}, true
	}
	if m == nil || base == "" || head == "" {
		return capAnswer{}, false
	}
	key := commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}
	m.mu.Lock()
	held, found := m.heldLocked(key, deadline.now())
	load := m.loads[key]
	m.mu.Unlock()
	switch {
	case found:
		return capAnswer{by: held.by, err: heldAnswer(held)}, true
	case load != nil && deadline != nil:
		messages, err := load.wait(ctx)
		return capAnswer{messages: messages, by: load.id, err: err}, true
	}
	return capAnswer{}, false
}

// historyAtCap answers the history of read, a pull request's history its count finds at GitHub's
// cap, for a read on ctx: the one function every read of such a history reaches. It answers the
// history m keeps; else the failure it holds of a load of it (holdPastCap); else, for a read on a
// history deadline (WithHistoryDeadline), the answer of the load of it under way, or of one it
// starts where the read fills the memo (fills, a writer's) and its deadline gives loads, waited for
// within ctx (historyLoad.wait). A results read that may start none and finds none running is
// answered loadNotStarted, and a read on no history deadline, which joins no load, meets
// errPastCapNeedsResultsRead. It also answers the id of the load or hold it answered from, "" for
// none. A nil m keeps and holds nothing: a writer's read on it starts a load of its own, which no
// other read joins.
func (m *CommitHistories) historyAtCap(ctx context.Context, read capRead, fills bool) ([]string, string, error) {
	repoFull := read.owner + "/" + read.repo
	deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline)
	if answer, answered := m.answerAtCap(ctx, repoFull, read.base, read.head); answered {
		return answer.messages, answer.by, answer.err
	}
	if deadline == nil {
		return nil, "", fmt.Errorf("the history of PR #%d at %s...%s: %w", read.number, read.base, read.head, errPastCapNeedsResultsRead)
	}
	loads := deadline.loads
	if !fills || loads == nil {
		return nil, "", &historyLoadError{reason: loadNotStarted}
	}
	load, started, answer := m.loadFor(read, deadline.now())
	if answer != nil {
		return answer.messages, answer.by, answer.err
	}
	if started {
		loads.Go(func() { m.runLoad(loads, load, read) })
	}
	messages, err := load.wait(ctx)
	return messages, load.id, err
}

// loadFor is the load of read's history m runs, and whether this call made it: the one under way
// or waiting for its turn, or a new one, which marks each load of another head of read's pull
// request that waits for its turn replaced, taking the later start for the newer head. Where m
// came to keep the history or hold a load's failure of it, judged at now, since its caller looked
// (answerAtCap), it answers that instead. A nil m makes a new load each time.
func (m *CommitHistories) loadFor(read capRead, now time.Time) (*historyLoad, bool, *capAnswer) {
	key := commitHistoryKey{repo: strings.ToLower(read.owner + "/" + read.repo), base: read.base, head: read.head}
	load := &historyLoad{key: key, number: read.number, id: uuid.NewString(), done: make(chan struct{})}
	if m == nil {
		return load, true, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, kept := m.held[key]; kept {
		return nil, false, &capAnswer{messages: slices.Clip(element.Value.(*commitHistory).messages)}
	}
	if held, found := m.heldLocked(key, now); found {
		return nil, false, &capAnswer{by: held.by, err: heldAnswer(held)}
	}
	if running, found := m.loads[key]; found {
		return running, false, nil
	}
	for _, other := range m.loads {
		if other.key.repo == key.repo && other.number == read.number && !other.turned {
			other.replaced = true
		}
	}
	if m.loads == nil {
		m.loads = map[commitHistoryKey]*historyLoad{}
	}
	m.loads[key] = load
	return load, true, nil
}

// finish answers each reader of load with messages or err, and m forgets it.
func (m *CommitHistories) finish(load *historyLoad, messages []string, err error) {
	if m != nil {
		m.mu.Lock()
		if m.loads[load.key] == load {
			delete(m.loads, load.key)
		}
		m.mu.Unlock()
	}
	load.messages, load.err = slices.Clip(messages), err
	close(load.done)
}

// runLoad runs load of read's history to its end and answers its readers (finish): it waits for
// the process's turn (takeTurn), skips a load replaced meanwhile (loadFor), and reads the history whole
// (readWholeAtCap) on loads' lifetime, under its own GitHub deadline from its turn and its own id,
// its pages under historyCaller and on calls of loads' pool, Width at a time, and the installation
// token each waits for asked of the reader's client (tokenFor) outside both. A whole history m
// keeps (keep). A failure the same read meets again (commitReadRefusedForGood), or any other that
// is not the end of its deadline or its server's lifetime, such as an answer GitHub failed or a
// rate limit, m holds for CommitPullSettledFor (holdPastCap), and the readers are answered the
// hold. A load its deadline or its server's lifetime ended holds nothing, and keeps for the next
// load of the history every page and date it read (historyProgress). It writes historyLoadMessage
// as it ends.
func (m *CommitHistories) runLoad(loads *HistoryLoads, load *historyLoad, read capRead) {
	repoFull := read.owner + "/" + read.repo
	outcome, calls := "whole", 0
	var messages []string
	var err error
	defer func() {
		attrs := []any{"load_id", load.id, "repo", repoFull, "number", read.number, "head", read.head, "calls", calls, "outcome", outcome}
		if err != nil {
			attrs = append(attrs, "error", err)
		}
		loads.log().Info(historyLoadMessage, attrs...)
		m.finish(load, messages, err)
	}()
	if turnErr := m.takeTurn(loads.Lifetime); turnErr != nil {
		outcome, err = "stopped", loadAnswer(&historyLoadError{by: load.id, reason: loadStopped, cause: turnErr}, load.id, time.Time{})
		return
	}
	defer m.releaseTurn()
	if m.takesTurn(load) {
		outcome, err = "replaced", loadAnswer(&historyLoadError{by: load.id, reason: loadReplaced}, load.id, time.Time{})
		return
	}
	bounded, cancel := loads.Deadline(loads.Lifetime)
	defer cancel()
	bounded = WithReadID(bounded, load.id)
	ctx := WithCallSlots(githubrate.WithCaller(bounded, historyCaller), loads.Calls, loads.Width)
	progress := m.progressOf(load.key)
	var readErr error
	messages, calls, readErr = readWholeAtCap(ctx, read, tokenFor(bounded, read.client, repoFull), progress)
	switch {
	case readErr == nil:
		m.keep(repoFull, read.base, read.head, messages)
		return
	case !commitReadRefusedForGood(readErr) && endedWith(ctx, readErr):
		outcome = "ran out"
		reason := loadRanOut
		if loads.Lifetime.Err() != nil {
			outcome, reason = "stopped", loadStopped
		}
		err = loadAnswer(&historyLoadError{by: load.id, reason: reason, cause: context.Cause(ctx)}, load.id, time.Time{})
		return
	}
	outcome, err = "held", readErr
	if held := m.holdPastCap(repoFull, read.base, read.head, load.id, readErr, loads.now()); held != nil {
		err = heldAnswer(held)
	}
}

// endedWith reports whether err is ctx's own end: ctx has ended, and err is its cause or a context's
// end, rather than an answer GitHub gave just before it.
func endedWith(ctx context.Context, err error) bool {
	return ctx.Err() != nil && (errors.Is(err, context.Cause(ctx)) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

// readWholeAtCap reads read's history whole on ctx, through comparisons GitHub answers under
// token, and answers its messages, oldest first, and the calls it made, its comparisons' pages and
// its queries of dates, none for a page or date kept holds (historyProgress). Page 1 of base...head
// must count the pull request's commits (read.want) at GitHub's cap (comparisonPastCap), its pages
// must end at the head, the commits it leaves out are read through its gap (readPastCap), and the
// whole history must hold each commit the pull request's list named. A miss is a
// *commitListIncompleteError: Final where the pull request is not open, and always for the gap's
// own counts, since the comparisons of that merge base and head do not change.
func readWholeAtCap(ctx context.Context, read capRead, token func() (string, error), kept *historyProgress) ([]string, int, error) {
	incomplete := func(got int, reason string) error {
		return &commitListIncompleteError{Number: read.number, Want: read.want, Got: got, Base: read.base, Head: read.head, Final: !read.open, Reason: reason}
	}
	retry := pageRetry(read.waits)
	var first githubapp.ComparisonHead
	commits, calls, err := read.client.CompareCommitList(ctx, read.owner, read.repo, read.base, read.head, comparePageSize, maxHistoryCommits, comparePagesWide(ctx), commitPageLimit,
		token, retry, func(page1 githubapp.ComparisonHead, _ int) error {
			first = page1
			if _, err := comparisonPastCap(first); err != nil {
				return fmt.Errorf("the history of PR #%d at %s...%s may be cut: %w", read.number, read.base, read.head, err)
			}
			if first.Total != read.want {
				return incomplete(first.Total, "the comparison counts another number of commits")
			}
			return nil
		}, kept.comparisonPages())
	if err != nil {
		return nil, calls, err
	}
	if len(commits) == 0 || commits[len(commits)-1].SHA != read.head {
		return nil, calls, incomplete(len(commits), "the comparison does not end at the head")
	}
	lasting := func(got int, reason string) error {
		return &commitListIncompleteError{Number: read.number, Want: read.want, Got: got, Base: read.base, Head: read.head, Final: true, Reason: reason}
	}
	commits, gap, err := readPastCap(ctx, read.waits, read.client, token, retry, read.owner, read.repo, first, commits, lasting, kept)
	calls += gap
	if err != nil {
		return nil, calls, err
	}
	held := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		held[commit.SHA] = struct{}{}
	}
	for _, sha := range read.listed {
		if _, ok := held[sha]; !ok {
			return nil, calls, incomplete(len(commits), "the comparison lacks the listed commit "+sha)
		}
	}
	messages := make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.Message
	}
	return messages, calls, nil
}

// takeTurn waits, until lifetime ends, for the process's one load at a time, first in first out,
// so a load finishes the history it reads rather than sharing its calls with every other load and
// finishing none. It answers lifetime's cause where lifetime ends first, holding no turn. A nil m
// holds no turn.
func (m *CommitHistories) takeTurn(lifetime context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if !m.turnTaken {
		m.turnTaken = true
		m.mu.Unlock()
		return nil
	}
	turn := make(chan struct{})
	m.turns = append(m.turns, turn)
	m.mu.Unlock()
	select {
	case <-turn:
		return nil
	case <-lifetime.Done():
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if index := slices.Index(m.turns, turn); index >= 0 {
		m.turns = slices.Delete(m.turns, index, index+1)
	} else {
		// The turn was handed over as lifetime ended.
		m.passTurnLocked()
	}
	return context.Cause(lifetime)
}

// releaseTurn hands the turn takeTurn took to the load that has waited longest, or frees it.
func (m *CommitHistories) releaseTurn() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passTurnLocked()
}

// passTurnLocked is releaseTurn's step; the caller holds m.mu.
func (m *CommitHistories) passTurnLocked() {
	if len(m.turns) == 0 {
		m.turnTaken = false
		return
	}
	next := m.turns[0]
	m.turns = m.turns[1:]
	close(next)
}

// takesTurn marks load as holding its turn, and reports whether a load of another head of its pull
// request started while it waited (loadFor).
func (m *CommitHistories) takesTurn(load *historyLoad) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	load.turned = true
	return load.replaced
}

// historyProgress is what the loads of one history kept of GitHub's answers, all of them for
// fixed commits, so a later load of it asks GitHub only for the rest: each page of each comparison
// they walked (githubapp.ComparisonPages), by its base, head and number, and the committer date
// of each commit a query named. It is part of its memo (CommitHistories): counted in the memo's
// size, held to its bound on one history, and dropped with the history it kept longest ago first,
// after which it keeps nothing more. Its fields are under the memo's lock. A nil one keeps nothing.
type historyProgress struct {
	memo    *CommitHistories
	key     commitHistoryKey
	pages   map[progressPage]githubapp.ComparisonPage
	dates   map[string]time.Time
	size    int64
	dropped bool
}

// progressPage is the key historyProgress keeps a comparison's page under.
type progressPage struct {
	base, head string
	page       int
}

// keptCommitBytes is what historyProgress counts a kept commit at beside its sha, message and
// parents' shas, and keptDateBytes a kept date beside its sha.
const (
	keptCommitBytes = 96
	keptDateBytes   = 48
)

// comparisonPages is p as the pages CompareCommitList keeps, none for a nil p.
func (p *historyProgress) comparisonPages() githubapp.ComparisonPages {
	if p == nil {
		return nil
	}
	return p
}

// Page is page of base...head as p kept it.
func (p *historyProgress) Page(base, head string, page int) (githubapp.ComparisonPage, bool) {
	if p == nil {
		return githubapp.ComparisonPage{}, false
	}
	p.memo.mu.Lock()
	defer p.memo.mu.Unlock()
	kept, found := p.pages[progressPage{base: base, head: head, page: page}]
	return kept, found
}

// Keep keeps page of base...head, where p is still part of its memo and the page fits its bound.
func (p *historyProgress) Keep(base, head string, page int, kept githubapp.ComparisonPage) {
	if p == nil {
		return
	}
	key := progressPage{base: base, head: head, page: page}
	size := pageSize(key, kept)
	p.memo.mu.Lock()
	defer p.memo.mu.Unlock()
	if _, held := p.pages[key]; held || !p.memo.growLocked(p, size) {
		return
	}
	if p.pages == nil {
		p.pages = map[progressPage]githubapp.ComparisonPage{}
	}
	p.pages[key] = kept
}

// Drop forgets every page of base...head p kept.
func (p *historyProgress) Drop(base, head string) {
	if p == nil {
		return
	}
	p.memo.mu.Lock()
	defer p.memo.mu.Unlock()
	for key, kept := range p.pages {
		if key.base != base || key.head != head {
			continue
		}
		size := pageSize(key, kept)
		p.size -= size
		if !p.dropped {
			p.memo.size -= size
		}
		delete(p.pages, key)
	}
}

// pageSize is what historyProgress counts kept, the page of key, at.
func pageSize(key progressPage, kept githubapp.ComparisonPage) int64 {
	size := int64(len(key.base) + len(key.head) + keptDateBytes)
	for _, commit := range kept.Commits {
		size += int64(len(commit.SHA)+len(commit.Message)) + keptCommitBytes
		for _, parent := range commit.Parents {
			size += int64(len(parent)) + commitMessageHeaderBytes
		}
	}
	return size
}

// date is the committer date of sha as p kept it.
func (p *historyProgress) date(sha string) (time.Time, bool) {
	if p == nil {
		return time.Time{}, false
	}
	p.memo.mu.Lock()
	defer p.memo.mu.Unlock()
	at, found := p.dates[sha]
	return at, found
}

// keepDate keeps at as sha's committer date, where p is still part of its memo and it fits.
func (p *historyProgress) keepDate(sha string, at time.Time) {
	if p == nil {
		return
	}
	p.memo.mu.Lock()
	defer p.memo.mu.Unlock()
	if _, held := p.dates[sha]; held || !p.memo.growLocked(p, int64(len(sha)+keptDateBytes)) {
		return
	}
	if p.dates == nil {
		p.dates = map[string]time.Time{}
	}
	p.dates[sha] = at
}

// progressOf is what m keeps of the loads of key's history, made where it keeps none. A nil m
// keeps none.
func (m *CommitHistories) progressOf(key commitHistoryKey) *historyProgress {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if element, found := m.kept[key]; found {
		return element.Value.(*historyProgress)
	}
	progress := &historyProgress{memo: m, key: key, size: commitHistoryEntryBytes}
	if m.kept == nil {
		m.kept = map[commitHistoryKey]*list.Element{}
	}
	m.kept[key] = m.order.PushBack(progress)
	m.size += progress.size
	m.dropOldestLocked()
	return progress
}

// growLocked counts size more of p, the newest of m's entries now, and drops the entries m kept
// longest ago past its bound, and reports whether p is still part of m: false, counting nothing,
// where p was dropped already or size takes it past m's bound on one history. The caller holds
// m.mu.
func (m *CommitHistories) growLocked(p *historyProgress, size int64) bool {
	if p.dropped || p.size+size-commitHistoryEntryBytes > m.readBound {
		return false
	}
	p.size += size
	m.size += size
	m.order.MoveToBack(m.kept[p.key])
	m.dropOldestLocked()
	return !p.dropped
}

// dropProgressLocked drops what m keeps of the loads of key's history. The caller holds m.mu.
func (m *CommitHistories) dropProgressLocked(key commitHistoryKey) {
	if element, found := m.kept[key]; found {
		m.dropLocked(element)
	}
}

// dropOldestLocked drops the entries m kept longest ago, histories and progress alike, until m
// holds no more than its bound. The caller holds m.mu.
func (m *CommitHistories) dropOldestLocked() {
	for m.size > m.bound && m.order.Len() > 0 {
		m.dropLocked(m.order.Front())
	}
}

// dropLocked drops element, a history or a progress m keeps. The caller holds m.mu.
func (m *CommitHistories) dropLocked(element *list.Element) {
	m.order.Remove(element)
	switch entry := element.Value.(type) {
	case *commitHistory:
		delete(m.held, entry.key)
		m.size -= entry.size
	case *historyProgress:
		delete(m.kept, entry.key)
		m.size -= entry.size
		entry.dropped = true
	}
}
