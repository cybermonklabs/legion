package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADiscardedLedgerRefusesAWrite(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	_, ledger := service.Join(context.Background(), tx)
	ledger.Discard()
	step := func(*store.WriteBatch) error { return nil }
	if err := ledger.Queue(step); !errors.Is(err, writequeue.ErrSealed) {
		t.Fatalf("a write queued after Discard: %v, want ErrSealed", err)
	}
	if err := ledger.AfterWrites(step); !errors.Is(err, writequeue.ErrSealed) {
		t.Fatalf("a step queued after the writes, after Discard: %v, want ErrSealed", err)
	}
}

func TestALedgerWithoutAQueueIsDiscardedAndRefusesAWrite(t *testing.T) {
	t.Parallel()
	ledger := &Ledger{}
	ledger.Discard()
	if err := ledger.Queue(func(*store.WriteBatch) error { return nil }); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("a write queued without a queue: %v, want ErrNoQueue", err)
	}
	if err := ledger.writes.Write(context.Background(), nil); !errors.Is(err, writequeue.ErrNoQueue) {
		t.Fatalf("a write run without a queue: %v, want ErrNoQueue", err)
	}
}

func joinProbe(t *testing.T, service *Service) (pgx.Tx, *Ledger) {
	t.Helper()
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	_, ledger := service.Join(context.Background(), tx)
	testcleanup.Add(t, ledger.Discard)
	return tx, ledger
}

func openBlockAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, block askBlock, author model.Actor) (asks.Ask, error) {
	unsent, lock, err := lockedAsks(ctx, tx, artifactID)
	if err != nil {
		return asks.Ask{}, err
	}
	owner, err := documentOwner(ctx, tx, artifactID)
	if err != nil {
		return asks.Ask{}, err
	}
	ask, opening, err := asks.Open(ctx, unsent, lock, asks.New{
		IssueKey: owner.IssueKey, Author: author, Kind: "question", Question: block.question, Options: block.options, Urgency: block.urgency,
		Block: &asks.Block{ID: block.id, Document: model.AskBlockArtifact{ID: artifactID, Slug: owner.Slug, Primary: owner.Primary}},
	})
	if err != nil {
		return asks.Ask{}, err
	}
	return ask, appendAskEvent(ctx, tx, broker, opening)
}

func TestMatchingPendingSiblingBlocksShareTheirQueuedAsk(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	second := createIssueDocument(t, service.store, 1, "# Sibling")
	tx, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	owner, err := documentOwner(ctx, tx, first)
	if err != nil {
		t.Fatalf("read the first document owner: %v", err)
	}
	block := askBlock{id: "shared-pending", question: "Ship it?", urgency: "med", options: []model.AskOption{}}
	author := model.Actor{Kind: "user", ID: "alice"}
	queued, err := openBlockAsk(ctx, tx, service.events, first, block, author)
	if err != nil {
		t.Fatalf("queue the first document's ask: %v", err)
	}
	ledger.RegisterArtifactOwner(first, ArtifactOwnerRow{IssueKey: owner.IssueKey, Project: owner.Project, Slug: owner.Slug, Name: owner.Name, Primary: owner.Primary})
	sources, err := copiedAskSources(ctx, tx, second, owner, []askBlock{block}, []string{block.id})
	if err != nil {
		t.Fatalf("read the sibling's copied source: %v", err)
	}
	if source, found := sources[block.id]; !found || source.ask.ID != queued.ID || !source.ask.Author.SameAs(author) {
		t.Fatalf("pending sibling sources = %+v, want the first queued ask %s credited to alice", sources, queued.ID)
	}
	block.question = "Ship it tomorrow?"
	sources, err = copiedAskSources(ctx, tx, second, owner, []askBlock{block}, []string{block.id})
	if err != nil {
		t.Fatalf("read the reworded sibling's copied source: %v", err)
	}
	if len(sources) != 0 {
		t.Fatalf("the differently worded sibling matched queued sources %+v", sources)
	}
}

