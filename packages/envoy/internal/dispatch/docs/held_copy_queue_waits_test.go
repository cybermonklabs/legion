package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The conditional edit queue's lock (conditionalEditQueueKey), a project's copy lock
// (ProjectCopiesKey) and the lock of the list of terms a settlement's carry of an approval is
// judged against (Service.carryHold) are each waited for before the transaction that takes them
// begins: a conditional edit's admission (admitConditionalEdit), a project document's settlement
// (settlementHold, lockCopiesBeforeStamp, waitForCopies), a settlement that carries an approval
// (settlementHold, tryCarry, waitForCarry) and the boot's restoration of decided wordings
// (RestoreDecidedWordings). Each site is readied below as a heldDocumentWait, and three tests
// drive it: with the lock held elsewhere past storetest.HeldWaitSpan, with it held only until the
// call queues, while pg_locks is sampled for the virtualtransaction of the wait and of the
// protected write, and with the call's context ended while it waits.

// heldDocumentWait is one site readied to run against its held lock.
type heldDocumentWait struct {
	// database is the store the holder's transaction runs on; pool is the pool the call runs on,
	// whose acquired connections the cancellation counts.
	database *store.Store
	pool     *store.Pool
	// key is the lock the call waits for before its transaction begins.
	key store.AdvisoryKey
	// table is the table the call's protected write writes once it holds key, whose writes the
	// write witness holds back (storetest.HeldWaitLock.Writing).
	table string
	// call runs the site under ctx and answers its error, an answer the site gives with no error
	// that is not the write it means among them.
	call func(ctx context.Context) error
	// wrote fails the test unless the call, run once the lock was given back, left its write.
	wrote func(t *testing.T)
	// untouched fails the test unless the call wrote nothing: what wrote checks is not there.
	untouched func(t *testing.T)
}

// heldDocumentWaits are the sites, each readied on a database of its own.
var heldDocumentWaits = []struct {
	name  string
	ready func(t *testing.T) heldDocumentWait
}{
	{"conditional-edit-admission", readyHeldAdmission},
	{"project-settlement/reconciliation", func(t *testing.T) heldDocumentWait {
		return readyHeldProjectSettlement(t, appendBlocks(t, heldRegionBlock))
	}},
	{"project-settlement/stamp", func(t *testing.T) heldDocumentWait {
		return readyHeldProjectSettlement(t, appendUnidentifiedBlocks(t, heldRegionBlock))
	}},
	{"settlement-carry/spec-terms", func(t *testing.T) heldDocumentWait {
		return readyHeldCarrySettlement(t, false)
	}},
	{"settlement-carry/spec-terms-moved", func(t *testing.T) heldDocumentWait {
		return readyHeldCarrySettlement(t, true)
	}},
	{"decided-wording-restoration", readyHeldRestoration},
	{"decision-restore-carry/spec-terms", func(t *testing.T) heldDocumentWait {
		return readyHeldRestoreCarry(t, false)
	}},
	{"decision-restore-carry/spec-terms-moved", func(t *testing.T) heldDocumentWait {
		return readyHeldRestoreCarry(t, true)
	}},
}

// heldRegionBlock is the ask block a project document's held settlement opens an ask for.
const heldRegionBlock = ":::ask{#held-region urgency=\"med\" multiple=\"false\"}\nWhich region?\n\n- EU: Frankfurt.\n- US: Virginia.\n:::\n"

// heldTermsRoot is the root whose list of terms judges a held carry's document (heldTermsGate).
const heldTermsRoot = "DOC-ROOT"

// heldTermsTry is heldTermsKey's take inside a transaction that waits for nothing, as the api
// package's form gate tries its root's list of terms (lockSpecTerms under withSpecTermsTry).
const heldTermsTry = `select pg_try_advisory_xact_lock(hashtext('spec-terms:' || $1))`

// heldTermsKey is the lock of root's list of terms in the spellings a hold takes it in, as the api
// package spells it (specTermsKey, which only that package builds): the single-key lock
// pg_advisory_xact_lock(hashtext('spec-terms:' || root)) that a person's approval under root and
// the carry of an approval of a document root judges take.
func heldTermsKey(root string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the list of terms of " + root,
		Session: `select pg_advisory_lock(hashtext('spec-terms:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('spec-terms:' || $1))`,
		Args:    []any{root},
	}
}

// TestQueueAndCopyWaitsStayOutsideTheirTransactions holds each site's lock in another session for
// storetest.HeldWaitSpan once the call's backend queues behind it. The call waits on its hold's
// statement (the key's Session) with no transaction of its own older than
// storetest.HeldWaitTransactionBound, and once the lock is given back writes what it writes.
func TestQueueAndCopyWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, row := range heldDocumentWaits {
		t.Run(row.name, func(t *testing.T) {
			site := row.ready(t)
			err, samples := storetest.HoldPastTries(t, site.database, 0, storetest.HeldKey(site.key).Writing(site.table), func() error {
				return site.call(context.Background())
			})
			samples.RequireOutside(t, site.key.Session)
			if err != nil {
				t.Fatalf("the call once its lock was given back: %v", err)
			}
			site.wrote(t)
		})
	}
}

// TestQueueAndCopyWaitsWriteInATransactionOfTheirOwn holds each site's lock in another session
// until a sample of pg_locks sees the call wait for it, and holds back the call's write of its
// table until a sample sees it ask for that table (storetest.ContendedWrite). The call succeeds,
// and no virtualtransaction of its waiting lock request is one its write ran in.
func TestQueueAndCopyWaitsWriteInATransactionOfTheirOwn(t *testing.T) {
	t.Parallel()
	for _, row := range heldDocumentWaits {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			site := row.ready(t)
			err, transactions := storetest.ContendedWrite(t, site.database, storetest.HeldKey(site.key).Writing(site.table), func() error {
				return site.call(context.Background())
			})
			transactions.RequireSeparate(t)
			if err != nil {
				t.Fatalf("the contended call: %v", err)
			}
			site.wrote(t)
		})
	}
}

