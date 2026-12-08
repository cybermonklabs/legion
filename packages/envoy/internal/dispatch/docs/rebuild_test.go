package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rebuildUpdateItems is the number of items each update of oversizedHistory prepends to its
// array; eleven updates of them exceed ygo's cap of 1<<20 items in one update.
const rebuildUpdateItems = 100_000

// rebuildHistoryClient is the client oversizedHistory's updates are written as. ygo's crdt.New
// draws a 32-bit client at random (crdt.NewClientID); any one of them makes the same history.
const rebuildHistoryClient = 3_141_592_653

// oversizedArray is the name of the root array oversizedHistory's items are prepended to.
const oversizedArray = "oversized"

// oversizedHistory is eleven updates one client made in turn, each prepending rebuildUpdateItems
// items of one integer each to the array oversizedArray. Each update is accepted on its own:
// AppendUpdate decodes it into an empty document (validateUpdate), where the first integrates and
// each later one parks whole behind the clock gap the earlier ones leave, within the pending cap
// that decode runs under (PgVersioned.maxPendingItems, maxUpdateItems). Merged, they are one
// client's 1.1 million items, which ygo refuses from that client's header before it integrates
// any (ygo's crdt/update.go decodeStructs, against maxV2Items), so the history cannot load and no
// load of it walks a million items first.
//
// That cap counts structs of any kind, so each item is a struct of its own that holds one
// integer: the lightest struct a client writes, where a paragraph is a whole shared type.
//
// The updates are written in ygo's V1 encoding directly (prependedIntegers), not made through a
// document: a document integrates every one of the 1.1 million items before it can encode them,
// and the bytes are the same. Each call first holds that encoding to the one a document makes of
// three updates of three prepended integers (integersPrependedThroughADocument), so a ygo whose
// encoding of them moves fails the caller here rather than handing it a history of another shape.
func oversizedHistory(t *testing.T) [][]byte {
	t.Helper()
	written := prependedIntegers(rebuildHistoryClient, 3, 3)
	if made := integersPrependedThroughADocument(rebuildHistoryClient, 3, 3); !slices.EqualFunc(written, made, bytes.Equal) {
		t.Fatalf("three updates of three prepended integers: prependedIntegers writes %x, a ygo document encodes %x", written, made)
	}
	return prependedIntegers(rebuildHistoryClient, 11, rebuildUpdateItems)
}

// prependedIntegers is the V1 updates a document of client makes when it inserts the integer 1 at
// index 0 of its array oversizedArray items times in each of updates transactions, as ygo encodes
// them (crdt/update.go encodeV1Locked, encodeItem, encodeContent). Each update is one struct group
// of the client's next items clocks and no deletions. Each item is a separate Any content struct
// (wire tag 8) of one value, which lib0's Any writes as an integer (encoding.Encoder's WriteAny).
// A prepended item's right origin is the item inserted just before it, at its clock less one.
// The array's very first item has no origin, so it names its parent, the root array, instead.
func prependedIntegers(client uint64, updates, items int) [][]byte {
	const (
		anyItem         = 8    // wire tag of ContentAny
		hasRightOrigin  = 0x40 // info flag: the right origin's ID follows
		namedRootParent = 1    // parent info: a root type, by name
	)
	encoded := make([][]byte, updates)
	for index := range encoded {
		start := uint64(index * items)
		encoded[index] = encoding.EncodeBytes(func(enc *encoding.Encoder) {
			enc.WriteVarUint(1) // one client's struct group
			enc.WriteVarUint(uint64(items))
			enc.WriteVarUint(client)
			enc.WriteVarUint(start)
			for clock := start; clock < start+uint64(items); clock++ {
				if clock == 0 {
					enc.WriteUint8(anyItem)
					enc.WriteUint8(namedRootParent)
					enc.WriteVarString(oversizedArray)
				} else {
					enc.WriteUint8(anyItem | hasRightOrigin)
					enc.WriteVarUint(client)
					enc.WriteVarUint(clock - 1)
				}
				enc.WriteVarUint(1) // the content's one value
				enc.WriteAny(1)
			}
			enc.WriteVarUint(0) // no client's deletions
		})
	}
	return encoded
}

