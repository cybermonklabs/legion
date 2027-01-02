//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func membershipExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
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
	if drained, err := refs.DrainWindowMembershipWriters(t.Context(), database.Pool, &barrier, slog.New(slog.DiscardHandler)); err != nil || !drained {
		t.Fatalf("drain the earlier window writers: %t, %v", drained, err)
	}
}

func finishMembership(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	var repair WindowMembershipRepair
	storetest.CompleteWindowMembership(t, database, func(ctx context.Context) error {
		_, err := service.ReconcileWindowMembership(ctx, &repair)
		return err
	})
	if left := membershipReasons(t, database); len(left) != 0 {
		t.Fatalf("the complete repair left the owners %v, want none", left)
	}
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
		where kind in ('document_block', 'comment_block', 'ask_part');
		update embedding_queue set covers = array['obsolete']
		where kind in ('document_block', 'comment_block', 'ask_part')`)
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
	if listed := membershipListed(t, database, message); len(listed) != 0 {
		t.Fatalf("the seed lists a message or its comment as %v, want neither", listed)
	}
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('message', $1)`, message)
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
	if done, err := refs.CompleteWindowMembership(ctx, database.Pool); err != nil || done {
		t.Fatalf("a held owner allowed completion: %t, %v", done, err)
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
	if listed := membershipListed(t, database, message); len(listed) != 0 {
		t.Errorf("the message that the older build listed is still listed as %v", listed)
	}
	if again, err := resumed.ReconcileWindowMembership(ctx, new(WindowMembershipRepair)); err != nil || again {
		t.Fatalf("a step after the completion asks for the next: %t, %v", again, err)
	}
}

// TestWindowMembershipRepairLeavesADirectPostWithoutAWindow: the text of a direct post is its
// conversation's alone, and a window's text goes to the embedding service. The seed lists no direct
// post. One that an older build listed, and gave a window that waits for its vector, holds no window
// once the repair is complete, and nothing of it waits.
func TestWindowMembershipRepairLeavesADirectPostWithoutAWindow(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	ctx := t.Context()
	var post string
	if err := database.Pool.QueryRow(ctx, `insert into comments (direct_session_id, author, body)
		values ('s-planner', '{"kind":"user","id":"alice"}', 'A word for one agent.') returning id::text`).Scan(&post); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	drainMembershipWriters(t, database)
	for seeded := false; !seeded; {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, 1)
		if err != nil {
			t.Fatal(err)
		}
		seeded = batch.Seeded
	}
	if listed := membershipListed(t, database, post); len(listed) != 0 {
		t.Fatalf("the seed lists the direct post as %v, want nothing", listed)
	}
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('comment', $1)`, post)
	window := "comment/" + post + "#b1"
	membershipExec(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash)
		values ('comment_block', $1, 'A word for one agent.', 'older')`, window)
	membershipExec(t, database, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		values ('comment_block', $1, 'A word for one agent.', 'older') on conflict do nothing`, window)
	finishMembership(t, database, service)
	if held := windowsOf(t, database, "comment_block", "comment/"+post); len(held) != 0 {
		t.Errorf("the direct post holds the windows %v after the repair, want none", held)
	}
	var waits int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_queue where split_part(id, '#', 1) = $1`, "comment/"+post).Scan(&waits); err != nil || waits != 0 {
		t.Errorf("%d windows of the direct post wait for the embedding service after the repair, want none: %v", waits, err)
	}
}

