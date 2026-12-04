package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackfillAnchorBlocksPinsResolvableLegacyRowsOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	// No settlement runs while the test holds its rows legacy: a settlement that writes no
	// version refreshes the document's anchors too (commitVersion), and the marks of both rows
	// below are live, so one landing between the update that leaves them legacy and the backfill
	// would pin them itself and leave the backfill nothing to pin.
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	askID := insertAnchoredAsk(t, service, artifactID, "Target passage")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	// Both rows are legacy ones, as a release before anchors named their block left them: the
	// last live write above is the comment's own mark, whose refresh gives the ask row - which
	// stood before it - the block its mark lies in, and this test is about what the backfill
	// pins.
	for _, row := range []struct{ table, id string }{{"asks", askID}, {"comments", commentID}} {
		if _, err := service.store.Pool.Exec(context.Background(),
			`update `+row.table+` set anchor = anchor - 'block_id' where id = $1`, row.id); err != nil {
			t.Fatalf("leave the %s row with no block id: %v", row.table, err)
		}
	}

	first, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if first.Asks != 1 || first.Comments != 1 || first.Skipped != 0 {
		t.Fatalf("first backfill = %#v, want both rows updated", first)
	}

	wantBlockID, err := service.BlockForQuote(context.Background(), artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve target block: %v", err)
	}
	for _, row := range []struct {
		id    string
		table string
	}{{askID, "asks"}, {commentID, "comments"}} {
		var encoded []byte
		if err := service.store.Pool.QueryRow(context.Background(), "select anchor from "+row.table+" where id = $1", row.id).Scan(&encoded); err != nil {
			t.Fatalf("load %s anchor: %v", row.table, err)
		}
		var anchor model.Anchor
		if err := json.Unmarshal(encoded, &anchor); err != nil {
			t.Fatalf("decode %s anchor: %v", row.table, err)
		}
		if anchor.BlockID == nil || *anchor.BlockID != wantBlockID {
			t.Fatalf("%s block_id = %v, want %q", row.table, anchor.BlockID, wantBlockID)
		}
	}

	second, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("repeat backfill anchor blocks: %v", err)
	}
	if second.Asks != 0 || second.Comments != 0 || second.Skipped != 0 {
		t.Fatalf("second backfill = %#v, want idempotent no-op", second)
	}
}