// integersPrependedThroughADocument is what prependedIntegers writes, made the way a ygo document
// makes it: a document of client inserts the integer 1 at index 0 of its array oversizedArray
// items times in each of updates transactions, and each update is what the transaction added.
func integersPrependedThroughADocument(client uint64, updates, items int) [][]byte {
	doc := crdt.New(crdt.WithClientID(crdt.ClientID(client)))
	array := doc.GetArray(oversizedArray)
	encoded := make([][]byte, updates)
	for index := range encoded {
		before := doc.StateVector()
		doc.Transact(func(transaction *crdt.Transaction) {
			for range items {
				array.Insert(transaction, 0, []any{1})
			}
		})
		encoded[index] = crdt.EncodeStateAsUpdateV1(doc, before)
	}
	return encoded
}

// rebuildDocument is rebuildDocumentWithin on context.Background().
func rebuildDocument(t *testing.T, service *Service, artifactID string, markdown *string) (RebuildReport, VersionResult, error) {
	t.Helper()
	return rebuildDocumentWithin(t, context.Background(), service, artifactID, markdown)
}

// rebuildDocumentWithin rebuilds on ctx the way the route does: inside a transaction joined with
// Service.Join, committed only when the rebuild succeeds.
func rebuildDocumentWithin(t *testing.T, ctx context.Context, service *Service, artifactID string, markdown *string) (RebuildReport, VersionResult, error) {
	t.Helper()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin rebuild: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	report, written, err := service.RebuildDocument(joined, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit rebuild: %v", err)
	}
	return report, written, nil
}

// A history that exceeds ygo's merged-update item cap cannot load. Rebuilding it preserves the
// latest saved version, advances the durable cursor, and leaves the artifact's version history.
// Until the rebuild's transaction ends its room refuses loads and a second rebuild, which would
// read the old history the transaction has not yet replaced; once it commits, the room opens.
func TestRebuildDocumentRestoresDocumentThatCannotLoad(t *testing.T) {
	// Not parallel: its history and cold read are those of
	// TestAnUndecodableHistoryLoadsAsDocumentUnloadable, whose decodes of the full-size history
	// hold memory that would overlap the other tests' allocations, with the race detector's
	// overhead on top, taking the binary toward the step's RACE_MEM_LIMIT_KB. Its cold read's fold
	// is bounded on a clock nothing moves, so it runs to its end (coldFoldService).
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	persistence := NewPgVersioned(database)
	for _, update := range oversizedHistory(t) {
		if _, err := persistence.AppendUpdate(context.Background(), artifactID, update); err != nil {
			t.Fatalf("append accepted history update: %v", err)
		}
	}

	service := coldFoldService(t, database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown rebuilt service: %v", err)
		}
	})
	// The read meets the history that does not decode itself, the state a rebuild repairs.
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
	report, written, err := service.RebuildDocument(joined, artifactID, nil, model.Actor{Kind: "user", ID: "alice"})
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

// refusedDeleteRangeUpdate is a V1 update with no structs and one delete range, which ygo refuses
// whenever it decodes it: clock + length passes 2^53-1, the highest clock a Yjs peer can make and
// the highest ygo's own state encodings carry. An earlier release took such an update, so a
// document stored before this one's ygo can hold it; AppendUpdate refuses it now.
func refusedDeleteRangeUpdate(client, clock, length uint64) []byte {
	return encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarUint(0) // no struct groups
		enc.WriteVarUint(1) // one client's deletions
		enc.WriteVarUint(client)
		enc.WriteVarUint(1) // one range
		enc.WriteVarUint(clock)
		enc.WriteVarUint(length)
	})
}

// A stored history ygo refuses from its clocks reads as a document that cannot load
// (ErrDocumentUnloadable), the answer every history that does not decode gets. Such a history
// does not even merge: the fold cannot apply the refused update, so the stored updates are served
// merged (stateThrough), and the merge refuses them as the apply did. A read that meets a merge
// ygo will not make must still name the document unloadable, which tells the caller the document
// is the one a person decides to rebuild, rather than a server fault it should retry past.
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

	service := newSchemaRepairService(t, database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown service: %v", err)
		}
	})
	if _, err := service.Text(ctx, artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("read the history ygo refuses: %v, want ErrDocumentUnloadable", err)
	}
}

