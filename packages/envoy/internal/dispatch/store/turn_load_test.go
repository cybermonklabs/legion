//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type parkedLoad struct {
	TurnLoad
	loads   atomic.Int32
	reached chan struct{}
	let     chan struct{}
	finish  func()
}

func newParkedLoad(owner Owner) *parkedLoad {
	load := &parkedLoad{reached: make(chan struct{}, 8), let: make(chan struct{})}
	load.finish = sync.OnceFunc(func() { close(load.let) })
	load.TurnLoad = TurnLoad{
		Owner: owner, Key: "one-document",
		Load: func(ctx context.Context) error {
			load.loads.Add(1)
			load.reached <- struct{}{}
			select {
			case <-load.let:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	return load
}

func (l *parkedLoad) requireLoads(t *testing.T, what string, want int32) {
	t.Helper()
	if got := l.loads.Load(); got != want {
		t.Errorf("%s loaded %d times, want %d", what, got, want)
	}
}

func (p *turnProcess) startLoading(ctx context.Context, what string, load TurnLoad, opening func(context.Context, pgx.Tx) error) <-chan turnWriteResult {
	result := make(chan turnWriteResult, 1)
	go func() {
		tx, err := p.pool.BeginInTurnLoading(ctx, load, opening)
		result <- turnWriteResult{what: what, tx: tx, err: err}
	}()
	return result
}

func TestAWriterPassesAnEditOnlyWhileADocumentLoads(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-load-closed", defaultTurnLimits)
	first, second := newParkedLoad(issues[0]), newParkedLoad(issues[0])
	t.Cleanup(func() { first.finish(); second.finish() })
	holder := process.begin(turnRequestContext(t), "the holder", issues[0])
	edit := process.startLoading(turnRequestContext(t), "the first edit", first.TurnLoad, lockEach(issues[0]))
	process.awaitCounts("the first edit", turnCounts{inMemory: 1, working: 1})
	next := process.startLoading(turnRequestContext(t), "the second edit", second.TurnLoad, lockEach(issues[0]))
	process.awaitCounts("the second edit", turnCounts{inMemory: 2, working: 1})
	first.requireLoads(t, "an edit behind a busy issue", 0)

	requireTurnCommit(t, holder)
	testwait.Receive(t, "the first edit to load", first.reached)
	if got := process.connections(); got != 0 {
		t.Errorf("%d connections are in use while an edit loads, want none", got)
	}
	comment := process.begin(turnRequestContext(t), "a comment while the first edit loads and the second waits", issues[0])
	later := process.start(turnRequestContext(t), "the next comment", lockEach(issues[0]))
	process.awaitCounts("the next comment behind the one at work", turnCounts{inMemory: 2, loading: 1, working: 1})
	first.finish()
	process.awaitCounts("the loaded edit behind the comment at work", turnCounts{inMemory: 3, working: 1})
	requireTurnCommit(t, comment)
	edited := process.granted(edit, "the first edit, before the comment that still waited")
	process.awaitCounts("the second edit and the next comment", turnCounts{inMemory: 2, working: 1})
	second.requireLoads(t, "the second edit, before the end of the first one's turn,", 0)

	requireTurnCommit(t, edited)
	testwait.Receive(t, "the second edit to load", second.reached)
	passed := process.granted(later, "the next comment while the second edit loads")
	last := process.start(turnRequestContext(t), "the last comment", lockEach(issues[0]))
	process.awaitCounts("the last comment", turnCounts{inMemory: 1, loading: 1, working: 1})
	second.finish()
	process.awaitCounts("the second edit and the last comment", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, passed)
	requireTurnCommit(t, process.granted(next, "the second edit, before the comment that still waited"))
	requireTurnCommit(t, process.granted(last, "the last comment"))
	first.requireLoads(t, "the first edit", 1)
	second.requireLoads(t, "the second edit", 1)
	process.requireNobodyLeft()
}

func TestEachWriteThatWaitsWhenAStepEndsGoesBeforeTheNextStepOfItsPass(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-load-steps", defaultTurnLimits)
	load := newParkedLoad(issues[0])
	works, let := make(chan struct{}), make(chan struct{})
	endFirst := sync.OnceFunc(func() { close(let) })
	t.Cleanup(func() { endFirst(); load.finish() })
	var ended atomic.Int32
	pass := make(chan error, 1)
	go func() {
		ctx := WithBackgroundPass(turnBackground(t))
		for _, work := range []func(){
			func() { close(works); <-let },
			func() {
				if got := ended.Load(); got != 3 {
					t.Errorf("the next step went after %d of the 3 writes that go before it", got)
				}
			},
		} {
			if err := process.pool.InBackground(ctx, BackgroundStep{
				Name: "role-copies", GiveWay: -1, Opening: lockAtMost(issues),
				Work: func(context.Context, pgx.Tx) error { work(); return nil },
			}); err != nil {
				pass <- err
				return
			}
		}
		pass <- nil
	}()
	end := func(write pgx.Tx) {
		t.Helper()
		ended.Add(1)
		requireTurnCommit(t, write)
	}

	testwait.Receive(t, "the first step to work", works)
	edit := process.startLoading(turnRequestContext(t), "the edit", load.TurnLoad, lockEach(issues[0]))
	process.awaitCounts("the edit", turnCounts{inMemory: 1, working: 1})
	comment := process.start(turnRequestContext(t), "the comment", lockEach(issues[0]))
	process.awaitCounts("the comment", turnCounts{inMemory: 2, working: 1})
	endFirst()
	testwait.Receive(t, "the edit to load", load.reached)
	commented := process.granted(comment, "the comment while the edit loads")
	process.awaitCounts("the next step", turnCounts{inMemory: 1, loading: 1, working: 1})
	end(commented)
	end(process.begin(turnRequestContext(t), "a comment that came after the step, while the edit loads", issues[0]))
	load.finish()
	end(process.granted(edit, "the edit"))
	requireStep(t, "the pass", pass)
	process.requireNobodyLeft()
}

func TestAnEditCountsAmongTheRequestsThatWaitFromItsArrival(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	limits := defaultTurnLimits
	limits.Requests = 2
	for _, behind := range []struct {
		name   string
		holder bool
		issue  Owner
		want   turnCounts
	}{
		{"a writer of its issue", true, IssueOwner("TRN-1"), turnCounts{inMemory: 2, working: 1}},
		{"the load of an earlier edit", false, IssueOwner("TRN-2"), turnCounts{inMemory: 1, loading: 1}},
	} {
		t.Run(behind.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, database, "turn-load-full", limits)
			load := newParkedLoad(behind.issue)
			t.Cleanup(load.finish)
			edit := func(what string) <-chan turnWriteResult {
				return process.startLoading(turnRequestContext(t), what, load.TurnLoad, lockEach(behind.issue))
			}
			var holder pgx.Tx
			if behind.holder {
				holder = process.begin(turnRequestContext(t), "the holder", behind.issue)
			}
			first := edit("the first edit")
			if !behind.holder {
				testwait.Receive(t, "the first edit to load", load.reached)
			}
			second := edit("the second edit")
			process.awaitCounts("as many edits as may wait", behind.want)
			loaded := load.loads.Load()
			got := testwait.Receive(t, "one more edit to be refused", edit("one more edit"))
			var refusal *TurnRefusedError
			if !errors.As(got.err, &refusal) || !refusal.Full || refusal.Owner != behind.issue {
				t.Errorf("one more edit got %v, want a refusal for a full queue that names %s", got.err, behind.issue.Key)
			}
			load.requireLoads(t, "with the refused edit the document", loaded)
			if holder != nil {
				requireTurnCommit(t, holder)
			}
			load.finish()
			commitEach(t, process, []<-chan turnWriteResult{first, second})
			process.requireNobodyLeft()
		})
	}
}

func TestAnEditWhoseOpeningRunsAgainLoadsOnce(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-load-again", defaultTurnLimits)
	release := holdOutside(t, database, issues[1])
	load := newParkedLoad(issues[0])
	load.finish()
	var openings atomic.Int32
	edit := process.startLoading(turnRequestContext(t), "the edit", load.TurnLoad, func(ctx context.Context, tx pgx.Tx) error {
		if openings.Add(1) == 1 {
			var locks int
			if err := tx.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`).Scan(&locks); err != nil {
				return err
			}
			if locks != 0 {
				t.Errorf("the edit holds %d locks before its first opening takes one, want none", locks)
			}
		}
		return lockEach(issues...)(ctx, tx)
	})
	process.awaitCounts("the edit in line for the issue that its opening found busy", turnCounts{inLine: 1})
	if ran := openings.Load(); ran == 0 {
		t.Error("the edit stands in line before its opening ran")
	}
	release()
	requireTurnCommit(t, process.granted(edit, "the edit"))
	if ran := openings.Load(); ran < 2 {
		t.Errorf("the edit's opening ran %d times, want two or more", ran)
	}
	load.requireLoads(t, "the edit", 1)
	process.requireNobodyLeft()
}

func TestTheNextEditGoesHoweverALoadEnds(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	failed := errors.New("the stored document does not load")
	for _, end := range []struct {
		name  string
		issue Owner
		load  func(ctx context.Context, leave func()) error
		want  error
	}{
		{"it fails", IssueOwner("TRN-1"), func(context.Context, func()) error { return failed }, failed},
		{"its caller leaves", IssueOwner("TRN-2"), func(ctx context.Context, leave func()) error {
			leave()
			<-ctx.Done()
			return ctx.Err()
		}, context.Canceled},
		{"it panics", IssueOwner("TRN-3"), func(context.Context, func()) error { panic(failed) }, failed},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, database, "turn-load-ends", defaultTurnLimits)
			load := newParkedLoad(end.issue)
			caller, leave := context.WithCancel(turnRequestContext(t))
			defer leave()
			ending, let := load.TurnLoad, make(chan struct{})
			ending.Load = func(ctx context.Context) error {
				load.reached <- struct{}{}
				<-let
				return end.load(ctx, leave)
			}
			ended := make(chan error, 1)
			go func() {
				defer func() {
					if panicked, ok := recover().(error); ok {
						ended <- panicked
					}
				}()
				_, err := process.pool.BeginInTurnLoading(caller, ending, lockEach(end.issue))
				ended <- err
			}()
			testwait.Receive(t, "the first edit to load", load.reached)
			next := process.startLoading(turnRequestContext(t), "the next edit", load.TurnLoad, lockEach(end.issue))
			process.awaitCounts("the next edit behind the load", turnCounts{inMemory: 1, loading: 1})
			load.finish()
			close(let)
			if got := testwait.Receive(t, "the first edit to end", ended); !errors.Is(got, end.want) {
				t.Errorf("the edit whose load ended got %v, want %v", got, end.want)
			}
			requireTurnCommit(t, process.granted(next, "the next edit"))
			process.requireNobodyLeft()
		})
	}
}

func TestALoadCountsTowardNoLimitOfAWait(t *testing.T) {
	t.Parallel()
	const wait = 2 * time.Second
	database, issues := openTestStore(t), turnIssues(1)
	limits := defaultTurnLimits
	limits.Wait = wait
	process := newTurnProcess(t, database, "turn-load-long", limits)
	registry := metrics.New()
	process.pool.RegisterTurnMetrics(registry)
	load := newParkedLoad(issues[0])
	t.Cleanup(load.finish)
	edit := process.startLoading(turnRequestContext(t), "the edit", load.TurnLoad, lockEach(issues[0]))
	testwait.Receive(t, "the edit to load", load.reached)
	comment := process.begin(turnRequestContext(t), "a comment while the edit loads", issues[0])
	testwait.Span(t, wait+wait/10, "the load takes longer than a request may wait")
	load.finish()
	process.awaitCounts("the loaded edit behind the comment", turnCounts{inMemory: 1, working: 1})
	requireTurnCommit(t, comment)
	requireTurnCommit(t, process.granted(edit, "the edit after a load that is longer than its limit"))
	load.requireLoads(t, "the edit", 1)
	process.requireNobodyLeft()
	const within = `envoy_dispatch_owner_turn_wait_seconds_bucket{writer="request",outcome="granted",le="1"} 2`
	if text := string(registry.Text("envoy_dispatch_owner_turn_wait_seconds")); !strings.Contains(text, within+"\n") {
		t.Errorf("the waits of the edit and the comment read\n%s\nwant %s: neither waited a second", text, within)
	}
}

func claimDocuments(owner Owner, documents ...string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		return ClaimDocument(tx, owner, documents...)
	}
}

func TestAWriteThatChecksItsDocumentHoldsUpOnlyThatDocumentsWriters(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-check", defaultTurnLimits)
	const document = "one-document"
	checking := process.granted(process.start(turnRequestContext(t), "the first write", claimDocuments(issues[0], document)), "the first write")
	release := HoldTurn(checking)
	alsoHeld := HoldTurn(checking)
	requireTurnCommit(t, checking)
	accept := process.start(turnRequestContext(t), "the accept", claimDocuments(issues[0], document))
	process.awaitCounts("the accept behind the first write", turnCounts{inMemory: 1, working: 1})
	load := newParkedLoad(issues[0])
	load.finish()
	edit := process.startLoading(turnRequestContext(t), "the edit", load.TurnLoad, lockEach(issues[0]))
	process.awaitCounts("the edit behind the first write", turnCounts{inMemory: 2, working: 1})
	comment := process.start(turnRequestContext(t), "the comment", lockEach(issues[0]))
	process.awaitCounts("the comment behind the first write", turnCounts{inMemory: 3, working: 1})

	stands := func() bool {
		process.pool.turns.mu.Lock()
		defer process.pool.turns.mu.Unlock()
		return slices.Contains(process.pool.turns.byLock[turnLock{owner: issues[0]}], turnOf(checking).writer.turn)
	}
	LeaveOwners(checking)
	if !stands() {
		t.Error("the first write gave its issue back while somebody else holds its whole turn too")
	}
	alsoHeld()
	LeaveOwners(checking)
	requireTurnCommit(t, process.granted(comment, "the comment, once the first write only checks its document"))
	requireTurnCommit(t, process.granted(
		process.start(turnRequestContext(t), "the edit of another document", claimDocuments(issues[0], "another-document")), "the edit of another document"))
	process.awaitCounts("the writes of the checked document", turnCounts{inMemory: 2, working: 1})
	if got := process.connections(); got != 0 {
		t.Errorf("%d connections are in use while two writes wait for a check, want none", got)
	}
	release()
	requireTurnCommit(t, process.granted(accept, "the accept, which came first"))
	requireTurnCommit(t, process.granted(edit, "the edit"))
	process.requireNobodyLeft()
}

func TestAWriteOfSeveralDocumentsHasItsPlaceAtEachFromItsFirstTry(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(4)
	for _, row := range []struct {
		name   string
		owners []Owner
	}{
		{"one-issue", []Owner{issues[0], issues[0], issues[0]}},
		{"three-issues", issues[1:4]},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, database, row.name, defaultTurnLimits)
			documents := []string{"first", "second", "third"}
			checks, claims := make([]func(), len(documents)), make([]OwnerDocuments, len(documents))
			for index, document := range documents {
				write := process.granted(process.start(turnRequestContext(t), "the write of the "+document, claimDocuments(row.owners[index], document)), "the write of the "+document)
				checks[index], claims[index] = HoldTurn(write), OwnerDocuments{Owner: row.owners[index], Documents: []string{document}}
				requireTurnCommit(t, write)
				LeaveOwners(write)
			}
			all := process.start(turnRequestContext(t), "the write of all", func(ctx context.Context, tx pgx.Tx) error {
				if err := LockOwners(ctx, tx, row.owners...); err != nil {
					return err
				}
				return ClaimDocumentsOf(tx, claims...)
			})
			process.awaitCounts("the write of all behind three checks", turnCounts{inMemory: 1, working: 3})
			edits := make([]<-chan turnWriteResult, len(documents))
			for index, document := range slices.Backward(documents) {
				edits[index] = process.start(turnRequestContext(t), "the later edit of the "+document, claimDocuments(row.owners[index], document))
				process.awaitCounts("the later edit of the "+document, turnCounts{inMemory: 1 + len(documents) - index, working: 1 + index})
				requireTurnCommit(t, process.granted(process.start(turnRequestContext(t), "a write of no document", claimDocuments(row.owners[index])), "a write of no document"))
				checks[index]()
			}
			requireTurnCommit(t, process.granted(all, "the write of all, once no document is checked"))
			for index, edit := range slices.Backward(edits) {
				requireTurnCommit(t, process.granted(edit, "the later edit of the "+documents[index]))
			}
			process.requireNobodyLeft()
		})
	}
}
