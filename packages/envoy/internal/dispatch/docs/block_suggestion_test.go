package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const blockSuggestionDocument = "# Export service\n\nExports keep 7 days.\n\n## Limits\n\nA file holds at most 10,000 rows.\n\n" +
	"- one item\n- two item\n\n> quoted words here\n\n```\ncode line\n```\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\n" +
	"## Rollout\n\nShip on Friday.\n\nTell support first.\n"

func blockSuggestionService(t *testing.T) (*Service, string, []string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, blockSuggestionDocument)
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

func TestBlockEditsBecomeTheOneSuggestionThatMakesThemExactly(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		first  int
		afters []string
		from   string
		to     string
	}{
		{"one paragraph", 1, []string{"Exports keep 30 days."}, "Exports keep 7 days.", "Exports keep 30 days."},
		{"a heading", 2, []string{"## Size limits"}, "## Limits\n", "## Size limits\n"},
		{"two blocks", 2, []string{"## Limits", "A file holds at most 50,000 rows."}, "10,000", "50,000"},
		{"one block taken out", 1, []string{""}, "Exports keep 7 days.\n\n", ""},
		{"the last section taken out", 8, []string{"", "", ""}, "\n\n## Rollout\n\nShip on Friday.\n\nTell support first.", ""},
		{"a section after a list", 4, []string{"- one item\n- two item\n\n## New section\n\nNew words."}, "- two item\n", "- two item\n\n## New section\n\nNew words.\n"},
		{"a list", 4, []string{"- one item\n- two items\n- three items"}, "- two item\n", "- two items\n- three items\n"},
		{"a quote", 5, []string{"> quoted words changed"}, "quoted words here", "quoted words changed"},
		{"a code block", 6, []string{"```\ncode line changed\n```"}, "code line\n", "code line changed\n"},
		{"a table", 7, []string{"| a | b |\n| --- | --- |\n| 1 | 3 |"}, "| 1 | 2 |", "| 1 | 3 |"},
		{"a table taken out", 7, []string{""}, "| a | b |\n| --- | --- |\n| 1 | 2 |\n\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(blockSuggestionDocument, test.from) {
				t.Fatalf("the seed does not hold %q", test.from)
			}
			want := strings.Replace(blockSuggestionDocument, test.from, test.to, 1)
			service, artifactID, ids := blockSuggestionService(t)
			found, err := service.SuggestBlocks(context.Background(), artifactID, blockEdits(ids, test.first, test.afters...))
			if err != nil {
				t.Fatalf("suggest: %v", err)
			}
			if len(found.Now) != len(test.afters) || found.Token == "" {
				t.Fatalf("want each edited block as it stands and the document's token, got %+v", found)
			}
			spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "user", ID: "alice"}}
			if _, err := joinedMarkQuote(service, artifactID, spec, found.Quote, found.Occurrence); err != nil {
				t.Fatalf("mark %q: %v", found.Quote, err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", found.ReplaceWith, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("accept %q: %v", found.ReplaceWith, err)
			}
			if got := documentText(t, service, artifactID); got != want {
				t.Fatalf("accepted %q with %q:\n got %q\nwant %q", found.Quote, found.ReplaceWith, got, want)
			}
		})
	}
}

func TestBlockEditsThatNoSuggestionMakesExactlyAreRefused(t *testing.T) {
	t.Parallel()
	service, artifactID, ids := blockSuggestionService(t)
	for _, test := range []struct {
		name  string
		edits []BlockEdit
	}{
		{"blocks apart", []BlockEdit{{Block: ids[1], After: "One."}, {Block: ids[3], After: "Three."}}},
		{"blocks out of order", []BlockEdit{{Block: ids[3], After: "Three."}, {Block: ids[2], After: "## Two"}}},
		{"a block that is not top-level", []BlockEdit{{Block: "not-a-block", After: "Words."}}},
		{"no block", nil},
		{"a paragraph that joins the list after it", blockEdits(ids, 3, "- a new item")},
	} {
		_, err := service.SuggestBlocks(context.Background(), artifactID, test.edits)
		var refused *ErrInvalidOp
		if !errors.As(err, &refused) || refused.Field != "edits" {
			t.Errorf("%s: want an edits refusal, got %v", test.name, err)
		}
	}
	if got := documentText(t, service, artifactID); got != blockSuggestionDocument {
		t.Fatalf("a refused suggestion changed the document: %q", got)
	}
}