// A stored history ygo refuses from its clocks reads as a document that cannot load, and the
// answer offers a rebuild from the latest saved version. The repair it offers must work: the
// rebuild reads the latest saved version, not the history that cannot load, so it restores the
// document. A read that offers no rebuild for this cause would be the other way to keep the answer
// true, and the test accepts it; what it refuses is an offered rebuild that then fails.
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

	service := newSchemaRepairService(t, database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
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

// A resident room remains live even when no writer holds its advisory lock, so the server registry
// refuses rebuilding it without changing durable history. The refusal names what a rebuild would
// discard, names no other repair, and tells the caller to stop and ask a person.
func TestRebuildDocumentRefusesALiveRoom(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	drainsToTheGiveUp(t, service)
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

// rebuildCaptureStore counts rebuilds, and while invalid loads the stored document once, of either
// kind (a room's or a cold read's), as a history that does not decode at the head it stands at.
type rebuildCaptureStore struct {
	VersionedStore
	invalid  bool
	rebuilds int
}

func (s *rebuildCaptureStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if s.invalid {
		s.invalid = false
		head, err := s.VersionedStore.Head(ctx, room)
		if err != nil {
			return persistence.LoadResult{}, err
		}
		return persistence.LoadResult{Update: []byte{0xff}, Version: head}, nil
	}
	return s.VersionedStore.Load(ctx, room)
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

func (s *rebuildCaptureStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, seed []byte) (RebuildReport, error) {
	s.rebuilds++
	return s.VersionedStore.RebuildTx(ctx, tx, room, loaded, seed)
}

func TestRebuildDocumentWritesThroughItsInjectedPersistence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	persist := &rebuildCaptureStore{
		VersionedStore: NewPgVersioned(database),
		invalid:        true,
	}
	service := New(Deps{Store: database, Persistence: persist, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	replacement := "replacement\n"
	if _, _, err := rebuildDocument(t, service, artifactID, &replacement); err != nil {
		t.Fatalf("rebuild document: %v", err)
	}
	if persist.rebuilds != 1 {
		t.Fatalf("injected persistence rebuild calls = %d, want 1", persist.rebuilds)
	}
}

// A rebuild from the latest version restores the server's own rendering of the document, which it
// reads back as every stored rendering is read, counting no elements: a version of 16,385
// paragraphs, past the 65,536 elements one write may make - stored before that bound, or grown past
// it by browser edits - rebuilds whole.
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
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version past the element limit: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != heavy {
		t.Fatalf("the rebuilt document reads %d bytes (%v), want the version's %d", len(text), err, len(heavy))
	}
}

// storeLatestVersion makes markdown the latest saved version of artifactID, as a build that wrote
// it stored it, and returns a service whose next load of the document's history does not decode,
// the one state a rebuild repairs. The service is shut down when the test ends.
func storeLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) *Service {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, markdown); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	return service
}

// A rebuild from the latest saved version reads markdown the request did not send. A version that
// holds an element this build does not know, which a newer build wrote during a release, is newer
// content (ErrDocNewerContent), as every read of the document is, and not invalid markdown of the
// caller's. Nothing is replaced.
func TestARebuildFromAVersionHoldingNewerContentIsRefusedAsNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	newer := "before\n\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, newer)
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrInvalidMarkdown) {
		t.Fatalf("rebuild from a version holding newer content: %v, want ErrDocNewerContent and not ErrInvalidMarkdown", err)
	}
	if !strings.Contains(err.Error(), UnknownElementForTest) {
		t.Errorf("the refusal %q does not name the element %q", err, UnknownElementForTest)
	}
}

// A version that holds an element this build reads but may not create yet holds content the
// document already stored, so a rebuild from it restores that content: the seed puts back what the
// version holds and creates nothing.
func TestARebuildFromAVersionHoldingAnElementThisBuildCannotCreateRestoresIt(t *testing.T) {
	// Not parallel: it stages a block in pmdoc's schema manifest for the whole process
	// (pmdoc.UseStagedBlockForTest).
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	staged := "before\n\n:::future{#future-1}\nBody.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, staged)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version holding an element this build cannot create: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != staged {
		t.Fatalf("the rebuilt document reads %q (%v), want the version's %q", text, err, staged)
	}
}