// TestAQueueOrCopyWaitWhoseContextEndsLeavesNoLock ends the call's context while it waits on its
// hold's statement behind another session's hold of the lock. The call answers its context's end
// having written nothing; no backend but the holder holds or waits for a lock of the key's
// namespace, or for a key of one argument the key itself (heldKeyRequests), and the call's pool
// has every connection back. Once the holder lets go the same call writes what it writes.
func TestAQueueOrCopyWaitWhoseContextEndsLeavesNoLock(t *testing.T) {
	t.Parallel()
	for _, row := range heldDocumentWaits {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			site := row.ready(t)
			ctx := context.Background()
			holder, err := site.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, site.key.Xact, site.key.Args...); err != nil {
				t.Fatalf("hold %s: %v", site.key.What, err)
			}
			holderPID := holder.Conn().PgConn().PID()
			acquired := site.pool.Stat().AcquiredConns()
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- site.call(waiting) }()
			waiter := storetest.WaitForStatementBehind(t, site.database, holder, site.key.Session)
			cancel()
			if err := testwait.Receive(t, "the call whose context ended to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the call whose context ended while backend %d waited answered %v, want its context's cancellation", waiter, err)
			}
			testwait.Until(t, fmt.Sprintf("no request of a %s lock but holder %d's, and the call's pool back at %d acquired connections", site.key.What, holderPID, acquired), func() (string, bool) {
				requests, conns := heldKeyRequests(t, site.database, site.key, holderPID), site.pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d lock requests, %d acquired connections", requests, conns), requests == 0 && conns == acquired
			})
			site.untouched(t)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release %s: %v", site.key.What, err)
			}
			if err := site.call(ctx); err != nil {
				t.Fatalf("the call once the holder let go: %v", err)
			}
			site.wrote(t)
		})
	}
}

// heldKeyRequests counts the advisory lock requests of database, granted or waiting, of every
// backend but holder and the reading one: for a two-key lock (a first argument of int32), every
// lock of the namespace that argument names; for a lock of one key, the very lock holder holds.
func heldKeyRequests(t *testing.T, database *store.Store, key store.AdvisoryKey, holder uint32) int {
	t.Helper()
	var requests int
	namespace, twoKeys := key.Args[0].(int32)
	var err error
	if twoKeys {
		err = database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and objsubid = 2 and classid::bigint = $1
			  and pid <> $2 and pid <> pg_backend_pid()
			  and database = (select oid from pg_database where datname = current_database())`,
			int64(namespace), int64(holder)).Scan(&requests)
	} else {
		err = database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks l
			where l.locktype = 'advisory' and l.pid <> $1 and l.pid <> pg_backend_pid()
			  and exists (
				select 1 from pg_locks h
				where h.pid = $1 and h.locktype = 'advisory' and h.granted and h.database = l.database
				  and h.classid = l.classid and h.objid = l.objid and h.objsubid = l.objsubid)`,
			int64(holder)).Scan(&requests)
	}
	if err != nil {
		t.Fatalf("read the database's %s lock requests: %v", key.What, err)
	}
	return requests
}

// readyHeldAdmission readies a conditional edit's admission (AcquireConditionalEdit) of a document
// on a service whose pool is its own: it writes this process's row of the document's queue,
// queued 1, and its release clears the row.
func readyHeldAdmission(t *testing.T) heldDocumentWait {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	var release func()
	queued := func(t *testing.T) (int, bool) {
		t.Helper()
		var count int
		err := database.Pool.QueryRow(context.Background(), `
			select queued from doc_conditional_edit_queue where artifact_id = $1 and process_id = $2
		`, artifactID, service.ProcessID()).Scan(&count)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read this process's queue row: %v", err)
		}
		return count, true
	}
	return heldDocumentWait{
		database: database,
		pool:     service.store.Pool,
		key:      conditionalEditQueueKey(artifactID),
		table:    "doc_conditional_edit_queue",
		call: func(ctx context.Context) error {
			acquired, err := service.AcquireConditionalEdit(ctx, artifactID)
			release = acquired
			return err
		},
		wrote: func(t *testing.T) {
			if count, present := queued(t); !present || count != 1 {
				t.Fatalf("this process's queue row holds %d (present %t) once admitted, want 1", count, present)
			}
			release()
			if count, present := queued(t); present {
				t.Fatalf("this process's queue row holds %d once its one edit left, want none", count)
			}
		},
		untouched: func(t *testing.T) {
			if count, present := queued(t); present {
				t.Fatalf("an admission that never took the queue lock left this process's row at %d", count)
			}
		},
	}
}

// readyHeldProjectSettlement readies the settlement of a project document (settleRoomWithin) whose
// room edit adds an ask block, an unindexed one, whose reconciliation reads its copies' sources
// under the project's copy lock (copiedAskSources), and, where the edit leaves the block without an
// id, which the settlement's stamp takes the lock before (lockCopiesBeforeStamp). It opens the
// block's ask.
func readyHeldProjectSettlement(t *testing.T, edit func(*pmdoc.Node) *pmdoc.Node) heldDocumentWait {
	t.Helper()
	key := ProjectCopiesKey("DOC")
	database := storetest.Open(t)
	document := createProjectDocument(t, database, "# Notes")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, document, "Context.\n")
	settleCurrentGeneration(t, service, document)
	editLiveTree(t, service, document, edit)
	generation := roomGeneration(t, service, document)
	return heldDocumentWait{
		database: database,
		pool:     database.Pool,
		key:      key,
		table:    "asks",
		call: func(ctx context.Context) error {
			return service.settleRoomWithin(ctx, document, generation, false).err
		},
		wrote: func(t *testing.T) {
			if count := asksOn(t, service, document); count != 1 {
				t.Fatalf("the settled project document holds %d asks, want the one its new block opened", count)
			}
			if owed := copyOwed(t, service, document); owed != 0 {
				t.Fatalf("the settled project document owes %d settlements, want none", owed)
			}
		},
		untouched: func(t *testing.T) {
			if count := asksOn(t, service, document); count != 0 {
				t.Fatalf("a settlement that never took its held lock opened %d asks", count)
			}
			if owed := copyOwed(t, service, document); owed != 1 {
				t.Fatalf("the project document owes %d settlements after a settlement that wrote nothing, want 1", owed)
			}
		},
	}
}

