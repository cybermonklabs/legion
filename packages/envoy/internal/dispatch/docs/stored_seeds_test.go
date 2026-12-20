package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An upload stores a block in the spelling its own bytes write it at, and a later write that
// leaves that block unchanged stores it in the spelling the latest version holds, on every path
// that spells a room's tree: a settlement of a browser's edit of another block, a snapshot of that
// edit, an API edit of the document, and a browser's edit that inserts a block before it. Each block
// holds a node stored a rung past its first choice: a title at its references, which its first
// choice writes raw, and a code span behind the short delimiter, which its first choice writes
// behind three backticks (pmdoc's TestEachWriterIsSpelledAgainAtTheRungItsMarkdownWrites). A
// room's tree carries no rung of its own, and its live read holds the editor's empty attributes,
// an image's, a code block's language and a table cell's alignment, as null where the stored
// version's parse leaves them absent; without the version's seeds each write would store the
// block at its first choice.
func TestABlockAWriteLeavesKeepsItsStoredSpelling(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	editLast := func(t *testing.T, service *Service, artifactID string) {
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[len(tree.Children)-1].Children[0].Text = "Edited."
			return tree
		})
	}
	for _, block := range []struct{ name, kept, first string }{
		{"a link title", "[x](https://u.test \"a&#10;b\")\n", "[x](https://u.test \"a\nb\")\n"},
		{"a linked image's link title", "[![x](i.png)](https://u.test \"a&#10;b\")\n", "[![x](i.png)](https://u.test \"a\nb\")\n"},
		{"a link title beside an image with no link", "![x](i.png) [x](https://u.test \"a&#10;b\")\n", "![x](i.png) [x](https://u.test \"a\nb\")\n"},
		{"a code span in a table cell", "| a |\n| --- |\n| a `x``y` b |\n", "| a |\n| --- |\n| a ```x``y``` b |\n"},
		{"a link title beside a code block with no language", "> ```\n> code\n> ```\n>\n> [x](https://u.test \"a&#10;b\")\n", "> ```\n> code\n> ```\n>\n> [x](https://u.test \"a\nb\")\n"},
	} {
		for _, row := range []struct {
			name  string
			write func(t *testing.T, service *Service, artifactID string)
			holds func(kept string) string
		}{
			{"a settlement of a browser's edit of another block", func(t *testing.T, service *Service, artifactID string) {
				editLast(t, service, artifactID)
				settleBrowserWrite(t, service, artifactID)
			}, func(kept string) string { return kept + "\nEdited.\n" }},
			{"a snapshot of a browser's edit of another block", func(t *testing.T, service *Service, artifactID string) {
				editLast(t, service, artifactID)
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := service.SnapshotVersion(ctx, artifactID, alice)
					return err
				}); err != nil {
					t.Fatalf("snapshot: %v", err)
				}
			}, func(kept string) string { return kept + "\nEdited.\n" }},
			{"an API edit of the document", func(t *testing.T, service *Service, artifactID string) {
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Added.\n"}}, alice, nil); err != nil {
						return err
					}
					_, err := service.SnapshotVersion(ctx, artifactID, alice)
					return err
				}); err != nil {
					t.Fatalf("edit: %v", err)
				}
			}, func(kept string) string { return kept + "\nPlain.\n\nAdded.\n" }},
			{"a browser's edit that inserts a block before it", func(t *testing.T, service *Service, artifactID string) {
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					before := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Before."}}}
					tree.Children = append([]*pmdoc.Node{before}, tree.Children...)
					pmdoc.EnsureBlockIDs(tree)
					return tree
				})
				settleBrowserWrite(t, service, artifactID)
			}, func(kept string) string { return "Before.\n\n" + kept + "\nPlain.\n" }},
		} {
			t.Run(block.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				service, artifactID, logs := roundTripService(t)
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := WriteDocumentText(ctx, service, artifactID, block.kept+"\nPlain.\n", alice, nil, false, nil)
					return err
				}); err != nil {
					t.Fatalf("upload: %v", err)
				}
				settleBrowserWrite(t, service, artifactID)
				if stored := latestVersionMarkdown(t, service, artifactID); stored != block.kept+"\nPlain.\n" {
					t.Fatalf("the upload stores %q, want the block as uploaded", stored)
				}
				row.write(t, service, artifactID)
				if stored, want := latestVersionMarkdown(t, service, artifactID), row.holds(block.kept); stored != want {
					t.Fatalf("the write stores %q, want %q: the unchanged block in its stored spelling, not its first choice %q", stored, want, block.first)
				}
				if strings.Contains(logs.String(), "writer=") {
					t.Fatalf("the write logged a loss:\n%s", logs.String())
				}
			})
		}
	}
}