// A rebuild whose seed holds more items than ygo decodes in one update (maxUpdateItems) is refused
// as too large to store, as an append of such an update is (AppendUpdateTx), not failed as a fault:
// the route answers it 413 CAP_EXCEEDED rather than 500. 160,000 empty list items make about 1.12
// million items, from 320 KB of markdown, and replace no history.
func TestARebuildWhoseSeedPassesTheItemCapIsRefusedAsTooLarge(t *testing.T) {
	// Not parallel: alone under the race detector it holds 509 to 623 MB of live heap after a
	// collection, and its heap reaches 0.95 to 1.19 GB (build-cluster runs legion-race-docssoak-1
	// and -3); with the detector's shadow of it that is about three times as much, so beside the
	// package's other tests it would take the binary toward the step's 8 GB RACE_MEM_LIMIT_KB.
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
	service := New(Deps{Store: database, Persistence: persist, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.HasPrefix(err.Error(), "document too large to store: ") || !strings.Contains(err.Error(), fmt.Sprintf("exceed the %d", maxUpdateItems)) {
		t.Fatalf("rebuild from a version past ygo's item cap: %v, want ErrDocumentTooLarge naming the cap, unwrapped", err)
	}
	if after := history(t); after != before {
		t.Fatalf("the refused rebuild changed the document history from %q to %q", before, after)
	}
}

// Markdown a caller supplies to a rebuild is weighed as a new document's is (SeedText): its
// rendering, which can run longer than what was sent, may hold no more than one upload. 16,384
// headings of exactly 1 MiB, which render as 1,064,959 bytes, are refused and replace no history;
// the same headings two bytes shorter rebuild the document. The two rebuilds are independent, so
// each runs beside the other on a document and a database of its own.
func TestARebuildFromSuppliedMarkdownIsWeighedAsANewDocument(t *testing.T) {
	t.Parallel()
	headings := func(width int) string {
		return strings.Repeat("# "+strings.Repeat("a", width-3)+"\n", 16_384)
	}
	// rebuilding is a document whose history does not load, and a service that rebuilds it through
	// a store counting the histories it replaced.
	rebuilding := func(t *testing.T) (*Service, *rebuildCaptureStore, string) {
		t.Helper()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "before\n")
		persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
		service := New(Deps{Store: database, Persistence: persist, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service, persist, artifactID
	}
	t.Run("headings whose rendering passes one upload", func(t *testing.T) {
		t.Parallel()
		service, persist, artifactID := rebuilding(t)
		long := headings(64)
		if _, _, err := rebuildDocument(t, service, artifactID, &long); !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), "1064959 bytes") {
			t.Fatalf("rebuild from 1 MiB of headings that render as 1,064,959 bytes: %v, want ErrDocumentTooLarge naming the rendering", err)
		}
		if persist.rebuilds != 0 {
			t.Fatalf("the refused rebuild replaced the history %d times, want none", persist.rebuilds)
		}
	})
	t.Run("headings whose rendering fits", func(t *testing.T) {
		t.Parallel()
		service, persist, artifactID := rebuilding(t)
		short := headings(62)
		if _, _, err := rebuildDocument(t, service, artifactID, &short); err != nil {
			t.Fatalf("rebuild from headings whose rendering fits: %v", err)
		}
		if persist.rebuilds != 1 {
			t.Fatalf("the rebuild that fits replaced the history %d times, want once", persist.rebuilds)
		}
	})
}

// A rebuild from supplied markdown writes a version only where the latest version does not hold
// its rendering. A latest version another renderer version wrote holds it in that renderer's
// spelling where its markdown reads as the rendering, so a rebuild from the document's own
// markdown writes no version and an approval of that version still reads approved; markdown that
// changes the document still writes one.
func TestARebuildFromMarkdownTheLatestVersionHoldsInAnotherSpellingWritesNoVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	same := createDocument(t, database, looseList)
	approved := respellLatestVersion(t, database, same, respelledLooseList)
	approveStoredVersion(t, database, same, approved, "alice")
	changed := createDocument(t, database, looseList)
	stored := respellLatestVersion(t, database, changed, respelledLooseList)
	persist := &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}
	service := New(Deps{Store: database, Persistence: persist, ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t))})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })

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