// readyHeldCarrySettlement readies the settlement (settleRoomWithin) of a document of DOC-1 that
// alice approved and whose ask block she then answered (answerBlockAs): the version it writes
// changes only the block's server-owned attributes, so it carries her approval, judged under the
// lock of the list of terms of heldTermsRoot (heldTermsGate). That lock is the last step of the
// settlement's hold (settlementHold, Service.carryHold), and the transaction tries it before it
// reads or writes anything of the room (tryCarry). Where moved, the first attempt holds another
// root's list, finds the root's own held by its try, rolls back having written nothing and waits
// for the root's lock holding nothing (waitForCarry, waitForCarryHold); the attempt after it holds
// that lock before it begins. The protected write is the carried review (artifact_reviews). The
// settlement runs on a store of one connection of its own, so its wait and its write are on one
// backend.
func readyHeldCarrySettlement(t *testing.T, moved bool) heldDocumentWait {
	t.Helper()
	database := storetest.Open(t)
	document := createDocument(t, database, regionSpec)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, document, regionSpec)
	settleCurrentGeneration(t, service, document)
	approved := latestVersionNumber(t, service, document)
	approveStoredVersion(t, database, document, approved, "alice")
	answerBlockAs(t, service, document, "region", "alice", []string{"East"})
	service.SetFormGate(heldTermsGate(heldTermsRoot, moved))
	generation := roomGeneration(t, service, document)
	runner := storetest.SingleConnection(t, database)
	service.store = runner
	return heldDocumentWait{
		database: database,
		pool:     runner.Pool,
		key:      heldTermsKey(heldTermsRoot),
		table:    "artifact_reviews",
		call: func(ctx context.Context) error {
			return service.settleRoomWithin(ctx, document, generation, false).err
		},
		wrote: func(t *testing.T) {
			if latest := latestVersionNumber(t, service, document); latest != approved+1 {
				t.Fatalf("the settled document is at version %d, want version %d, the one its answer wrote", latest, approved+1)
			}
			if reviews, approvals := carriedReviews(t, database, document); reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version %d carried to version %d", reviews, approvals, approved, approved+1)
			}
		},
		untouched: func(t *testing.T) {
			if latest := latestVersionNumber(t, service, document); latest != approved {
				t.Fatalf("a settlement that never took the lock of the list of terms left version %d, want version %d", latest, approved)
			}
			if reviews, approvals := carriedReviews(t, database, document); reviews != 1 || approvals != 0 {
				t.Fatalf("a settlement that never took the lock of the list of terms left reviews = %d, artifact.approved events = %d; want alice's approval alone", reviews, approvals)
			}
		},
	}
}

// readyHeldRestoreCarry readies the decisions step's restore of DOC-1 (RestoreAndConvert,
// restoreIssue) whose spec alice approved holding an answered ask that an agent then removed: the
// restore returns the ask under the Decisions heading it adds and carries her approval to its
// version, judged under the lock of the list of terms of heldTermsRoot (heldTermsGate). The
// restore holds that lock before its transaction begins, the last step of each document's live
// write (LiveWriteReservation.Steps). Where moved, the first attempt holds another root's list,
// its carry finds the root's own held (WithCarryTry), the attempt rolls back with its ledger and
// reservations, and the restore waits for the root's lock holding nothing (waitForBusyCarry)
// before it restores again. The step and the document service run on one store of one connection,
// so the wait and the write are on one backend. The protected write is the carried review
// (artifact_reviews).
func readyHeldRestoreCarry(t *testing.T, moved bool) heldDocumentWait {
	t.Helper()
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n\n"
	const block = ":::ask{#q-h urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	issue := newRestoreIssue(t, head+block)
	issue.answer(issue.spec, "q-h", "The base release.")
	issue.approveLatest(issue.spec)
	issue.replace(issue.spec, head)
	before := latestVersionNumber(t, issue.service, issue.spec)
	reviews, _ := carriedReviews(t, issue.database, issue.spec)
	issue.service.SetFormGate(heldTermsGate(heldTermsRoot, moved))
	runner := storetest.SingleConnection(t, issue.database)
	issue.service.store = runner
	step := NewDecisionStep(runner, "", nil)
	step.UseDocuments(issue.service)
	return heldDocumentWait{
		database: issue.database,
		pool:     runner.Pool,
		key:      heldTermsKey(heldTermsRoot),
		table:    "artifact_reviews",
		call: func(ctx context.Context) error {
			pass, err := step.RestoreAndConvert(ctx, "DOC", false, false)
			switch {
			case err != nil:
				return err
			case len(pass.Failed) > 0:
				return fmt.Errorf("the restore of %s failed: %w", pass.Failed[0].Issue, pass.Failed[0].Err)
			case len(pass.Done) != 1 || len(pass.Done[0].Restored) != 1 || pass.Done[0].SpecApproval != "carried":
				return fmt.Errorf("the restore did %+v, want the ask restored and alice's approval carried", pass)
			}
			return nil
		},
		wrote: func(t *testing.T) {
			if latest := latestVersionNumber(t, issue.service, issue.spec); latest <= before {
				t.Fatalf("the restored spec is at version %d, want a version past %d", latest, before)
			}
			if carried, _ := carriedReviews(t, issue.database, issue.spec); carried != reviews+1 {
				t.Fatalf("the spec holds %d reviews after the restore, want %d: alice's approval carried to the restore's version", carried, reviews+1)
			}
		},
		untouched: func(t *testing.T) {
			if latest := latestVersionNumber(t, issue.service, issue.spec); latest != before {
				t.Fatalf("a restore that never took the lock of the list of terms left the spec at version %d, want %d", latest, before)
			}
			if carried, _ := carriedReviews(t, issue.database, issue.spec); carried != reviews {
				t.Fatalf("a restore that never took the lock of the list of terms left %d reviews, want %d", carried, reviews)
			}
		},
	}
}

