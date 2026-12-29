package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rebuildUpdateItems = 100_000

const oversizedArray = "oversized"

func oversizedHistory(t *testing.T) [][]byte {
	t.Helper()
	doc := crdt.New()
	array := doc.GetArray(oversizedArray)
	updates := make([][]byte, 11)
	for index := range updates {
		before := doc.StateVector()
		doc.Transact(func(transaction *crdt.Transaction) {
			for range rebuildUpdateItems {
				array.Insert(transaction, 0, []any{1})
			}
		})
		updates[index] = crdt.EncodeStateAsUpdateV1(doc, before)
	}
	return updates
}

func rebuildDocument(t *testing.T, service *Service, artifactID string, markdown *string) (RebuildReport, VersionResult, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rebuild: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	report, written, err := service.RebuildDocument(joined, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit rebuild: %v", err)
	}
	return report, written, nil
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it writes the package variable coldReadTimeout (letTheColdFoldFinish). It also adds hundreds of megabytes: its history and cold read are those of TestAnUndecodableHistoryLoadsAsDocumentUnloadable, which peaks at 543 MB of HeapInuse without the race detector; the detector multiplies that, and beside the package's other tests that would take the binary past the memory its race targets reserve (BUILD.bazel).
func TestRebuildDocumentRestoresDocumentThatCannotLoad(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	persistence := NewPgVersioned(database)
	for _, update := range oversizedHistory(t) {
		if _, err := persistence.AppendUpdate(context.Background(), artifactID, update); err != nil {
			t.Fatalf("append accepted history update: %v", err)
		}
	}

	service := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown rebuilt service: %v", err)
		}
	})
	letTheColdFoldFinish(t)
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("read over-cap history: %v, want ErrDocumentUnloadable", err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rebuild: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	report, written, err := service.RebuildDocument(joined, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil {
		t.Fatalf("rebuild document: %v", err)
	}
	if report.SourceVersion != 1 || report.RemovedUpdates != 11 || report.Head != 12 || written.Wrote {
		t.Fatalf("rebuild report = %#v (%#v), want source version 1, 11 updates removed, head 12, no version", report, written)
	}
	if _, _, err := rebuildDocument(t, service, artifactID, nil); !errors.Is(err, ErrDocumentLive) {
		t.Fatalf("second rebuild before the first commits: %v, want ErrDocumentLive", err)
	}
	if err := service.warmLiveDocument(ctx, artifactID); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("load before the rebuild commits: %v, want ErrServiceUnavailable", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit rebuild: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "before\n" {
		t.Fatalf("read rebuilt document: %q (%v), want latest version markdown", text, err)
	}
	var updates, versions int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
		t.Fatalf("count rebuilt updates: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count artifact versions after rebuild: %v", err)
	}
	if updates != 1 || versions != 1 {
		t.Fatalf("rebuild left %d updates and %d artifact versions, want 1 and 1", updates, versions)
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load after the rebuild commits: %v", err)
	}
}

func refusedDeleteRangeUpdate(client, clock, length uint64) []byte {
	return encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarUint(0)
		enc.WriteVarUint(1)
		enc.WriteVarUint(client)
		enc.WriteVarUint(1)
		enc.WriteVarUint(clock)
		enc.WriteVarUint(length)
	})
}

func TestAStoredHistoryYgoRefusesFromItsClocksCannotLoad(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	tree, err := pmdoc.Parse("before\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	seed := crdt.New()
	fragment := seed.GetXmlFragment(fragmentName)
	seed.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write the seed document: %v", err)
		}
	})
	persist := NewPgVersioned(database)
	if _, err := persist.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(seed, nil)); err != nil {
		t.Fatalf("store the document's first update: %v", err)
	}
	refused := refusedDeleteRangeUpdate(7, 1<<53, 2)
	if _, err := persist.AppendUpdate(ctx, artifactID, refused); err == nil {
		t.Fatal("the store appended an update ygo refuses")
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 2, $2, true)
	`, artifactID, refused); err != nil {
		t.Fatalf("store the update an earlier release took: %v", err)
	}

	service := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown service: %v", err)
		}
	})
	if _, err := service.Text(ctx, artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("read the history ygo refuses: %v, want ErrDocumentUnloadable", err)
	}
}

func TestTheRebuildAStoredHistoryYgoRefusesIsOfferedRestoresTheDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	tree, err := pmdoc.Parse("before\n")
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	seed := crdt.New()
	fragment := seed.GetXmlFragment(fragmentName)
	seed.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write the seed document: %v", err)
		}
	})
	if _, err := NewPgVersioned(database).AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(seed, nil)); err != nil {
		t.Fatalf("store the document's first update: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 2, $2, true)
	`, artifactID, refusedDeleteRangeUpdate(7, 1<<53, 2)); err != nil {
		t.Fatalf("store the update an earlier release took: %v", err)
	}

	service := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown service: %v", err)
		}
	})
	_, readErr := service.Text(ctx, artifactID)
	if readErr == nil {
		t.Fatal("the history ygo refuses read as a document")
	}
	if !strings.Contains(readErr.Error(), "rebuild") {
		return
	}
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("the read offered a rebuild (%v), and the rebuild failed: %v", readErr, err)
	}
	if text, err := service.Text(ctx, artifactID); err != nil || text != "before\n" {
		t.Fatalf("read the rebuilt document: %q (%v), want the latest saved version", text, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestRebuildDocumentRefusesALiveRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load live room: %v", err)
	}
	var before int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&before); err != nil {
		t.Fatalf("count updates before rebuild: %v", err)
	}
	saved := savedVersion(t, service.store, artifactID)
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	requireLiveRebuildRefusal(t, err, saved, "is open in this Dispatch process", "Stop. Ask a person whether to rebuild the document after two minutes")
	var after int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&after); err != nil {
		t.Fatalf("count updates after refused rebuild: %v", err)
	}
	if after != before {
		t.Fatalf("resident-room rebuild changed doc_updates from %d to %d", before, after)
	}
}