func membershipListed(t *testing.T, database *store.Store, id string) (kinds []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(kind order by kind), '{}')
		from embedding_window_membership_owed where id = $1`, id).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	return kinds
}

const (
	eventsCausedByMigration         = 20270101082900
	graphTuplesLeftOutRowsMigration = 20270101153000
	textLinksMigration              = 20270102062000
	textLinksHeldMigration          = 20270102080000
)

// textEditionsMigrations give a schema that is older than text_editions that table and the queue of the marks.
var textEditionsMigrations = []int{
	20270101054000, 20270101140001, 20270102062100, 20270102062101, 20270102062102, 20270102062103, 20270102062104, 20270102062105, 20270102075000,
	20270102083001, 20270102083002, 20270102083003, 20270102083004, 20270102083005, 20270102083006, 20270102083007, 20270102083008,
}

// TestWindowMembershipRepairEndsAfterTheOlderTriggersStop: a deployment may stop the older triggers while
// owners still wait for the repair, and while one of its calls runs. The repair then finds texts that
// the window writer put into embeddings before, and it must leave each window with its vector or in
// the queue. The windows of a comment that a message was moved to are none of the repair's: only the
// current writer makes them, so they hold the right blocks from the start. The migrations after the one that stops the triggers run once that call has ended: one that
// builds an index concurrently would wait for it.
func TestWindowMembershipRepairEndsAfterTheOlderTriggersStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.OpenThrough(t, 20261230225300)
	added := append([]int{eventsCausedByMigration, graphTuplesLeftOutRowsMigration, textLinksMigration, textLinksHeldMigration}, textEditionsMigrations...)
	if _, err := storetest.MigrateVersions(ctx, database, added); err != nil {
		t.Fatalf("add what this build's append of an event, its writers of graph_tuples and of text_editions and its block index ask for: %v", err)
	}
	for _, later := range []int{20261231131700, 20270101132051} {
		migration, err := store.MigrationText(later)
		if err != nil {
			t.Fatal(err)
		}
		membershipExec(t, database, migration)
	}
	service := blockIndexServiceOn(t, database)
	embedding := embedqueue.DevDepsForTest(database)
	membershipExec(t, database, `update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	stored := createOwedDocument(t, database, service, "CORE-1", "", "stored", "First paragraph.\n\nSecond paragraph.\n", "")
	waiting := createOwedDocument(t, database, service, "CORE-2", "", "waiting", "Third paragraph.\n\nFourth paragraph.\n", "")
	settle(t, database, stored)
	settle(t, database, waiting)
	comment, message, ask := seedItemsWithBlocks(t, database)
	reconcileBlockIndex(t, service, "")
	returned := []string{"comment/" + comment}
	membershipExec(t, database, `with stored as (
			update embeddings set embedding = array_fill(0.1::real, array[1536])::vector, embedded_hash = content_hash,
				model = $2, embedded_at = now()
			where split_part(id, '#', 1) = any($1) returning kind, id
		) delete from embedding_queue q using stored s where q.kind = s.kind and q.id = s.id`, append([]string{stored}, returned...), embedding.Embedder.Identity())
	want := searchableWindows(t, database)
	for _, owner := range append([]string{stored, waiting, "ask/" + ask}, returned...) {
		if !slices.ContainsFunc(want, func(window string) bool { return strings.HasPrefix(window, owner+"#") }) {
			t.Fatalf("the owner %s has no window among %q", owner, want)
		}
	}
	membershipExec(t, database, `select embedding_windows_enqueue(kind, split_part(id, '#', 1), jsonb_agg(jsonb_build_object(
			'suffix', split_part(id, '#', 2), 'text', 'The text between.', 'covers', covers)))
		from embeddings where split_part(id, '#', 1) = any($1) group by kind, split_part(id, '#', 1)`, returned)
	for _, table := range []string{"embeddings", "embedding_queue"} {
		membershipExec(t, database, `update `+table+` set covers = array['obsolete'] where kind <> 'issue' and split_part(id, '#', 1) <> $1`, "comment/"+message)
	}
	var between int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings e join embedding_queue q using (kind, id)
		where e.text_snapshot = 'The text between.' and q.text_snapshot = e.text_snapshot
		  and e.embedding is not null and e.embedded_hash <> e.content_hash`).Scan(&between); err != nil || between != len(returned) {
		t.Fatalf("%d windows hold the text between over the vector of the returned text, %v; want %d", between, err, len(returned))
	}
	drainMembershipWriters(t, database)
	for seeded := false; !seeded; {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, 10)
		if err != nil {
			t.Fatal(err)
		}
		seeded = batch.Seeded
	}
	for _, owner := range [][2]string{{"document", stored}, {"ask", ask}} {
		if done, err := service.repairWindowOwner(ctx, owner[0], owner[1]); err != nil || !done {
			t.Fatalf("repair the %s before the triggers stop: %t, %v", owner[0], done, err)
		}
	}

	slot, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer slot.Rollback(ctx)
	if tag, err := slot.Exec(ctx, `select from search_upkeep_window_slots
		where slot = search_upkeep_slot('comment_block', $1) for update`, "comment/"+comment); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the slot of the comment: %v, %v", tag, err)
	}
	spanning := make(chan error, 1)
	go func() {
		spanning <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			settled, err := refs.RepairItemWindowMembership(ctx, tx, refs.ItemKind("comment"), comment)
			if err == nil && !settled {
				err = errors.New("the repair left the comment")
			}
			return err
		})
	}()
	storetest.WaitForLockWaiters(t, slot, 1)
	if err := storetest.MigrateThrough(ctx, database, 20261230232000); err != nil {
		t.Fatalf("stop the older triggers beside the repair: %v", err)
	}
	var stand bool
	if err := database.Pool.QueryRow(ctx, `select public.search_upkeep_kept_triggers_stand()`).Scan(&stand); err != nil || stand {
		t.Fatalf("after the migration the older triggers work: %t, %v", stand, err)
	}
	if left := membershipReasons(t, database); len(left) != 2 {
		t.Fatalf("when the triggers stop %d owners wait for the repair, want 2: %v", len(left), left)
	}
	if err := slot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the repair's call that was open when the triggers stopped", spanning); err != nil {
		t.Fatal(err)
	}
	membershipExec(t, database, `drop table document_version_totals`)
	membershipExec(t, database, `alter table artifact_version_forms drop column schema_digest`)
	if err := storetest.MigrateToMovedPostsCopy(ctx, database); err != nil {
		t.Fatalf("run the migrations of the release before after the one that stops the triggers: %v", err)
	}
	if err := storetest.CopiesCompared(ctx, database); err != nil {
		t.Fatalf("compare the copies as the release before does: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("run this release's migrations: %v", err)
	}
	if left := membershipReasons(t, database); len(left) == 0 {
		t.Fatal("no owner waits for the repair when the older upkeep goes")
	}
	if _, err := database.RetireSearchUpkeep(ctx); err != nil {
		t.Fatalf("drop the older upkeep beside the repair: %v", err)
	}
	if standing, err := store.RetiredUpkeepStanding(ctx, database.Pool); err != nil || len(standing) != 0 {
		t.Fatalf("after the removal %q of the older upkeep stand, %v", standing, err)
	}
	finishMembership(t, database, service)
	if got := searchableWindows(t, database); !slices.Equal(got, want) {
		t.Errorf("after the repair the windows are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	embedWaiting(t, embedding)
	for i := range want {
		want[i] = strings.Replace(want[i], "waits in the queue", "has its vector", 1)
	}
	if got := searchableWindows(t, database); !slices.Equal(got, want) {
		t.Errorf("after the embeddings the windows are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func embedWaiting(t *testing.T, deps embedqueue.Deps) {
	t.Helper()
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, deps.Store.Pool), embedqueue.HoldName, deps.Holder,
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the embedding hold: %v", err)
	}
	defer func() {
		if err := hold.Release(testwait.Context(t)); err != nil {
			t.Errorf("release the embedding hold: %v", err)
		}
	}()
	for {
		stored, failed, blocked, _, err := embedqueue.ProcessBatch(t.Context(), deps)
		if err != nil || failed != 0 || blocked {
			t.Fatalf("embed the waiting texts: %d failed, blocked %t, %v", failed, blocked, err)
		}
		if stored == 0 {
			return
		}
	}
}

func searchableWindows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id || ' ' || coalesce(q.text_snapshot, e.text_snapshot) || ' ' || coalesce(q.covers, e.covers)::text || ' ' ||
			case when q.id is null and e.embedding is not null and e.embedded_hash = e.content_hash then 'has its vector'
			     when q.id is not null and e.embedded_hash is distinct from q.content_hash then 'waits in the queue'
			     else 'has neither its vector nor a place in the queue' end
		from (select * from embeddings where kind <> 'issue') e
		full join (select * from embedding_queue where kind <> 'issue') q using (kind, id)
		order by kind, id`)
	if err != nil {
		t.Fatal(err)
	}
	windows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return windows
}