// readyHeldRestoration readies the boot's restoration (RestoreDecidedWordings) of an answered ask
// on a project document whose row a task of an earlier release reworded after the answer
// (rewordAsAnEarlierRelease), its document owing nothing: it restores the question the answer was
// given on and marks the document owed.
func readyHeldRestoration(t *testing.T) heldDocumentWait {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	original := createProjectDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	answer, _ := decidedShip("answered")
	if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
		t.Fatal(err)
	}
	source := blockAskOn(t, service, original, "ship")
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
	})
	rewordAsAnEarlierRelease(t, service, original, source)
	waitForLandedAppends(t, service, original)
	if _, err := database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, original); err != nil {
		t.Fatalf("settle the document as the earlier release did: %v", err)
	}
	return heldDocumentWait{
		database: database,
		pool:     database.Pool,
		key:      ProjectCopiesKey("DOC"),
		table:    "asks",
		call: func(ctx context.Context) error {
			restored, copies, err := service.RestoreDecidedWordings(ctx)
			if err == nil && (restored != 1 || copies != 0) {
				err = fmt.Errorf("the restoration restored %d asks and marked %d copies owed, want the one ask and no copy", restored, copies)
			}
			return err
		},
		wrote: func(t *testing.T) {
			if question := blockAskOn(t, service, original, "ship").Question; question != "Ship on Monday?" {
				t.Fatalf("the restored ask asks %q, want the question it was answered on", question)
			}
			if owed := copyOwed(t, service, original); owed != 1 {
				t.Fatalf("the restored ask's document owes %d settlements, want the one the restoration marked", owed)
			}
		},
		untouched: func(t *testing.T) {
			if question := blockAskOn(t, service, original, "ship").Question; question != "Ship on Tuesday?" {
				t.Fatalf("a restoration that never took the copy lock left the ask asking %q, want the rewording", question)
			}
			if owed := copyOwed(t, service, original); owed != 0 {
				t.Fatalf("a restoration that never took the copy lock marked the document owed %d times", owed)
			}
		},
	}
}

// A settlement during Shutdown waits behind no writer: one whose project's copy lock another
// transaction holds tries the lock in its transaction (lockProjectCopies under withCopyTries),
// finds it held and leaves the document to resume (waitForCopies), sending no statement that waits
// for the lock, inside its transaction or before it. The service runs on a held fake clock, so
// Shutdown's drain budget never ends the settlement: a settlement that waited for the lock would
// keep Shutdown from returning until the test's context ends. What it leaves is a debt, not a
// loss: once the holder lets go, a fresh service on the same database, as the next process's boot
// is, resumes the document (resumeOwedSettlements), and that settlement opens the new block's ask
// and writes the version the shutdown left unwritten.
func TestAShutdownsSettlementWhoseCopyLockIsHeldLeavesTheDocumentToResume(t *testing.T) {
	t.Parallel()
	shutdownBehindHeldLock(t, heldShutdownLock{
		key: ProjectCopiesKey("DOC"), gate: formKept,
		try: projectCopiesTry, waits: []string{projectCopiesLock, projectCopiesHold},
	})
}

// TestAShutdownsSettlementWhoseFormLockIsHeldLeavesTheDocumentToResume is
// TestAShutdownsSettlementWhoseCopyLockIsHeldLeavesTheDocumentToResume for the lock of the list of
// terms the settlement's carry is judged against (heldTermsGate): Shutdown ends the settlement's
// hold at the owner, so the transaction tries that lock before it writes anything into the room
// (tryCarry), finds it held and leaves the document to resume (waitForCarry), failing no room.
func TestAShutdownsSettlementWhoseFormLockIsHeldLeavesTheDocumentToResume(t *testing.T) {
	t.Parallel()
	key := heldTermsKey(heldTermsRoot)
	shutdownBehindHeldLock(t, heldShutdownLock{
		key: key, gate: heldTermsGate(heldTermsRoot, false),
		try: heldTermsTry, waits: []string{key.Xact, key.Session},
	})
}

// heldShutdownLock is a lock a shutdown's settlement meets held (shutdownBehindHeldLock): key, the
// lock; gate, the form gate of the services that settle; try, the statement that takes it inside a
// transaction without waiting; and waits, its spellings that wait.
type heldShutdownLock struct {
	key   store.AdvisoryKey
	gate  FormGate
	try   string
	waits []string
}