type rebuildCaptureStore struct {
	VersionedStore
	invalid  bool
	rebuilds int

	beforeRebuild func()
	taken         func() error
}

func (s *rebuildCaptureStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	invalid := s.invalid
	s.invalid = false
	loaded, err := s.VersionedStore.LoadRoom(ctx, room)
	if err != nil || !invalid {
		return loaded, err
	}
	loaded.Update = []byte{0xff}
	return loaded, nil
}

func (s *rebuildCaptureStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func (s *rebuildCaptureStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if s.invalid {
		s.invalid = false
		if err := crdt.ApplyUpdateV1(newDocumentCopy(), []byte{0xff}, nil); err != nil {
			return LoadedDocument{}, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
		}
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s *rebuildCaptureStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	s.rebuilds++
	if s.beforeRebuild != nil {
		s.beforeRebuild()
	}
	if s.taken != nil {
		tx = &takeAnswerTx{Tx: tx, taken: s.taken}
	}
	return s.VersionedStore.RebuildTx(ctx, tx, room, loaded, generation, seed, claim)
}

type takeAnswerTx struct {
	pgx.Tx
	taken func() error
}

func (tx *takeAnswerTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := tx.Tx.QueryRow(ctx, sql, args...)
	if !strings.Contains(sql, "owner_fence = owner_fence + 1") {
		return row
	}
	return takeAnswerRow{Row: row, taken: tx.taken}
}

type takeAnswerRow struct {
	pgx.Row
	taken func() error
}

func (row takeAnswerRow) Scan(dest ...any) error {
	if err := row.Row.Scan(dest...); err != nil {
		return err
	}
	return row.taken()
}

// If this test fails because it is brittle, delete it.
func TestARebuildFromTheLatestVersionRestoresItWhateverItWeighs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	heavy := strings.Repeat("a\n\n", 16_384) + "a\n"
	if size := pmdoc.MeasureDocument(heavy); !size.TooHeavy() {
		t.Fatalf("the version measures %+v, want past the element limit", size)
	}
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, heavy); err != nil {
		t.Fatalf("store a version past the element limit: %v", err)
	}
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version past the element limit: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != heavy {
		t.Fatalf("the rebuilt document reads %d bytes (%v), want the version's %d", len(text), err, len(heavy))
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // alone under the race detector it holds 509 to 623 MB of live heap after a collection, and its heap reaches 0.95 to 1.19 GB (build-cluster runs legion-race-docssoak-1 and -3); with the detector's shadow of it that is about three times as much, so beside the package's other tests it would take the binary past the memory its race targets reserve.
func TestARebuildWhoseSeedPassesTheItemCapIsRefusedAsTooLarge(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	items := strings.Repeat("-\n", 160_000)
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, items); err != nil {
		t.Fatalf("store a version past the item cap: %v", err)
	}
	history := func(t *testing.T) string {
		t.Helper()
		var rows string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(version::text || ':' || md5(update), ',' order by version), '')
			from doc_updates where artifact_id = $1
		`, artifactID).Scan(&rows); err != nil {
			t.Fatalf("read document history: %v", err)
		}
		return rows
	}
	before := history(t)
	persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
	service := New(Deps{Store: database, Persistence: persist, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.HasPrefix(err.Error(), "document too large to store: ") || !strings.Contains(err.Error(), fmt.Sprintf("exceed the %d", maxUpdateItems)) {
		t.Fatalf("rebuild from a version past ygo's item cap: %v, want ErrDocumentTooLarge naming the cap, unwrapped", err)
	}
	if after := history(t); after != before {
		t.Fatalf("the refused rebuild changed the document history from %q to %q", before, after)
	}
}

func TestARebuildFromSuppliedMarkdownIsWeighedAsANewDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
	service := New(Deps{Store: database, Persistence: persist, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	headings := func(width int) string {
		return strings.Repeat("# "+strings.Repeat("a", width-3)+"\n", 16_384)
	}
	long := headings(64)
	if _, _, err := rebuildDocument(t, service, artifactID, &long); !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), "1064959 bytes") {
		t.Fatalf("rebuild from 1 MiB of headings that render as 1,064,959 bytes: %v, want ErrDocumentTooLarge naming the rendering", err)
	}
	if persist.rebuilds != 0 {
		t.Fatalf("the refused rebuild replaced the history %d times, want none", persist.rebuilds)
	}
	persist.invalid = true
	short := headings(62)
	if _, _, err := rebuildDocument(t, service, artifactID, &short); err != nil {
		t.Fatalf("rebuild from headings whose rendering fits: %v", err)
	}
	if persist.rebuilds != 1 {
		t.Fatalf("the rebuild that fits replaced the history %d times, want once", persist.rebuilds)
	}
}

func TestARebuildFromMarkdownTheLatestVersionHoldsInAnotherSpellingWritesNoVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	same := createDocument(t, database, looseList)
	approved := respellLatestVersion(t, database, same, respelledLooseList, pmdoc.RendererVersion-1)
	approveStoredVersion(t, database, same, approved, "alice")
	changed := createDocument(t, database, looseList)
	stored := respellLatestVersion(t, database, changed, respelledLooseList, pmdoc.RendererVersion-1)
	persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
	service := New(Deps{Store: database, Persistence: persist, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})

	markdown := looseList
	_, written, err := rebuildDocument(t, service, same, &markdown)
	if err != nil {
		t.Fatalf("rebuild from the document's own markdown: %v", err)
	}
	if persist.rebuilds != 1 {
		t.Fatalf("the rebuild replaced the history %d times, want once", persist.rebuilds)
	}
	if written.Wrote || written.Version.Number != approved {
		t.Fatalf("rebuild = version %d wrote=%t, want version %d without a write: it holds the same tree in another renderer version's spelling", written.Version.Number, written.Wrote, approved)
	}
	requireApprovedAt(t, service, same, approved)

	persist.invalid = true
	edited := looseList + "\nAfter the list.\n"
	_, written, err = rebuildDocument(t, service, changed, &edited)
	if err != nil {
		t.Fatalf("rebuild from markdown that changes the document: %v", err)
	}
	if !written.Wrote || written.Version.Number != stored+1 {
		t.Fatalf("rebuild from markdown that changes the document = version %d wrote=%t, want version %d written", written.Version.Number, written.Wrote, stored+1)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAskWrittenWithOptionsAndNoQuestion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "before\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := parsedBlock(t, ":::ask{#ask-options urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich month?\n\n- May\n:::\n")
		ask.Children[0].Children = nil
		tree.Children = append(tree.Children, ask)
		return tree
	})
	settleCurrentGeneration(t, service, artifactID)

	stored, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("the tree path: %v, want the document stored", err)
	}
	if !strings.Contains(stored, ":::ask{#ask-options") || strings.Contains(stored, "Which month?") {
		t.Fatalf("the tree path stored %q, want the ask with its options and no question", stored)
	}

	second := createDocument(t, database, "before\n")
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set markdown = $2 where artifact_id = $1`, second, stored); err != nil {
		t.Fatalf("store the version: %v", err)
	}
	rebuilding := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, Rooms: roombus.None()})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, rebuilding)
		if err := rebuilding.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown rebuilding service: %v", err)
		}
	})
	if _, _, err := rebuildDocument(t, rebuilding, second, nil); err != nil {
		t.Fatalf("rebuilding the stored version: %v, want it rebuilt", err)
	}
	if text, err := rebuilding.Text(context.Background(), second); err != nil || text != stored {
		t.Fatalf("the rebuild restored %q (%v), want the stored bytes", text, err)
	}

	var invalid *ErrInvalidAskBlock
	third := createDocument(t, database, "")
	fresh := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, fresh)
		if err := fresh.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown fresh service: %v", err)
		}
	})
	seedServiceText(t, fresh, third, "before\n")
	if _, err := joinedReplaceText(fresh, third, stored, model.Actor{Kind: "user", ID: "alice"}); !errors.As(err, &invalid) {
		t.Fatalf("the same bytes written into another document: %v, want ErrInvalidAskBlock", err)
	} else if !strings.Contains(err.Error(), "options and no question") {
		t.Fatalf("leg 3 refused with %v, want the refusal to name the missing question", err)
	}
	if _, err := joinedReplaceText(service, artifactID, stored, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the same bytes over the document holding that ask: %v, want it stored", err)
	}
}

