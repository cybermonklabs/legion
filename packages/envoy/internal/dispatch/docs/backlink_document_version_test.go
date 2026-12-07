package docs

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestADocumentVersionKeepsQ holds R4's "every writer keeps the count" for group B1 of the writers'
// matrix, a version of a document, written by the document service's own writer of a version of
// live edits: the text replaced live, then the room's settlement, which writes the version,
// indexes its references, its blocks' links and their nodes, and states the blocks' tuples under
// the version's event, in one transaction. The seed's document cites DOC-2 from a block reserved
// for alice, its author, and DOC-3 from another; the version moves the second citation to DOC-2,
// so DOC-3's count falls and DOC-2's first part rises while alice's part stays. Once the worker of
// the count kept in the background settles, every stored first part is Q(NULL), each author's part
// Q(a) − Q(NULL), and each reader's stored read Q(a).
func TestADocumentVersionKeepsQ(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# Notes")
	for number := 2; number <= 3; number++ {
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'DOC', $2, 'Cited', '{"kind":"user","id":"alice"}', 'U')
		`, fmt.Sprintf("DOC-%d", number), number); err != nil {
			t.Fatalf("create DOC-%d: %v", number, err)
		}
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	alice := model.Actor{Kind: "user", ID: "alice"}
	readers := []model.Actor{alice, {Kind: "user", ID: "bob"}, {Kind: "user", ID: "carol"}, {}}
	// version replaces the live text and settles the room, which writes the version numbered
	// number.
	version := func(markdown string, number int) {
		t.Helper()
		if _, err := joinedReplaceText(service, artifactID, markdown, alice); err != nil {
			t.Fatalf("replace the document's text: %v", err)
		}
		settleCurrentGeneration(t, service, artifactID)
		waitForDocumentVersion(t, database, artifactID, number)
	}
	q := func(issue string, who model.Actor) int {
		t.Helper()
		return refstest.BacklinkCount(t, database.Pool, issue, refs.VisibilityArg(who))
	}

	seedServiceText(t, service, artifactID, "before")
	version("Alice's line cites dispatch://DOC-2.\n\nThe plan waits on dispatch://DOC-3.\n", 2)
	reserved, err := database.Pool.Exec(ctx, `
		update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"alice"}'
		where kind = 'block' and id in (
			select node_address from block_refs
			where artifact_id = $1::uuid and node_kind = 'block' and to_kind = 'issue' and to_id = 'DOC-2')
	`, artifactID)
	if err != nil {
		t.Fatalf("reserve the block citing DOC-2 for alice: %v", err)
	}
	if reserved.RowsAffected() != 1 {
		t.Fatalf("reserving the block citing DOC-2 for alice wrote %d nodes, want the one block's", reserved.RowsAffected())
	}
	if public := q("DOC-2", model.Actor{}); q("DOC-2", alice) == public {
		t.Fatalf("DOC-2's Q is %d for alice and for every reader alike: the seed holds no node reserved for its author that counts", public)
	}

	identity := refs.NewBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler))
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the count definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process registered no count definition: the catalog holds a counted function this build's migrations did not make")
	}
	worker := &refs.BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-test", Logger: slog.New(slog.DiscardHandler)}
	settle := func() {
		t.Helper()
		refstest.SettleBacklinks(t, database.Pool, func(ctx context.Context) error {
			_, err := worker.Pass(ctx)
			return err
		}, worker.Definition)
	}
	settle()

	before := q("DOC-3", model.Actor{})
	version("Alice's line cites dispatch://DOC-2.\n\nThe plan waits on dispatch://DOC-2.\n", 3)
	if after := q("DOC-3", model.Actor{}); after == before {
		t.Fatalf("the version left DOC-3's Q(NULL) at %d: the check would hold nothing the version moved", before)
	}
	settle()
	refstest.RequireBacklinkCountsAreQ(t, database.Pool, refstest.BacklinkReads[model.Actor]{
		Credential: refs.VisibilityArg,
		Stored: func(ctx context.Context, issue, definition string, who model.Actor) (int, bool, error) {
			read, err := refs.ReadStoredBacklinkCount(ctx, database.Pool, issue, definition, who)
			return read.Count, read.Stored, err
		},
	}, worker.Definition, readers)
}