// shutdownBehindHeldLock shuts a service down while another transaction holds lock and the
// service's project document owes the settlement of a new ask block, then resumes that settlement
// on a fresh service once the holder has let go.
func shutdownBehindHeldLock(t *testing.T, lock heldShutdownLock) {
	t.Helper()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	observer := storetest.SecondProcess(t, database)
	document := createProjectDocument(t, database, "# Notes")
	service := newShutdownTestServiceOn(t, traced, nil, clocktest.Held(), nil)
	service.SetFormGate(lock.gate)
	seedServiceText(t, service, document, "Context.\n")
	settleCurrentGeneration(t, service, document)
	editLiveTree(t, service, document, appendBlocks(t, heldRegionBlock))
	waitForSettlementOwed(t, service, document)
	waitForLandedAppends(t, service, document)
	versioned, _, _ := latestDocumentVersion(t, observer, document)

	ctx := context.Background()
	key := lock.key
	holder, err := observer.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of %s: %v", key.What, err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("hold %s: %v", key.What, err)
	}
	since := tracer.mark()
	if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
		t.Errorf("Shutdown with %s held elsewhere: %v", key.What, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", key.What, err)
	}
	if tries := lockStatements(tracer, lock.try, key.Args[0], since); tries == 0 {
		t.Errorf("the shutdown's settlement sent no try of %s, so it never met the held lock", key.What)
	}
	waits := 0
	for _, statement := range lock.waits {
		waits += lockStatements(tracer, statement, key.Args[0], since)
	}
	if waits != 0 {
		t.Errorf("the shutdown's settlement sent %d statements that wait for %s, want none", waits, key.What)
	}
	if owed, err := settlementPending(ctx, observer.Pool, document); err != nil || !owed {
		t.Errorf("the document owes no settlement (%v) after a shutdown whose settlement met %s held, want it left to resume", err, key.What)
	}
	if number, _, _ := latestDocumentVersion(t, observer, document); number != versioned {
		t.Errorf("the document's latest version is %d, want %d: the settlement left it", number, versioned)
	}
	if count := asksOn(t, service, document); count != 0 {
		t.Errorf("the shutdown's settlement opened %d asks, want none", count)
	}

	restarted := newTestServiceOn(t, database)
	restarted.SetFormGate(lock.gate)
	if err := restarted.resumeOwedSettlements(ctx, 0); err != nil {
		t.Fatalf("resume the document's owed settlement on a fresh service: %v", err)
	}
	waitFor(t, roomWait(t), "the document the shutdown left to resume to settle on a fresh service", func() bool {
		owed, err := settlementPending(ctx, observer.Pool, document)
		return err == nil && !owed
	})
	if count := asksOn(t, restarted, document); count != 1 {
		t.Errorf("the resumed settlement left %d asks on the document, want the one its new block opened", count)
	}
	if number, markdown, _ := latestDocumentVersion(t, observer, document); number <= versioned || !strings.Contains(markdown, "Which region?") {
		t.Errorf("the document's latest version is %d, reading:\n%s\nwant a version past %d holding the new block", number, markdown, versioned)
	}
}

// lockStatements is how many statements whose text holds statement, a lock's spelling, tracer
// recorded since mark, a pipeline's counted one by one, with first, the lock's first argument (a
// two-key lock's namespace, a one-key lock's key), as their first argument.
func lockStatements(tracer *statementTracer, statement string, first any, since int) int {
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	count := 0
	for _, trip := range tracer.trips[since:] {
		for _, traced := range trip.statements {
			if strings.Contains(traced.sql, statement) && len(traced.args) > 0 && traced.args[0] == first {
				count++
			}
		}
	}
	return count
}

// A legacy row refusal must leave both the transaction and the settlement's room claim before
// the outside wait. Cancellation leaves the ask unopened and the pending row intact.
func TestAHeldSettlementReleasesItsRoomBeforeWaitingForALegacyOwnerRow(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", canceled), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document := createProjectDocument(t, database, "Context.\n")
			service := newTestServiceOn(t, database)
			service.settle = time.Hour
			seedServiceText(t, service, document, "Context.\n")
			settleCurrentGeneration(t, service, document)
			editLiveTree(t, service, document, appendBlocks(t, heldRegionBlock))
			waitForLandedAppends(t, service, document)
			generation := roomGeneration(t, service, document)
			runner := storetest.SingleConnection(t, database)
			service.store = runner
			pid := backendOf(t, runner)
			holder := holdLegacyDocumentOwner(t, database, document, false)
			defer holder.Rollback(context.Background())
			ctx, cancel := context.WithCancel(store.WithTransactionTracking(testwait.Context(t)))
			defer cancel()
			answered := make(chan settleOutcome, 1)
			go func() { answered <- service.settleRoomWithin(ctx, document, generation, false) }()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("settlement returned before its outside row wait: %+v", answer)
			}
			requireNoDocumentClaim(t, service, document)
			requireNoAdvisoryHold(t, database, pid)
			var count int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1`, document).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("the waiting settlement opened %d asks", count)
			}
			if canceled {
				cancel()
				answer := testwait.Receive(t, "the canceled settlement", answered)
				if answer.next != settleOutOfBudget || !errors.Is(answer.err, context.Canceled) {
					t.Fatalf("canceled settlement = %+v, want its context cancellation", answer)
				}
				if owed := copyOwed(t, service, document); owed != 1 {
					t.Fatalf("the canceled settlement left %d pending rows, want 1", owed)
				}
			}
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !canceled {
				if answer := testwait.Receive(t, "the settlement after its row is free", answered); answer.err != nil {
					t.Fatalf("settlement after release: %+v", answer)
				}
				if count := asksOn(t, service, document); count != 1 {
					t.Fatalf("the retried settlement opened %d asks, want 1", count)
				}
				if owed := copyOwed(t, service, document); owed != 0 {
					t.Fatalf("the retried settlement left %d pending rows", owed)
				}
			}
		})
	}
}

// WithPrepared must release its preparation as well as the attempt's ledger and reserved slot
// before waiting for a legacy row. The successful retry uses a new preparation and reservation;
// both success and cancellation preserve the caller's deadline.
func TestAPreparedHeldWriteReleasesEverythingBeforeWaitingForALegacyOwnerRow(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", canceled), func(t *testing.T) {
			t.Parallel()
			service, _, database, document := newPreparedLoadService(t, preparedBase)
			runner := storetest.SingleConnection(t, database)
			service.store = runner
			pid := backendOf(t, runner)
			holder := holdLegacyDocumentOwner(t, database, "DOC-1", true)
			defer holder.Rollback(context.Background())
			ctx, cancel := context.WithCancel(store.WithTransactionTracking(testwait.Context(t)))
			defer cancel()
			deadline, hasDeadline := ctx.Deadline()
			var preparations []*Preparation
			answered := make(chan error, 1)
			go func() {
				answered <- service.WithPrepared(ctx, []string{document}, func(attempt context.Context) error {
					gotDeadline, gotHasDeadline := attempt.Deadline()
					if gotHasDeadline != hasDeadline || gotDeadline != deadline {
						return fmt.Errorf("the held retry changed the caller's deadline")
					}
					prepared, _ := attempt.Value(preparationContextKey{}).(*Preparation)
					preparations = append(preparations, prepared)
					_, err := reservedEdit(attempt, service, document, preparedEdit)
					return err
				})
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("prepared write returned before its outside row wait: %v", answer)
			}
			requirePreparedAdmissionReleased(t, service)
			requireNoDocumentClaim(t, service, document)
			requireNoAdvisoryHold(t, database, pid)
			if canceled {
				cancel()
			} else if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "the prepared write after its row wait", answered)
			if canceled {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled prepared write = %v, want context cancellation", err)
				}
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatalf("prepared write after release: %v", err)
			}
			if len(preparations) == 0 || preparations[0] == nil || preparations[0].active {
				t.Fatalf("the first attempt's preparation was not released")
			}
			if !canceled && (len(preparations) < 2 || preparations[0] == preparations[len(preparations)-1]) {
				t.Fatalf("the successful retry did not create a fresh preparation")
			}
			if text := preparedEditText(t, service, document); strings.Contains(text, "Charlie") == canceled {
				t.Fatalf("cancel=%t: the document reads %q", canceled, text)
			}
			requirePreparedAdmissionReleased(t, service)
		})
	}
}

// holdLegacyDocumentOwner registers a row-locking build and holds the owner's row for share,
// without its advisory lock, as that build's Inbox can do.
func holdLegacyDocumentOwner(t *testing.T, database *store.Store, id string, issue bool) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'row-locking-build', $1, $2, now() + interval '1 hour', 0)
	`, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	statement := `select 1 from artifacts where id = $1 for share`
	if issue {
		statement = `select 1 from issues where key = $1 for share`
	}
	var found int
	if err := tx.QueryRow(ctx, statement, id).Scan(&found); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	return tx
}