func corruptStoredHistory(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the corruption: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
		`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("corrupt the document's history: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the corruption: %v", err)
	}
}

func TestARebuildIsRefusedWhenItsQuestionToTheOtherProcessesDoesNotGetOut(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	pair.taskA.roomAnswerWait = func() time.Duration { return roomQueryWait }
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	closeDocumentRoom(t, pair.taskA, pair.artifactID)
	corruptStoredHistory(t, pair.database, pair.artifactID)
	head := storedHead(t, pair.database, pair.artifactID)
	takeQueryOwner(t, pair.taskB, pair.artifactID)
	if err := pair.taskA.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropSent: []roombus.Kind{roombus.KindOwner}}); err != nil {
		t.Fatal(err)
	}
	_, _, err := rebuildDocument(t, pair.taskA, pair.artifactID, nil)
	requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, pair.artifactID), roomOwnerUnanswered, askAfterTwoMinutes)
	if after := storedHead(t, pair.database, pair.artifactID); after != head {
		t.Errorf("the refused rebuild moved the head from %d to %d", head, after)
	}
	var update []byte
	if err := pair.database.Pool.QueryRow(context.Background(), `select update from doc_updates where artifact_id = $1`, pair.artifactID).Scan(&update); err != nil || !bytes.Equal(update, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Errorf("the refused rebuild left the stored history %x (%v), want it as it stood", update, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestARebuildIsRefusedWhileAnotherProcessHoldsTheRoom(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	database, artifactID := pair.database, pair.artifactID
	taskA, taskB := pair.taskA, pair.taskB
	seedServiceText(t, taskA, artifactID, "before\n")
	if err := taskA.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close task A's room: %v", err)
	}
	takeQueryOwner(t, taskB, artifactID)
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	corruptStoredHistory(t, database, artifactID)
	if taskA.srv.GetDoc(artifactID) != nil {
		t.Fatal("task A holds a room of the document, so its own check would refuse the rebuild")
	}
	head := storedHead(t, database, artifactID)
	saved := savedVersion(t, database, artifactID)

	_, _, err := rebuildDocument(t, taskA, artifactID, nil)
	requireLiveRebuildRefusal(t, err, saved, "is open in another Dispatch process", "Stop. Ask a person whether to rebuild the document after two minutes")
	if after := storedHead(t, database, artifactID); after != head {
		t.Fatalf("the refused rebuild moved the head from %d to %d", head, after)
	}
}

func TestARebuildRefusesABrowserHeardWithoutLocalOwnership(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"", uuid.NewString()} {
		name := "no owner"
		if owner != "" {
			name = "gone owner"
		}
		t.Run(name, func(t *testing.T) {
			pair := newBusProcessPair(t, func(pair processPair) {
				setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
				setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
			})
			ctx, room := testwait.Context(t), pair.artifactID
			if err := pair.taskA.Evict(ctx, room); err != nil {
				t.Fatalf("close task A's room: %v", err)
			}
			if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
				t.Fatal(err)
			}
			browser := pair.openReader(t, pair.serverB, "bob")
			setAwareness(t, browser, aliceClient, cursorOf("bob", 1))
			testwait.Eventually(t, "task A to hear task B's browser", func() bool {
				return pair.taskA.awarenessRelay.hearsRemote(room)
			})
			corruptStoredHistory(t, pair.database, room)
			if _, err := pair.database.Pool.Exec(ctx, `
				update doc_room_state set owner = nullif($2, '')::uuid, owner_fence = owner_fence + 1
				where artifact_id = $1
			`, room, owner); err != nil {
				t.Fatalf("set the document's owner: %v", err)
			}
			history := historyCountOf(t, pair.taskA, room)
			versions := savedVersionsOf(t, pair.taskA, room)
			if pair.taskA.srv.GetDoc(room) != nil {
				t.Fatal("task A holds a room, so its local-room check would refuse the rebuild")
			}

			_, _, err := rebuildDocument(t, pair.taskA, room, nil)

			requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, room), roomOpenElsewhere, askAfterTwoMinutes)
			if after := historyCountOf(t, pair.taskA, room); after != history {
				t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, pair.taskA, room); !maps.Equal(after, versions) {
				t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
			}
		})
	}
}

func TestARebuildRefusesWhenItsOwnerHearsABrowserElsewhere(t *testing.T) {
	t.Parallel()
	pair := newBusProcessPair(t, func(pair processPair) {
		setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
		setRoomFaults(t, pair.taskB, roombus.FaultSettings{RereadOff: true})
	})
	ctx, room := testwait.Context(t), pair.artifactID
	if err := pair.taskA.Evict(ctx, room); err != nil {
		t.Fatalf("close the owner's room: %v", err)
	}
	if err := pair.taskB.roomFaults.Set(roombus.FaultSettings{
		RereadOff:    true,
		DropReceived: []roombus.Kind{roombus.KindAwareness},
		DropLegacy:   []string{documentAwarenessChannel},
	}); err != nil {
		t.Fatal(err)
	}
	rooms := newBusRooms(t, pair.busServer.URL(), "process-c")
	other := newBusServiceOnClock(t, storetest.SecondProcess(t, pair.database), rooms, nil)
	setRoomFaults(t, other, roombus.FaultSettings{RereadOff: true})
	runRoomSync(t, newRoomSync(other))
	if err := other.roomFaults.Set(roombus.FaultSettings{RereadOff: true, DropReceived: []roombus.Kind{roombus.KindQuery}}); err != nil {
		t.Fatal(err)
	}
	browser := pair.openReader(t, newTestServer(t, other), "carol")
	setAwareness(t, browser, aliceClient, cursorOf("carol", 1))
	testwait.Eventually(t, "the owner to hear the browser on task C", func() bool {
		return pair.taskA.awarenessRelay.hearsRemote(room)
	})
	takeQueryOwner(t, pair.taskA, room)
	if pair.taskA.srv.GetDoc(room) != nil || pair.taskB.awarenessRelay.hearsRemote(room) {
		t.Fatal("the owner holds a room or the rebuilder hears the browser, so the owner's answer is not needed")
	}
	corruptStoredHistory(t, pair.database, room)
	history := historyCountOf(t, pair.taskB, room)
	versions := savedVersionsOf(t, pair.taskB, room)

	_, _, err := rebuildDocument(t, pair.taskB, room, nil)

	requireLiveRebuildRefusal(t, err, savedVersion(t, pair.database, room), roomOpenElsewhere, askAfterTwoMinutes)
	if after := historyCountOf(t, pair.taskB, room); after != history {
		t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
	}
	if after := savedVersionsOf(t, pair.taskB, room); !maps.Equal(after, versions) {
		t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
	}
}

func TestARebuildRefusesAnOwnershipChangeOrLockAfterItsJudgement(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{true, false} {
		name := "ownership moved"
		if !moved {
			name = "ownership row locked"
		}
		t.Run(name, func(t *testing.T) {
			service, room := newTestService(t)
			ctx := testwait.Context(t)
			service.settle = time.Hour
			seedServiceText(t, service, room, "before\n")
			if err := service.Evict(ctx, room); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
				t.Fatalf("give up the document before judgement: %v", err)
			}
			other, _ := newTestServiceInstance(t, storetest.SecondProcess(t, service.store))
			gate, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the ownership lock: %v", err)
			}
			defer gate.Rollback(ctx)
			persist := &rebuildCaptureStore{VersionedStore: service.persistence}
			persist.beforeRebuild = func() {
				if moved {
					takeQueryOwner(t, other, room)
				} else if _, err := gate.Exec(ctx, `select 1 from doc_room_state where artifact_id = $1 for no key update`, room); err != nil {
					t.Fatalf("lock the ownership row after judgement: %v", err)
				}
			}
			service.persistence = persist
			corruptStoredHistory(t, service.store, room)
			if _, err := service.persistence.LoadDocument(ctx, room); !errors.Is(err, ErrDocumentUnloadable) {
				t.Fatalf("the corrupted history loads before the rebuild: %v", err)
			}
			before, err := readHistoryHead(ctx, service.store.Pool, room)
			if err != nil {
				t.Fatal(err)
			}
			history := historyCountOf(t, service, room)
			versions := savedVersionsOf(t, service, room)

			_, _, err = rebuildDocument(t, service, room, nil)

			requireLiveRebuildRefusal(t, err, savedVersion(t, service.store, room),
				"ownership changed or another transaction locked its ownership row", readAgainFirst)
			if after, err := readHistoryHead(ctx, service.store.Pool, room); err != nil || after != before {
				t.Fatalf("the refused rebuild moved the history from %+v to %+v: %v", before, after, err)
			}
			if after := historyCountOf(t, service, room); after != history {
				t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, service, room); !maps.Equal(after, versions) {
				t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
			}
			if _, err := service.persistence.LoadDocument(ctx, room); !errors.Is(err, ErrDocumentUnloadable) {
				t.Fatalf("the refused rebuild repaired the invalid history: %v", err)
			}
		})
	}
}

func TestARebuildJudgesItsOwnerAgainUnderTheDocumentsLock(t *testing.T) {
	t.Parallel()
	owner, next := uuid.NewString(), uuid.NewString()
	for _, test := range []struct {
		name   string
		live   string
		moves  bool
		probed []string
	}{
		{name: "the owner stays gone", probed: []string{owner, owner}},
		{name: "the owner returns", live: owner, probed: []string{owner, owner}},
		{name: "a live process takes the document", live: next, moves: true, probed: []string{owner, next}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			ctx := testwait.Context(t)
			var mu sync.Mutex
			var live string
			var probed []string
			service.roomBus = roombus.New(roombus.None(), service.processID, roombus.Options{})
			service.roomOwners = roomowner.New(service.processID, func(_ context.Context, process string) error {
				mu.Lock()
				defer mu.Unlock()
				probed = append(probed, process)
				if process == live {
					return nil
				}
				return roombus.ErrOwnerGone
			})
			service.persistence.pgVersioned().owners = service.roomOwners
			service.settle = time.Hour
			seedServiceText(t, service, room, "before\n")
			if err := service.Evict(ctx, room); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			give := func(process string) {
				t.Helper()
				if _, err := service.store.Pool.Exec(ctx, `
					update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1
				`, room, process); err != nil {
					t.Fatalf("give the document to process %s: %v", process, err)
				}
			}
			give(owner)
			corruptStoredHistory(t, service.store, room)
			history := historyCountOf(t, service, room)
			versions := savedVersionsOf(t, service, room)
			gate, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the document's lock: %v", err)
			}
			defer gate.Rollback(ctx)
			if err := lockDocumentRoom(ctx, gate, room); err != nil {
				t.Fatal(err)
			}
			backends, rebuilt := make(chan uint32, 1), make(chan error, 1)
			go func() {
				rebuilt <- joinedWrite(service, func(ctx context.Context) error {
					backends <- ledgerFrom(ctx).tx.Conn().PgConn().PID()
					_, _, err := service.RebuildDocument(ctx, room, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
					return err
				})
			}()
			backend := testwait.Receive(t, "the rebuild's transaction to begin", backends)
			if err, early := storetest.WaitForQueuedBehind(t, gate, backend, rebuilt); early {
				t.Fatalf("the rebuild returned (%v) before it queued for the document's lock", err)
			}
			mu.Lock()
			live = test.live
			mu.Unlock()
			if test.moves {
				give(next)
			}
			standing, err := roomowner.Read(ctx, service.store.Pool, room)
			if err != nil {
				t.Fatal(err)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatalf("let the document's lock go: %v", err)
			}

			err = testwait.Receive(t, "the rebuild to return once it could lock the document", rebuilt)

			mu.Lock()
			asked := slices.Clone(probed)
			mu.Unlock()
			if !slices.Equal(asked, test.probed) {
				t.Errorf("the rebuild asked whether %q live, want %q", asked, test.probed)
			}
			after, readErr := roomowner.Read(ctx, service.store.Pool, room)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if test.live == "" {
				if err != nil {
					t.Fatalf("rebuild a document whose owner stays gone: %v", err)
				}
				if want := (roomowner.Standing{Room: room, Owner: service.processID, Fence: standing.Fence + 1}); after != want {
					t.Fatalf("the rebuild left the ownership %+v, want %+v", after, want)
				}
				return
			}
			requireLiveRebuildRefusal(t, err, savedVersion(t, service.store, room), roomOwnerUnanswered, askAfterTwoMinutes)
			if after != standing {
				t.Fatalf("the refused rebuild moved the ownership from %+v to %+v", standing, after)
			}
			if after := historyCountOf(t, service, room); after != history {
				t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, service, room); !maps.Equal(after, versions) {
				t.Fatalf("the refused rebuild changed the saved versions from %v to %v", versions, after)
			}
		})
	}
}

func TestARebuildInterruptedAtItsTakeStoresNothingAndCanRunAgain(t *testing.T) {
	t.Parallel()
	errAnswerLost := errors.New("the take's answer was lost")
	for _, test := range []struct {
		name  string
		taken func(end context.CancelFunc) error
		want  error
	}{
		{"the take's answer is lost", func(context.CancelFunc) error { return errAnswerLost }, errAnswerLost},
		{"the request ends once the take has run", func(end context.CancelFunc) error { end(); return nil }, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, room := newTestService(t)
			ctx := testwait.Context(t)
			service.settle = time.Hour
			seedServiceText(t, service, room, "before\n")
			if err := service.Evict(ctx, room); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
				t.Fatalf("give up the document before the rebuild: %v", err)
			}
			persist := &rebuildCaptureStore{VersionedStore: service.persistence}
			service.persistence = persist
			corruptStoredHistory(t, service.store, room)
			standing, err := roomowner.Read(ctx, service.store.Pool, room)
			if err != nil || standing.Owner != "" {
				t.Fatalf("the document's ownership before the rebuild is %+v (%v), want no owner", standing, err)
			}
			history := historyCountOf(t, service, room)
			versions := savedVersionsOf(t, service, room)
			takes := 0

			err = joinedWrite(service, func(ctx context.Context) error {
				ctx, end := context.WithCancel(ctx)
				defer end()
				persist.taken = func() error {
					takes++
					return test.taken(end)
				}
				_, _, err := service.RebuildDocument(ctx, room, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
				return err
			})

			if takes != 1 || !errors.Is(err, test.want) {
				t.Fatalf("the rebuild took the document %d times and answered %v, want one take and %v", takes, err, test.want)
			}
			if after, err := roomowner.Read(ctx, service.store.Pool, room); err != nil || after != standing {
				t.Fatalf("the interrupted rebuild moved the ownership from %+v to %+v: %v", standing, after, err)
			}
			if after := historyCountOf(t, service, room); after != history {
				t.Fatalf("the interrupted rebuild changed the history from %+v to %+v", history, after)
			}
			if after := savedVersionsOf(t, service, room); !maps.Equal(after, versions) {
				t.Fatalf("the interrupted rebuild changed the saved versions from %v to %v", versions, after)
			}

			persist.taken = nil
			if _, _, err := rebuildDocument(t, service, room, nil); err != nil {
				t.Fatalf("rebuild again after the interrupted rebuild: %v", err)
			}
			want := roomowner.Standing{Room: room, Owner: service.processID, Fence: standing.Fence + 1}
			if after, err := roomowner.Read(ctx, service.store.Pool, room); err != nil || after != want {
				t.Fatalf("the second rebuild left the ownership %+v (%v), want %+v", after, err, want)
			}
		})
	}
}

func unloadableDocument(t *testing.T, owned bool) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	room := createDocument(t, database, "# First")
	_, url := testnats.Start(t)
	service := newBusServiceOnClock(t, database, newBusRooms(t, url, "rebuild"), nil)
	ctx := testwait.Context(t)
	service.settle = time.Hour
	seedServiceText(t, service, room, "before\n")
	if err := service.Evict(ctx, room); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	corruptStoredHistory(t, service.store, room)
	if owned {
		takeQueryOwner(t, service, room)
		return service, room
	}
	if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
		t.Fatalf("give up the document before the rebuild: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_room_state where artifact_id = $1`, room); err != nil {
		t.Fatalf("take the document's room state row out: %v", err)
	}
	return service, room
}

