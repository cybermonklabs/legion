package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const blockRewriteDocument = "# Export service\n\nExports keep 7 days.\n\n## Limits\n\nA file holds at most 10,000 rows.\n\n" +
	"- one item\n- two item\n\n> quoted words here\n\n```\ncode line\n```\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\n" +
	"## Rollout\n\nShip on Friday.\n\nTell support first.\n"

func blockRewriteService(t *testing.T) (*Service, string, []string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, blockRewriteDocument)
	tree := liveTree(t, service, artifactID)
	ids := make([]string, len(tree.Children))
	for index, child := range tree.Children {
		ids[index] = child.ID()
	}
	if len(ids) != 11 {
		t.Fatalf("the seed has %d top-level blocks, want 11", len(ids))
	}
	return service, artifactID, ids
}

func blockEdits(ids []string, first int, afters ...string) []BlockEdit {
	edits := make([]BlockEdit, len(afters))
	for at, after := range afters {
		edits[at] = BlockEdit{Block: ids[first+at], After: after}
	}
	return edits
}

func TestBlockRewritesGiveTheTextAfterEachBlockAndEachRun(t *testing.T) {
	t.Parallel()
	service, artifactID, ids := blockRewriteService(t)
	for _, test := range []struct {
		name   string
		edits  []BlockEdit
		want   string
		blocks []RewrittenBlock
		runs   []RewrittenRun
	}{
		{"one block", blockEdits(ids, 1, "Exports keep 30 days."), strings.Replace(blockRewriteDocument, "7 days", "30 days", 1),
			[]RewrittenBlock{{Block: ids[1], Before: "Exports keep 7 days.", After: "Exports keep 30 days."}},
			[]RewrittenRun{{Before: "Exports keep 7 days.", After: "Exports keep 30 days.", Previous: "# Export service", Next: "## Limits", Written: 1, Blocks: 1}}},
		{"two blocks, one taken out", blockEdits(ids, 9, "Ship on Monday.", ""), strings.Replace(blockRewriteDocument, "Ship on Friday.\n\nTell support first.\n", "Ship on Monday.\n", 1),
			[]RewrittenBlock{{Block: ids[9], Before: "Ship on Friday.", After: "Ship on Monday."}, {Block: ids[10], Before: "Tell support first."}},
			[]RewrittenRun{{Before: "Ship on Friday.\n\nTell support first.", After: "Ship on Monday.", Previous: "## Rollout", Written: 9, Blocks: 1}}},
		{"a block taken out", blockEdits(ids, 9, ""), strings.Replace(blockRewriteDocument, "Ship on Friday.\n\n", "", 1),
			[]RewrittenBlock{{Block: ids[9], Before: "Ship on Friday."}},
			[]RewrittenRun{{Before: "Ship on Friday.", Previous: "## Rollout", Next: "Tell support first.", Written: 9}}},
		{"blocks named out of document order", []BlockEdit{{Block: ids[3], After: "A file holds at most 50,000 rows."}, {Block: ids[1], After: "Exports keep 30 days."}},
			strings.Replace(strings.Replace(blockRewriteDocument, "7 days", "30 days", 1), "10,000", "50,000", 1),
			[]RewrittenBlock{
				{Block: ids[1], Before: "Exports keep 7 days.", After: "Exports keep 30 days."},
				{Block: ids[3], Before: "A file holds at most 10,000 rows.", After: "A file holds at most 50,000 rows."},
			},
			[]RewrittenRun{
				{Before: "Exports keep 7 days.", After: "Exports keep 30 days.", Previous: "# Export service", Next: "## Limits", Written: 1, Blocks: 1},
				{Before: "A file holds at most 10,000 rows.", After: "A file holds at most 50,000 rows.", Previous: "## Limits", Next: "- one item\n- two item", Written: 3, Blocks: 1},
			}},
		{"three places, the first grows", []BlockEdit{{Block: ids[0], After: "# Export service\n\nA short note."}, {Block: ids[2], After: "## Size limits"}, {Block: ids[10], After: "Tell support on Thursday."}},
			strings.Replace(strings.Replace(strings.Replace(blockRewriteDocument, "# Export service\n", "# Export service\n\nA short note.\n", 1), "## Limits", "## Size limits", 1), "Tell support first.", "Tell support on Thursday.", 1),
			[]RewrittenBlock{
				{Block: ids[0], Before: "# Export service", After: "# Export service\n\nA short note."},
				{Block: ids[2], Before: "## Limits", After: "## Size limits"},
				{Block: ids[10], Before: "Tell support first.", After: "Tell support on Thursday."},
			},
			[]RewrittenRun{
				{Before: "# Export service", After: "# Export service\n\nA short note.", Next: "Exports keep 7 days.", Written: 0, Blocks: 2},
				{Before: "## Limits", After: "## Size limits", Previous: "Exports keep 7 days.", Next: "A file holds at most 10,000 rows.", Written: 3, Blocks: 1},
				{Before: "Tell support first.", After: "Tell support on Thursday.", Previous: "Ship on Friday.", Written: 11, Blocks: 1},
			}},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			rewrite, err := service.RewriteBlocks(context.Background(), artifactID, test.edits)
			if err != nil {
				t.Fatal(err)
			}
			if rewrite.Markdown != test.want || rewrite.Token == "" || !slices.Equal(rewrite.Runs, test.runs) ||
				!slices.Equal(rewrite.Edits, test.blocks) || rewrite.Kept != len(ids)-len(test.edits) || !slices.Equal(rewrite.Order, ids) {
				t.Fatalf("got %+v\nwant markdown %q, blocks %+v and runs %+v", rewrite, test.want, test.blocks, test.runs)
			}
		})
	}
	if got := documentText(t, service, artifactID); got != blockRewriteDocument {
		t.Fatalf("a rewrite changed the document: %q", got)
	}
}

