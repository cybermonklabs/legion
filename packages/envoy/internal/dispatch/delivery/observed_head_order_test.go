package delivery

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnObservedHeadAndADefaultBranchCorrectionKeepTheirLockOrder(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const repo = gadgetsRepo
	const number = 2394
	if err := recordRepositoryBranch(m.ctx, m.pool, m.broker, repo, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	at := formerHeadsAt(0)
	merged := crossingHead(repo, 2395, m.issues.own, strings.Repeat("d", 40), at)
	merged.State, merged.MergeCommitSHA = "merged", strings.Repeat("e", 40)
	if err := UpsertPullRequestHead(m.ctx, m.pool, m.broker, merged); err != nil {
		t.Fatal(err)
	}
	if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || !got[0].Protected {
		t.Fatalf("the correction has finalized events %+v, want one protected merge in %s of %s", got, repo, m.issues.own)
	}
	m.link(m.issues.own, firstSourceURL(number))
	head := crossingHead(repo, number, m.issues.own, firstSourceHead(number), at)
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	pull := &firstSourcePull{title: "Work", branch: head.HeadRef, commits: []string{"Work"}}
	serveFirstSourcePull(t, m.fake, number, pull)
	hold := &statementHold{}
	writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
	reached, release := hold.arm(func(sql string, _ []any) bool {
		return strings.Contains(sql, "dispatch.repository-default-branch:") &&
			strings.Contains(sql, "pull-request-link-read:") && strings.Contains(sql, "pg_advisory_xact_lock_shared")
	})
	defer release()
	observed := make(chan error, 1)
	go func() {
		r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
		r.readsEveryWord = true
		observed <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: repo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
	}()
	testwait.UntilBeforeAnswer(t, "the observed head's shared repository acquisition", "the observed read", observed, func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		default:
			return false, false
		}
	})
	other, otherPID := crossingPool(t, m.pool, nil, leavesTheCycle)
	corrected := make(chan error, 1)
	go func() { corrected <- recordRepositoryBranch(m.ctx, other, m.broker, repo, "other", time.Now()) }()
	correctionErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, writerPID, otherPID, corrected)
	release()
	if ended {
		t.Errorf("the correction answered before the observed head released its held statement: %v", correctionErr)
	}
	requireNotDeadlocked(t, "the observed head", testwait.Receive(t, "the observed read", observed))
	if !ended {
		correctionErr = testwait.Receive(t, "the branch correction", corrected)
	}
	requireNotDeadlocked(t, "the branch correction", correctionErr)
	got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own)
	if len(got) != 2 || got[1].Number != merged.Number || got[1].Protected {
		t.Errorf("the same-issue correction left %+v, want one unprotected correction of %s#%d", got, repo, merged.Number)
	}
	if current := readHead(t, m.ctx, m.pool, repo, number); current.CheckedAt == nil {
		t.Error("the observed head was not stored")
	}
}

