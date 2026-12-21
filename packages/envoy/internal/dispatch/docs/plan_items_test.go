package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const ownerPlanA = ":::plan_task{#a}\nWork on **A**.\n:::\n"
const ownerPlanB = ":::plan_task{#b}\nWork on B.\n:::\n"

func TestOwnerItemBrowserVersionKeepsWaitThroughRemovalAndRestoration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	plan := createOwedDocument(t, database, service, "CORE-1", "", "plan-md", "# Plan\n", "")
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	browserReplaceText(t, service, plan, ownerPlanA, bob)
	settleNow(service, plan)
	before := readPlanOwnerItem(t, database, "a")
	if before.Revision != 1 || before.State != "open" || before.Title != "Work on A." || before.UpdatedBy.ID != "bob" {
		t.Fatalf("browser-created item = %+v, want an open revision 1 item credited to bob", before)
	}
	var version int
	if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, plan).Scan(&version); err != nil || version != 2 {
		t.Fatalf("browser version = %d, %v; want 2", version, err)
	}

	waiting := before
	waiting.Revision++
	waiting.State = "waiting"
	waiting.HolderSession = "wait-holder"
	waiting.WaitsOn = &OwnerItemWait{Kind: "issue", Ref: "CORE-2"}
	waiting.UpdatedAt = time.Now().UTC().Truncate(time.Microsecond)
	waiting.UpdatedBy = alice
	checkAt := waiting.UpdatedAt.Add(time.Hour)
	waiting.CheckAt = &checkAt
	savePlanOwnerItem(t, database, waiting, before.Revision, true)
	writeThroughLedger(t, service, plan, alice, "More context.\n", withSnapshotVersion)
	if unchanged := readPlanOwnerItem(t, database, "a"); unchanged.Revision != 2 || unchanged.UpdatedBy.ID != "alice" {
		t.Fatalf("unrelated edit changed the item: %+v", unchanged)
	}

	browserReplaceText(t, service, plan, ownerPlanB, alice)
	settleNow(service, plan)
	removed := readPlanOwnerItem(t, database, "a")
	if removed.RemovedAt == nil || removed.Revision != 3 || removed.ItemID != before.ItemID || removed.State != "waiting" {
		t.Fatalf("removed waiting item = %+v; want the same waiting item at revision 3", removed)
	}
	browserReplaceText(t, service, plan, ownerPlanA+"\n"+ownerPlanB, bob)
	settleNow(service, plan)
	restored := readPlanOwnerItem(t, database, "a")
	if restored.ItemID != before.ItemID || restored.Revision != 4 || restored.RemovedAt != nil || restored.State != "waiting" || restored.HolderSession != "wait-holder" || restored.WaitsOn == nil || restored.WaitsOn.Ref != "CORE-2" || restored.CheckAt == nil || !restored.CheckAt.Equal(checkAt) {
		t.Fatalf("restored item = %+v, want the same item and wait at revision 4", restored)
	}
}

