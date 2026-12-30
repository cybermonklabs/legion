//go:build testhooks

package docs

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func membershipExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func membershipDone(t *testing.T, database *store.Store) bool {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(t.Context(), `select completed_at is not null
		and writers_drained_at is not null and seed_kind = 4
		and not exists (select from embedding_window_membership_owed)
		from embedding_window_membership_repair where id`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	return done
}

func activeMembershipService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	database, service := blockIndexService(t)
	membershipExec(t, database, `update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	return database, service
}

func drainMembershipWriters(t *testing.T, database *store.Store) {
	t.Helper()
	var barrier refs.WindowMembershipBarrier
	if drained, err := refs.DrainWindowMembershipWriters(t.Context(), database.Pool, &barrier); err != nil || !drained {
		t.Fatalf("drain the earlier window writers: %t, %v", drained, err)
	}
}

func finishMembership(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	var repair WindowMembershipRepair
	testwait.Eventually(t, "committed window membership repair completion", func() bool {
		if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
			t.Fatal(err)
		}
		return membershipDone(t, database)
	})
}

func TestWindowMembershipRepairResumesAllKindsAndKeepsHeldOwnerDebt(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	ctx := t.Context()
	document := createOwedDocument(t, database, service, "CORE-1", "", "membership", "First paragraph.\n\nSecond paragraph.\n", "")
	settle(t, database, document)
	comment, message, ask := seedItemsWithBlocks(t, database)
	reconcileBlockIndex(t, service, "")
	owners := map[string]string{
		refs.DocumentWindowKind: document,
		"comment_block":         "comment/" + comment,
		"message_block":         "message/" + message,
		"ask_part":              "ask/" + ask,
	}
	want := map[string]map[string][]string{}
	for kind, owner := range owners {
		want[kind] = windowsOf(t, database, kind, owner)
		if len(want[kind]) == 0 {
			t.Fatalf("fixture %s has no windows", kind)
		}
	}
	membershipExec(t, database, `update embeddings set covers = array['obsolete']
		where kind in ('document_block', 'comment_block', 'message_block', 'ask_part');
		update embedding_queue set covers = array['obsolete']
		where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')`)
	drainMembershipWriters(t, database)
	for {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Seeded {
			break
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatal(err)
	}
	if done, err := service.repairWindowOwner(ctx, "comment", comment); err == nil || done {
		t.Fatalf("held owner settled: %t, %v", done, err)
	}
	if membershipDone(t, database) {
		t.Fatal("held owner allowed completion")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	resumed := blockIndexProcess(t, database, "membership-resumed")
	finishMembership(t, database, resumed)
	for kind, owner := range owners {
		if got := windowsOf(t, database, kind, owner); !reflect.DeepEqual(got, want[kind]) {
			t.Errorf("%s windows = %v, want %v", kind, got, want[kind])
		}
	}
	if _, err := resumed.ReconcileWindowMembership(ctx, new(WindowMembershipRepair)); err != nil || !membershipDone(t, database) {
		t.Fatalf("completed repeat: %v", err)
	}
}

func TestWindowMembershipRepairKeepsUnreadyDebtAndSettlesEmptyAndAbsentSources(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	ctx := t.Context()
	comment, message, _ := seedItemsWithBlocks(t, database)
	membershipExec(t, database, `update comments set body = '' where id = $1`, comment)
	drainMembershipWriters(t, database)
	for {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Seeded {
			break
		}
	}
	membershipExec(t, database, `delete from message_block_state where message_id = $1`, message)
	if settled, err := service.repairWindowOwner(ctx, "message", message); err != nil || settled {
		t.Fatalf("missing item index: %t, %v", settled, err)
	}
	var retained bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_window_membership_owed where kind = 'message' and id = $1)
		and exists (select from message_block_state where message_id = $1 and owed_at is not null)`, message).Scan(&retained); err != nil || !retained {
		t.Fatalf("unready item lost debt or indexing request: %t, %v", retained, err)
	}
	membershipExec(t, database, `delete from messages where id = $1`, message)
	if settled, err := service.repairWindowOwner(ctx, "message", message); err != nil || !settled {
		t.Fatalf("deleted item: %t, %v", settled, err)
	}
	for _, kind := range refs.WindowMembershipRepairKinds {
		id := "00000000-0000-4000-8000-000000000001"
		membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2)`, kind, id)
		if settled, err := service.repairWindowOwner(ctx, kind, id); err != nil || !settled {
			t.Fatalf("absent %s: %t, %v", kind, settled, err)
		}
	}
	tick := reconcileBlockIndex(t, service, "")
	if tick.ItemBlocks == 0 {
		t.Fatal("ordinary indexing made no progress while repair remained owed")
	}
	finishMembership(t, database, service)
	if got := windowsOf(t, database, "comment_block", "comment/"+comment); len(got) != 0 {
		t.Fatalf("indexed empty comment has windows: %v", got)
	}
}

