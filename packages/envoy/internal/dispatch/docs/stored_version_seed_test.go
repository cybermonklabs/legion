package docs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The stored-version seed writes, for a browser's whole state and a source's markdown, a version
// holding that markdown byte for byte and the issue's task count taken from it, and a live tree
// that is the tree the browser wrote: pmdoc's corpus document of a checked task whose first
// paragraph holds only an HTML comment, before a heading, as the browser editor's engine encodes
// it. The room stores the tree before the version commits, and the settlement its append leaves
// owed runs after the version, finds no update past it and writes no version of its own, so the
// document still holds the one seeded version and the browser's tree once it has run.
func TestASeededVersionHoldsItsMarkdownAndTheBrowsersTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service := newStoredVersionSeedService(t, database)
	fixture := corpusDocument(t, "task-form-checked-heading")
	want := browserTree(t, fixture.Update)
	key := seedUncountedIssue(t, database, 1, "")
	artifactID := primaryDocumentOf(t, database, key)

	version, err := service.SeedStoredVersionForTest(ctx, artifactID, fixture.Markdown, fixture.Update, SeedCounted)
	if err != nil {
		t.Fatalf("seed the version and the tree: %v", err)
	}
	if version.Number != 2 {
		t.Fatalf("the seed answered version %d, want 2, the one after the issue's first", version.Number)
	}
	if stored := storedVersionMarkdown(t, database, artifactID, 2); stored != fixture.Markdown {
		t.Fatalf("version 2 stores %q, want the source %q byte for byte", stored, fixture.Markdown)
	}
	if done, total, counted := taskCount(t, database, key); done != 1 || total != 1 || counted != 2 {
		t.Fatalf("%s counts %d/%d at version %d, want 1/1 at version 2", key, done, total, counted)
	}
	requireSeededTree(t, database, artifactID, want, "once the seed returned")

	testwait.UntilPolling(t, 20*time.Millisecond, "the settlement the seeded tree's append left owed to run (the document's pending settlements)", func() (int, bool) {
		var pending int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending where artifact_id = $1`, artifactID).Scan(&pending); err != nil {
			t.Fatalf("read the document's pending settlements: %v", err)
		}
		return pending, pending == 0
	})
	if versions := storedVersionCount(t, database, artifactID); versions != 2 {
		t.Fatalf("the document holds %d versions once its settlement ran, want the 2 it held after the seed", versions)
	}
	requireSeededTree(t, database, artifactID, want, "once the owed settlement ran")
}

// Markdown seeded alone whose rendering the reader cannot read - quotes nested past the reader's
// bound - has no tree to count, and is refused; the seed stores nothing: no version, and the
// issue's count as the version before left it. The same markdown seeded with a browser's tree is
// counted from that tree, the one it seeds from, and stores its version.
func TestASeededVersionWhoseTasksCannotBeCountedStoresNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service := newStoredVersionSeedService(t, database)
	key := seedUncountedIssue(t, database, 1, "")
	artifactID := primaryDocumentOf(t, database, key)
	if _, err := service.SeedStoredVersionForTest(ctx, artifactID, "- [x] one\n- [ ] two\n", nil, SeedCounted); err != nil {
		t.Fatalf("seed the counted version: %v", err)
	}
	if done, total, counted := taskCount(t, database, key); done != 1 || total != 2 || counted != 2 {
		t.Fatalf("%s counts %d/%d at version %d before the refusal, want 1/2 at version 2", key, done, total, counted)
	}

	deep := strings.Repeat("> ", 200) + "- [x] deep\n"
	_, err := service.SeedStoredVersionForTest(ctx, artifactID, deep, nil, SeedCounted)
	if !errors.Is(err, ErrSeedMarkdownUncounted) {
		t.Fatalf("the markdown alone: the seed answered %v, want ErrSeedMarkdownUncounted", err)
	}
	if versions := storedVersionCount(t, database, artifactID); versions != 2 {
		t.Fatalf("the markdown alone: the document holds %d versions after the refusal, want the 2 it held", versions)
	}
	if done, total, counted := taskCount(t, database, key); done != 1 || total != 2 || counted != 2 {
		t.Fatalf("the markdown alone: %s counts %d/%d at version %d after the refusal, want 1/2 at version 2", key, done, total, counted)
	}
	var updates int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
		t.Fatalf("read the document's stored updates: %v", err)
	}
	if updates != 0 {
		t.Fatalf("the markdown alone: the document holds %d stored updates after the refusal, want none", updates)
	}

	update := corpusDocument(t, "task-form-checked-heading").Update
	tree, err := seedTree(update)
	if err != nil {
		t.Fatalf("read the browser's tree: %v", err)
	}
	want := pmdoc.CountTasks(tree.Node())
	version, err := service.SeedStoredVersionForTest(ctx, artifactID, deep, update, SeedCounted)
	if err != nil {
		t.Fatalf("the markdown with a browser's tree: %v", err)
	}
	if done, total, counted := taskCount(t, database, key); done != want.Done || total != want.Total || counted != version.Number {
		t.Fatalf("the markdown with a browser's tree: %s counts %d/%d at version %d, want the tree's %d/%d at version %d",
			key, done, total, counted, want.Done, want.Total, version.Number)
	}
}

// An uncounted seed stores its version byte for byte and counts nothing: it clears the issue's
// three count columns together, leaves the stamp naming the version the last count read, and
// leaves the issue drift. It takes no count of the markdown at all, so a source the reader cannot
// count is seeded as any other is. A mode the seed does not know stores nothing.
func TestAnUncountedSeededVersionLeavesTheIssueUncounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service := newStoredVersionSeedService(t, database)
	key := seedUncountedIssue(t, database, 1, "")
	artifactID := primaryDocumentOf(t, database, key)
	if _, err := service.SeedStoredVersionForTest(ctx, artifactID, "- [x] one\n- [ ] two\n", nil, SeedCounted); err != nil {
		t.Fatalf("seed the counted version: %v", err)
	}
	requireCounted(t, database, key, 1, 2, 2)

	for _, seeded := range []struct {
		number   int
		markdown string
	}{
		{3, "- # [x] words\n"},
		{4, strings.Repeat("> ", 200) + "- [x] deep\n"},
	} {
		version, err := service.SeedStoredVersionForTest(ctx, artifactID, seeded.markdown, nil, SeedUncounted)
		if err != nil {
			t.Fatalf("seed version %d uncounted: %v", seeded.number, err)
		}
		if version.Number != seeded.number {
			t.Fatalf("the uncounted seed answered version %d, want %d", version.Number, seeded.number)
		}
		if stored := storedVersionMarkdown(t, database, artifactID, seeded.number); stored != seeded.markdown {
			t.Fatalf("version %d stores %q, want %q byte for byte", seeded.number, stored, seeded.markdown)
		}
		requireUncounted(t, database, key)
		if stamped, rule := taskStamp(t, database, key); stamped != 2 || rule != TaskProgressRule {
			t.Fatalf("after version %d the stamp names version %d by %q, want version 2 by %q, as the counted seed left it",
				seeded.number, stamped, rule, TaskProgressRule)
		}
	}

	if _, err := service.SeedStoredVersionForTest(ctx, artifactID, "- [x] one\n", nil, SeedTaskProgress("later")); !errors.Is(err, ErrSeedTaskProgress) {
		t.Fatalf("a seed of an unknown task progress answered %v, want ErrSeedTaskProgress", err)
	}
	if versions := storedVersionCount(t, database, artifactID); versions != 4 {
		t.Fatalf("the document holds %d versions after the refused seed, want the 4 it held", versions)
	}
	requireUncounted(t, database, key)
}

// newStoredVersionSeedService is a document service on database that settles a document 20 ms
// after its last stored update, shut down when the test ends.
func newStoredVersionSeedService(t *testing.T, database *store.Store) *Service {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return service
}

// corpusDocumentEntry is one document of pmdoc's corpus (pmdoc/testdata/fixtures.json): its
// markdown, and its tree as one Yjs update the browser editor's engine encoded.
type corpusDocumentEntry struct {
	Name     string `json:"name"`
	Markdown string `json:"markdown"`
	Update   []byte `json:"yjs_update_v1_b64"`
}

// corpusDocument is the corpus document named name.
func corpusDocument(t *testing.T, name string) corpusDocumentEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "fixtures.json"))
	if err != nil {
		t.Fatalf("read pmdoc's corpus: %v", err)
	}
	var documents []corpusDocumentEntry
	if err := json.Unmarshal(raw, &documents); err != nil {
		t.Fatalf("decode pmdoc's corpus: %v", err)
	}
	for _, document := range documents {
		if document.Name == name {
			return document
		}
	}
	t.Fatalf("pmdoc's corpus holds no document %q", name)
	return corpusDocumentEntry{}
}

// browserTree is the tree update holds, read as a room reads its document.
func browserTree(t *testing.T, update []byte) *pmdoc.Node {
	t.Helper()
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the browser's update: %v", err)
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatalf("read the browser's tree: %v", err)
	}
	return tree
}

// requireSeededTree fails t unless artifactID's stored document is want, block ids included.
func requireSeededTree(t *testing.T, database *store.Store, artifactID string, want *pmdoc.Node, when string) {
	t.Helper()
	got, err := StoredTreeForTest(context.Background(), database, artifactID)
	if err != nil {
		t.Fatalf("read the stored tree %s: %v", when, err)
	}
	if !got.EqualWithBlockIDs(want) {
		gotJSON, _ := got.JSON()
		wantJSON, _ := want.JSON()
		t.Fatalf("the stored tree %s is\n%s\nwant the browser's\n%s", when, gotJSON, wantJSON)
	}
}

// storedVersionCount is how many versions artifactID holds.
func storedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return versions
}
