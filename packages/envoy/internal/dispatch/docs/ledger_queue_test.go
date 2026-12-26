package docs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func queueProbe(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `create table ledger_queue_probe (step int primary key)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
}

func probedSteps(t *testing.T, service *Service) []int {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `select step from ledger_queue_probe order by step`)
	if err != nil {
		t.Fatalf("read the probe table: %v", err)
	}
	steps, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the probe table: %v", err)
	}
	return steps
}

func probeStep(n int, ran *[]int) WriteStep {
	return func(b *store.WriteBatch) error {
		b.Queue("probe", `insert into ledger_queue_probe (step) values ($1)`, n).Exec(func(pgconn.CommandTag) error {
			*ran = append(*ran, n)
			return nil
		})
		return nil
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

func TestLedgerQueueRunsItsStepsInOrderAtCommit(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	_, ledger := joinProbe(t, service)
	var ran []int
	for _, n := range []int{3, 1, 2} {
		if err := ledger.Queue(probeStep(n, &ran)); err != nil {
			t.Fatalf("queue step %d: %v", n, err)
		}
	}
	if len(ran) != 0 {
		t.Fatalf("steps ran when queued: %v", ran)
	}
	var lateErr error
	if err := ledger.Queue(func(*store.WriteBatch) error {
		lateErr = ledger.Queue(probeStep(9, &ran))
		return nil
	}); err != nil {
		t.Fatalf("queue the step that queues another: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !errors.Is(lateErr, ErrQueueSealed) {
		t.Fatalf("a step queued during the write phase: %v, want ErrQueueSealed", lateErr)
	}
	if !slices.Equal(ran, []int{3, 1, 2}) {
		t.Fatalf("steps ran in order %v, want the queue's order [3 1 2]", ran)
	}
	if got := probedSteps(t, service); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("committed rows %v, want [1 2 3]", got)
	}
	if err := ledger.Queue(probeStep(4, &ran)); !errors.Is(err, ErrQueueSealed) {
		t.Fatalf("a step queued after Commit: %v, want ErrQueueSealed", err)
	}
}

func TestLedgerQueueStopsAtTheFirstFailingStepAndRollsBack(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	_, ledger := joinProbe(t, service)
	refused := &ErrInvalidOp{Field: "probe", Reason: "the step's own refusal"}
	var ran []int
	for _, step := range []WriteStep{
		probeStep(1, &ran),
		func(*store.WriteBatch) error { return refused },
		probeStep(2, &ran),
	} {
		if err := ledger.Queue(step); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}
	err := ledger.Commit(context.Background())
	var invalid *ErrInvalidOp
	if err != error(refused) || !errors.As(err, &invalid) || invalid != refused {
		t.Fatalf("commit returned %v, want the failing step's typed error unchanged", err)
	}
	if !slices.Equal(ran, []int{1}) {
		t.Fatalf("steps that ran: %v, want only the one before the failure", ran)
	}
	if got := probedSteps(t, service); len(got) != 0 {
		t.Fatalf("a failed write phase left rows %v", got)
	}
	if err := ledger.Queue(probeStep(3, &ran)); !errors.Is(err, ErrQueueSealed) {
		t.Fatalf("a step queued after a failed Commit: %v, want ErrQueueSealed", err)
	}
}

func refusingStep(refused error) WriteStep {
	return func(b *store.WriteBatch) error {
		b.Queue("refused probe", `update ledger_queue_probe set step = step where step < 0`).Exec(func(pgconn.CommandTag) error {
			return refused
		})
		return nil
	}
}

func TestLedgerBatchStopsAtARefusingCallbackAndRollsBack(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	_, ledger := joinProbe(t, service)
	refused := &ErrInvalidOp{Field: "probe", Reason: "the callback's refusal"}
	var ran []int
	for _, step := range []WriteStep{probeStep(1, &ran), refusingStep(refused), probeStep(2, &ran)} {
		if err := ledger.Queue(step); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}
	err := ledger.Commit(context.Background())
	if err != error(refused) {
		t.Fatalf("commit returned %v, want the callback's typed error unchanged", err)
	}
	if !slices.Equal(ran, []int{1}) {
		t.Fatalf("callbacks that ran: %v, want only the one before the refusal", ran)
	}
	if got := probedSteps(t, service); len(got) != 0 {
		t.Fatalf("a refused write phase left rows %v", got)
	}
}

func TestLedgerBatchReturnsItsFirstFailingStatement(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	_, ledger := joinProbe(t, service)
	refused := &ErrInvalidOp{Field: "probe", Reason: "a later refusal"}
	var ran []int
	for _, step := range []WriteStep{probeStep(1, &ran), probeStep(1, &ran), refusingStep(refused), probeStep(2, &ran)} {
		if err := ledger.Queue(step); err != nil {
			t.Fatalf("queue: %v", err)
		}
	}
	err := ledger.Commit(context.Background())
	if !store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) || errors.Is(err, refused) {
		t.Fatalf("commit returned %v, want the duplicate insert's unique violation", err)
	}
	if !slices.Equal(ran, []int{1}) {
		t.Fatalf("callbacks that ran: %v, want only the first insert's", ran)
	}
	if got := probedSteps(t, service); len(got) != 0 {
		t.Fatalf("a failed write phase left rows %v", got)
	}
}

func TestLedgerDiscardRunsNothingItQueued(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	queueProbe(t, service)
	tx, ledger := joinProbe(t, service)
	var ran []int
	if err := ledger.Queue(probeStep(1, &ran)); err != nil {
		t.Fatalf("queue: %v", err)
	}
	ledger.Discard()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit the bare transaction: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("Discard ran steps %v", ran)
	}
	if got := probedSteps(t, service); len(got) != 0 {
		t.Fatalf("Discard left rows %v", got)
	}
	if err := ledger.Queue(probeStep(2, &ran)); !errors.Is(err, ErrQueueSealed) {
		t.Fatalf("a step queued after Discard: %v, want ErrQueueSealed", err)
	}
}

func TestAQueuedAskCanBeResolvedBeforeItsInsertRuns(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	tx, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	owner, err := documentOwner(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the document owner: %v", err)
	}
	author := model.Actor{Kind: "user", ID: "alice"}
	ask, opening, err := createAskBlock(ctx, tx, artifactID, owner, askBlock{id: "pending-close", question: "Ship it?", urgency: "med", options: []model.AskOption{}}, author)
	if err != nil {
		t.Fatalf("queue the new ask: %v", err)
	}
	at, err := ledger.Now(ctx)
	if err != nil {
		t.Fatalf("read the close time: %v", err)
	}
	resolution := model.AskResolution{Kind: "withdrawn", Reason: "Issue closed.", Actor: author, At: at}
	change := asks.Resolved(resolution)
	var held graphstore.Uncaused
	change.Who, change.At, change.Held = author, at, &held
	settled, err := ledger.PlanSettle(ctx, ask.ID, change)
	if err != nil {
		t.Fatalf("plan withdrawal before the ask insert runs: %v", err)
	}
	if err := ledger.Queue(settled.Queue); err != nil {
		t.Fatalf("queue withdrawal: %v", err)
	}
	if len(held.Tuples) == 0 || opening.node == nil || opening.followed == nil {
		t.Fatalf("the queued opening and withdrawal lost their causes: opening=%+v withdrawal=%+v", opening, held)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit the new ask and withdrawal: %v", err)
	}
	rows := askRowsOn(t, service, artifactID)
	if len(rows) != 1 || rows[0].State != "resolved" || rows[0].Resolution == nil || rows[0].Resolution.Kind != "withdrawn" || !rows[0].Author.SameAs(author) {
		t.Fatalf("committed asks = %+v, want the original author's withdrawn ask", rows)
	}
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
	queued, _, err := createAskBlock(ctx, tx, first, owner, block, author)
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
	var queued []model.Ask
	for _, document := range []string{first, second, other} {
		own, err := documentOwner(ctx, tx, document)
		if err != nil {
			t.Fatalf("read a sibling owner: %v", err)
		}
		ask, _, err := createAskBlock(ctx, tx, document, own, block, author)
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
		ask.State = "resolved"
		ask.Resolution = &model.AskResolution{Kind: model.AskResolutionDocumentDeleted}
		recordAskBlock(ctx, tx, *ask.BlockArtifactID, ask)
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

// If this test fails because it is brittle, delete it.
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
		cursor, err := currentUpdateCursor(context.Background(), service.store.Pool, artifactID)
		if err != nil {
			t.Fatalf("read the head: %v", err)
		}
		return cursor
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