func TestWindowMembershipRepairDefersNewerContentAndUsesStoredVersion(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	ctx := t.Context()
	document := createOwedDocument(t, database, service, "CORE-1", "", "stored-membership", "Stored paragraph.\n", "")
	settle(t, database, document)
	reconcileBlockIndex(t, service, "")
	want := windowsOf(t, database, refs.DocumentWindowKind, document)
	if _, err := joinedReplaceText(service, document, "Stored paragraph.\n\nLive paragraph.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	drainMembershipWriters(t, database)
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
	membershipExec(t, database, `insert into artifact_version_forms (version_id, schema_version)
		select id, $2 from artifact_versions where artifact_id = $1
		on conflict (version_id) do update set schema_version = excluded.schema_version`, document, pmdoc.SchemaVersion()+1)
	if settled, err := service.repairWindowOwner(ctx, "document", document); err == nil || settled {
		t.Fatalf("newer content settled: %t, %v", settled, err)
	}
	membershipExec(t, database, `update artifact_version_forms f set schema_version = $2
		from artifact_versions v where f.version_id = v.id and v.artifact_id = $1`, document, pmdoc.SchemaVersion())
	if settled, err := service.repairWindowOwner(ctx, "document", document); err != nil || !settled {
		t.Fatalf("stored version repair: %t, %v", settled, err)
	}
	if got := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored membership changed to live membership: %v, want %v", got, want)
	}
}

type membershipWindows struct {
	marked bool
	stamp  *string
	state  *string
	rows   map[string]string
	queue  map[string]string
}

func membershipWindowsOf(t *testing.T, database *store.Store, document string) membershipWindows {
	t.Helper()
	var held membershipWindows
	if err := database.Pool.QueryRow(t.Context(), `
		select b.windows_owed_at is not null,
		       (select row(w.*)::text from embedding_window_states w
		        where w.kind = $2 and w.owner_key = $1::uuid::text),
		       (select w.block_state from embedding_window_states w
		        where w.kind = $2 and w.owner_key = $1::uuid::text),
		       (select coalesce(jsonb_object_agg(e.id, row(e.*)::text || '@' || e.xmin::text), '{}')
		        from embeddings e where e.kind = $2 and split_part(e.id, '#', 1) = $1::uuid::text),
		       (select coalesce(jsonb_object_agg(q.id, row(q.*)::text || '@' || q.xmin::text), '{}')
		        from embedding_queue q where q.kind = $2 and split_part(q.id, '#', 1) = $1::uuid::text)
		from document_block_versions b where b.artifact_id = $1::uuid
	`, document, refs.DocumentWindowKind).Scan(&held.marked, &held.stamp, &held.state, &held.rows, &held.queue); err != nil {
		t.Fatal(err)
	}
	return held
}

func membershipDocumentFacts(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	var stand string
	if err := database.Pool.QueryRow(t.Context(), `
		select (to_jsonb(b) - 'windows_owed_at')::text
		from document_block_versions b where b.artifact_id = $1
	`, document).Scan(&stand); err != nil {
		t.Fatal(err)
	}
	facts := []string{stand}
	for _, rows := range []documentRows{
		{"artifacts", `id = $1::uuid`},
		{"artifact_versions", `artifact_id = $1::uuid`},
		{"artifact_version_forms", `version_id in (select id from artifact_versions where artifact_id = $1::uuid)`},
		{"artifact_retirements", `artifact_id = $1::uuid`},
		{"document_blocks", `artifact_id = $1::uuid`},
		{"document_block_texts", `artifact_id = $1::uuid`},
		{"document_indexed_versions", `artifact_id = $1::uuid`},
		documentBlockRefRows,
		documentRefRows,
	} {
		facts = append(facts, documentRowsFingerprint(t, database, rows, document))
	}
	return facts
}