func requireNoDocumentClaim(t *testing.T, service *Service, document string) {
	t.Helper()
	state := service.lockState(document)
	settling, writer := state.settling, state.liveWriter != nil
	service.unlockState(document, state)
	if settling != 0 || writer {
		t.Fatalf("the outside row wait kept document resources: settling=%d writer=%t", settling, writer)
	}
}

func requireNoAdvisoryHold(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks where pid = $1 and locktype = 'advisory'
	`, pid).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("the outside row waiter backend %d still holds %d advisory locks", pid, count)
	}
}

// Beside an earlier build, which serialises an owner's writers on the owner's row (protocol 0),
// the owner call of a held transaction of this service only tries that row: where that build's
// writer holds it, the attempt rolls back, gives back everything it reserved, waits for the row
// with no transaction open and is made again under the caller's own context and deadline
// (store.RetryHeld; a settlement's settleRoomWithin, through store.BusyOf). Each pass of this
// service that takes an owner lock is readied below as a legacyOwnerPass, on a store of one
// connection of its own, so its wait and its write are on one backend, and two tests drive it: with
// the row held by that build's writer past storetest.HeldWaitSpan, and with the pass's context
// ended while it waits. The same passes under this build's owner lock are
// TestThePassesWaitForTheirDocumentOwnerOutsideTheirTransactions's and
// TestUndrivenDocumentWaitsStayOutsideTheirTransactions's rows.

// legacyOwnerPass is one pass readied to run against its owner's held row.
type legacyOwnerPass struct {
	// database is the store the holder runs on; runner is the store of one connection the pass
	// runs on.
	database, runner *store.Store
	// owner is the owner the pass locks first, whose row the holder holds.
	owner store.Owner
	// run runs the pass once under ctx and answers an error where it did not write what it writes.
	run func(ctx context.Context) error
	// wrote reports whether what the pass writes is in the database.
	wrote func(t *testing.T) bool
}

// legacyOwnerPasses are the passes, each readied on a database of its own.
var legacyOwnerPasses = []struct {
	name  string
	ready func(t *testing.T) legacyOwnerPass
}{
	{"settlement/settleRoomWithin", readyLegacySettlement},
	{"edit-notices/sendEditNotice", readyLegacyEditNotice},
	{"reference-excerpts/recordReconciledExcerpts", readyLegacyExcerptRecord},
	{"decisions-step/catchUpAsk", readyLegacyAskCatchUp},
	{"live-write/WithPrepared", readyLegacyPreparedEdit},
}

// TestEachPassWaitsForALegacyOwnerRowOutsideItsTransaction publishes an earlier build and holds the
// pass's owner's row as that build's writer does (`for no key update`, storetest.HeldOwnerRow) in
// another session for storetest.HeldWaitSpan once the pass's backend queues behind it. The pass
// waits on the row's statement with no transaction of its own older than
// storetest.HeldWaitTransactionBound, its wait and its write after the release run in different
// virtualtransactions (the write's holding the owner's lock), and it writes what it writes.
func TestEachPassWaitsForALegacyOwnerRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, row := range legacyOwnerPasses {
		t.Run(row.name, func(t *testing.T) {
			pass := row.ready(t)
			publishEarlierBuild(t, pass.database)
			statement := legacyOwnerRowStatement(t, pass.owner)
			lock := storetest.HeldOwnerRow(t, pass.database, pass.owner, statement)
			err, samples := storetest.HoldPastTries(t, pass.database, backendOf(t, pass.runner), lock, func() error {
				return pass.run(store.WithTransactionTracking(context.Background()))
			})
			samples.RequireOutside(t, statement)
			if err != nil {
				t.Fatalf("the pass once the row was given back: %v", err)
			}
			if !pass.wrote(t) {
				t.Fatal("the pass answered nil once the row was given back but what it writes is not in the database")
			}
		})
	}
}

// TestAPassWhoseLegacyOwnerRowWaitIsCancelledLeavesNothingBehind publishes an earlier build, holds
// the pass's owner's row as that build's writer does, and ends the pass's context once its backend
// waits for the row. The pass answers its context's end; no backend waits behind the holder, none
// holds the owner's lock, the pass's store has its connection back, and nothing is written. Once
// the row is given back the same pass writes what it writes.
func TestAPassWhoseLegacyOwnerRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, row := range legacyOwnerPasses {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pass := row.ready(t)
			publishEarlierBuild(t, pass.database)
			statement := legacyOwnerRowStatement(t, pass.owner)
			ctx := context.Background()
			holder, err := pass.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, statement, []string{pass.owner.Key}); err != nil {
				t.Fatalf("hold the row of %s as an earlier build's writer does: %v", pass.owner.LockKey(), err)
			}
			waiting, cancel := context.WithCancel(store.WithTransactionTracking(ctx))
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- pass.run(waiting) }()
			storetest.WaitForStatementBehind(t, pass.database, holder, statement)
			cancel()
			if err := testwait.Receive(t, "the cancelled pass", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the pass cancelled while it waited for the row answered %v, want its context's end", err)
			}
			testwait.Until(t, "nothing of the cancelled pass to remain", func() (string, bool) {
				waiters, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				var held int
				if err := pass.database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
					  and classid = ($1::int::bigint & 4294967295)::oid and objid = (hashtext($2::text)::bigint & 4294967295)::oid and objsubid = 2`,
					store.OwnerLockNamespace, pass.owner.LockKey()).Scan(&held); err != nil {
					t.Fatal(err)
				}
				conns := pass.runner.Pool.Stat().AcquiredConns()
				return fmt.Sprintf("waiting behind the row %d, holding %s's lock %d, connections out %d", waiters, pass.owner.LockKey(), held, conns),
					waiters == 0 && held == 0 && conns == 0
			})
			if pass.wrote(t) {
				t.Fatal("the cancelled pass wrote what it writes")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := pass.run(store.WithTransactionTracking(ctx)); err != nil {
				t.Fatalf("the pass once the row is given back: %v", err)
			}
			if !pass.wrote(t) {
				t.Fatal("the pass answered nil once the row was given back but what it writes is not in the database")
			}
		})
	}
}