func endRebuild(t *testing.T, service *Service, room string, wrap func(pgx.Tx) pgx.Tx, end func(context.Context, *Ledger) error) error {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rebuild: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, wrap(tx))
	defer ledger.Discard()
	if _, _, err := service.RebuildDocument(joined, room, nil, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		return err
	}
	return end(joined, ledger)
}

func requireOwnership(t *testing.T, service *Service, want roomowner.Standing, owns bool) {
	t.Helper()
	ctx := testwait.Context(t)
	if after, err := roomowner.Read(ctx, service.store.Pool, want.Room); err != nil || after != want {
		t.Fatalf("the rebuild left the ownership %+v (%v), want %+v", after, err, want)
	}
	if got := service.roomOwners.Owns(want.Room); got != owns {
		t.Errorf("after the rebuild, Owns answered %t, want %t", got, owns)
	}
	releasing, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := service.roomOwners.ReleaseAll(releasing, service.store.Pool); err != nil {
		t.Errorf("give up every document after the rebuild: %v", err)
	}
	want.Owner = ""
	if after, err := roomowner.Read(ctx, service.store.Pool, want.Room); err != nil || after != want {
		t.Errorf("the give-up left the ownership %+v (%v), want %+v", after, err, want)
	}
}

func TestARolledBackRebuildLeavesTheOwnershipThatStoodBefore(t *testing.T) {
	t.Parallel()
	errStopped := errors.New("the rebuild's request stopped")
	unwrapped := func(tx pgx.Tx) pgx.Tx { return tx }
	beforeCommit := func(context.Context, *Ledger) error { return errStopped }
	atLastRead := func(ctx context.Context, ledger *Ledger) error {
		return ledger.CommitReading(ctx, func(context.Context, pgx.Tx) error { return errStopped })
	}
	loseTake := func(tx pgx.Tx) pgx.Tx {
		return &takeAnswerTx{Tx: tx, taken: func() error { return errStopped }}
	}
	for _, test := range []struct {
		name  string
		owned bool
		wrap  func(pgx.Tx) pgx.Tx
		end   func(context.Context, *Ledger) error
	}{
		{name: "no room state, discarded before its rollback", wrap: unwrapped, end: beforeCommit},
		{name: "no room state, rolled back by its commit", wrap: unwrapped, end: atLastRead},
		{name: "no room state, the take's answer lost", wrap: loseTake, end: beforeCommit},
		{name: "owned, discarded before its rollback", owned: true, wrap: unwrapped, end: beforeCommit},
		{name: "owned, rolled back by its commit", owned: true, wrap: unwrapped, end: atLastRead},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, room := unloadableDocument(t, test.owned)
			before, err := roomowner.Read(testwait.Context(t), service.store.Pool, room)
			if err != nil || (before.Owner == service.processID) != test.owned {
				t.Fatalf("the ownership before the rebuild is %+v (%v), want this process to own it: %t", before, err, test.owned)
			}
			if err := endRebuild(t, service, room, test.wrap, test.end); !errors.Is(err, errStopped) {
				t.Fatalf("the rebuild answered %v, want %v", err, errStopped)
			}
			requireOwnership(t, service, before, test.owned)
		})
	}
}