func membershipDebt(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select from embedding_window_membership_owed where kind = 'document' and id = $1)
	`, document).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
}

type membershipReadStore struct {
	VersionedStore
	reads atomic.Int64
}

func (s *membershipReadStore) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	s.reads.Add(1)
	return s.VersionedStore.DocumentStamp(ctx, room)
}

func (s *membershipReadStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	s.reads.Add(1)
	return s.VersionedStore.LoadDocument(ctx, room)
}

func membershipUnreadableSource(t *testing.T, database *store.Store, writer *Service, document, source string) {
	t.Helper()
	if source == "readable" || source == "store error" {
		return
	}
	if source == "newer content" {
		if err := writer.InjectUnknownElementForTest(t.Context(), document); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	switch source {
	case "unloadable":
		corruptStoredHistory(t, database, document)
	case "outside schema":
		if err := OutsideSchemaCorruptionsForTest[0].Corrupt(t.Context(), database, document); err != nil {
			t.Fatal(err)
		}
	case "no state":
		if err := NewPgVersioned(database).Delete(t.Context(), document); err != nil {
			t.Fatal(err)
		}
	}
}

func membershipRequireSource(t *testing.T, service *Service, document, source string) {
	t.Helper()
	markdown, blocks, hasState, err := service.indexedRead(t.Context(), document)
	switch source {
	case "readable":
		if err != nil || !hasState {
			t.Fatalf("read = state %t, %v; want readable stored state", hasState, err)
		}
	case "unloadable":
		if !errors.Is(err, ErrDocumentUnloadable) {
			t.Fatalf("read = %v, want ErrDocumentUnloadable", err)
		}
	case "outside schema":
		if !errors.Is(err, ErrDocOutsideSchema) {
			t.Fatalf("read = %v, want ErrDocOutsideSchema", err)
		}
	case "no state":
		if err != nil || hasState || markdown != "" || len(blocks) != 0 {
			t.Fatalf("read = %q, %d blocks, state %t, %v; want no state", markdown, len(blocks), hasState, err)
		}
	case "newer content":
		if !errors.Is(err, ErrDocNewerContent) {
			t.Fatalf("read = %v, want ErrDocNewerContent", err)
		}
	}
}

func membershipIndexOrdinary(t *testing.T, database *store.Store, service *Service, document string, version int) {
	t.Helper()
	owed, err := service.owedDocuments(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(owed, func(row owedDocument) bool { return row.id == document })
	if index < 0 || owed[index].version != version {
		t.Fatalf("ordinary listing = %+v, want %s at version %d", owed, document, version)
	}
	if indexed, ahead, err := service.indexOwedDocument(t.Context(), owed[index], nil); err != nil || !indexed || ahead {
		t.Fatalf("ordinary indexing = indexed %t, ahead %t, %v; want indexed", indexed, ahead, err)
	}
	if at := blockIndexAt(t, database, document); at == nil || *at != version {
		t.Fatalf("ordinary index = %v, want version %d", at, version)
	}
	if count := countRows(t, database, "document_blocks", document); count != 0 {
		t.Fatalf("ordinary index has %d block rows, want zero", count)
	}
}

func membershipRequireEmptyWindows(t *testing.T, database *store.Store, document, state string) {
	t.Helper()
	held := membershipWindowsOf(t, database, document)
	if held.marked || held.state == nil || *held.state != state || len(held.rows) != 0 || len(held.queue) != 0 {
		t.Errorf("window state = %+v, want no windows, no queued windows, no marker and stamp %q", held, state)
	}
}

func TestWindowMembershipRepairSettlesOrdinaryZeroBlockIndexes(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, source := range []string{"unloadable", "outside schema", "no state"} {
		t.Run(source, func(t *testing.T) {
			writer.blockIndexBound = deferBlockIndexBlocks
			document := writeIndexedDocument(t, database, writer, "ordinary-zero-"+strings.ReplaceAll(source, " ", "-"), "Earlier paragraph.\n")
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			writer.blockIndexBound = 1
			uploadDocumentVersion(t, database, writer, document, looseList)
			if at := blockIndexAt(t, database, document); at != nil {
				t.Fatalf("the upload indexed version %d, want ordinary indexing still owed", *at)
			}
			if source == "no state" {
				respellLatestVersion(t, database, document, respelledLooseList, pmdoc.RendererVersion-1)
				rendered, _, err := closedVersionBlocks(respelledLooseList, "", nil, nil)
				if err != nil || strings.TrimSpace(rendered) == strings.TrimSpace(respelledLooseList) {
					t.Fatalf("historical spelling re-renders as %q, %v; want a different spelling", rendered, err)
				}
			}
			membershipUnreadableSource(t, database, writer, document, source)
			reader := blockIndexProcess(t, database, "ordinary-zero-reader")
			membershipRequireSource(t, reader, document, source)
			membershipIndexOrdinary(t, database, reader, document, 2)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			before := membershipDocumentFacts(t, database, document)
			if held := membershipWindowsOf(t, database, document); !held.marked || len(held.rows) == 0 {
				t.Fatalf("ordinary index left %+v, want older windows still owed to the window arm", held)
			}
			if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled {
				t.Fatalf("current ordinary zero-block index did not settle: %t, %v", settled, err)
			}
			if membershipDebt(t, database, document) {
				t.Error("current ordinary zero-block index kept independent repair debt")
			}
			membershipRequireEmptyWindows(t, database, document, "2")
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, before) {
				t.Error("membership repair changed source or ordinary index state")
			}
		})
	}
}

func TestWindowMembershipRepairRetainsDebtForUnsafeReads(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, test := range []struct {
		name, source, retired string
	}{
		{name: "active newer content", source: "newer content"},
		{name: "active store error", source: "store error"},
		{name: "active unsupported declared schema", source: "unsupported declared schema"},
		{name: "active cancellation", source: "cancellation"},
		{name: "B newer content", source: "newer content", retired: "B"},
		{name: "B store error", source: "store error", retired: "B"},
		{name: "C newer content", source: "newer content", retired: "C"},
		{name: "C store error", source: "store error", retired: "C"},
		{name: "C unsupported declared schema", source: "unsupported declared schema", retired: "C"},
		{name: "C cancellation", source: "cancellation", retired: "C"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := test.source
			writer.blockIndexBound = deferBlockIndexBlocks
			document := writeIndexedDocument(t, database, writer, "unsafe-"+strings.ReplaceAll(test.name, " ", "-"), "Earlier paragraph.\n")
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			if test.retired == "B" {
				writer.blockIndexBound = 1
				uploadDocumentVersion(t, database, writer, document, "Later first paragraph.\n\nLater second paragraph.\n")
				if at := blockIndexAt(t, database, document); at != nil || countRows(t, database, "document_blocks", document) != 1 {
					t.Fatal("deferred upload did not retain the earlier index with a null version")
				}
			} else {
				uploadDocumentVersion(t, database, writer, document, "")
				if at := blockIndexAt(t, database, document); at == nil || *at != 2 || countRows(t, database, "document_blocks", document) != 0 {
					t.Fatal("empty upload did not commit an ordinary current zero-block index")
				}
			}
			physicalSource := source
			if source == "unsupported declared schema" {
				physicalSource = "unloadable"
			}
			membershipUnreadableSource(t, database, writer, document, physicalSource)
			if source == "unsupported declared schema" {
				membershipExec(t, database, `insert into artifact_version_forms (version_id, schema_version)
					select id, $2 from artifact_versions where artifact_id = $1 and number = 2
					on conflict (version_id) do update set schema_version = excluded.schema_version`, document, pmdoc.SchemaVersion()+1)
			}
			if test.retired != "" {
				retireCommitted(t, database, document)
			}
			storeFailure := errors.New("the membership fixture's store read failed")
			deps := testServiceDeps(database)
			if source == "store error" {
				deps.Persistence = failingVersionedStore{VersionedStore: NewPgVersioned(database), loadErr: storeFailure}
			}
			reader := newSeamService(t, deps)
			if source != "store error" {
				membershipRequireSource(t, reader, document, physicalSource)
			}
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			windows, facts := membershipWindowsOf(t, database, document), membershipDocumentFacts(t, database, document)
			if len(windows.rows) == 0 {
				t.Fatal("the control holds no older windows to protect")
			}
			ctx := t.Context()
			if source == "cancellation" {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			settled, err := reader.repairWindowOwner(ctx, "document", document)
			if settled || err == nil {
				t.Errorf("unsafe read settled: %t, %v", settled, err)
			}
			if source == "store error" && !errors.Is(err, storeFailure) {
				t.Errorf("store failure = %v, want the read's error", err)
			}
			if source == "newer content" && !errors.Is(err, ErrDocNewerContent) {
				t.Errorf("newer-content failure = %v, want ErrDocNewerContent", err)
			}
			if source == "cancellation" && !errors.Is(err, context.Canceled) {
				t.Errorf("cancellation = %v, want context.Canceled", err)
			}
			if !membershipDebt(t, database, document) {
				t.Error("unsafe read lost independent repair debt")
			}
			if after := membershipWindowsOf(t, database, document); !reflect.DeepEqual(after, windows) {
				t.Error("unsafe read changed windows, queue or stamp")
			}
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, facts) {
				t.Error("unsafe read changed source or ordinary index state")
			}
		})
	}
}

func TestWindowMembershipRepairWaitsForOrdinaryZeroBlockIndex(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, source := range []string{"unloadable", "outside schema", "no state"} {
		t.Run(source, func(t *testing.T) {
			document := createOwedDocument(t, database, writer, "CORE-1", "", "unready-zero-"+strings.ReplaceAll(source, " ", "-"), "Earlier paragraph.\n", "")
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			membershipUnreadableSource(t, database, writer, document, source)
			reader := blockIndexProcess(t, database, "unready-zero-reader")
			membershipRequireSource(t, reader, document, source)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			windows := membershipWindowsOf(t, database, document)
			if at := blockIndexAt(t, database, document); at != nil {
				t.Fatalf("unready fixture already indexed version %d", *at)
			}
			if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || settled {
				t.Errorf("unready unreadable index = settled %t, %v; want normal indexing requested, not settlement", settled, err)
			}
			var requested bool
			if err := database.Pool.QueryRow(t.Context(), `
				select version is null and store_owed_at is not null
				from document_block_versions where artifact_id = $1
			`, document).Scan(&requested); err != nil || !requested {
				t.Errorf("normal indexing request = %t, %v; want it retained with repair debt", requested, err)
			}
			if !membershipDebt(t, database, document) {
				t.Error("unready index lost independent repair debt")
			}
			if after := membershipWindowsOf(t, database, document); !reflect.DeepEqual(after, windows) {
				t.Error("requesting normal indexing changed the windows")
			}
			membershipIndexOrdinary(t, database, reader, document, 1)
			if windowed, err := reader.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("ordinary windows after indexing = %t, %v", windowed, err)
			}
			membershipRequireEmptyWindows(t, database, document, "1")
			facts := membershipDocumentFacts(t, database, document)
			if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled {
				t.Errorf("ordinary indexing did not allow repair settlement: %t, %v", settled, err)
			}
			if membershipDebt(t, database, document) {
				t.Error("ordinary indexing left independent repair debt")
			}
			membershipRequireEmptyWindows(t, database, document, "1")
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, facts) {
				t.Error("post-index repair changed source or ordinary index state")
			}
		})
	}
}

func TestWindowMembershipRepairKeepsNonzeroIndexOnReconstructionDisagreement(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, test := range []struct {
		name, source, stored, refusal string
		pending                       bool
	}{
		{name: "readable disagreement", source: "readable", stored: "A different stored paragraph.", refusal: refusedLiveText},
		{name: "unloadable disagreement", source: "unloadable", stored: "A different stored paragraph.", refusal: refusedLoad},
		{name: "outside schema disagreement", source: "outside schema", stored: "A different stored paragraph.", refusal: refusedLoad},
		{name: "no state disagreement", source: "no state", stored: "A different stored paragraph.", refusal: refusedIndex},
		{name: "changed block row", source: "readable", refusal: refusedIndex},
		{name: "readable before its settlement", source: "readable", stored: "A different stored paragraph.", pending: true},
		{name: "unloadable before its settlement", source: "unloadable", stored: "A different stored paragraph.", pending: true, refusal: refusedLoad},
		{name: "readable parse failure", source: "readable", stored: ":::callout{#b7 kind=\"note\" title=\"T\"}\n## Inside\n", refusal: refusedParse},
		{name: "no state parse failure", source: "no state", stored: ":::callout{#b7 kind=\"note\" title=\"T\"}\n## Inside\n", refusal: refusedParse},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := writeIndexedDocument(t, database, writer, "nonzero-"+strings.ReplaceAll(test.name, " ", "-"), "Indexed first paragraph.\n\nIndexed second paragraph.\n")
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			if test.stored != "" {
				membershipExec(t, database, `update artifact_versions set markdown = $2
					where artifact_id = $1 and number = 1`, document, test.stored)
			} else {
				membershipExec(t, database, `update document_blocks set text_sha256 = repeat('0', 64)
					where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`, document)
			}
			membershipUnreadableSource(t, database, writer, document, test.source)
			reader := blockIndexProcess(t, database, "nonzero-disagreement-reader")
			membershipRequireSource(t, reader, document, test.source)
			if count := countRows(t, database, "document_blocks", document); count != 2 {
				t.Fatalf("fixture has %d indexed blocks, want the two real indexed paragraphs", count)
			}
			if test.pending {
				membershipExec(t, database, `insert into doc_settlements_pending (artifact_id) values ($1)`, document)
			}
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			windows, facts := membershipWindowsOf(t, database, document), membershipDocumentFacts(t, database, document)
			if len(windows.rows) == 0 {
				t.Fatal("the nonzero index has no membership to protect")
			}
			settled, err := reader.repairWindowOwner(t.Context(), "document", document)
			if settled {
				t.Errorf("nonzero reconstruction disagreement settled: %t, %v", settled, err)
			}
			var refusal lastingRefusal
			if lasting := errors.As(err, &refusal); lasting != (test.refusal != "") || string(refusal) != test.refusal {
				t.Errorf("the repair answered %v, want the lasting refusal %q", err, test.refusal)
			}
			if !membershipDebt(t, database, document) {
				t.Error("nonzero reconstruction disagreement lost repair debt")
			}
			if after := membershipWindowsOf(t, database, document); !reflect.DeepEqual(after, windows) {
				t.Error("nonzero reconstruction disagreement changed windows, queue or stamp")
			}
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, facts) {
				t.Error("nonzero reconstruction disagreement changed source or indexed rows")
			}
		})
	}
}

func TestWindowMembershipRepairFollowsRetiredDocumentWindowRules(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	writer.blockIndexBound = 2
	for _, test := range []struct {
		name, state, source string
		liveAhead           bool
	}{
		{name: "B latest version", state: "B", source: "readable"},
		{name: "B stored version before live typing", state: "B", source: "readable", liveAhead: true},
		{name: "C empty upload", state: "C", source: "readable"},
		{name: "C unloadable", state: "C", source: "unloadable"},
		{name: "C outside schema", state: "C", source: "outside schema"},
		{name: "C no state", state: "C", source: "no state"},
		{name: "D never indexed", state: "D", source: "readable"},
		{name: "D store error", state: "D", source: "store error"},
		{name: "D newer content", state: "D", source: "newer content"},
	} {
		t.Run(test.name, func(t *testing.T) {
			slug := "retired-membership-" + strings.ReplaceAll(test.name, " ", "-")
			const first = "Version one first paragraph.\n\nVersion one second paragraph.\n"
			const latest = "Version two first paragraph.\n\nVersion two second paragraph.\n\nVersion two third paragraph.\n"
			var document string
			if test.state == "D" {
				document = createOwedDocument(t, database, writer, "CORE-1", "", slug, first, "")
			} else {
				document = writeIndexedDocument(t, database, writer, slug, first)
			}
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			var latestBlocks []model.ArtifactBlock
			switch test.state {
			case "B":
				uploadDocumentVersion(t, database, writer, document, latest)
				var markdown string
				var err error
				markdown, latestBlocks, err = writer.TextWithBlocks(t.Context(), document)
				if err != nil || strings.TrimSpace(markdown) != strings.TrimSpace(latest) || len(latestBlocks) != 3 {
					t.Fatalf("latest upload = %q with %d blocks, %v; want three latest-version paragraphs", markdown, len(latestBlocks), err)
				}
				if at := blockIndexAt(t, database, document); at != nil || countRows(t, database, "document_blocks", document) != 2 {
					t.Fatal("deferred upload did not leave version null with version one's two indexed rows")
				}
				if test.liveAhead {
					if _, err := joinedReplaceText(writer, document, latest+"\nTyping no saved version holds.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
						t.Fatal(err)
					}
				}
			case "C":
				uploadDocumentVersion(t, database, writer, document, "")
				if at := blockIndexAt(t, database, document); at == nil || *at != 2 || countRows(t, database, "document_blocks", document) != 0 {
					t.Fatal("empty upload did not leave a current zero-block index at version two")
				}
			case "D":
				if at := blockIndexAt(t, database, document); at != nil || countRows(t, database, "document_blocks", document) != 0 {
					t.Fatal("never-indexed document already holds an index")
				}
			}
			membershipUnreadableSource(t, database, writer, document, test.source)
			membershipExec(t, database, `update document_block_versions
				set windows_owed_at = coalesce(windows_owed_at, now()) where artifact_id = $1`, document)
			retireCommitted(t, database, document)
			if number := latestVersionNumber(t, writer, document); test.state == "B" && number != 2 {
				t.Fatalf("retirement saved version %d, want version two with later typing unsaved", number)
			}
			deps := testServiceDeps(database)
			if test.source == "store error" {
				deps.Persistence = failingVersionedStore{VersionedStore: NewPgVersioned(database), loadErr: errors.New("the retired document's store read failed")}
			}
			stored := deps.Persistence
			if stored == nil {
				stored = NewPgVersioned(database)
			}
			reads := &membershipReadStore{VersionedStore: stored}
			deps.Persistence = reads
			reader := newSeamService(t, deps)
			membershipRequireSource(t, reader, document, test.source)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			windows, facts := membershipWindowsOf(t, database, document), membershipDocumentFacts(t, database, document)
			if !windows.marked || len(windows.rows) == 0 || windows.stamp == nil {
				t.Fatalf("retired fixture has %+v, want owed historical windows and their stamp", windows)
			}
			beforeReads := reads.reads.Load()
			if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled {
				t.Fatalf("retired state %s did not settle under the ordinary window rule: %t, %v", test.state, settled, err)
			}
			if test.state == "D" && reads.reads.Load() != beforeReads {
				t.Error("never-indexed retirement read document text instead of using its no-index proof")
			}
			if membershipDebt(t, database, document) {
				t.Errorf("retired state %s kept independent repair debt", test.state)
			}
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, facts) {
				t.Error("membership repair changed the retired source, index or retirement record")
			}
			switch test.state {
			case "B":
				held := membershipWindowsOf(t, database, document)
				if held.marked || held.state == nil || *held.state != "" {
					t.Errorf("retired unfinished index stamped %+v, want no marker and the null-index stamp", held)
				}
				var covered []string
				for _, ids := range windowsOf(t, database, refs.DocumentWindowKind, document) {
					covered = append(covered, ids...)
				}
				want := make([]string, len(latestBlocks))
				for index, block := range latestBlocks {
					want[index] = block.ID
				}
				slices.Sort(covered)
				slices.Sort(want)
				if !slices.Equal(covered, want) {
					t.Errorf("retired unfinished index covers %v, want the latest version's blocks %v", covered, want)
				}
				texts := windowTextsOf(t, database, refs.DocumentWindowKind, document)
				if len(texts) != 1 {
					t.Errorf("latest three short paragraphs have %d windows, want one", len(texts))
				}
				for _, text := range texts {
					if strings.Contains(text, "Version one") || strings.Contains(text, "Typing no saved version holds.") ||
						!strings.Contains(text, "Version two first paragraph.") || !strings.Contains(text, "Version two second paragraph.") ||
						!strings.Contains(text, "Version two third paragraph.") {
						t.Errorf("retired unfinished index window = %q, want only latest saved-version text", text)
					}
				}
			case "C":
				membershipRequireEmptyWindows(t, database, document, "2")
			case "D":
				windows.marked = false
				if after := membershipWindowsOf(t, database, document); !reflect.DeepEqual(after, windows) {
					t.Error("never-indexed retirement rewrote historical windows, queue or stamp instead of clearing only its marker")
				}
			}
			covers := windowsOf(t, database, refs.DocumentWindowKind, document)
			texts := windowTextsOf(t, database, refs.DocumentWindowKind, document)
			if windowed, err := reader.windowDocument(t.Context(), document); err != nil || windowed != (test.state != "D") {
				t.Errorf("ordinary retired window pass = %t, %v", windowed, err)
			}
			if after := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, covers) {
				t.Error("ordinary window pass disagreed with repaired membership")
			}
			if after := windowTextsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, texts) {
				t.Error("ordinary window pass disagreed with repaired text")
			}
			if after := membershipDocumentFacts(t, database, document); !reflect.DeepEqual(after, facts) {
				t.Error("ordinary window pass changed the retired source, index or retirement record")
			}
		})
	}
}

func membershipReasons(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select id::text, coalesce(reason, '') from embedding_window_membership_owed`)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	var id, reason string
	if _, err := pgx.ForEachRow(rows, []any{&id, &reason}, func() error {
		reasons[id] = reason
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// TestTheWindowMembershipRepairEndsBesideADocumentTheIndexLeavesOwed: ordinary indexing refuses a live
// text that is not the latest version, so the repair waits for such an index in vain.
func TestTheWindowMembershipRepairEndsBesideADocumentTheIndexLeavesOwed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		stuck bool
	}{{"control: every document has its index", false}, {"one document's text is not its latest version", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := activeMembershipService(t)
			good := createOwedDocument(t, database, service, "CORE-1", "", "good", "First paragraph.\n\nSecond paragraph.\n", "")
			settle(t, database, good)
			want := map[string]string{}
			var stuck string
			if test.stuck {
				stuck = createOwedDocument(t, database, service, "CORE-1", "", "stuck", shipItSpec, "Ship it.\n")
				settle(t, database, stuck)
				want[stuck] = refusedLiveText
			}
			var repair WindowMembershipRepair
			complete := false
			for passes := 0; passes < 100 && !complete; passes++ {
				reconcileBlockIndex(t, service, "")
				if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
					t.Fatal(err)
				}
				if err := database.Pool.QueryRow(t.Context(), `select completed_at is not null
					from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
					t.Fatal(err)
				}
			}
			if blockIndexAt(t, database, good) == nil {
				t.Fatal("the good document has no index: this test proves nothing")
			}
			if test.stuck && blockIndexAt(t, database, stuck) != nil {
				t.Fatal("the other document has its index: this test proves nothing")
			}
			if got := membershipReasons(t, database); !complete || !reflect.DeepEqual(got, want) {
				t.Errorf("complete %t with the owners %v listed, want it complete with %v", complete, got, want)
			}
		})
	}
}

// TestWindowMembershipRepairReadsATextOfAnEarlierRendererAsOrdinaryIndexingDoes: the index of such a
// version can hold the text sums of the earlier renderer too, and its block IDs still name the blocks.
func TestWindowMembershipRepairReadsATextOfAnEarlierRendererAsOrdinaryIndexingDoes(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	for _, test := range []struct {
		name, corrupt string
		settled       bool
	}{
		{name: "the same blocks", corrupt: `select $1::uuid`, settled: true},
		{name: "another block in the index", corrupt: `update document_blocks set block_id = 'another'
			where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := writeIndexedDocument(t, database, service, "renderer-"+strings.ReplaceAll(test.name, " ", "-"), "A paragraph.\n\n"+looseList)
			settle(t, database, document)
			if windowed, err := service.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			want := windowsOf(t, database, refs.DocumentWindowKind, document)
			if len(want) == 0 {
				t.Fatal("the document has no windows to repair")
			}
			respellLatestVersion(t, database, document, "A paragraph.\n\n"+respelledLooseList, pmdoc.RendererVersion-1)
			membershipExec(t, database, `update document_blocks set text_sha256 = $2 where artifact_id = $1`, document, refs.BlockTextSum("as the earlier renderer wrote it"))
			membershipExec(t, database, test.corrupt, document)
			membershipExec(t, database, `with stored as (update embeddings set covers = array['obsolete'] where kind = $1 and split_part(id, '#', 1) = $2)
				update embedding_queue set covers = array['obsolete'] where kind = $1 and split_part(id, '#', 1) = $2`, refs.DocumentWindowKind, document)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)

			settled, err := service.repairWindowOwner(t.Context(), "document", document)
			if settled != test.settled || (err == nil) != test.settled {
				t.Fatalf("the repair answered %t, %v, want settled %t", settled, err, test.settled)
			}
			var refusal lastingRefusal
			if !test.settled && (!errors.As(err, &refusal) || refusal != refusedIndex) {
				t.Errorf("the repair answered %v, want the lasting refusal %q", err, refusedIndex)
			}
			if owed := membershipDebt(t, database, document); owed == test.settled {
				t.Errorf("the document is owed %t after the repair", owed)
			}
			if got := windowsOf(t, database, refs.DocumentWindowKind, document); reflect.DeepEqual(got, want) != test.settled {
				t.Errorf("windows = %v, the document's own are %v", got, want)
			}
		})
	}
}