// publishEarlierBuild publishes a dashboard build as a build before the owner lock protocol
// publishes one (a dashboard_builds row of its own), which stamps that build's arrival mark, so every
// owner lock reads an earlier build in the fleet for the mark's window. It registers no process.
func publishEarlierBuild(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into dashboard_builds (build, entry) values ($1, '')`, "earlier-"+t.Name()); err != nil {
		t.Fatalf("publish as an earlier build: %v", err)
	}
}

// legacyOwnerRowStatement is the row lock a writer of owner takes beside an earlier build, `for no
// key update`, as owner's kind spells it: the statement a wait for that row runs while it waits,
// outside its transaction (store.WaitForOwnerRows) and, in a build that waits inside, in its owner
// call.
func legacyOwnerRowStatement(t *testing.T, owner store.Owner) string {
	t.Helper()
	switch owner.Kind {
	case store.OwnerIssue:
		return `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`
	case store.OwnerArtifact:
		return `select id::text from artifacts where id = any($1::uuid[]) order by id for no key update`
	case store.OwnerProject:
		return `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`
	}
	t.Fatalf("owner %s has no row", owner.LockKey())
	return ""
}

// readyLegacySettlement is the settlement (settleRoomWithin) of a document of DOC-1 that a
// connected peer edited, which locks the issue's owner first (lockArtifactOwner) and writes a
// version.
func readyLegacySettlement(t *testing.T) legacyOwnerPass {
	t.Helper()
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, id, "First.\n")
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlocks(t, "The edit the held settlement saves.\n"))
	waitForLandedAppends(t, service, id)
	before := latestVersionNumber(t, service, id)
	generation := roomGeneration(t, service, id)
	runner := storetest.SingleConnection(t, database)
	service.store = runner
	return legacyOwnerPass{
		database: database,
		runner:   runner,
		owner:    store.IssueOwner("DOC-1"),
		run: func(ctx context.Context) error {
			return service.settleRoomWithin(ctx, id, generation, false).err
		},
		wrote: func(t *testing.T) bool {
			return latestVersionNumber(t, service, id) > before
		},
	}
}