func TestWindowMembershipRepairKeepsUnreadyDebtAndSettlesEmptyAndAbsentSources(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	ctx := t.Context()
	comment, _, ask := seedItemsWithBlocks(t, database)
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
	membershipExec(t, database, `
		with no_copy as (select set_config('dispatch.copy_mirrors', 'on', true) as set)
		delete from text_editions e using no_copy where no_copy.set = 'on' and e.ask_id = $1`, ask)
	if settled, err := service.repairWindowOwner(ctx, "ask", ask); err != nil || settled {
		t.Fatalf("missing item index: %t, %v", settled, err)
	}
	var retained bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_window_membership_owed where kind = 'ask' and id = $1)
		and exists (select from refs_forms_owed where kind = 'ask' and id = $1)`, ask).Scan(&retained); err != nil || !retained {
		t.Fatalf("unready item lost debt or indexing request: %t, %v", retained, err)
	}
	membershipExec(t, database, `delete from asks where id = $1`, ask)
	if settled, err := service.repairWindowOwner(ctx, "ask", ask); err != nil || !settled {
		t.Fatalf("deleted item: %t, %v", settled, err)
	}
	for _, kind := range refs.WindowMembershipRepairKinds {
		id := "00000000-0000-4000-8000-000000000001"
		membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ($1, $2)`, kind, id)
		if settled, err := service.repairWindowOwner(ctx, kind, id); err != nil || !settled {
			t.Fatalf("absent %s: %t, %v", kind, settled, err)
		}
	}
	if _, items := indexOwed(t, service); items == 0 {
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

// TestWindowMembershipRepairAsksForNoIndexOfADocumentThatCannotBeRead: ordinary indexing gives such a document an index
// without blocks, and its window pass then removes every window.
func TestWindowMembershipRepairAsksForNoIndexOfADocumentThatCannotBeRead(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	for _, source := range []string{"unloadable", "outside schema", "no state"} {
		for _, index := range []struct{ name, statement string }{
			{"no row of its index", `delete from document_block_versions where artifact_id = $1`},
			{"an index without its version", `update document_block_versions set version = null where artifact_id = $1`},
			{"an older index that names every block", `update artifact_versions set number = 2 where artifact_id = $1`},
		} {
			t.Run(source+", "+index.name, func(t *testing.T) {
				document := writeIndexedDocument(t, database, writer, "unread-"+strings.NewReplacer(" ", "-", ",", "").Replace(source+" "+index.name), "Earlier paragraph.\n")
				settle(t, database, document)
				if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
					t.Fatalf("initial windows = %t, %v", windowed, err)
				}
				membershipUnreadableSource(t, database, writer, document, source)
				membershipExec(t, database, index.statement, document)
				reader := blockIndexProcess(t, database, "unread-reader")
				membershipRequireSource(t, reader, document, source)
				membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
				windows, facts := windowsOf(t, database, refs.DocumentWindowKind, document), documentRowsFingerprint(t, database, documentRows{"document_block_versions", `artifact_id = $1::uuid`}, document)
				if len(windows) == 0 {
					t.Fatal("the document has no windows to keep")
				}
				if settled, err := reader.repairWindowOwner(t.Context(), "document", document); settled || !errors.Is(err, refusedLoad) {
					t.Errorf("the repair answered %t, %v, want the reason %q", settled, err, refusedLoad)
				}
				if reason, owed := membershipReasons(t, database)[document]; !owed || reason != string(refusedLoad) {
					t.Errorf("the document is listed %t with the reason %q, want it listed with %q", owed, reason, refusedLoad)
				}
				if after := documentRowsFingerprint(t, database, documentRows{"document_block_versions", `artifact_id = $1::uuid`}, document); after != facts {
					t.Errorf("the repair changed the state of the document's index from %s to %s, so ordinary indexing takes the document", facts, after)
				}
				if after := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, windows) {
					t.Errorf("the windows cover %v, want %v as before", after, windows)
				}
			})
		}
	}
}