func TestAnObservedHeadAndCheckedAdmissionHoldTheirEvidenceUntilCommit(t *testing.T) {
	t.Parallel()
	for _, admissionFirst := range []bool{true, false} {
		name := "observed head first"
		if admissionFirst {
			name = "checked admission first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			const number = 2396
			m.link(m.issues.own, firstSourceURL(number))
			head := crossingHead(gadgetsRepo, number, m.issues.own, firstSourceHead(number), formerHeadsAt(0))
			if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
				t.Fatal(err)
			}
			pull := &firstSourcePull{title: "Work", branch: head.HeadRef, commits: []string{"Work"}}
			serveFirstSourcePull(t, m.fake, number, pull)
			hold := &statementHold{}
			writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
			admitter, admitterPID := crossingPool(t, m.pool, nil, leavesTheCycle)
			observed := make(chan error, 1)
			read := func() {
				r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
				r.readsEveryWord = true
				observed <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
			}
			admission, err := admitter.Begin(m.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollbackOnItsOwnContext(m.ctx, admission)
			if admissionFirst {
				if err := store.LockDeliveryEvidenceForAdmission(m.ctx, admission); err != nil {
					t.Fatal(err)
				}
				go read()
				writeErr, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, admitterPID, writerPID, observed)
				if err := admission.Commit(m.ctx); err != nil {
					t.Fatal(err)
				}
				if early {
					t.Errorf("the observed head answered %v before checked admission committed", writeErr)
				} else {
					writeErr = testwait.Receive(t, "the observed head after checked admission committed", observed)
				}
				if writeErr != nil {
					t.Fatal(writeErr)
				}
			} else {
				reached, release := hold.arm(func(sql string, _ []any) bool { return sql == storedSpelling })
				defer release()
				go read()
				testwait.UntilBeforeAnswer(t, "the observed head's stored spelling read", "the observed head", observed, func() (bool, bool) {
					select {
					case <-reached:
						return true, true
					default:
						return false, false
					}
				})
				admitted := make(chan error, 1)
				go func() {
					admitted <- store.LockDeliveryEvidenceForAdmission(m.ctx, admission)
				}()
				admissionErr, early := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, writerPID, admitterPID, admitted)
				release()
				if err := testwait.Receive(t, "the observed head to commit", observed); err != nil {
					t.Fatal(err)
				}
				if early {
					t.Errorf("checked admission acquired its evidence with error %v before the observed head committed", admissionErr)
				} else {
					admissionErr = testwait.Receive(t, "checked admission after the observed head committed", admitted)
				}
				if admissionErr != nil {
					t.Fatal(admissionErr)
				}
				if err := admission.Commit(m.ctx); err != nil {
					t.Fatal(err)
				}
			}
			var title string
			var checked *time.Time
			if err := m.pool.QueryRow(m.ctx, `select title, checked_at from pull_request_heads where repo=$1 and number=$2`, gadgetsRepo, number).Scan(&title, &checked); err != nil {
				t.Fatal(err)
			}
			if title != "Work" || checked == nil {
				t.Errorf("the observed head is %q, checked %v; want Work and a completed read", title, checked)
			}
		})
	}
}

func serveObservedMerge(t *testing.T, m *everyMove, number int) *firstSourcePull {
	t.Helper()
	if err := recordRepositoryBranch(m.ctx, m.pool, m.broker, gadgetsRepo, "main", time.Now()); err != nil {
		t.Fatal(err)
	}
	pull := &firstSourcePull{title: "Work", branch: "legion/work", commits: []string{"Work"}, merged: true}
	serveFirstSourcePull(t, m.fake, number, pull)
	m.link(m.issues.own, firstSourceURL(number))
	return pull
}

func storeOpenHead(t *testing.T, m *everyMove, number int) {
	t.Helper()
	head := crossingHead(gadgetsRepo, number, m.issues.own, firstSourceHead(number), formerHeadsAt(0))
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
		t.Fatal(err)
	}
}

func observedWriteState(t *testing.T, m *everyMove, number int) string {
	t.Helper()
	var state string
	if err := m.pool.QueryRow(m.ctx, `select jsonb_build_object(
			'head', (select to_jsonb(h) from pull_request_heads h where h.repo = $1 and h.number = $2),
			'item', (select to_jsonb(i) from pull_request_items i where i.repo = $1 and i.number = $2),
			'marks', (select jsonb_agg(to_jsonb(m) order by m.id) from pull_request_item_claim_marks m where m.repo = $1 and m.number = $2),
			'seeds', (select count(*) from branch_commits b where b.repo = $1),
			'events', (select count(*) from events e where e.type = any($3)))::text`, gadgetsRepo, number,
		[]string{FinalizedEventType, AttributionEventType, model.IssueEligibilityChangedEventType}).Scan(&state); err != nil {
		t.Fatalf("read what the observed write can change: %v", err)
	}
	return state
}