// readyLegacyEditNotice is the edit notice sweep's send (sendEditNotice) of a project document's
// due notice, which locks the document's own owner first and appends its artifact.human_edited.
func readyLegacyEditNotice(t *testing.T) legacyOwnerPass {
	t.Helper()
	service, _ := newTestService(t)
	database := service.store
	document := createProjectDocument(t, database, "First.")
	addPersonsVersion(t, database, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	runner := storetest.SingleConnection(t, database)
	service.store = runner
	return legacyOwnerPass{
		database: database,
		runner:   runner,
		owner:    store.ArtifactOwner(document),
		run: func(ctx context.Context) error {
			sent, err := service.sendEditNotice(ctx, document)
			if err == nil && !sent {
				err = errors.New("the edit notice sweep sent no notice")
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			return len(humanEdits(t, database, document)) == 1
		},
	}
}

// readyLegacyExcerptRecord is the reference excerpt reconciliation's record
// (recordReconciledExcerpts) of a document of CORE-1 whose mention owes an excerpt, which locks the
// issue's owner first.
func readyLegacyExcerptRecord(t *testing.T) legacyOwnerPass {
	t.Helper()
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "waited-excerpts", "Version one mentions dispatch://CORE-10.\n", "")
	settle(t, database, id)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-10')
	`, id); err != nil {
		t.Fatalf("owe the document's mention an excerpt: %v", err)
	}
	runner := storetest.SingleConnection(t, database)
	service.store = runner
	return legacyOwnerPass{
		database: database,
		runner:   runner,
		owner:    store.IssueOwner("CORE-1"),
		run: func(ctx context.Context) error {
			documents, _, err := service.ReconcileReferenceExcerpts(ctx)
			if err == nil && documents != 1 {
				err = fmt.Errorf("the reconciliation recorded %d documents, want the one owed", documents)
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			freshness := excerptFreshnessOf(t, database, id)
			return freshness != nil && *freshness == 1
		},
	}
}

// readyLegacyAskCatchUp is the decisions step's catch-up (catchUp, catchUpAsk) of an ask the
// release before answered, which locks the ask's issue's owner first and states the answer on the
// ask's node. A catch-up that fails on an ask logs it and answers failed, so a failed pass answers
// its context's end where that ended.
func readyLegacyAskCatchUp(t *testing.T) legacyOwnerPass {
	t.Helper()
	database := storetest.Open(t)
	ask, issue := seedCatchUpAsk(t, database, "HELD")
	answered := answerAsThePreviousBuild(t, database, issue, ask, "Ship")
	runner := storetest.SingleConnection(t, database)
	step := NewDecisionStep(runner, catchUpCommit, nil)
	return legacyOwnerPass{
		database: database,
		runner:   runner,
		owner:    store.IssueOwner(issue),
		run: func(ctx context.Context) error {
			failed, err := step.catchUp(ctx)
			if err == nil && failed {
				if err = ctx.Err(); err == nil {
					err = errors.New("the catch-up failed on an ask")
				}
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			state, event := newestAnswerState(t, database, ask)
			return state == asks.StateAnswered && event == answered
		},
	}
}

// readyLegacyPreparedEdit is a live edit of a document of DOC-1 that no room holds, made through a
// preparation (WithPrepared) as the API's prepared writes make it, holding the issue's owner, the
// flush, the writer slot and the room before its transaction begins (reservedEdit).
func readyLegacyPreparedEdit(t *testing.T) legacyOwnerPass {
	t.Helper()
	service, _, database, document := newPreparedLoadService(t, preparedBase)
	runner := storetest.SingleConnection(t, database)
	service.store = runner
	return legacyOwnerPass{
		database: database,
		runner:   runner,
		owner:    store.IssueOwner("DOC-1"),
		run: func(ctx context.Context) error {
			return service.WithPrepared(ctx, []string{document}, func(attempt context.Context) error {
				_, err := reservedEdit(attempt, service, document, preparedEdit)
				return err
			})
		},
		wrote: func(t *testing.T) bool {
			return strings.Contains(preparedEditText(t, service, document), "Charlie")
		},
	}
}

// preparedEditText is the text of document as the service reads it (Service.Text): a live edit
// commits its update to the document's stored history, and its version waits for a settlement,
// which the prepared load service stages past the test (stagedAhead).
func preparedEditText(t *testing.T, service *Service, document string) string {
	t.Helper()
	text, err := service.Text(context.Background(), document)
	if err != nil {
		t.Fatalf("read the document's text: %v", err)
	}
	return text
}

// The restoration can outlive several changes to the projects its first read names. Each stale
// attempt must roll back before it reads fresh holds, with no three-attempt terminal refusal.
func TestARestorationReadsFreshCopyHoldsWhenProjectsKeepChanging(t *testing.T) {
	t.Parallel()
	site := readyHeldRestoration(t)
	projects := []string{"MOVEDA", "MOVEDB", "MOVEDC", "MOVEDD"}
	if _, err := site.database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee)
		select key, key, 'alice' from unnest($1::text[]) as key
	`, projects); err != nil {
		t.Fatal(err)
	}
	var document string
	if err := site.database.Pool.QueryRow(context.Background(), `
		select block_artifact_id::text from asks where block_id = 'ship'
	`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	trace := &restorationProjectMoves{pool: site.pool, document: document, projects: projects}
	site.database.Pool = storetest.Traced(t, site.pool, trace, nil)
	if err := site.call(testwait.Context(t)); err != nil {
		t.Fatalf("restore after repeated project changes: %v", err)
	}
	if trace.err != nil {
		t.Fatalf("move a document between the restoration's reads: %v", trace.err)
	}
	if trace.reads != len(projects)+1 {
		t.Fatalf("restoration made %d project reads, want %d for four stale holds and one successful attempt", trace.reads, len(projects)+1)
	}
	site.wrote(t)
}

// restorationProjectMoves moves the real artifact row after each of the first four pool reads of
// its restoration's projects, before the corresponding transaction reads that same row.
type restorationProjectMoves struct {
	pool     *store.Pool
	document string
	projects []string
	reads    int
	err      error
}

type restorationProjectsRead struct{}

func (m *restorationProjectMoves) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == decidedWordingProjects {
		return context.WithValue(ctx, restorationProjectsRead{}, true)
	}
	return ctx
}

func (m *restorationProjectMoves) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if reading, _ := ctx.Value(restorationProjectsRead{}).(bool); !reading {
		return
	}
	m.reads++
	if m.reads <= len(m.projects) && m.err == nil {
		_, m.err = m.pool.Exec(context.Background(), `update artifacts set project_key = $2 where id = $1`, m.document, m.projects[m.reads-1])
	}
}