// TestWindowMembershipRepairKeepsTheWindowsItCannotCorrect: a cause outside the document leaves its owner
// open, and a cause in the document's own content is stored with the owner as the reason.
func TestWindowMembershipRepairKeepsTheWindowsItCannotCorrect(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	const (
		paragraphs = "Indexed first paragraph.\n\nIndexed second paragraph.\n"
		unparsable = ":::callout{#b7 kind=\"note\" title=\"T\"}\n## Inside\n"
		emptied    = "an upload of no text"
		behind     = "an upload that only the older index precedes"
	)
	storeFailure := errors.New("the membership fixture's store read failed")
	for _, test := range []struct {
		name, source, upload, edit, stored, index string
		retired, pending, newer, canceled         bool
		refused                                   lastingRefusal
		fails                                     error
	}{
		{name: "content of a newer build", source: "newer content", upload: emptied, fails: ErrDocNewerContent},
		{name: "content of a newer build, retired", source: "newer content", upload: behind, retired: true, fails: ErrDocNewerContent},
		{name: "a version that a newer build declares", source: "unloadable", upload: emptied, newer: true, fails: ErrDocNewerContent},
		{name: "a failed read", source: "store error", upload: emptied, fails: storeFailure},
		{name: "a failed read, retired", source: "store error", upload: emptied, retired: true, fails: storeFailure},
		{name: "a canceled read", source: "readable", upload: emptied, canceled: true, fails: context.Canceled},
		{name: "a stored text that does not parse, before its settlement", source: "readable", stored: unparsable, pending: true},
		{name: "a stored text that does not parse", source: "readable", stored: unparsable, refused: refusedParse},
		{name: "a stored text that does not parse, with no live state", source: "no state", stored: unparsable, refused: refusedParse},
		{name: "an index of another text", source: "no state", stored: "Another paragraph.\n", refused: refusedIndex},
		{name: "an index of another text, before its settlement", source: "readable", stored: "Another paragraph.\n", pending: true},
		{name: "a text of an older renderer, with a later change of content", source: "readable", stored: "Indexed first  paragraph.\n\nIndexed second paragraph.\n",
			index: `with older as (` + versionOfAnOlderRenderer + `) ` + laterChangeOfContent, refused: refusedIndex},
		{name: "a block that a current index and the live text do not name", source: "readable", stored: paragraphs + "\nA paragraph of no ID.\n",
			refused: refusedUnnamed},
		{name: "a block that a current index and the live text do not name, retired", source: "readable", stored: paragraphs + "\nA paragraph of no ID.\n",
			retired: true, refused: refusedUnnamed},
		{name: "a live document that does not decode", source: "unloadable", refused: refusedLoad},
		{name: "a live document that does not decode, before its settlement", source: "unloadable", pending: true, refused: refusedLoad},
		{name: "a live document outside the schema", source: "outside schema", refused: refusedLoad},
		{name: "a live document that does not decode, retired with an older index of no block", source: "unloadable", retired: true, refused: refusedLoad,
			index: `with emptied as (delete from document_blocks where artifact_id = $1) update artifact_versions set number = 2 where artifact_id = $1`},
		{name: "a block of the latest version that no index and no live text names, retired", source: "readable", upload: behind,
			edit: "Later first paragraph.\n", retired: true, refused: refusedUnnamed},
		{name: "blocks without a row of their version, retired", source: "readable", retired: true, refused: refusedRetiredIndex,
			index: `delete from document_block_versions where artifact_id = $1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			writer.blockIndexBound = deferBlockIndexBlocks
			document := writeIndexedDocument(t, database, writer, "kept-"+strings.NewReplacer(" ", "-", ",", "").Replace(test.name), paragraphs)
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			switch test.upload {
			case emptied:
				uploadDocumentVersion(t, database, writer, document, "")
				if at := blockIndexAt(t, database, document); at == nil || *at != 2 || countRows(t, database, "document_blocks", document) != 0 {
					t.Fatal("the empty upload did not commit a current index without blocks")
				}
			case behind:
				writer.blockIndexBound = 1
				uploadDocumentVersion(t, database, writer, document, "Later first paragraph.\n\nLater second paragraph.\n")
				if at := blockIndexAt(t, database, document); at != nil || countRows(t, database, "document_blocks", document) != 2 {
					t.Fatal("the deferred upload did not keep the earlier index without its version")
				}
			}
			if test.edit != "" {
				if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
					t.Fatalf("the windows of the upload = %t, %v", windowed, err)
				}
				if _, err := joinedReplaceText(writer, document, test.edit, model.Actor{Kind: "user", ID: "alice"}); err != nil {
					t.Fatal(err)
				}
			}
			if test.stored != "" {
				membershipExec(t, database, `update artifact_versions set markdown = $2 where artifact_id = $1`, document, test.stored)
			}
			membershipUnreadableSource(t, database, writer, document, test.source)
			if test.newer {
				membershipExec(t, database, `insert into artifact_version_forms (version_id, schema_version)
					select id, $2 from artifact_versions where artifact_id = $1 and number = 2
					on conflict (version_id) do update set schema_version = excluded.schema_version`, document, pmdoc.SchemaVersion()+1)
			}
			if test.retired {
				retireCommitted(t, database, document)
			}
			if test.index != "" {
				membershipExec(t, database, test.index, document)
			}
			deps := testServiceDeps(database)
			if test.source == "store error" {
				deps.Persistence = failingVersionedStore{VersionedStore: NewPgVersioned(database), loadErr: storeFailure}
			}
			reader := newSeamService(t, deps)
			membershipRequireSource(t, reader, document, test.source)
			if test.pending {
				membershipExec(t, database, `insert into doc_settlements_pending (artifact_id) values ($1)`, document)
			}
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			windows, texts := windowsOf(t, database, refs.DocumentWindowKind, document), windowTextsOf(t, database, refs.DocumentWindowKind, document)
			if len(windows) == 0 {
				t.Fatal("the document has no windows to keep")
			}
			ctx := t.Context()
			if test.canceled {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			settled, err := reader.repairWindowOwner(ctx, "document", document)
			var refused lastingRefusal
			if errors.As(err, &refused); settled || refused != test.refused || test.fails != nil && !errors.Is(err, test.fails) ||
				test.fails == nil && test.refused == "" && err != nil {
				t.Errorf("the repair answered %t, %v, want the reason %q or the error %v", settled, err, test.refused, test.fails)
			}
			if reason, owed := membershipReasons(t, database)[document]; !owed || reason != string(test.refused) {
				t.Errorf("the document is listed %t with the reason %q, want it listed with %q", owed, reason, test.refused)
			}
			if after := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, windows) {
				t.Errorf("the windows cover %v, want the blocks that they covered before, %v", after, windows)
			}
			if after := windowTextsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, texts) {
				t.Errorf("the windows hold %v, want the texts that they held before, %v", after, texts)
			}
		})
	}
}

// TestWindowMembershipRepairReadsADocumentAgainThatASaveReplacedBeforeItsLock: a live text read before
// the owner's lock gives no lasting reason once a save has replaced it.
func TestWindowMembershipRepairReadsADocumentAgainThatASaveReplacedBeforeItsLock(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "replaced-before-the-lock", "First paragraph.\n")
	settle(t, database, document)
	if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
		t.Fatalf("initial windows = %t, %v", windowed, err)
	}
	if err := writer.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	var saved bool
	deps := testServiceDeps(database)
	deps.Persistence = replacedAfterFirstLoad{VersionedStore: NewPgVersioned(database), replace: func() {
		if saved {
			return
		}
		saved = true
		uploadDocumentVersion(t, database, writer, document, looseList)
		respellLatestVersion(t, database, document, respelledLooseList, pmdoc.RendererVersion-1)
		membershipExec(t, database, `update document_blocks set text_sha256 = $2
			where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`,
			document, refs.BlockTextSum("another build's rendering"))
	}}
	reader := newSeamService(t, deps)
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
	settled, err := reader.repairWindowOwner(t.Context(), "document", document)
	if !saved {
		t.Fatal("no save came between the read and the lock: this case proves nothing")
	}
	if at := blockIndexAt(t, database, document); at == nil || *at != 2 {
		t.Fatalf("the save left the index at %v, want it at version 2", at)
	}
	if reason, owed := membershipReasons(t, database)[document]; err != nil || settled || !owed || reason != "" {
		t.Fatalf("the repair of the replaced text answered %t, %v and lists the document %t with the reason %q, want it listed without one", settled, err, owed, reason)
	}
	if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled || membershipDebt(t, database, document) {
		t.Errorf("the repair of the saved text answered %t, %v, want the document settled", settled, err)
	}
}

// TestWindowMembershipRepairWritesWhatTheWindowPassWrites: the repair settles each document that the
// ordinary window pass can write, and leaves the windows that this pass would write.
func TestWindowMembershipRepairWritesWhatTheWindowPassWrites(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	const first, both = "First paragraph.\n", "First paragraph.\n\nSecond paragraph.\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name, markdown, source string
		change                 func(t *testing.T, document string)
	}{
		{"a paragraph deleted and typed again before the settlement", both, "readable", func(t *testing.T, document string) {
			for _, markdown := range []string{first, both} {
				if _, err := joinedReplaceText(writer, document, markdown, alice); err != nil {
					t.Fatal(err)
				}
			}
			settleCurrentGeneration(t, writer, document)
			_, blocks, err := writer.TextWithBlocks(t.Context(), document)
			if err != nil || len(blocks) != 2 {
				t.Fatalf("the live document has the blocks %v: %v", blocks, err)
			}
			var indexed bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from document_blocks where artifact_id = $1 and block_id = $2)
				or (select max(number) from artifact_versions where artifact_id = $1) > 1`, document, blocks[1].ID).Scan(&indexed); err != nil || indexed {
				t.Fatalf("the settlement indexed the paragraph's new ID or wrote a version (%v): this case proves nothing", err)
			}
		}},
		{"a text of an earlier renderer, with another block ID in its index", looseList, "readable", func(t *testing.T, document string) {
			respellLatestVersion(t, database, document, respelledLooseList, pmdoc.RendererVersion-1)
			membershipExec(t, database, `update document_blocks set block_id = 'another'
				where artifact_id = $1 and block_id = (select min(block_id) from document_blocks where artifact_id = $1)`, document)
		}},
		{"a live text that is no version", both, "readable", func(t *testing.T, document string) {
			if _, err := joinedReplaceText(writer, document, first, alice); err != nil {
				t.Fatal(err)
			}
			settle(t, database, document)
		}},
		{"a stored text in a spelling that this renderer does not write", "- alpha\n- beta\n", "readable", func(t *testing.T, document string) {
			respellLatestVersion(t, database, document, "* alpha\n* beta\n", pmdoc.RendererVersion)
		}},
		{"a text that an older renderer wrote with other blank space", spacedToday, "readable", func(t *testing.T, document string) {
			storeSpacedOlder(t, database, document)
		}},
		{"retired, with no live state and no indexed version", both, "no state", func(t *testing.T, document string) {
			retireCommitted(t, database, document)
			membershipExec(t, database, `update document_block_versions set version = null where artifact_id = $1`, document)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := writeIndexedDocument(t, database, writer, "written-"+strings.NewReplacer(" ", "-", ",", "").Replace(test.name), test.markdown)
			settle(t, database, document)
			if windowed, err := writer.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			test.change(t, document)
			membershipUnreadableSource(t, database, writer, document, test.source)
			reader := blockIndexProcess(t, database, "written-reader")
			membershipRequireSource(t, reader, document, test.source)
			membershipExec(t, database, `with stored as (update embeddings set covers = array['obsolete'] where kind = $1 and split_part(id, '#', 1) = $2)
				update embedding_queue set covers = array['obsolete'] where kind = $1 and split_part(id, '#', 1) = $2`, refs.DocumentWindowKind, document)
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			if settled, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !settled || membershipDebt(t, database, document) {
				t.Fatalf("the repair answered %t, %v, want the document settled", settled, err)
			}
			covers, texts := windowsOf(t, database, refs.DocumentWindowKind, document), windowTextsOf(t, database, refs.DocumentWindowKind, document)
			if windowed, err := reader.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("the window pass answered %t, %v", windowed, err)
			}
			if want := windowsOf(t, database, refs.DocumentWindowKind, document); len(want) == 0 || !reflect.DeepEqual(covers, want) {
				t.Errorf("the repair's windows cover %v, and the window pass's %v", covers, want)
			}
			if want := windowTextsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(texts, want) {
				t.Errorf("the repair's windows hold %v, and the window pass's %v", texts, want)
			}
		})
	}
}