// A settlement's anchor refresh owns three fields of an anchor: the quote, the orphan flag and
// the block id. It reads each row's anchor and writes it back, so a write of the whole column
// erases whatever another writer put in that anchor after the refresh read it. The advisory lock
// holds the settlement in its update of the asks, after it read the rows and before it updates
// the comments.
//
// Both writers take the row's owner lock - the settlement through its version write
// (lockArtifactOwner), the backfill through refs.LockItemOwner - so the interleaving cannot
// happen and the backfill parks on that lock until the settlement commits. What the test proves
// is that they serialise on the owner and that each row is left as the writer that owns it left
// it: the settlement's refresh pins the comment whose mark is live and clears its orphan flag,
// and the backfill, let through after it, finds that row pinned and passes it by, while the
// legacy comment whose mark the document lacks is left with no block at all even though its
// quote stands once in the text.
func TestAnchorRefreshAndBackfillSerialiseOnTheRowsOwner(t *testing.T) {
	t.Parallel()
	const holdKey = int64(4815162342)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n\nOther passage.\n")
	askID := insertAnchoredAsk(t, service, artifactID, "Other passage")
	commentID := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000002", "Target passage")

	// Both rows are stale: their marks are live but their anchors say orphaned, so the refresh
	// has a reason to write each one. The ask's block is already pinned, which is what keeps the
	// backfill off the row the settlement locks first.
	if _, err := service.store.Pool.Exec(context.Background(), `
		update asks
		set anchor = jsonb_set(jsonb_set(anchor, '{orphaned}', to_jsonb(true)), '{block_id}', to_jsonb('already-pinned'::text), true)
		where id = $1
	`, askID); err != nil {
		t.Fatalf("stale the ask anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`, commentID); err != nil {
		t.Fatalf("stale the comment anchor: %v", err)
	}
	// The backfill's own contender: a legacy comment as a release before the block identity left
	// one - resolved, not orphaned, no block id - whose mark the document does not hold and whose
	// quote stands once in the text. It stays a candidate through the settlement, since the
	// refresh gives a closed row its mark's block and finds no mark of this one, and the backfill
	// leaves it unpinned: the quote's block is not this row's to take.
	const legacyID = "00000000-0000-4000-8000-000000000003"
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor, resolved)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Legacy comment', $2::jsonb, true)
	`, legacyID, fmt.Sprintf(
		`{"artifact_id":%q,"mark_id":"a mark the document never held","version":1,"quote":"Other passage","orphaned":false}`,
		artifactID)); err != nil {
		t.Fatalf("insert the legacy comment the backfill reads: %v", err)
	}
	if standing, err := service.BlockForQuote(context.Background(), artifactID, "Other passage"); err != nil || standing == "" {
		t.Fatalf("the legacy comment's quote resolves to %q (%v), so the row cannot show that the backfill passed its quote's block by", standing, err)
	}
	wantBlockID, err := service.BlockForQuote(context.Background(), artifactID, "Target passage")
	if err != nil {
		t.Fatalf("resolve target block: %v", err)
	}

	if _, err := service.store.Pool.Exec(context.Background(), `
		create function dispatch_test_hold_anchor_refresh() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(4815162342);
			return new;
		end;
		$$
	`); err != nil {
		t.Fatalf("create anchor refresh hold function: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		create trigger dispatch_test_hold_anchor_refresh
		before update on asks for each row
		when (new.anchor is distinct from old.anchor)
		execute function dispatch_test_hold_anchor_refresh()
	`); err != nil {
		t.Fatalf("create anchor refresh hold trigger: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = service.store.Pool.Exec(context.Background(), `drop trigger if exists dispatch_test_hold_anchor_refresh on asks`)
		_, _ = service.store.Pool.Exec(context.Background(), `drop function if exists dispatch_test_hold_anchor_refresh()`)
	})

	// A content change is what makes the settlement write a version, and a version write is what
	// refreshes the anchors.
	editLiveTree(t, service, artifactID, replaceRun("Introduction.", "Intro."))
	settleCtx := testwait.Context(t)
	if err := service.waitForPendingUpdates(settleCtx, artifactID); err != nil {
		t.Fatalf("wait for live updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(settleCtx, artifactID); err != nil {
		t.Fatalf("wait for live updates to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()

	hold, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin anchor refresh hold: %v", err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, holdKey); err != nil {
		t.Fatalf("hold the anchor refresh: %v", err)
	}

	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	waitForHeldAnchorRefresh(t, service, holdKey, settled)

	// The backfill runs beside the held settlement, in a goroutine: it takes the comment's owner
	// lock, which the settlement's version write holds (lockArtifactOwner, refs.LockItemOwner), so
	// it parks there until the settlement commits. Its own wait is the proof, read off pg_locks
	// rather than off a clock.
	backfilled := make(chan backfillResult, 1)
	go func() {
		report, err := service.BackfillAnchorBlocks(context.Background())
		backfilled <- backfillResult{report: report, err: err}
	}()
	waitForHeldOwnerLock(t, service, store.IssueOwner("DOC-1"), backfilled)

	if err := hold.Rollback(context.Background()); err != nil {
		t.Fatalf("release the anchor refresh: %v", err)
	}
	testwait.Receive(t, "settleRoom to return once the anchor refresh's hold rolled back", settled)

	result := testwait.Receive(t, "the backfill to finish once the settlement released the comment's owner lock", backfilled)
	if result.err != nil {
		t.Fatalf("backfill anchor blocks after the settlement: %v", result.err)
	}
	backfill := result.report
	if backfill.Asks != 0 || backfill.Comments != 0 || backfill.Skipped != 1 {
		t.Fatalf("backfill after the settlement = %#v, want no row pinned and the legacy comment skipped", backfill)
	}

	var encoded []byte
	if err := service.store.Pool.QueryRow(context.Background(), `select anchor from comments where id = $1`, commentID).Scan(&encoded); err != nil {
		t.Fatalf("load comment anchor: %v", err)
	}
	var anchor model.Anchor
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode comment anchor: %v", err)
	}
	if anchor.BlockID == nil || *anchor.BlockID != wantBlockID {
		t.Fatalf("comment block_id after the settlement = %v, want %q, the block of its mark that the settlement's refresh pinned", anchor.BlockID, wantBlockID)
	}
	if anchor.Orphaned {
		t.Fatalf("comment anchor stayed orphaned, so the settlement never refreshed it")
	}
	if block := anchorBlockID(t, service, "comments", legacyID); block != "" {
		t.Fatalf("the legacy comment names the block %q, want none: its mark is gone, so the backfill pins it nowhere", block)
	}
}