func TestAnObservedHeadRestartsWithNewOwnersAndStopsAtItsBound(t *testing.T) {
	t.Parallel()
	const number = 2397
	for _, tc := range []struct {
		name, at        string
		grows, attempts int
		refused         bool
	}{
		{name: "one new owner", grows: 1, attempts: 2},
		{name: "a new owner at each attempt", grows: 3, attempts: 3, refused: true},
		{name: "a new owner behind each write of the head", at: "insert into pull_request_heads as stored", grows: 3, attempts: 3, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			serveObservedMerge(t, m, number)
			storeOpenHead(t, m, number)
			var before string
			growth := &finalOwnerGrowth{t: t, pool: m.pool, issue: m.issues.own, at: tc.at, limit: tc.grows, firstObserved: func() {
				claimMarkExec(t, m.pool, `insert into pull_request_item_claim_marks (repo, number, own_issue_keys)
					values ($1, $2, array[$3::text])`, gadgetsRepo, number, m.issues.bystander)
				before = observedWriteState(t, m, number)
			}}
			published, stop := m.broker.Subscribe()
			defer stop()
			r := NewReconcile(storetest.Traced(t, m.pool, growth, nil), m.fake.newTestClient(), m.broker, NewAttributor())
			err := r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
			if growth.observed != tc.attempts || growth.added != tc.grows {
				t.Errorf("the observed write ran %d times and met %d new owners, want %d and %d", growth.observed, growth.added, tc.attempts, tc.grows)
			}
			if tc.refused {
				if !errors.Is(err, ErrHeadNotStored) || !strings.Contains(err.Error(), "3 attempts") {
					t.Fatalf("a changing owner set answered %v, want an unwritten head after three attempts", err)
				}
				if after := observedWriteState(t, m, number); after != before {
					t.Errorf("the refused attempts left\n%s\nwant what stood before them\n%s", after, before)
				}
				if len(published) != 0 {
					t.Errorf("the refused attempts published %d events, want none", len(published))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var state, words string
			var captured bool
			var seeds, marks, notices int
			if err := m.pool.QueryRow(m.ctx, `select h.state, coalesce(i.own_inputs->>'head_sha', ''), $3 = any(i.own_issue_keys),
					(select count(*) from branch_commits b where b.repo = $1 and b.sha = $4 and b.on_branch),
					(select count(*) from pull_request_item_claim_marks m where m.repo = $1 and m.number = $2),
					(select count(*) from events e where e.type = $5)
				from pull_request_heads h join pull_request_items i on i.repo = h.repo and i.number = h.number
				where h.repo = $1 and h.number = $2`, gadgetsRepo, number, m.issues.bystander, firstSourceMerge(number),
				model.IssueEligibilityChangedEventType).Scan(&state, &words, &captured, &seeds, &marks, &notices); err != nil {
				t.Fatal(err)
			}
			if state != "merged" || words != firstSourceHead(number) || seeds != 1 {
				t.Errorf("the head is %s with the words of %q and %d merges on its branch, want merged, %s and 1", state, words, seeds, firstSourceHead(number))
			}
			if !captured || marks != 0 {
				t.Errorf("the item took the key of the mark behind the read: %t, and holds %d marks; want true and none", captured, marks)
			}
			if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || notices != 1 || len(published) != 2 {
				t.Errorf("the write stored %d finalized events and %d notices and published %d, want 1, 1 and both", len(got), notices, len(published))
			}
		})
	}
}

func TestAnObservedHeadHoldsNoRowWhileItWaitsForANewOwner(t *testing.T) {
	t.Parallel()
	const number = 2398
	spellings := [2]string{gadgetsRepo, "Acme/Gadgets"}
	for _, tc := range []struct {
		name                 string
		delivered, respelled bool
		appears              func(*testing.T, *everyMove)
	}{
		{name: "an issue that the merge no longer blocks", appears: func(t *testing.T, m *everyMove) {
			claimMarkExec(t, m.pool, `insert into issue_links (issue_key, target_key, kind) values ($1, $2, 'blocked_by')`,
				m.issues.other, m.issues.own)
		}},
		{name: "the issue that its head came to be credited to", appears: func(t *testing.T, m *everyMove) {
			claimMarkExec(t, m.pool, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
				gadgetsRepo, number, m.issues.other)
		}},
		{name: "the issue that its delivery is credited to", delivered: true, appears: func(*testing.T, *everyMove) {}},
		{name: "the issue of a spelling that the write came to drop", respelled: true, appears: func(t *testing.T, m *everyMove) {
			storeHeadSpellings(t, m.ctx, m.pool, spellings, number, m.issues.own, m.issues.other)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			pull := serveObservedMerge(t, m, number)
			written, wantTold := gadgetsRepo, 1
			switch {
			case tc.delivered:
				storeFirstSourceDelivery(t, m.ctx, m.pool, number, *pull, &m.issues.other)
			case tc.respelled:
				written, _ = storeHeadSpellings(t, m.ctx, m.pool, spellings, number, m.issues.own, m.issues.own)
				claimMarkExec(t, m.pool, `delete from pull_request_heads where repo = $1 and number = $2`, written, number)
				wantTold = 0
			default:
				storeOpenHead(t, m, number)
			}
			hold := &statementHold{}
			writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
			reached, release := hold.arm(statementWith("public.owner_lock("))
			defer release()
			observed := make(chan error, 1)
			go func() {
				r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
				observed <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
			}()
			testwait.UntilBeforeAnswer(t, "the observed head to request the owners that it prepared", "the observed head", observed, func() (bool, bool) {
				select {
				case <-reached:
					return true, true
				default:
					return false, false
				}
			})
			tc.appears(t, m)
			holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.other)
			release()
			if err, ended := storetest.WaitForQueuedBehind(t, holder, writerPID, observed); ended {
				t.Fatalf("the observed head was written (%v) while the owner lock of %s was held", err, m.issues.other)
			}
			for _, table := range []string{"pull_request_heads", "pull_request_items"} {
				if rowLockedByAnother(t, m.ctx, m.pool, fmt.Sprintf(`select 1 from %s where repo = $1 and number = $2`, table), gadgetsRepo, number) {
					t.Errorf("the observed head holds its row of %s while it waits for the owner lock of %s", table, m.issues.other)
				}
			}
			if err := holder.Rollback(m.ctx); err != nil {
				t.Fatalf("release the owner lock of %s: %v", m.issues.other, err)
			}
			if err := testwait.Receive(t, "the observed head", observed); err != nil {
				t.Fatal(err)
			}
			if got := readHead(t, m.ctx, m.pool, written, number); got.State != "merged" || creditedTo(got.IssueKey) != m.issues.own {
				t.Errorf("the head is %s and credited to %q, want merged and %s", got.State, creditedTo(got.IssueKey), m.issues.own)
			}
			var told int
			if err := m.pool.QueryRow(m.ctx, `select count(*) from events where issue_key = $1`, m.issues.other).Scan(&told); err != nil {
				t.Fatal(err)
			}
			if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || told != wantTold {
				t.Errorf("the write appended %d finalized events and told %s %d times, want 1 and %d", len(got), m.issues.other, told, wantTold)
			}
		})
	}
}