// TestWindowMembershipRepairKeepsTheTextOfALiveBlockWithoutAnID: a paragraph that a person deletes and types again has no
// ID of its own until the settlement. The repair takes a document off its list once, so it waits for that ID, or takes it
// from the index where no settlement is pending.
func TestWindowMembershipRepairKeepsTheTextOfALiveBlockWithoutAnID(t *testing.T) {
	t.Parallel()
	const settled = `delete from doc_settlements_pending where artifact_id = $1`
	missing := func(*pmdoc.Node) string { return "" }
	for _, test := range []struct {
		name            string
		id              func(first *pmdoc.Node) string
		change          []string
		retired         bool
		pending, listed bool
		reason          string
	}{
		{name: "no ID, and its settlement is pending", id: missing, pending: true, listed: true},
		{name: "the ID of another block, and its settlement is pending", id: (*pmdoc.Node).ID, pending: true, listed: true},
		{name: "no ID, retired, and its settlement is pending", id: missing, retired: true, pending: true, listed: true},
		{name: "no ID, no settlement, and the index has it", id: missing, change: []string{settled}},
		{name: "no ID, no settlement, and the index lacks it", id: missing, listed: true, reason: string(refusedUnnamed), change: []string{settled,
			`delete from document_blocks where artifact_id = $1 and block_id = (select block_id from document_blocks where artifact_id = $1 order by position desc limit 1)`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedDocument(t, database, service, "waits-for-its-id", "First paragraph.\n\nLast paragraph.\n")
			settle(t, database, document)
			if windowed, err := service.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("initial windows = %t, %v", windowed, err)
			}
			texts, covers := windowTextsOf(t, database, refs.DocumentWindowKind, document), windowsOf(t, database, refs.DocumentWindowKind, document)

			retypeLastParagraph(t, service, document, test.id)
			for _, change := range test.change {
				membershipExec(t, database, change, document)
			}
			if test.retired {
				retireCommitted(t, database, document)
			}

			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			repaired, err := service.repairWindowOwner(t.Context(), "document", document)
			reason, listed := membershipReasons(t, database)[document]
			if repaired == test.listed || listed != test.listed || reason != test.reason || (err != nil) != (test.reason != "") {
				t.Errorf("the repair answered %t, %v and lists the document %t with the reason %q, want it listed %t with %q", repaired, err, listed, reason, test.listed, test.reason)
			}
			if got := windowTextsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(got, texts) {
				t.Errorf("the repair left the windows %q, want %q", got, texts)
			}
			if got := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(got, covers) {
				t.Errorf("the repair's windows cover %v, want %v", got, covers)
			}
			if !test.pending {
				return
			}

			settleCurrentGeneration(t, service, document)
			if version := latestVersionNumber(t, service, document); version != 1 {
				t.Fatalf("the settlement wrote version %d, want no new version", version)
			}
			if repaired, err := service.repairWindowOwner(t.Context(), "document", document); err != nil || !repaired {
				t.Fatalf("after the settlement the repair answered %t, %v, want the document settled", repaired, err)
			}
			requireEveryBlockCovered(t, service, document, 2)
		})
	}
}