// waitForHeldAnchorRefresh returns once the settlement is inside its anchor refresh, waiting on
// the advisory lock the test holds. The lock's own wait queue is the settlement's observable
// position; nothing here assumes how long a step takes. A closed settled means settleRoom
// returned, which it cannot do while the test's lock holds it in the refresh, so the test fails
// at once.
func waitForHeldAnchorRefresh(t *testing.T, service *Service, key int64, settled <-chan struct{}) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the settlement to reach its anchor refresh: a transaction waiting on the test's advisory lock %d", key), func() (int, bool) {
		select {
		case <-settled:
			t.Fatalf("settleRoom returned before it reached its anchor refresh and waited on the test's advisory lock %d", key)
		default:
		}
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
				and ((classid::bigint << 32) | objid::bigint) = $1
		`, key).Scan(&waiting); err != nil {
			t.Fatalf("read the anchor refresh hold: %v", err)
		}
		return waiting, waiting > 0
	})
}

// backfillResult is what a BackfillAnchorBlocks run on a goroutine of its own returned.
type backfillResult struct {
	report AnchorBlockBackfill
	err    error
}

// waitForHeldOwnerLock returns once a transaction is waiting on owner's lock, which is where a
// writer that takes it parks while another transaction holds it (store.LockOwner). The lock's own
// wait queue is that writer's observable position, read as waitForHeldAnchorRefresh reads the
// test's own key, so nothing here waits a fixed length for a step to happen. A result on
// returned means the backfill returned before it waited on the lock, so the test fails at once
// with that result.
func waitForHeldOwnerLock(t *testing.T, service *Service, owner store.Owner, returned <-chan backfillResult) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a transaction to wait on %s %s's owner lock", owner.Kind, owner.Key), func() (int, bool) {
		select {
		case result := <-returned:
			t.Fatalf("the backfill returned (report %+v, error %v) before it waited on %s %s's owner lock", result.report, result.err, owner.Kind, owner.Key)
		default:
		}
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read the waiters on %s %s's owner lock: %v", owner.Kind, owner.Key, err)
		}
		return waiting, waiting > 0
	})
}

func TestBlockForQuoteLeavesTopLevelCrossBlockAnchorsUnpinned(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "One.\n\nTwo.\n")

	blockID, err := service.BlockForQuote(context.Background(), artifactID, "One. Two.")
	if err != nil {
		t.Fatalf("resolve cross-block quote: %v", err)
	}
	if blockID != "" {
		t.Fatalf("cross-block quote block_id = %q, want empty", blockID)
	}
}

// anchorBlockID is the block id the row's stored anchor names, "" where it names none. It is read
// from the anchor column rather than through model.Anchor, so a row that holds no block_id key at
// all - the legacy row this command exists for - reads as naming none.
func anchorBlockID(t *testing.T, service *Service, table, id string) string {
	t.Helper()
	var block *string
	if err := service.store.Pool.QueryRow(context.Background(),
		"select anchor->>'block_id' from "+table+" where id = $1", id).Scan(&block); err != nil {
		t.Fatalf("read the block id of the %s row %s: %v", table, id, err)
	}
	if block == nil {
		return ""
	}
	return *block
}

// The backfill pins a row only to the block that holds the row's own mark, never to a copy of its
// quote: an orphaned row with no block id, whose quote stands once in the document as unmarked
// text, is left with no block and counted skipped, so an orphan is placed nowhere.
func TestTheAnchorBlockBackfillLeavesAnOrphanWithoutABlock(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n\nOther passage.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "Target passage")
	askID := insertAnchoredAsk(t, service, artifactID, "Other passage")
	rows := []struct{ table, id string }{{"comments", commentID}, {"asks", askID}}
	// Both rows are legacy ones, as a release before anchors named their block left them: the
	// comment's own mark write above is the last live write, and its refresh gave the ask row -
	// which stood before it - the block its mark lay in. A row the refresh later takes a block id
	// off is no candidate of the backfill at all (anchorBlockCandidates), and this row is about
	// the rows that never named one.
	for _, row := range rows {
		if _, err := service.store.Pool.Exec(context.Background(),
			`update `+row.table+` set anchor = anchor - 'block_id' where id = $1`, row.id); err != nil {
			t.Fatalf("leave the %s row with no block id: %v", row.table, err)
		}
	}

	// A peer writes the document again with no mark in it and one word changed, so the markdown
	// changes and the settlement that follows writes a version: each row's quote still stands
	// once, as unmarked text, and that settlement's refresh orphans the two rows.
	browserReplaceText(t, service, artifactID, "Introduction, revised.\n\nTarget passage.\n\nOther passage.\n",
		model.Actor{Kind: "user", ID: "alice"})
	settleCurrentGeneration(t, service, artifactID)
	for _, row := range rows {
		if stored := loadAnchor(t, service, row.table, row.id); !stored.Orphaned {
			t.Fatalf("the %s row is not orphaned before the backfill, so this is no orphan's row", row.table)
		}
		if block := anchorBlockID(t, service, row.table, row.id); block != "" {
			t.Fatalf("the %s row names the block %q before the backfill, so the backfill would pass it by", row.table, block)
		}
	}

	report, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks: %v", err)
	}
	if report.Comments != 0 || report.Asks != 0 || report.Skipped != len(rows) {
		t.Errorf("the backfill reports %#v, want no row pinned and the two orphans skipped", report)
	}
	for _, row := range rows {
		if block := anchorBlockID(t, service, row.table, row.id); block != "" {
			t.Errorf("the backfill pinned the orphaned %s row to %q, want it left with no block", row.table, block)
		}
	}
}

// A repeated block id is no reason to pin a row to the wrong half. While a peer's split leaves
// one id on both halves and no settlement has repaired it, a read resolves that id to the first
// half, which is not the half holding the row's mark, so the backfill leaves the row unpinned.
// The settlement then repairs the repeat, and its own refresh pins the row to the second half's
// new id; a second run of the backfill pins nothing, the row already holding its block.
func TestTheAnchorBackfillLeavesARepeatUnpinned(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nAlpha beta.\n")
	commentID := insertAnchoredComment(t, service, artifactID, "beta")
	held := blockIDOfText(t, liveTree(t, service, artifactID), "Alpha beta.")

	editLiveTree(t, service, artifactID, splitKeepingOneBlockID("beta"))
	tree := liveTree(t, service, artifactID)
	if holders := blockIDHolders(tree, held); holders != 2 {
		t.Fatalf("%d blocks hold %q after the peer's split, want the two halves a merged edit leaves", holders, held)
	}

	report, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks over the repeat: %v", err)
	}
	if report.Comments != 0 || report.Asks != 0 || report.Skipped != 1 {
		t.Errorf("the backfill over the repeat reports %#v, want the one row skipped and none pinned", report)
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != "" {
		t.Errorf("the backfill pinned the row to %q while both halves held %q, want it left unpinned", block, held)
	}

	settleCurrentGeneration(t, service, artifactID)
	repaired := blockIDOfText(t, liveTree(t, service, artifactID), "beta.")
	if repaired == held {
		t.Fatalf("the settlement left the second half under %q, want the repair to give it an id of its own", held)
	}
	if block := anchorBlockID(t, service, "comments", commentID); block != repaired {
		t.Errorf("after the repair the row names the block %q, want the second half's new id %q", block, repaired)
	}

	second, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill anchor blocks after the repair: %v", err)
	}
	if second.Comments != 0 || second.Asks != 0 || second.Skipped != 0 {
		t.Errorf("the backfill after the repair reports %#v, want it to pass the pinned row by", second)
	}
}

// splitKeepingOneBlockID splits the top-level block holding word in two, before the run that
// holds it, with both halves keeping the block's id: what peers' merged edits leave until a
// settlement repairs it. Each half keeps the marks of the runs it holds, so the mark on word
// lies in the second half alone.
func splitKeepingOneBlockID(word string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		for index, child := range tree.Children {
			cut := -1
			for run, node := range child.Children {
				if node.Type == "text" && strings.Contains(node.Text, word) {
					cut = run
					break
				}
			}
			if cut <= 0 {
				continue
			}
			first := &pmdoc.Node{Type: child.Type, Attrs: child.Attrs, Children: child.Children[:cut]}
			second := &pmdoc.Node{Type: child.Type, Attrs: maps.Clone(child.Attrs), Children: child.Children[cut:]}
			if last := first.Children[len(first.Children)-1]; last.Type == "text" {
				last.Text = strings.TrimRight(last.Text, " ")
			}
			tree.Children = slices.Concat(tree.Children[:index], []*pmdoc.Node{first, second}, tree.Children[index+1:])
			return tree
		}
		return tree
	}
}

// blockIDHolders is how many blocks of tree hold id, which is two while a peer's split has left
// one id on both halves.
func blockIDHolders(tree *pmdoc.Node, id string) int {
	holders := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if held, _ := node.Attrs[pmdoc.BlockIDAttr].(string); held == id {
			holders++
		}
		return true
	})
	return holders
}