// TestWindowMembershipRepairWaitsAfterAFullPageThatSettlesNothing: the repair reads a full page of owners
// whose index is not ready, and only ordinary indexing can help them.
func TestWindowMembershipRepairWaitsAfterAFullPageThatSettlesNothing(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	membershipExec(t, database, `insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Comment ' || n from generate_series(1, $1::int) n`, blockIndexItemBatch)
	var repair WindowMembershipRepair
	testwait.Eventually(t, "every owner to be listed", func() bool {
		if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
			t.Fatal(err)
		}
		return repair.seeded
	})
	for range 3 {
		again, err := service.ReconcileWindowMembership(t.Context(), &repair)
		if err != nil || again {
			t.Fatalf("a step that settled nothing asks for the next at once: %t, %v", again, err)
		}
	}
	if owed := membershipReasons(t, database); len(owed) != blockIndexItemBatch {
		t.Fatalf("%d owners are owed, want the %d comments", len(owed), blockIndexItemBatch)
	}
	reconcileBlockIndex(t, service, "")
	finishMembership(t, database, service)
}

// TestWindowMembershipRepairWaitsForTheActivation: before it, a waiting window can have its retries and its
// age in embeddings alone, and a write of its owner's windows starts them again in the queue.
func TestWindowMembershipRepairWaitsForTheActivation(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	document := writeIndexedDocument(t, database, service, "waiting-before-activation", "A waiting paragraph.\n")
	settle(t, database, document)
	if windowed, err := service.windowDocument(t.Context(), document); err != nil || !windowed {
		t.Fatalf("initial windows = %t, %v", windowed, err)
	}
	membershipExec(t, database, `delete from embedding_queue`)
	membershipExec(t, database, `update embeddings set attempt_count = 3, pending_since = '2026-01-01' where kind = $1`, refs.DocumentWindowKind)
	before := membershipWindowsOf(t, database, document)
	if len(before.rows) == 0 || len(before.queue) != 0 {
		t.Fatalf("the fixture has %+v, want a waiting window in embeddings alone", before)
	}
	var repair WindowMembershipRepair
	for range 5 {
		if again, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil || again {
			t.Fatalf("a step before the activation asks for the next at once: %t, %v", again, err)
		}
	}
	if after := membershipWindowsOf(t, database, document); !reflect.DeepEqual(after, before) || len(membershipReasons(t, database)) != 0 {
		t.Errorf("before the activation the repair changed the windows from %+v to %+v or listed an owner", before, after)
	}
	membershipExec(t, database, `update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	testwait.Eventually(t, "the repair to complete once search upkeep is active", func() bool {
		if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
			t.Fatal(err)
		}
		return membershipDone(t, database)
	})
}

// TestWindowMembershipRepairGivesEqualParagraphsTheirOwnBlocks: the index alone says which of two equal
// paragraphs has which ID, where the document has no live state.
func TestWindowMembershipRepairGivesEqualParagraphsTheirOwnBlocks(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "equal-paragraphs", "## First part\n\nThe same paragraph.\n\n## Second part\n\nThe same paragraph.\n")
	settle(t, database, document)
	membershipExec(t, database, `with places as (select block_id, row_number() over (order by position) as place from document_blocks
			where artifact_id = $1 and type = 'paragraph')
		update document_blocks b set block_id = (array['z', 'a'])[p.place] from places p where b.artifact_id = $1 and b.block_id = p.block_id`, document)
	if err := NewPgVersioned(database).Delete(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	reader := blockIndexProcess(t, database, "equal-paragraphs-reader")
	membershipRequireSource(t, reader, document, "no state")
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
	if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled {
		t.Fatalf("the repair answered %t, %v", settled, err)
	}
	covers, texts := windowsOf(t, database, refs.DocumentWindowKind, document), windowTextsOf(t, database, refs.DocumentWindowKind, document)
	for id, text := range texts {
		for part, block := range map[string]string{"First part": "z", "Second part": "a"} {
			if strings.Contains(text, part) != slices.Contains(covers[id], block) {
				t.Errorf("the window %q covers %v; want the paragraph %s of %q and no other", text, covers[id], block, part)
			}
		}
	}
	if len(texts) != 2 {
		t.Errorf("the document has %d windows, want one for each part", len(texts))
	}
}

func TestWindowMembershipRepairStoresWhyARetiredDocumentsIndexCannotHelp(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, test := range []struct{ name, source, index, refusal string }{
		{"no indexed version", "no state", `update document_block_versions set version = null where artifact_id = $1`, refusedRetiredIndex},
		{"no row of the index", "no state", `delete from document_block_versions where artifact_id = $1`, refusedRetiredIndex},
		{"an older index with no blocks", "unloadable", `with emptied as (delete from document_blocks where artifact_id = $1)
			update artifact_versions set number = 2 where artifact_id = $1`, refusedLoad},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := writeIndexedDocument(t, database, writer, "retired-"+strings.ReplaceAll(test.name, " ", "-"), "An indexed paragraph.\n")
			settle(t, database, document)
			membershipExec(t, database, `update artifact_versions set markdown = 'A later paragraph.' where artifact_id = $1`, document)
			membershipUnreadableSource(t, database, writer, document, test.source)
			retireCommitted(t, database, document)
			membershipExec(t, database, test.index, document)
			reader := blockIndexProcess(t, database, "retired-index-reader")
			membershipRequireSource(t, reader, document, test.source)
			settled, err := reader.repairWindowOwner(t.Context(), "document", document)
			var refusal lastingRefusal
			if settled || !errors.As(err, &refusal) || string(refusal) != test.refusal {
				t.Errorf("the repair answered %t, %v, want the lasting refusal %q", settled, err, test.refusal)
			}
		})
	}
}