func TestPendingSiblingSourcesKeepTheirOwnerAndRetractionRules(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	second := createIssueDocument(t, service.store, 1, "# Second")
	target := createIssueDocument(t, service.store, 1, "# Target")
	other := createIssueDocument(t, service.store, 2, "# Other issue")
	tx, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	owner, err := documentOwner(ctx, tx, first)
	if err != nil {
		t.Fatalf("read the document owner: %v", err)
	}
	block := askBlock{id: "same-block", question: "Ship it?", urgency: "med", options: []model.AskOption{}}
	author := model.Actor{Kind: "user", ID: "alice"}
	var queued []asks.Ask
	for _, document := range []string{first, second, other} {
		ask, err := openBlockAsk(ctx, tx, service.events, document, block, author)
		if err != nil {
			t.Fatalf("queue a sibling ask: %v", err)
		}
		queued = append(queued, ask)
	}
	want := queued[0]
	if queued[1].ID < want.ID {
		want = queued[1]
	}
	sources, err := copiedAskSources(ctx, tx, target, owner, []askBlock{block}, []string{block.id})
	if err != nil {
		t.Fatalf("read pending sibling matches: %v", err)
	}
	if got := sources[block.id].ask.ID; got != want.ID {
		t.Fatalf("the pending sibling source is %s, want %s: equal creation times are ordered by id inside this issue", got, want.ID)
	}
	for _, ask := range queued[:2] {
		deleted := asks.NowWithdrawn(asks.Resolution(model.AskResolutionDocumentDeleted, "The document was deleted.", author, time.Now()))
		if _, err := settleAsk(ctx, tx, service.events, *ask.BlockArtifactID, ask.ID, deleted); err != nil {
			t.Fatalf("withdraw a queued ask by deletion: %v", err)
		}
	}
	sources, err = copiedAskSources(ctx, tx, target, owner, []askBlock{block}, []string{block.id})
	if err != nil {
		t.Fatalf("read after both eligible asks are withdrawn by deletion: %v", err)
	}
	if len(sources) != 0 {
		t.Fatalf("deleted or other-owner pending asks remained eligible: %+v", sources)
	}
}

