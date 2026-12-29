package delivery

import (
	"strings"
	"testing"
	"time"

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
