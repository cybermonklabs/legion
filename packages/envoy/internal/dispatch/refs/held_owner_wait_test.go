package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// heldPass is one drain or pass whose transactions take an owner lock first: the owner it takes,
// and, once prepare has seeded its database, the pass run once (an error where it wrote other
// than what it must) and whether what it writes is in the database (nil where no read tells).
type heldPass struct {
	name    string
	owner   store.Owner
	prepare func(t *testing.T, database *store.Store) (run func(context.Context) error, wrote func(*testing.T) bool)
}

// The drains of the serving process that re-index one comment, ask or issue message under its
// owner's lock - the forms queue's and the whole grammar's (ReindexOwed), a document scope's
// (ReindexScopeSource) and the block index's (IndexOwedItemBlocks) - wait for that lock before
// their transaction begins (BeginUnderSourceOwner). Each holds the comment's owner, the issue
// CORE-1.
var heldDrains = []heldPass{
	{name: "forms-queue/ReindexOwed", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
		listed, err := ListOwed(context.Background(), database.Pool, RefsFormsOwed, 10)
		if err != nil || len(listed) != 1 || listed[0].ID != comment {
			t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
		}
		run := func(ctx context.Context) error {
			indexed, err := ReindexOwed(ctx, database.Pool, listed[0], testOrigins)
			if err == nil && !indexed {
				err = errors.New("the forms queue's drain indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			return slices.Equal(edgesFrom(t, database.Pool, "comment", comment), []string{"issue CORE-1"}) && len(formsOwed(t, database.Pool)) == 0
		}
	}},
	{name: "scope/ReindexScopeSource", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "See #q1.")
		run := func(ctx context.Context) error {
			indexed, err := ReindexScopeSource(ctx, database.Pool, "comment", comment, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the scope drain re-indexed nothing, want the comment")
			}
			return err
		}
		return run, nil
	}},
	{name: "block-index/IndexOwedItemBlocks", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "First paragraph cites dispatch://CORE-1.")
		run := func(ctx context.Context) error {
			indexed, err := IndexOwedItemBlocks(ctx, database.Pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the block index's drain indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			t.Helper()
			var revision int
			var owedAt *time.Time
			err := database.Pool.QueryRow(context.Background(), `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("read the comment's block state: %v", err)
			}
			return err == nil && revision == 1 && owedAt == nil
		}
	}},
}

// The passes that take an owner lock first in each of their transactions - rebuild-refs' re-index
// of one source (replaceInTx) and one batch of the excerpt reconciliation's marking
// (markStaleExcerptsBatch) - wait for those owners before the transaction begins.
var heldPasses = []heldPass{
	{name: "rebuild-refs/replaceInTx", owner: store.IssueOwner("CORE-1"), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
		run := func(ctx context.Context) error {
			indexed, err := replaceInTx(ctx, database.Pool, "comment", comment, testOrigins)
			if err == nil && !indexed {
				err = errors.New("the rebuild's re-index indexed nothing, want the comment")
			}
			return err
		}
		return run, func(t *testing.T) bool {
			return slices.Equal(edgesFrom(t, database.Pool, "comment", comment), []string{"issue CORE-1"})
		}
	}},
	{name: "excerpt-marking/markStaleExcerptsBatch", owner: markedHeldDocument.owner(), prepare: func(t *testing.T, database *store.Store) (func(context.Context) error, func(*testing.T) bool) {
		createMarkingProject(t, database)
		writeMarkedDocuments(t, database, markedHeldDocument)
		run := func(ctx context.Context) error {
			owed, err := MarkStaleExcerpts(ctx, database.Pool)
			if err == nil && owed != 1 {
				err = fmt.Errorf("the marking owed %d mentions, want the document's one stale mention", owed)
			}
			return err
		}
		return run, func(t *testing.T) bool { return len(owedMentions(t, database.Pool)) == 1 }
	}},
}

// markedHeldDocument is the excerpt marking's document of the held-wait rows: an issue's document
// one of whose mentions is cut at a version before its latest.
var markedHeldDocument = markedDocument{id: markedID(1), issue: "CORE-50", state: excerptState{latest: 2, rows: []excerptRow{cutRow(1, "CORE-9")}}}

// TestTheOwedDrainsWaitForTheSourceOwnerOutsideTheirTransactions drives each drain (heldDrains)
// under each owner lock protocol (requireHeldPassOutside).
func TestTheOwedDrainsWaitForTheSourceOwnerOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a
	// wall-clock bound the parallel tests' load could make a correct drain miss.
	for _, protocol := range heldOwnerProtocols {
		for _, pass := range heldDrains {
			t.Run(protocol.name+"/"+pass.name, func(t *testing.T) { requireHeldPassOutside(t, protocol, pass) })
		}
	}
}

// TestTheRebuildAndTheExcerptMarkingWaitForTheirOwnersOutsideTheirTransactions drives each pass
// (heldPasses) under each owner lock protocol (requireHeldPassOutside).
func TestTheRebuildAndTheExcerptMarkingWaitForTheirOwnersOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, protocol := range heldOwnerProtocols {
		for _, pass := range heldPasses {
			t.Run(protocol.name+"/"+pass.name, func(t *testing.T) { requireHeldPassOutside(t, protocol, pass) })
		}
	}
}

// requireHeldPassOutside holds pass's owner under protocol in another session for
// storetest.HeldWaitSpan once the pass's backend queues behind it: this build's owner lock, or,
// beside an earlier build, that build's writer's hold of the owner's row, which the pass's own
// owner call only tries, so its attempt rolls back and waits for the row outside any transaction
// (store.RetryHeld). It requires the wait to be on the hold's statement with no transaction older
// than storetest.HeldWaitTransactionBound, the wait and the pass's write after the release in
// different virtualtransactions, and the pass, let in by the release, to write. The pass runs
// under a tracked context, as its entry point's does.
func requireHeldPassOutside(t *testing.T, protocol heldOwnerProtocol, pass heldPass) {
	t.Helper()
	database := storetest.Open(t)
	run, wrote := pass.prepare(t, database)
	lock := protocol.lock(t, database, pass.owner)
	got, samples := storetest.HoldPastTries(t, database, 0, lock, func() error {
		return run(poolguard.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the pass after the hold: %v", got)
	}
	if wrote != nil && !wrote(t) {
		t.Fatal("the pass answered nil but what it writes is not in the database")
	}
}

// TestADrainOrPassWhoseRowWaitIsCancelledLeavesNothingBehind: beside an earlier build whose writer
// holds the owner's row, each drain and pass whose context ends while it waits for that row outside
// its transaction answers that end, leaves no backend waiting and no advisory lock held, and wrote
// nothing; once the row is given back the same drain or pass writes all it must.
func TestADrainOrPassWhoseRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, pass := range slices.Concat(heldDrains, heldPasses) {
		t.Run(pass.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			run, wrote := pass.prepare(t, database)
			requireCancelledRowWaitLeavesNothing(t, database, pass.owner, run, wrote)
		})
	}
}

// heldOwnerProtocol is one owner lock protocol a held wait is driven under: protocol 1, this
// build's owner lock, and protocol 0, an earlier build's, which serialises an owner's writers on
// the owner's row.
type heldOwnerProtocol struct {
	name   string
	legacy bool
}

var heldOwnerProtocols = []heldOwnerProtocol{{"protocol-1", false}, {"protocol-0", true}}

// lock is the lock a held wait's holder takes over owner under p: this build's owner lock
// (storetest.HeldOwner), or, with a live process of an earlier build registered
// (registerEarlierBuild), that build's writer's hold of owner's row, taking no owner lock
// (storetest.HeldOwnerRow), whose waiter waits on the row lock heldOwnerRowStatement spells.
func (p heldOwnerProtocol) lock(t *testing.T, database *store.Store, owner store.Owner) storetest.HeldWaitLock {
	t.Helper()
	if !p.legacy {
		return storetest.HeldOwner(owner, store.OwnerHoldStatement)
	}
	registerEarlierBuild(t, database)
	return storetest.HeldOwnerRow(t, database, owner, heldOwnerRowStatement(t, owner))
}

// heldOwnerRowStatement is the row lock a writer of owner takes beside an earlier build, `for no
// key update`, as owner's kind spells it: the statement a wait for that row runs while it waits,
// outside its transaction (store.WaitForOwnerRows) and, in a build that waits inside, in its owner
// call (lockOwnerRows).
func heldOwnerRowStatement(t *testing.T, owner store.Owner) string {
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

// registerEarlierBuild writes a server_processes row as a live process of a build before the owner
// lock protocol writes it, so every owner lock reads an earlier build in the fleet.
func registerEarlierBuild(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}

// requireCancelledRowWaitLeavesNothing registers an earlier build and holds owner's row as that
// build's writer does, starts run under a tracked context, and cancels that context once a backend
// waits for the row: run must answer the cancellation, no backend may wait and no advisory lock
// stay held, and wrote, where it is not nil, must answer false. Then the row is given back and run,
// under a context of its own, must answer nil and leave wrote true.
func requireCancelledRowWaitLeavesNothing(t *testing.T, database *store.Store, owner store.Owner, run func(context.Context) error, wrote func(*testing.T) bool) {
	t.Helper()
	registerEarlierBuild(t, database)
	statement := heldOwnerRowStatement(t, owner)
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(context.Background(), statement, []string{owner.Key}); err != nil {
		t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
	}
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- run(ctx) }()
	storetest.WaitForStatementBehind(t, database, holder, statement)
	cancel()
	if err := testwait.Receive(t, "the cancelled pass", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("the pass cancelled while it waited for the row answered %v, want its context's end", err)
	}
	testwait.Until(t, "nothing of the cancelled pass to remain", func() (string, bool) {
		var waiting, advisory int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0),
			       (select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting, &advisory); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("waiting %d advisory %d", waiting, advisory), waiting == 0 && advisory == 0
	})
	if wrote != nil && wrote(t) {
		t.Fatal("the cancelled pass wrote what it writes")
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := run(poolguard.WithTransactionTracking(context.Background())); err != nil {
		t.Fatalf("the pass once the row is given back: %v", err)
	}
	if wrote != nil && !wrote(t) {
		t.Fatal("the pass answered nil once the row was given back but what it writes is not in the database")
	}
}

// heldWaitComment seeds project CORE and its issue CORE-1 and writes a comment of CORE-1 with
// body as an older build writes one, its row alone, which owes it every index this build reads,
// and answers its id.
func heldWaitComment(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	seedRefsGrammarIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, body).Scan(&comment); err != nil {
		t.Fatalf("write the comment %q: %v", body, err)
	}
	return comment
}

// commentOwnerRead is the statement sourceOwner reads a comment's owner with: on the pool before a
// drain's transaction begins (BeginUnderSourceOwner), and again in that transaction
// (readSourceUnderOwner).
const commentOwnerRead = `select issue_key, artifact_id::text from comments where id = $1::uuid`

// A drain whose read of its source's owner fails before its transaction begins answers that
// failure and changes nothing: it never begins without the hold of the owner its transaction then
// locks. The comment is seeded as an older build writes it, owed by the forms queue and by the
// block index. Each drain runs on a store of its own whose first read of the comment's owner
// outside a transaction fails (storetest.StatementFailure) and whose every other read works: it
// answers that failure, and the comment stays owed, with no edge and no block index; the same
// drain on a working store then indexes it. A drain that began without the hold would read the
// owner only in its transaction, which the failure never touches, and index and settle the comment.
func TestADrainWhoseOwnerReadFailsLeavesItsSourceOwed(t *testing.T) {
	t.Parallel()
	for _, drain := range []struct {
		name string
		run  func(pool Pool, comment string, listed Owed) (bool, error)
	}{
		{"forms-queue/ReindexOwed", func(pool Pool, _ string, listed Owed) (bool, error) {
			return ReindexOwed(context.Background(), pool, listed, testOrigins)
		}},
		{"block-index/IndexOwedItemBlocks", func(pool Pool, comment string, _ Owed) (bool, error) {
			return IndexOwedItemBlocks(context.Background(), pool, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
		}},
	} {
		t.Run(drain.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			comment := heldWaitComment(t, database, "The plan: dispatch://CORE-1/plan.")
			listed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
			if err != nil || len(listed) != 1 || listed[0].ID != comment {
				t.Fatalf("list what the forms queue owes = %#v (%v), want the comment alone", listed, err)
			}
			failure := storetest.NewStatementFailure(commentOwnerRead)
			failure.Arm()
			indexed, err := drain.run(storetest.TracedStore(t, database, failure).Pool, comment, listed[0])
			if !failure.Fired() {
				t.Fatalf("the drain answered (%v, %v) with no read of the comment's owner before its transaction", indexed, err)
			}
			if indexed || !errors.Is(err, context.Canceled) {
				t.Fatalf("the drain whose owner read failed answered (%v, %v), want that read's failure", indexed, err)
			}
			if owed := formsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
				t.Fatalf("the forms queue holds %v after the failed drain, want the comment still owed", owed)
			}
			if edges := edgesFrom(t, database.Pool, "comment", comment); len(edges) != 0 {
				t.Fatalf("the failed drain wrote the comment's edges %v, want none", edges)
			}
			var revision int
			var owedAt *time.Time
			if err := database.Pool.QueryRow(ctx, `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt); err != nil || revision != 0 || owedAt == nil {
				t.Fatalf("the comment's block state after the failed drain = revision %d, owed at %v (%v); want revision 0 and still owed", revision, owedAt, err)
			}
			if indexed, err := drain.run(database.Pool, comment, listed[0]); err != nil || !indexed {
				t.Fatalf("the drain on a working store = (%v, %v), want the comment indexed", indexed, err)
			}
		})
	}
}