func TestAJoinedDocumentWriteHoldsNoTransactionIDUntilCommit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Alpha paragraph cites dispatch://DOC-1.\n")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}}, actor, nil); err != nil {
		t.Fatalf("apply ops: %v", err)
	}
	written, err := service.NamedVersion(joined, artifactID, "Beta", actor)
	if err != nil {
		t.Fatalf("named version: %v", err)
	}
	var assigned bool
	if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is not null`).Scan(&assigned); err != nil {
		t.Fatalf("read the transaction id: %v", err)
	}
	if assigned {
		t.Fatal("the joined write's transaction holds a transaction id before Commit: a document write ran in its read phase")
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var markdown string
	var named bool
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown, named from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, written.Version.Number).Scan(&markdown, &named); err != nil {
		t.Fatalf("read the committed version %d: %v", written.Version.Number, err)
	}
	if !named || markdown != "Beta paragraph cites dispatch://DOC-1.\n" {
		t.Fatalf("committed version: named=%v markdown=%q", named, markdown)
	}
}

// TestTheEndsOfARepairedDocumentAreWrittenAsTheTablesOwner: Commit writes the credit of a document's authors and the head of
// its room behind the queue, where the role that the repair's caller switched to is gone.
func TestTheEndsOfARepairedDocumentAreWrittenAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	requests := storetest.RequestAsReleased(t, service.store)
	for _, role := range []string{store.OpenRole, store.RequestRole} {
		if _, err := service.store.Pool.Exec(t.Context(), `revoke all on doc_room_state from `+role); err != nil {
			t.Fatalf("close the heads of the rooms to %s: %v", role, err)
		}
	}
	const rule = store.OwnerRepairsIssueTree
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice@example.com", Open: true}), "PUT /probe", []ownerrule.Rule{rule})
	write := func(t *testing.T, find, with string, queue func(*Ledger, func() error) error) error {
		t.Helper()
		tx, err := requests.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(context.Background())
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if err := store.AsOwner(joined, tx, rule, func(pgx.Tx) error {
			return queue(ledger, func() error {
				_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, model.Actor{Kind: "user", ID: "alice@example.com"}, nil)
				return err
			})
		}); err != nil {
			t.Fatalf("replace %s with %s: %v", find, with, err)
		}
		return ledger.Commit(joined)
	}
	var refused *pgconn.PgError
	err := write(t, "Alpha", "Beta", func(ledger *Ledger, edit func() error) error { return ledger.QueueAsOwner(rule, edit) })
	if !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Fatalf("a commit that writes the head of a room in the role of the request: %v, want PostgreSQL to refuse it", err)
	}
	if err := write(t, "Alpha", "Beta", func(ledger *Ledger, edit func() error) error { return ledger.RepairAsOwner(rule, edit) }); err != nil {
		t.Fatalf("commit the repair: %v", err)
	}
	if got := documentText(t, service, artifactID); got != "Beta paragraph.\n" {
		t.Errorf("the repaired document reads %q", got)
	}
}

func TestALedgerForgetsATakeWhoseCommitStepRolledBack(t *testing.T) {
	t.Parallel()
	errStopped := errors.New("the rebuild's commit step failed")
	stop := func(context.Context, pgx.Tx) error { return errStopped }
	commit := func(_ *testing.T, ctx context.Context, ledger *Ledger) error { return ledger.Commit(ctx) }
	commitAborted := func(_ *testing.T, ctx context.Context, ledger *Ledger) error {
		return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var refused *pgconn.PgError
			if _, err := tx.Exec(ctx, `select 1/0`); !errors.As(err, &refused) {
				return fmt.Errorf("the statement that aborts the rebuild's transaction answered %v", err)
			}
			return nil
		})
	}
	commitRefused := func(_ *testing.T, ctx context.Context, ledger *Ledger) error {
		return ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
			for _, statement := range []string{
				`create temporary table refused_commit (id int unique deferrable initially deferred) on commit drop`,
				`insert into refused_commit values (1), (1)`,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("make PostgreSQL refuse the rebuild's COMMIT: %w", err)
				}
			}
			return nil
		})
	}
	commitCanceled := func(_ *testing.T, ctx context.Context, ledger *Ledger) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		return ledger.CommitReading(ctx, func(context.Context, pgx.Tx) error {
			cancel()
			return nil
		})
	}
	commitAfterItsClientLeft := func(t *testing.T, _ context.Context, ledger *Ledger) error {
		written := make(chan struct{})
		request := aborttest.Serve(t, func(ctx context.Context) error {
			return ledger.CommitReading(ctx, func(ctx context.Context, _ pgx.Tx) error {
				close(written)
				<-ctx.Done()
				return nil
			})
		})
		testwait.Receive(t, "the rebuild to have only its COMMIT left", written)
		request.End()
		return request.Answer(t, "the rebuild whose client left")
	}
	unwrapped := func(tx pgx.Tx) pgx.Tx { return tx }
	for _, test := range []struct {
		name     string
		step     store.BeforeCommit
		wrap     func(pgx.Tx) pgx.Tx
		commit   func(*testing.T, context.Context, *Ledger) error
		answered func(error) bool
		keeps    bool
	}{
		{name: "its commit step failed", step: stop, wrap: unwrapped, commit: commit, answered: func(err error) bool {
			var failed *store.BeforeCommitError
			return errors.As(err, &failed) && errors.Is(err, errStopped)
		}},
		{name: "its COMMIT rolled back", wrap: unwrapped, commit: commitAborted, answered: func(err error) bool {
			return errors.Is(err, pgx.ErrTxCommitRollback)
		}},
		{name: "PostgreSQL refused its COMMIT", wrap: unwrapped, commit: commitRefused, answered: func(err error) bool {
			return store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) && !pgconn.SafeToRetry(err)
		}},
		{name: "its COMMIT was never sent", wrap: unwrapped, commit: commitCanceled, answered: func(err error) bool {
			return errors.Is(err, context.Canceled) && errors.As(err, new(*store.CommitNotSentError))
		}},
		{name: "its client left before its COMMIT", step: func(context.Context, pgx.Tx) error { return nil }, wrap: unwrapped, commit: commitAfterItsClientLeft, answered: func(err error) bool {
			return errors.As(err, new(*store.CommitNotSentError)) && !pgconn.SafeToRetry(err)
		}},
		{name: "an install overtook it", wrap: func(tx pgx.Tx) pgx.Tx {
			return &schemaTransaction{Tx: tx, state: new(transactionSchema), root: true}
		}, commit: commit, answered: IsTransactionSchemaChanged},
		{name: "its COMMIT's answer was lost", wrap: func(tx pgx.Tx) pgx.Tx { return lostCommitAnswerTx{Tx: tx} }, commit: commit, answered: func(err error) bool {
			return errors.Is(err, errCommitAnswerLost)
		}, keeps: true},
		{name: "it committed", wrap: unwrapped, commit: commit, answered: func(err error) bool { return err == nil }, keeps: true},
	} {
		for _, owned := range []bool{false, true} {
			name := test.name + ", new ownership"
			if owned {
				name = test.name + ", preexisting ownership"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, room := unloadableDocument(t, owned)
				ctx := testwait.Context(t)
				want, err := roomowner.Read(ctx, service.store.Pool, room)
				if err != nil {
					t.Fatal(err)
				}
				if test.keeps && !owned {
					want.Owner, want.Fence = service.processID, want.Fence+1
				}
				tx, err := service.store.Pool.Begin(store.WithBeforeCommit(ctx, test.step))
				if err != nil {
					t.Fatalf("begin the rebuild: %v", err)
				}
				defer tx.Rollback(context.Background())
				joined, ledger := service.Join(ctx, test.wrap(tx))
				defer ledger.Discard()
				if _, _, err := service.RebuildDocument(joined, room, nil, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
					t.Fatalf("rebuild before its commit: %v", err)
				}
				if err := test.commit(t, ctx, ledger); !test.answered(err) {
					t.Fatalf("Commit answered %v, which is not the outcome under test", err)
				}
				if after, err := roomowner.Read(ctx, service.store.Pool, room); err != nil || after != want {
					t.Fatalf("the commit left the ownership %+v (%v), want %+v", after, err, want)
				}
				owns := owned || test.keeps
				if got := service.roomOwners.Owns(room); got != owns {
					t.Errorf("after the commit, Owns answered %t, want %t", got, owns)
				}
				ledger.Discard()
				requireOwnership(t, service, want, owns)
			})
		}
	}
}