func writeIndexedEmptyParagraph(t *testing.T, database *store.Store, service *Service, name string, at int) string {
	t.Helper()
	document := writeIndexedDocument(t, database, service, name, "First paragraph.\n\nLast paragraph.\n")
	settle(t, database, document)
	newRoomPeer(t, service, document, 1, reuseAlice, nil).editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = slices.Insert(tree.Children, at, &pmdoc.Node{Type: "paragraph"})
		return tree
	})
	waitForLandedAppends(t, service, document)
	settleCurrentGeneration(t, service, document)
	for range 3 {
		reconcileBlockIndex(t, service, "")
	}
	return document
}

// TestWindowMembershipRepairReadsADocumentAgainThatASettlementNamedBeforeItsLock: a live text read before the owner's
// lock says nothing lasting about the block IDs once a settlement has written them.
func TestWindowMembershipRepairReadsADocumentAgainThatASettlementNamedBeforeItsLock(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	holdRoomsResident(t, writer)
	document := writeIndexedEmptyParagraph(t, database, writer, "named-before-the-lock", 1)
	retypeLastParagraph(t, writer, document, func(*pmdoc.Node) string { return "" })
	var settled bool
	deps := testServiceDeps(database)
	deps.Persistence = replacedAfterFirstLoad{VersionedStore: NewPgVersioned(database), replace: func() {
		if !settled {
			settled = true
			settleCurrentGeneration(t, writer, document)
		}
	}}
	reader := newSeamService(t, deps)
	membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
	repaired, err := reader.repairWindowOwner(t.Context(), "document", document)
	pending, pendingErr := settlementPending(t.Context(), database.Pool, document)
	if !settled || pending || pendingErr != nil {
		t.Fatalf("between the read and the lock the settlement ran %t and is pending %t (%v): this case proves nothing", settled, pending, pendingErr)
	}
	if reason, listed := membershipReasons(t, database)[document]; err != nil || repaired || !listed || reason != "" {
		t.Fatalf("the repair of the earlier read answered %t, %v and lists the document %t with the reason %q, want it listed without one", repaired, err, listed, reason)
	}
	if repaired, err := reader.repairWindowOwner(t.Context(), "document", document); err != nil || !repaired || membershipDebt(t, database, document) {
		t.Errorf("the next repair answered %t, %v, want the document settled", repaired, err)
	}
}