func TestBlockRewritesGiveTheTextAfterAndEachRunToFindAgain(t *testing.T) {
	t.Parallel()
	service, artifactID, ids := blockSuggestionService(t)
	for _, test := range []struct {
		name  string
		edits []BlockEdit
		want  string
		runs  []RewrittenRun
	}{
		{"one block", blockEdits(ids, 1, "Exports keep 30 days."), strings.Replace(blockSuggestionDocument, "7 days", "30 days", 1),
			[]RewrittenRun{{Before: "Exports keep 7 days.", After: "Exports keep 30 days.", Previous: "# Export service", Next: "## Limits", Written: 1, Blocks: 1}}},
		{"two blocks, one taken out", blockEdits(ids, 9, "Ship on Monday.", ""), strings.Replace(blockSuggestionDocument, "Ship on Friday.\n\nTell support first.\n", "Ship on Monday.\n", 1),
			[]RewrittenRun{{Before: "Ship on Friday.\n\nTell support first.", After: "Ship on Monday.", Previous: "## Rollout", Written: 9, Blocks: 1}}},
		{"a block taken out", blockEdits(ids, 9, ""), strings.Replace(blockSuggestionDocument, "Ship on Friday.\n\n", "", 1),
			[]RewrittenRun{{Before: "Ship on Friday.", Previous: "## Rollout", Next: "Tell support first.", Written: 9}}},
		{"the first block", blockEdits(ids, 0, "# Export service, version 2"), strings.Replace(blockSuggestionDocument, "# Export service\n", "# Export service, version 2\n", 1),
			[]RewrittenRun{{Before: "# Export service", After: "# Export service, version 2", Next: "Exports keep 7 days.", Written: 0, Blocks: 1}}},
		{"two places, the first taken out", append(blockEdits(ids, 1, ""), blockEdits(ids, 3, "A file holds at most 50,000 rows.", "- one item\n- two item\n- three item")...),
			strings.Replace(strings.Replace(blockSuggestionDocument, "Exports keep 7 days.\n\n", "", 1), "10,000 rows.\n\n- one item\n- two item\n", "50,000 rows.\n\n- one item\n- two item\n- three item\n", 1),
			[]RewrittenRun{
				{Before: "Exports keep 7 days.", Previous: "# Export service", Next: "## Limits", Written: 1},
				{Before: "A file holds at most 10,000 rows.\n\n- one item\n- two item", After: "A file holds at most 50,000 rows.\n\n- one item\n- two item\n- three item",
					Previous: "## Limits", Next: "> quoted words here", Written: 2, Blocks: 2},
			}},
		{"three places, the first grows", []BlockEdit{{Block: ids[0], After: "# Export service\n\nA short note."}, {Block: ids[2], After: "## Size limits"}, {Block: ids[10], After: "Tell support on Thursday."}},
			strings.Replace(strings.Replace(strings.Replace(blockSuggestionDocument, "# Export service\n", "# Export service\n\nA short note.\n", 1), "## Limits", "## Size limits", 1), "Tell support first.", "Tell support on Thursday.", 1),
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
				rewrite.Kept != len(ids)-len(test.edits) || !slices.Equal(rewrite.Order, ids) || len(rewrite.Now) != len(test.edits) {
				t.Fatalf("got %+v\nwant markdown %q and runs %+v", rewrite, test.want, test.runs)
			}
		})
	}
	for _, test := range []struct {
		name, reason string
		edits        []BlockEdit
	}{
		{"blocks out of document order", "the edited blocks must be in document order", []BlockEdit{{Block: ids[3], After: "x"}, {Block: ids[1], After: "y"}}},
		{"a block named twice", "the edited blocks must be in document order", []BlockEdit{{Block: ids[1], After: "x"}, {Block: ids[1], After: "y"}}},
		{"a second place that joins the list after it", besideReason, []BlockEdit{{Block: ids[1], After: "Exports keep 30 days."}, {Block: ids[3], After: "- a new item"}}},
	} {
		_, err := service.RewriteBlocks(context.Background(), artifactID, test.edits)
		var refused *ErrInvalidOp
		if !errors.As(err, &refused) || refused.Field != "edits" || refused.Reason != test.reason {
			t.Errorf("%s: want the refusal %q, got %v", test.name, test.reason, err)
		}
	}
	if got := documentText(t, service, artifactID); got != blockSuggestionDocument {
		t.Fatalf("a rewrite changed the document: %q", got)
	}
}

func TestABlockRewriteThatJoinsAOneItemListAfterItIsRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const document = "Intro.\n\nMiddle.\n\nFirst words.\n\n- only item\n\nLast words.\n"
	seedServiceText(t, service, artifactID, document)
	tree := liveTree(t, service, artifactID)
	if len(tree.Children) != 5 {
		t.Fatalf("the seed has %d top-level blocks, want 5", len(tree.Children))
	}
	_, err := service.RewriteBlocks(context.Background(), artifactID, []BlockEdit{
		{Block: tree.Children[0].ID(), After: "Intro, changed."}, {Block: tree.Children[2].ID(), After: "- a new item"},
	})
	var refused *ErrInvalidOp
	if !errors.As(err, &refused) || refused.Field != "edits" || refused.Reason != besideReason {
		t.Fatalf("want the refusal %q, got %v", besideReason, err)
	}
	if got := documentText(t, service, artifactID); got != document {
		t.Fatalf("a refused rewrite changed the document: %q", got)
	}
}
