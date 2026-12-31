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

func TestARepairsDeferredWriteKeepsItsOwnerRule(t *testing.T) {
	t.Parallel()
	for name, deferWrite := range map[string]func(ctx context.Context, tx pgx.Tx, ledger *Ledger, step writequeue.Step) error{
		"a queued write": func(_ context.Context, _ pgx.Tx, ledger *Ledger, step writequeue.Step) error {
			return ledger.Queue(step)
		},
		"a write after the queue": func(_ context.Context, _ pgx.Tx, ledger *Ledger, step writequeue.Step) error {
			return ledger.AfterWrites(step)
		},
		"a write of the document's own code": func(ctx context.Context, tx pgx.Tx, _ *Ledger, step writequeue.Step) error {
			return write(ctx, tx, step)
		},
		"a write of the asks, which hold the same queue": func(ctx context.Context, _ pgx.Tx, ledger *Ledger, step writequeue.Step) error {
			return ledger.writes.Write(ctx, step)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			var issue string
			if err := service.store.Pool.QueryRow(t.Context(), `select issue_key from artifacts where id = $1`, artifactID).Scan(&issue); err != nil {
				t.Fatalf("read the document's issue: %v", err)
			}
			ctx := store.WithViewer(context.Background(), store.Viewer{})
			ctx = store.WithOwnerRules(ctx, "the test's route", []store.OwnerRule{store.OwnerRepairsIssueTree})
			tx, err := storetest.Request(t, service.store).Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if err := ledger.AsOwner(store.OwnerRepairsIssueTree, false, func() error {
				return deferWrite(joined, tx, ledger, func(b *store.WriteBatch) error {
					b.Queue("", `update issues set title = 'repaired' where key = $1`, issue)
					return nil
				})
			}); err != nil {
				t.Fatalf("defer the repair's write: %v", err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			var title string
			if err := service.store.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, issue).Scan(&title); err != nil {
				t.Fatalf("read the repaired issue: %v", err)
			}
			if title != "repaired" {
				t.Errorf("the title of an issue that the caller does not see is %q after its repair, want %q", title, "repaired")
			}
		})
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

func TestOwnPendingAppendsKeepTheRoomAtTheHead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox\n")
	if _, err := service.Text(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("warm the room: %v", err)
	}
	head := func() int64 {
		t.Helper()
		stored, _, err := currentHistoryHead(context.Background(), service.store.Pool, artifactID)
		if err != nil {
			t.Fatalf("read the head: %v", err)
		}
		return stored.head
	}
	before := head()
	var forks []bool
	service.afterForkRead = func(room string) {
		if room != artifactID {
			return
		}
		state := service.room(artifactID)
		state.mu.Lock()
		write := state.liveWriter
		state.mu.Unlock()
		forks = append(forks, write != nil && write.cold)
	}
	defer func() { service.afterForkRead = nil }()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: alice}, "brown", nil); err != nil {
			return err
		}
		return service.ProjectMark(ctx, artifactID, "c1", MarkRecord{Kind: "comment", By: "alice", Text: "Colour?"}, alice)
	}); err != nil {
		t.Fatalf("mark and project in one transaction: %v", err)
	}
	if len(forks) != 2 || forks[0] || forks[1] {
		t.Fatalf("forks (cold?) = %v, want two warm forks: a room judged behind its head forks cold", forks)
	}
	if after := head(); after != before+2 {
		t.Fatalf("head after the transaction = %d, want %d: its two appends as consecutive versions", after, before+2)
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