func TestARebuildWhoseCommitAnswerIsLostKeepsItsOwnership(t *testing.T) {
	t.Parallel()
	service, room := unloadableDocument(t, false)
	err := endRebuild(t, service, room,
		func(tx pgx.Tx) pgx.Tx { return lostCommitAnswerTx{Tx: tx} },
		func(ctx context.Context, ledger *Ledger) error { return ledger.Commit(ctx) })
	if !errors.Is(err, errCommitAnswerLost) {
		t.Fatalf("the rebuild answered %v, want %v", err, errCommitAnswerLost)
	}
	requireOwnership(t, service, roomowner.Standing{Room: room, Owner: service.processID, Fence: 1}, true)
}

func TestTwoRebuildsOnTwoProcessesAtOnceReplaceTheHistoryOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seedServiceText(t, taskA, artifactID, "before\n")
	corruptStoredHistory(t, database, artifactID)
	head := storedHead(t, database, artifactID)
	saved := savedVersion(t, database, artifactID)

	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner-locked transaction: %v", err)
	}
	defer gate.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, gate, artifactID); err != nil {
		t.Fatalf("lock the document's owner: %v", err)
	}
	results := make(chan error, 2)
	for _, service := range []*Service{taskA, taskB} {
		go func() {
			results <- joinedWrite(service, func(ctx context.Context) error {
				_, _, err := service.RebuildDocument(ctx, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
				return err
			})
		}()
	}
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	var succeeded int
	var refusals []error
	for range 2 {
		if err := <-results; err == nil {
			succeeded++
		} else {
			refusals = append(refusals, err)
		}
	}
	if succeeded != 1 || len(refusals) != 1 || !errors.Is(refusals[0], ErrDocumentLive) || !strings.Contains(refusals[0].Error(), "changed while it was being rebuilt") {
		t.Fatalf("two rebuilds at once: %d succeeded, refusals %v; want one success and one ErrDocumentLive for the moved head", succeeded, refusals)
	}
	requireLiveRebuildRefusal(t, refusals[0], saved, "changed while it was being rebuilt", "Another rebuild may already have repaired the document: read it again, and ask a person whether to rebuild it only if it still does not load")
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&rows); err != nil {
		t.Fatalf("count the rebuilt rows: %v", err)
	}
	if after := storedHead(t, database, artifactID); rows != 1 || after != head+1 {
		t.Fatalf("after the rebuilds the history holds %d rows at head %d, want the one row a single rebuild seeds at %d", rows, after, head+1)
	}
}

func requireLiveRebuildRefusal(t *testing.T, err error, saved int, cause, next string) {
	t.Helper()
	if !errors.Is(err, ErrDocumentLive) {
		t.Fatalf("the rebuild = %v, want ErrDocumentLive", err)
	}
	message := err.Error()
	for _, want := range []string{
		cause,
		"so Dispatch refused the rebuild.",
		fmt.Sprintf("A rebuild from the latest saved version, %d, discards every edit made after it.", saved),
		next,
	} {
		if !strings.Contains(message, want) {
			t.Errorf("the refusal %q does not say %q", message, want)
		}
	}
	for _, advice := range []string{"markdown", "replace", "retry", "close its editors", "before rebuilding", "either"} {
		if strings.Contains(message, advice) {
			t.Errorf("the refusal %q offers a repair a person did not decide (%q)", message, advice)
		}
	}
}