func TestWindowMembershipRepairReadsTheIDsBesideAnEmptyParagraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		at   int
	}{{"between two paragraphs", 1}, {"after the last paragraph", 2}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedEmptyParagraph(t, database, service, "holds-an-empty-paragraph", test.at)
			covers := windowsOf(t, database, refs.DocumentWindowKind, document)
			if len(covers) == 0 {
				t.Fatal("the document has no windows before the repair")
			}
			for _, table := range []string{"embeddings", "embedding_queue"} {
				membershipExec(t, database, `update `+table+` set covers = array['obsolete'] where kind = $1 and split_part(id, '#', 1) = $2`, refs.DocumentWindowKind, document)
			}

			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)
			repaired, err := service.repairWindowOwner(t.Context(), "document", document)
			if reason, listed := membershipReasons(t, database)[document]; err != nil || !repaired || listed {
				t.Errorf("the repair answered %t, %v and lists the document %t with the reason %q, want it settled", repaired, err, listed, reason)
			}
			if got := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(got, covers) {
				t.Errorf("the repaired windows cover %v, want %v", got, covers)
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
// text that is not the latest version, and no settlement brings a removed document's text into one.
func TestTheWindowMembershipRepairEndsBesideADocumentTheIndexLeavesOwed(t *testing.T) {
	t.Parallel()
	const edited = "Ship it.\n\nAn edit that no version has.\n"
	removed := func(t *testing.T, database *store.Store, document string) {
		membershipExec(t, database, `insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, document)
		membershipExec(t, database, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, document)
	}
	for _, test := range []struct {
		name   string
		make   func(t *testing.T, database *store.Store, service *Service) string
		index  bool
		reason lastingRefusal
	}{
		{name: "control: every document has its index", index: true, make: func(t *testing.T, database *store.Store, service *Service) string {
			document := createOwedDocument(t, database, service, "CORE-1", "", "other", "Ship it.\n", "")
			settle(t, database, document)
			return document
		}},
		{name: "a text that is no version", reason: refusedLiveText, make: func(t *testing.T, database *store.Store, service *Service) string {
			document := createOwedDocument(t, database, service, "CORE-1", "", "other", edited, "Ship it.\n")
			settle(t, database, document)
			return document
		}},
		{name: "a removed document with an unsettled edit", reason: refusedLiveText, make: func(t *testing.T, database *store.Store, service *Service) string {
			document := createOwedDocument(t, database, service, "CORE-1", "", "other", edited, "Ship it.\n")
			removed(t, database, document)
			return document
		}},
		{name: "a removed document with an unsettled edit after its index", index: true, make: func(t *testing.T, database *store.Store, service *Service) string {
			document := writeIndexedDocument(t, database, service, "other", "Ship it.\n")
			if _, err := joinedReplaceText(service, document, edited, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatal(err)
			}
			removed(t, database, document)
			return document
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := activeMembershipService(t)
			good := createOwedDocument(t, database, service, "CORE-1", "", "good", "First paragraph.\n\nSecond paragraph.\n", "")
			settle(t, database, good)
			other := test.make(t, database, service)
			var repair WindowMembershipRepair
			storetest.CompleteWindowMembership(t, database, func(ctx context.Context) error {
				reconcileBlockIndex(t, service, "")
				_, err := service.ReconcileWindowMembership(ctx, &repair)
				return err
			})
			if blockIndexAt(t, database, good) == nil || blockIndexAt(t, database, other) != nil != test.index {
				t.Fatalf("the good document's index is at %v and the other's at %v: this case proves nothing",
					blockIndexAt(t, database, good), blockIndexAt(t, database, other))
			}
			want := map[string]string{}
			if test.reason != "" {
				want[other] = string(test.reason)
			}
			if got := membershipReasons(t, database); !reflect.DeepEqual(got, want) {
				t.Errorf("the complete repair keeps the owners %v, want %v", got, want)
			}
		})
	}
}

// TestWindowMembershipRepairWaitsForTheRoomOfAnUnchangedDocument: the text that an open room gives can hold an edit that
// is not stored yet, so it proves no document unchanged. A stored change decides at once.
func TestWindowMembershipRepairWaitsForTheRoomOfAnUnchangedDocument(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ changed, behind bool }{
		"no change":                 {},
		"a later change of content": {changed: true},
		"an index that is behind":   {behind: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedDocument(t, database, service, "held", spacedToday)
			settle(t, database, document)
			storeSpacedOlder(t, database, document)
			newRoomPeer(t, service, document, 1, reuseAlice, nil)
			if tc.changed {
				membershipExec(t, database, laterChangeOfContent, document)
			}
			if tc.behind {
				membershipExec(t, database, `update document_block_versions set version = null where artifact_id = $1`, document)
			}
			membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id) values ('document', $1)`, document)

			settled, err := service.repairWindowOwner(t.Context(), "document", document)
			want := ""
			if tc.changed {
				want = string(refusedIndex)
			}
			if reason, listed := membershipReasons(t, database)[document]; settled || !listed || reason != want || (err != nil) != tc.changed {
				t.Fatalf("beside the open room the repair answered %t, %v and lists the document %t with the reason %q, want it listed with %q", settled, err, listed, reason, want)
			}
			if tc.changed {
				return
			}
			if err := service.Evict(t.Context(), document); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			if tc.behind {
				reconcileBlockIndex(t, service, "")
			}
			if settled, err := service.repairWindowOwner(t.Context(), "document", document); err != nil || !settled {
				t.Fatalf("after the room closed the repair answered %t, %v, want the document settled", settled, err)
			}
			requireEveryBlockCovered(t, service, document, spacedBlocks)
		})
	}
}