func TestOnlyAPassThatReadsEveryWordMakesTheObservedWrite(t *testing.T) {
	t.Parallel()
	const number = 2399
	for _, tc := range []struct {
		name                string
		everyWord           bool
		attempts, finalized int
		state               string
	}{
		{name: "a pass as it is constructed", state: "open"},
		{name: "a pass that reads every word", everyWord: true, attempts: 2, finalized: 1, state: "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			serveObservedMerge(t, m, number)
			storeOpenHead(t, m, number)
			growth := &finalOwnerGrowth{t: t, pool: m.pool, issue: m.issues.own, limit: 1}
			r := NewReconcile(storetest.Traced(t, m.pool, growth, nil), m.fake.newTestClient(), m.broker, NewAttributor())
			if tc.everyWord {
				r.readsEveryWord = true
			}
			if err := r.reconcileObservedItemClaims(m.ctx, time.Now()); err != nil {
				t.Fatal(err)
			}
			if growth.observed != tc.attempts {
				t.Errorf("the pass made the observed write %d times, want %d", growth.observed, tc.attempts)
			}
			if got := readHead(t, m.ctx, m.pool, gadgetsRepo, number); got.State != tc.state {
				t.Errorf("the pass left the head %s, want %s", got.State, tc.state)
			}
			if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != tc.finalized {
				t.Errorf("the pass appended %d finalized events, want %d", len(got), tc.finalized)
			}
		})
	}
}