func TestOwnerItemSyncReplaysOlderBuildRemovalBeforeReusingTerminalBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	plan := createOwedDocument(t, database, service, "CORE-1", "", "plan-md", ownerPlanA, "")
	titles := syncPlanOwnerItems(t, database, nil)
	if titles["a"] != "Work on A." {
		t.Fatalf("legacy plan titles = %v, want a's title", titles)
	}
	initial := readPlanOwnerItem(t, database, "a")
	finished := initial
	finished.Revision++
	finished.State = "done"
	finished.EvidenceURL = "https://example.com/evidence"
	finished.UpdatedAt = time.Now().UTC()
	finished.UpdatedBy = model.Actor{Kind: "user", ID: "alice"}
	savePlanOwnerItem(t, database, finished, initial.Revision, true)

	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values
		($1, 2, '# Nothing here', '[{"kind":"user","id":"alice"}]'),
		($1, 3, $2, '[{"kind":"user","id":"bob"}]')
	`, plan, ownerPlanA); err != nil {
		t.Fatal(err)
	}
	syncPlanOwnerItems(t, database, nil)
	replacement := readPlanOwnerItem(t, database, "a")
	if replacement.ItemID == finished.ItemID || replacement.Revision != 5 || replacement.State != "open" || replacement.UpdatedBy.ID != "bob" {
		t.Fatalf("replacement = %+v; want a new open item at revision 5 credited to bob", replacement)
	}
	syncPlanOwnerItems(t, database, nil)
	if repeated := readPlanOwnerItem(t, database, "a"); repeated.ItemID != replacement.ItemID || repeated.Revision != replacement.Revision {
		t.Fatalf("repeat sync changed the replacement: %+v", repeated)
	}
	var revision int64
	if err := database.Pool.QueryRow(ctx, `select revision from plan_owner_items where item_id = $1`, finished.ItemID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	finished.Revision = revision + 1
	finished.State = "open"
	finished.EvidenceURL = ""
	savePlanOwnerItem(t, database, finished, revision, false)
	var formerEvidence string
	if err := database.Pool.QueryRow(ctx, `select item->>'evidence_url' from plan_owner_item_history where item_id = $1 and revision = 2`, finished.ItemID).Scan(&formerEvidence); err != nil || formerEvidence != "https://example.com/evidence" {
		t.Fatalf("archived item's evidence = %q, %v; want the original evidence", formerEvidence, err)
	}
}

func TestOwnerItemSyncDoesNotRestoreASelectedLegionTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	plan := createOwedDocument(t, database, service, "CORE-1", "", "plan-md", ownerPlanA+"\n"+ownerPlanB, "")
	if _, err := database.Pool.Exec(ctx, `update issues set labels = '{legion}' where key = 'CORE-1'`); err != nil {
		t.Fatal(err)
	}
	syncPlanOwnerItems(t, database, nil)
	old := readPlanOwnerItem(t, database, "a")
	actor := model.Actor{Kind: "session", ID: "legion-daemon:CORE"}
	generation := int64(1)
	source := workflowstore.PlanSourceOwner
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: "00000000-0000-4000-8000-000000000001", Issue: "CORE-1", Source: &source, Generation: &generation,
		Document: workflowstore.PlanDocument{ArtifactID: plan, Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: "a", Steps: []string{"implementer"}}},
	}, actor, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	selected, err := workflowstore.NewestPlan(ctx, database.Pool, "CORE-1")
	if err != nil || selected == nil {
		t.Fatalf("read selected plan = %+v, %v", selected, err)
	}
	if titles := syncPlanOwnerItems(t, database, selected); titles["a"] != "Work on A." {
		t.Fatalf("selected task titles = %v, want a's title", titles)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	replaceOwnerPlan(t, service, plan, alice, ownerPlanB)
	replaceOwnerPlan(t, service, plan, alice, ownerPlanA+"\n"+ownerPlanB)
	items, err := ReadOwnerItems(ctx, database.Pool, "CORE-1")
	if err != nil || len(items) != 1 || items[0].BlockID != "b" {
		t.Fatalf("owner items after removing and restoring a Legion block = %+v, %v; want only b", items, err)
	}
	if err := database.Pool.QueryRow(ctx, `select revision from plan_owner_items where item_id = $1`, old.ItemID).Scan(&old.Revision); err != nil {
		t.Fatal(err)
	}
	old.Revision++
	savePlanOwnerItem(t, database, old, old.Revision-1, false)
}

func TestOwnerItemVersionUsesPlanRoleBeforeLegacySlug(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	explicit := createOwedDocument(t, database, service, "CORE-1", "", "renamed-plan", ownerPlanA, "")
	if _, err := database.Pool.Exec(ctx, `update artifacts set role = 'plan' where id = $1`, explicit); err != nil {
		t.Fatal(err)
	}
	legacy := createOwedDocument(t, database, service, "CORE-1", "", "plan-md", "# A former plan", "")
	syncPlanOwnerItems(t, database, nil)
	actor := model.Actor{Kind: "user", ID: "alice"}
	browserReplaceText(t, service, legacy, ownerPlanB, actor)
	settleNow(service, legacy)
	var version int
	if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, legacy).Scan(&version); err != nil || version != 2 {
		t.Fatalf("legacy document version = %d, %v; want 2", version, err)
	}
	items, err := ReadOwnerItems(ctx, database.Pool, "CORE-1")
	if err != nil || len(items) != 1 || items[0].BlockID != "a" || items[0].RemovedAt != nil || items[0].Revision != 1 {
		t.Fatalf("owner items after settling the legacy document = %+v, %v; want only a at revision 1", items, err)
	}
}

func readPlanOwnerItem(t *testing.T, database *store.Store, block string) OwnerItem {
	t.Helper()
	items, err := ReadOwnerItems(context.Background(), database.Pool, "CORE-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.BlockID == block {
			return item
		}
	}
	t.Fatalf("no owner item for %q: %+v", block, items)
	return OwnerItem{}
}

func replaceOwnerPlan(t *testing.T, service *Service, plan string, actor model.Actor, markdown string) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := WriteDocumentText(joined, service, plan, markdown, actor, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func savePlanOwnerItem(t *testing.T, database *store.Store, item OwnerItem, expected int64, want bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(item.Issue)); err != nil {
		t.Fatal(err)
	}
	if saved, err := SaveOwnerItem(ctx, tx, item, expected); err != nil || saved != want {
		t.Fatalf("save %+v at revision %d = %t, %v; want %t", item, expected, saved, err, want)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func syncPlanOwnerItems(t *testing.T, database *store.Store, selected *workflowstore.Plan) map[string]string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner("CORE-1")); err != nil {
		t.Fatal(err)
	}
	titles, err := SyncOwnerItems(ctx, tx, "CORE-1", selected)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return titles
}

func TestOwnerItemWriteComparesRevisionAndRetainsHistory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('PLAN', 'Plans', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by)
		values ('PLAN-1', 'PLAN', 1, 'Owner items', 'U', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner("PLAN-1")); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	writer := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "alice-session"}}
	if err := reconcileOwnerItems(ctx, tx, "PLAN-1", map[string]string{"a": "Name the work"}, nil, at, writer); err != nil {
		t.Fatal(err)
	}
	items, err := ReadOwnerItems(ctx, tx, "PLAN-1")
	if err != nil || len(items) != 1 || items[0].Revision != 1 {
		t.Fatalf("read initial item = %+v, %v; want revision 1", items, err)
	}
	next := items[0]
	next.Revision = 2
	next.UpdatedAt = at.Add(time.Second)
	next.UpdatedBy = writer
	next.State = OwnerItemWaiting
	next.HolderSession = "alice-session"
	next.WaitsOn = &OwnerItemWait{Kind: "issue", Ref: "PLAN-2"}
	checkAt := at.Add(time.Hour)
	next.CheckAt = &checkAt
	if saved, err := SaveOwnerItem(ctx, tx, next, 1); err != nil || !saved {
		t.Fatalf("save current revision = %t, %v; want success", saved, err)
	}
	if saved, err := SaveOwnerItem(ctx, tx, next, 1); err != nil || saved {
		t.Fatalf("save stale revision = %t, %v; want refusal", saved, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var historyCount int
	if err := database.Pool.QueryRow(ctx, `select count(*) from plan_owner_item_history where item_id = $1`, next.ItemID).Scan(&historyCount); err != nil || historyCount != 2 {
		t.Fatalf("history count = %d, %v; want creation and one change", historyCount, err)
	}
	var historyAt time.Time
	var session, holder, state string
	if err := database.Pool.QueryRow(ctx, `
		select changed_at, actor->'act'->>'session', item->>'holder_session', item->>'state'
		from plan_owner_item_history where item_id = $1 and revision = 2
	`, next.ItemID).Scan(&historyAt, &session, &holder, &state); err != nil {
		t.Fatal(err)
	}
	if !historyAt.Equal(next.UpdatedAt) || session != "alice-session" || holder != "alice-session" || state != "waiting" {
		t.Fatalf("history = %v, actor session %q, holder %q, state %q", historyAt, session, holder, state)
	}
}