// TestWindowMembershipRepairTriesOnceWhatTheReleaseBeforeRefused: that release took the text of an older renderer for a
// changed one. It can also refuse an owner, and end the repair, after a worker of this release has started.
func TestWindowMembershipRepairTriesOnceWhatTheReleaseBeforeRefused(t *testing.T) {
	t.Parallel()
	for name, started := range map[string]bool{"before this release starts": false, "while this release runs": true} {
		for _, earlier := range []string{
			"a block of the index is not found in the text of its version",
			"a block of the latest version has no ID in the live text or in the index",
			"the live text is not the latest version, and no settlement will bring it into one",
		} {
			t.Run(name+", "+earlier, func(t *testing.T) {
				t.Parallel()
				database, writer := activeMembershipService(t)
				service := blockIndexProcess(t, database, "")
				logs, logger := testLogger(slog.LevelWarn)
				service.logger = logger
				unchanged := writeIndexedDocument(t, database, writer, "unchanged", spacedToday)
				changed := writeIndexedDocument(t, database, writer, "changed", spacedToday)
				for _, document := range []string{unchanged, changed} {
					settle(t, database, document)
					storeSpacedOlder(t, database, document)
				}
				membershipExec(t, database, laterChangeOfContent, changed)
				drainMembershipWriters(t, database)
				repair := WindowMembershipRepair{seeded: started}
				membershipExec(t, database, `update embedding_window_membership_repair set seed_kind = 4, after_id = null where id`)
				membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id, reason) select 'document', id, $2 from unnest($1::uuid[]) id`,
					[]string{unchanged, changed}, earlier)
				membershipExec(t, database, `update embedding_window_membership_repair set completed_at = now() where id`)

				step := func() {
					t.Helper()
					if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
						t.Fatal(err)
					}
				}
				testwait.Eventually(t, "the repair to decide both documents", func() bool {
					step()
					return repair.done
				})
				if failed := "left an owner owed"; strings.Contains(logs.String(), failed) {
					t.Errorf("a try of an owner failed, so a worker whose passes all end early would never decide it:\n%s", logs.String())
				}
				want := map[string]string{changed: string(refusedIndex)}
				if got := membershipReasons(t, database); !reflect.DeepEqual(got, want) {
					t.Errorf("the repair keeps the owners %v, want %v", got, want)
				}
				requireEveryBlockCovered(t, service, unchanged, spacedBlocks)

				var ended, still time.Time
				completed := `select completed_at from embedding_window_membership_repair where id`
				if err := database.Pool.QueryRow(t.Context(), completed).Scan(&ended); err != nil {
					t.Fatalf("the repair has no end: %v", err)
				}
				repair = WindowMembershipRepair{}
				step()
				if err := database.Pool.QueryRow(t.Context(), completed).Scan(&still); err != nil || !repair.done || !still.Equal(ended) {
					t.Errorf("a later process finds the repair done %t at %s (%v), want it done at %s", repair.done, still, err, ended)
				}
			})
		}
	}
}

// TestWindowMembershipRepairEndsBesideEachReasonOfThisRelease: a reason with the text of one that the release before
// stored would be tried again without end.
func TestWindowMembershipRepairEndsBesideEachReasonOfThisRelease(t *testing.T) {
	t.Parallel()
	database, service := activeMembershipService(t)
	drainMembershipWriters(t, database)
	membershipExec(t, database, `update embedding_window_membership_repair set seed_kind = 4, after_id = null where id`)
	reasons := []lastingRefusal{refusedLiveText, refusedRetiredIndex, refusedLoad, refusedParse, refusedIndex, refusedUnnamed}
	for _, reason := range reasons {
		membershipExec(t, database, `insert into embedding_window_membership_owed (kind, id, reason) values ('document', gen_random_uuid(), $1)`, string(reason))
	}
	var repair WindowMembershipRepair
	testwait.Eventually(t, "the repair to end", func() bool {
		if _, err := service.ReconcileWindowMembership(t.Context(), &repair); err != nil {
			t.Fatal(err)
		}
		return repair.done
	})
	if kept := membershipReasons(t, database); len(kept) != len(reasons) {
		t.Errorf("the repair keeps the owners %v, want one with each of the %d reasons", kept, len(reasons))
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
	finishMembership(t, database, service)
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
