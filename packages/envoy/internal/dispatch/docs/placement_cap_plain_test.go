//go:build !race

// The decode cap is 1 << 20 items, which a document cannot shrink below under the race detector.
// docs_norace_test, a plain build (BUILD.bazel), runs this regression at full size.

package docs

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A refused insert on a document whose stored history decodes, but whose retry at the anchor the
// refusal names would carry the live state past the decode cap, names that anchor: the retry is an
// edit, which rebuilds the history (rebuildUpload), so the cap is no cause to withhold it. The
// advice reserves no room: with a room of the document open here, the identical batch at that
// anchor is refused as the edit's rebuild is, and changes nothing. With every room closed it is
// taken: the stored history is one update of the document the retry left, every client of the
// history it replaced is retired, every saved version stays, and a cold load of the store reads
// the inserted text. An unconditional batch is qualified after its apply refused it; a conditional
// batch that deletes a table row is qualified by its table check, before the write reads the
// document (prevalidateLiveOperations).
func TestAnInsertRefusedPastTheDecodeCapNamesItsRetryAnchor(t *testing.T) {
	for _, path := range []struct {
		name        string
		conditional bool
	}{
		{name: "ordinary"},
		{name: "conditional_table_prevalidation", conditional: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			// Not parallel: the document holds about a million CRDT items.
			ctx := context.Background()
			database := storetest.Open(t)
			markdown := ":::requirement{#r1}\nRule.\n:::\n"
			if path.conditional {
				markdown = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n" + markdown
			}
			document := createDocument(t, database, markdown)
			seeder := New(testServiceDeps(database))
			seeder.SetFormGate(formKept)
			seedServiceText(t, seeder, document, markdown)
			if err := seeder.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			// The retry writes a heading and as many paragraphs as the margin, several items each,
			// so it adds more items than the margin leaves below the cap.
			const margin = 32
			versioned := NewPgVersioned(database)
			fill := maxUpdateItems - margin - loadDocument(t, versioned, document).Doc.StructCount()
			// Each entry of a map no reader reads is one item, so the stored state reaches the margin
			// below the cap without the walks a tree of that size costs.
			if err := AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
				filler := transaction.GetMap("decode-cap-filler")
				for entry := range fill {
					filler.Set(transaction, strconv.Itoa(entry), true)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			loaded := loadDocument(t, versioned, document)
			if count := loaded.Doc.StructCount(); count != maxUpdateItems-margin {
				t.Fatalf("the stored document holds %d items, want %d", count, maxUpdateItems-margin)
			}
			if err := refuseUndecodable(loaded.Doc); err != nil {
				t.Fatalf("the fixture is past the cap before any write: %v", err)
			}
			replaced := slices.Collect(maps.Keys(loaded.Doc.StateVector()))
			loaded = LoadedDocument{}

			service := newTestServiceOnTo(t, database, nil)
			// A settlement would write the document while the test reads it.
			service.settle = time.Hour
			holdRoomsResident(t, service)
			prior, err := service.storedTree(ctx, document)
			if err != nil {
				t.Fatal(err)
			}
			history := historyCountOf(t, service, document)
			saved := savedVersionsOf(t, service, document)
			unchanged := func(t *testing.T, what string) {
				t.Helper()
				after, err := service.storedTree(ctx, document)
				if err != nil || !after.Equal(prior) {
					t.Fatalf("%s changed the stored document: %v", what, err)
				}
				if now := historyCountOf(t, service, document); now != history {
					t.Fatalf("%s left the stored history %+v, want it as it was, %+v", what, now, history)
				}
			}

			actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
			var ops []model.EditOp
			var precondition *model.EditPrecondition
			if path.conditional {
				precondition = liveDocumentToken(t, service, document)
				ops = append(ops, model.EditOp{Op: "delete_row", Block: prior.Children[0].ID(), Index: json.RawMessage("1")})
			}
			index := len(ops)
			ops = append(ops, model.EditOp{Op: "insert", After: "Rule.", Markdown: "## H\n\n" + strings.Repeat("More.\n\n", margin)})
			_, err = joinedApplyOps(service, document, ops, actor, precondition)
			var placement *ErrInsertDoesNotFit
			if !errors.As(err, &placement) || !strings.Contains(err.Error(), "operation "+strconv.Itoa(index)+":") {
				t.Fatalf("the refused insert = %T %v, want INSERT_DOES_NOT_FIT at operation %d", err, err, index)
			}
			unchanged(t, "the refused insert")
			offered := namedAnchor.FindAllStringSubmatch(err.Error(), -1)
			if placement.OutsideRefused != nil || len(offered) != 1 || offered[0][1] != "after" || offered[0][2] != "r1" {
				t.Fatalf("the refusal offers %v with the cause %v, want the requirement's own anchor (after: \"block:r1\"): %v", offered, placement.OutsideRefused, err)
			}
			retry := slices.Clone(ops)
			retry[index].After = "block:r1"

			// A room loaded here before the retry reads the document holds off its rebuild.
			liveTree(t, service, document)
			_, err = joinedApplyOps(service, document, retry, actor, precondition)
			rebuildRefused(t, service, document, "the named retry beside a room open here", err, roomOpenHere, closeThenEdit, history)
			unchanged(t, "the retry refused for the open room")
			if err := service.Evict(ctx, document); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}

			outcome, err := joinedApplyOps(service, document, retry, actor, precondition)
			if err != nil || !outcome.Changed || outcome.Applied != len(retry) {
				t.Fatalf("the named retry with no room open: changed %t, applied %d, error %v; want all %d operations applied", outcome.Changed, outcome.Applied, err, len(retry))
			}
			if after := historyCountOf(t, service, document); after.rows != 1 || after.head != history.head+1 {
				t.Fatalf("the retry left the stored history %+v, want one update at head %d", after, history.head+1)
			}
			retired, err := readRetiredClients(ctx, service.store.Pool, document)
			if err != nil {
				t.Fatalf("read the document's retired clients: %v", err)
			}
			for _, client := range replaced {
				if _, listed := retired[client]; !listed {
					t.Fatalf("the document's retired clients are %v, want every client of the replaced history %v", retired, replaced)
				}
			}
			if now := savedVersionsOf(t, service, document); !maps.Equal(now, saved) {
				t.Fatalf("the rebuild left the saved versions %v, want them as they were, %v", now, saved)
			}

			loaded = loadDocument(t, versioned, document)
			if count := loaded.Doc.StructCount(); count*16 > maxUpdateItems {
				t.Fatalf("the rebuilt history holds %d items, want under a 16th of the cap of %d", count, maxUpdateItems)
			}
			tree, err := treeOf(loaded.Doc)
			if err != nil {
				t.Fatalf("read the rebuilt tree: %v", err)
			}
			text, err := pmdoc.Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(text, ":::\n\n## H\n\nMore.\n\n") || strings.Count(text, "More.") != margin {
				t.Fatalf("the rebuilt document reads %q, want the heading and its %d paragraphs after the requirement", text, margin)
			}
			if path.conditional && (strings.Contains(text, "| delete ") || !strings.Contains(text, "| retain ")) {
				t.Fatalf("the rebuilt document reads %q, want the table's delete row gone and its retain row kept", text)
			}
		})
	}
}

// savedVersionsOf is artifactID's saved versions, each number's markdown.
func savedVersionsOf(t *testing.T, service *Service, artifactID string) map[int]string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the saved versions: %v", err)
	}
	defer rows.Close()
	saved := make(map[int]string)
	for rows.Next() {
		var number int
		var markdown string
		if err := rows.Scan(&number, &markdown); err != nil {
			t.Fatalf("read a saved version: %v", err)
		}
		saved[number] = markdown
	}
	if err := rows.Err(); err != nil || len(saved) == 0 {
		t.Fatalf("read the saved versions: %d, %v; want at least the document's first", len(saved), err)
	}
	return saved
}