// TestABlockRewriteKeepsAnIDOnlyOnTheBlockItsOwnEditWrites: a block of the rewrite keeps the id of
// the edited block whose edit wrote it as one block, so taking a paragraph out and writing the one
// after it as two gives the id of the paragraph taken out, and what hangs on it, to no block.
func TestABlockRewriteKeepsAnIDOnlyOnTheBlockItsOwnEditWrites(t *testing.T) {
	t.Parallel()
	service, artifactID, ids := blockRewriteService(t)
	for _, test := range []struct {
		name  string
		edits []BlockEdit
		want  map[int]string
	}{
		{"one block", blockEdits(ids, 1, "Exports keep 30 days."), map[int]string{1: ids[1]}},
		{"a block taken out, the next written as two", blockEdits(ids, 9, "", "Tell support first.\n\nTell sales on Monday."), map[int]string{}},
		{"a block written as two, the next taken out", blockEdits(ids, 9, "Ship on Monday.\n\nShip the guide on Tuesday.", ""), map[int]string{}},
		{"a block changed, the next taken out", blockEdits(ids, 9, "Ship on Monday.", ""), map[int]string{9: ids[9]}},
		{"a block taken out, the next changed", blockEdits(ids, 9, "", "Tell support on Thursday."), map[int]string{9: ids[10]}},
	} {
		t.Run(strings.ReplaceAll(test.name, " ", "_"), func(t *testing.T) {
			rewrite, err := service.RewriteBlocks(context.Background(), artifactID, test.edits)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(rewrite.IDs, test.want) {
				t.Errorf("the rewrite keeps the ids %v, want %v: each on the one block its own edit writes", rewrite.IDs, test.want)
			}
		})
	}
}

func TestBlockRewritesRefuseWhatTheyCannotMakeExactly(t *testing.T) {
	t.Parallel()
	service, artifactID, ids := blockRewriteService(t)
	item := liveTree(t, service, artifactID).Children[4].Children[0].ID()
	if item == "" {
		t.Fatal("the seed's list item has no block id")
	}
	for _, test := range []struct {
		name, reason string
		edits        []BlockEdit
	}{
		{"no block", "name at least one block", nil},
		{"a block named twice", `block "` + ids[1] + `" is named twice: give each block one edit`, []BlockEdit{{Block: ids[1], After: "x"}, {Block: ids[1], After: "y"}}},
		{"a block inside another", `block "` + item + `" is inside block "` + ids[4] + `": name the top-level block that holds it`, []BlockEdit{{Block: item, After: "- one"}}},
		{"a second place that joins the list after it", besideReason, []BlockEdit{{Block: ids[1], After: "Exports keep 30 days."}, {Block: ids[3], After: "- a new item"}}},
		{"edits that change nothing", "the edits change no block: each block already holds the markdown its edit gives", blockEdits(ids, 1, "Exports keep 7 days.", "## Limits")},
	} {
		_, err := service.RewriteBlocks(context.Background(), artifactID, test.edits)
		var refused *ErrInvalidOp
		if !errors.As(err, &refused) || refused.Field != "edits" || refused.Reason != test.reason {
			t.Errorf("%s: want the refusal %q, got %v", test.name, test.reason, err)
		}
	}
	_, err := service.RewriteBlocks(context.Background(), artifactID, []BlockEdit{{Block: ids[1], After: "x"}, {Block: "not-a-block", After: "Words."}})
	var missing *ErrBlockNotFound
	if !errors.As(err, &missing) || missing.Block != "not-a-block" {
		t.Errorf("a block the document does not hold: want an ErrBlockNotFound naming it, got %v", err)
	}
	if got := documentText(t, service, artifactID); got != blockRewriteDocument {
		t.Fatalf("a refused rewrite changed the document: %q", got)
	}
}