// An ask whose question is empty and whose options follow is kept where the document service
// already holds it and refused where a caller writes it: the live tree stores it, since a person's
// edit can empty a question and this package repairs such a block through its question
// (refuseEmptyQuestionEdit); a rebuild from the document's own stored markdown restores it, so
// nothing the store holds is left with no way back; and the same bytes written as a caller's
// markdown, where that ask is new, are refused by name, since no one can answer options with no
// question. A replacement that leaves the ask as it was stores, as every ask rule here is held to
// the asks a write makes or changes (refuseChangedAsks).
func TestAnAskWrittenWithOptionsAndNoQuestion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := newSchemaRepairService(t, database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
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
	settleWhenDurable(t, service, artifactID)

	stored, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("the tree path: %v, want the document stored", err)
	}
	if !strings.Contains(stored, ":::ask{#ask-options") || strings.Contains(stored, "Which month?") {
		t.Fatalf("the tree path stored %q, want the ask with its options and no question", stored)
	}

	// A document whose latest version holds those bytes, with nothing live, rebuilds.
	second := createDocument(t, database, "before\n")
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set markdown = $2 where artifact_id = $1`, second, stored); err != nil {
		t.Fatalf("store the version: %v", err)
	}
	// The rebuild path runs for a document that does not load, which is the maintenance case:
	// rebuildCaptureStore{invalid: true} is how rebuild_test stands one up.
	rebuilding := New(Deps{
		Store:                 database,
		Persistence:           &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true},
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), rebuilding); err != nil {
			t.Errorf("shutdown rebuilding service: %v", err)
		}
	})
	if _, _, err := rebuildDocument(t, rebuilding, second, nil); err != nil {
		t.Fatalf("rebuilding the stored version: %v, want it rebuilt", err)
	}
	if text, err := rebuilding.Text(context.Background(), second); err != nil || text != stored {
		t.Fatalf("the rebuild restored %q (%v), want the stored bytes", text, err)
	}

	// The same bytes as a caller's markdown, into a document where that ask is new.
	var invalid *ErrInvalidAskBlock
	third := createDocument(t, database, "")
	fresh := newSchemaRepairService(t, database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), fresh); err != nil {
			t.Errorf("shutdown fresh service: %v", err)
		}
	})
	seedServiceText(t, fresh, third, "before\n")
	if _, err := joinedReplaceText(fresh, third, stored, model.Actor{Kind: "user", ID: "alice"}); !errors.As(err, &invalid) {
		t.Fatalf("the same bytes written into another document: %v, want ErrInvalidAskBlock", err)
	} else if !strings.Contains(err.Error(), "options and no question") {
		t.Fatalf("leg 3 refused with %v, want the refusal to name the missing question", err)
	}
	// The same bytes over the document that already holds that ask unchanged are stored,
	// since a replacement is held to the ask rule for the asks it writes or changes
	// (refuseChangedAsks), which is how main reads it too.
	if _, err := joinedReplaceText(service, artifactID, stored, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the same bytes over the document holding that ask: %v, want it stored", err)
	}
}

// settleWhenDurable runs the room's settlement at its current generation once every live update
// is durable, as settleCurrentGeneration does, with no bound of its own on the two waits before
// it: the service's waits for the room's updates to reach persistence and then to land
// (waitForPendingUpdates, waitForDurableAppends) end on those facts, under the shared wait's
// bound alone (testwait.Context), however long a loaded machine takes to land an append.
func settleWhenDurable(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's live updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's live updates to become durable: %v", err)
	}
	settleNow(service, artifactID)
}

// corruptStoredHistory makes artifactID's stored history one update ygo cannot decode, at the head
// it stood at, so a rebuild has something to rebuild and no room's cursor moves. It announces
// nothing, so no room of the document hears of it.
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

// A rebuild asks every other process whether it holds a room of the document (plan D9): task B's
// room is resident, so a rebuild through task A, whose own server holds none, is refused as live
// and replaces nothing, though the stored history cannot load. Before the holds query task A
// asked only its own rooms and replaced the history under task B's. The refusal says what the
// in-process refusal says: the saved version a rebuild would discard every edit after, and that
// the caller stops and asks a person, with no other repair, such as a replacement from markdown.
func TestARebuildIsRefusedWhileAnotherProcessHoldsTheRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	// Both processes run on one fake nothing moves, so neither the bound on task B's send of its
	// answer to task A's holds query (roomSyncSendTimeout) nor task A's wait for that answer
	// (roomQueries) ends before the answer comes: the refusal is what this test reads, and an
	// answer a loaded machine is slow to carry across Postgres must still reach it. The rebuild
	// runs on the shared wait's context (testwait.Context), so an answer that never comes ends the
	// holds query where the test gives up, and requireLiveRebuildRefusal fails the test by name.
	// Each process's listener hub runs on a held clock (pglisten.Hub.Clock, clocktest.Held), so
	// its idle wait never ends into a ping whose bound could drop the connection task A's query
	// crosses: the query has no catch-up after a reconnect. On that clock the LISTEN's bound and
	// the redial's backoff never fire either: a correct run needs neither, and a LISTEN that never
	// stands fails the test by name at the shared wait.
	serviceClock := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	taskA, _ := newTestServiceInstanceOnClock(t, database, nil, serviceClock)
	taskB, _ := newTestServiceInstanceOnClock(t, storetest.SecondProcess(t, database), nil, serviceClock)
	drainsToTheGiveUp(t, taskA)
	drainsToTheGiveUp(t, taskB)
	seedServiceText(t, taskA, artifactID, "before\n")
	runRoomSyncOnClock(t, newRoomSync(taskA), clocktest.Held())
	runRoomSyncOnClock(t, newRoomSync(taskB), clocktest.Held())
	if err := taskB.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	corruptStoredHistory(t, database, artifactID)
	if taskA.srv.GetDoc(artifactID) != nil {
		t.Fatal("task A holds a room of the document, so its own check would refuse the rebuild")
	}
	head := storedHead(t, database, artifactID)
	saved := savedVersion(t, database, artifactID)

	_, _, err := rebuildDocumentWithin(t, testwait.Context(t), taskA, artifactID, nil)
	requireLiveRebuildRefusal(t, err, saved, "is open in another Dispatch process", "Stop. Ask a person whether to rebuild the document after two minutes")
	if after := storedHead(t, database, artifactID); after != head {
		t.Fatalf("the refused rebuild moved the head from %d to %d", head, after)
	}
}

// drainsToTheGiveUp ends service's Shutdown drain where the test gives up
// (Deps.ShutdownDrainDeadline, testwait.GiveUpAt), not at production's ShutdownDrainBudget, a span
// on the wall clock that a loaded machine can outlast, and returns service. A drain that budget
// cuts short fails a cleanup that checks Shutdown's error, and leaves alive for the leak check a
// service whose cleanup does not. The shared builders already set this deadline; this helper
// also bounds a service built directly with caller-supplied dependencies.
func drainsToTheGiveUp(t *testing.T, service *Service) *Service {
	t.Helper()
	service.shutdownDrain = clock.DeadlineAt(testwait.GiveUpAt(t))
	return service
}

// Two rebuilds of one document on two processes that each loaded the same history that cannot
// load: both wait on the issue's owner lock (lockArtifactOwner) until the test lets them go, so
// each validated the old history before either replaces it. Exactly one replaces it; the other
// finds the head moved under the document's lock (RebuildTx) and is refused as live, rather than
// replacing the history the first had just rebuilt. That refusal names the saved version a
// rebuild discards every edit after and tells the caller to stop and ask a person, rather than
// to rebuild again.
func TestTwoRebuildsOnTwoProcessesAtOnceReplaceTheHistoryOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	drainsToTheGiveUp(t, taskA)
	drainsToTheGiveUp(t, taskB)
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
	// Each rebuild runs in a transaction the test began, so the test knows its backend, and the
	// owner lock is let go only once both of those backends queue behind it: a count of the
	// backends queued there is met by any other session of either process that takes the issue's
	// lock, and one rebuild could then replace the history before the other had validated it.
	answers := make([]chan error, 2)
	backends := make([]uint32, 2)
	for index, service := range []*Service{taskA, taskB} {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin rebuild %d's transaction: %v", index+1, err)
		}
		answers[index], backends[index] = make(chan error, 1), tx.Conn().PgConn().PID()
		go func() {
			answers[index] <- joinedWriteIn(service, tx, func(ctx context.Context) error {
				_, _, err := service.RebuildDocument(ctx, artifactID, nil, model.Actor{Kind: "user", ID: "alice"})
				return err
			})
		}()
	}
	for index, backend := range backends {
		if err, early := storetest.WaitForQueuedBehind(t, gate, backend, answers[index]); early {
			t.Fatalf("rebuild %d answered (%v) before its backend queued behind the issue's owner lock", index+1, err)
		}
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	var succeeded int
	var refusals []error
	for index, answer := range answers {
		if err := testwait.Receive(t, fmt.Sprintf("rebuild %d to return once the issue's owner lock was let go", index+1), answer); err == nil {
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

// joinedWriteIn is joinedWrite inside tx, a transaction the caller began, and so knows the backend
// of: it joins tx with Service.Join, runs write, and commits when write succeeds. It returns
// write's own error or the commit's, and never fails the test itself, so a goroutine may call it.
func joinedWriteIn(service *Service, tx pgx.Tx, write func(ctx context.Context) error) error {
	ctx := context.Background()
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// requireLiveRebuildRefusal holds a DOCUMENT_LIVE refusal of a rebuild to the one rule every such
// refusal keeps: it is ErrDocumentLive, says why (cause), names the latest saved version a rebuild
// from it would discard every later edit back to (saved), says what the caller does next (next),
// and offers no repair a person did not decide.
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
