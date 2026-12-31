package docs

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestAnUploadFollowsACommentsBlockByItsWordsWhereNoneStandsInItsPlace(t *testing.T) {
	t.Parallel()
	const (
		fox, foxEdited     = "The red fox jumps over the dog.\n\n", "The red fox leaps over the dog.\n\n"
		blue, blueEdited   = "My blue phrase stands in this line.\n\n", "My blue phrase stands in that line.\n\n"
		third, thirdEdited = "A third one reads so.\n\n", "A third one reads thus.\n\n"
		added              = "Words that nobody wrote before.\n\n"
		address            = "See https://example.com/a today.\n\n"
		follows            = "My blue phrase stands in that line."
	)
	for _, row := range []struct {
		name, live, upload string
		quote, where       string
		occurrence         *int
		typed              bool
	}{
		{name: "the paragraph below changes too", live: blue + fox, upload: blueEdited + foxEdited, where: follows},
		{name: "the paragraph above changes too", live: fox + blue, upload: foxEdited + blueEdited, where: follows},
		{name: "the paragraphs above and below change too", live: fox + blue + third, upload: foxEdited + blueEdited + thirdEdited, where: follows},
		{name: "changed and moved", live: blue + fox + third, upload: fox + third + blueEdited, where: follows},
		{name: "changed and swapped with a changed one", live: fox + blue, upload: blueEdited + foxEdited, where: follows},
		{name: "a paragraph added above", live: blue, upload: added + blueEdited, where: follows},
		{name: "a paragraph added below", live: blue, upload: blueEdited + added, where: follows},
		{name: "the paragraph above deleted", live: fox + blue, upload: blueEdited, where: follows},
		{name: "the paragraph below deleted", live: blue + fox, upload: blueEdited, where: follows},
		{name: "beside a copy of the paragraph above", quote: "alpha beta", occurrence: new(1),
			live:   "one two alpha beta five five six\n\none two alpha beta seven five six\n\n",
			upload: "one two alpha beta five five six\n\none two alpha beta five five six\n\nalpha beta seven five six\n\n",
			where:  "alpha beta seven five six"},
		{name: "a typed web address is kept, and the paragraph below changes", quote: "today", typed: true,
			live: address + third, upload: address + thirdEdited, where: "See https://example.com/a today."},
		{name: "a typed web address is kept, and the paragraph above changes", quote: "today", typed: true,
			live: fox + address, upload: foxEdited + address, where: "See https://example.com/a today."},
		{name: "the block of a comment becomes code", live: fox + blue, upload: foxEdited + "```\n" + follows + "\n```\n\n", where: follows},
		{name: "deleted, and a paragraph as alike changed", quote: "Q", occurrence: new(0),
			live: "The red Q is good.\n\nThe blue Q is good.\n\n", upload: "The blue Q is good!\n\n"},
		{name: "deleted, and the paragraph above takes its quote", live: fox + blue, upload: "The red fox jumps over the blue phrase.\n\n"},
		{name: "two uploaded paragraphs as alike", live: blue, upload: blueEdited + "My blue phrase stands in one line.\n\n"},
		{name: "changed, and a new paragraph less alike also holds its quote", live: blue, upload: blueEdited + "Nobody wrote this blue phrase before today.\n\n"},
		{name: "another uploaded paragraph as alike without its quote", live: blue, upload: blueEdited + "My red phrase stands in this line.\n\n"},
		{name: "rewritten, and a new one more alike also holds its quote", quote: "Q",
			live: fox + "a1 a2 a3 a4 a5 a6 a7 Q\n\n", upload: foxEdited + "b1 b2 b3 a4 b5 b6 b7 Q\n\na1 a2 b3 a4 a5 a6 b7 Q\n\n"},
		{name: "half of its words left", live: fox + blue, upload: foxEdited + "My blue phrase sits where nobody looks.\n\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.quote == "" {
				row.quote = "blue phrase"
			}
			service, artifactID := newUploadOccurrenceService(t, "Start here.\n\n"+row.live+"End here.\n")
			if row.typed {
				editLiveTree(t, service, artifactID, withoutLinks)
			}
			placed := markOccurrence(t, service, artifactID, uploadCommentID(0), row.quote, row.occurrence)
			uploadOver(t, service, artifactID, "Start here.\n\n"+row.upload+"End here.\n")
			if row.where == "" {
				requireClearedByTheUpload(t, service, artifactID, placed)
				return
			}
			requireMarkedIn(t, service, artifactID, placed, "after the upload", row.where)
		})
	}

	t.Run("every paragraph changes, past the bound of the comparison of blocks", func(t *testing.T) {
		t.Parallel()
		logs, _ := testLogger(slog.LevelInfo)
		service, artifactID := newTestServiceTo(t, slog.New(slog.NewJSONHandler(logs, nil)))
		service.settle = time.Hour
		const blocks, rewritten = 100, 13
		var live, upload strings.Builder
		for index := range blocks {
			fmt.Fprintf(&live, "Line %d reads as before.\n\n", index)
			if index == rewritten {
				upload.WriteString("Nothing here says it.\n\n")
			} else {
				fmt.Fprintf(&upload, "Line %d reads as after.\n\n", index)
			}
		}
		seedServiceText(t, service, artifactID, live.String())
		var placed []uploadOccurrence
		for line := 10; line <= rewritten; line++ {
			placed = append(placed, markOccurrence(t, service, artifactID, uploadCommentID(line), fmt.Sprintf("Line %d reads", line), nil))
		}
		start := logs.Len()
		uploadOver(t, service, artifactID, upload.String())
		for index, comment := range placed[:len(placed)-1] {
			requireMarkedIn(t, service, artifactID, comment, "after the upload", fmt.Sprintf("Line %d reads as after.", 10+index))
		}
		requireClearedByTheUpload(t, service, artifactID, placed[len(placed)-1])
		if counts := loggedOrphanCounts(logs.String()[start:], artifactID); len(counts) != 1 || counts[0] != 1 {
			t.Errorf("the orphans of undecided blocks that the upload logs = %v, want [1]: at 0 it did not pass the bound", counts)
		}
	})

	for _, row := range []struct{ name, live, upload, quote, where string }{
		{name: "the block of an ask becomes code", live: fox + blue, upload: foxEdited + "```\n" + follows + "\n```\n\n", quote: "blue phrase"},
		{name: "an ask's paragraph and code as alike become one heading", quote: "blue",
			live: "ship blue crate today\n\n```\nship red crate tomorrow\n```\n\n", upload: "# ship blue crate tomorrow\n\n", where: "ship blue crate tomorrow"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newUploadOccurrenceService(t, "Start here.\n\n"+row.live+"End here.\n")
			id := insertAnchoredAsk(t, service, artifactID, row.quote)
			uploadOver(t, service, artifactID, "Start here.\n\n"+row.upload+"End here.\n")
			tree, where := liveTree(t, service, artifactID), ""
			if at, _, found := pmdoc.FindMark(tree, string(MarkAsk), id); found {
				block, _ := pmdoc.ContainingTextblock(tree, at.From)
				where = pmdoc.TextContent(block.Node)
			}
			if orphaned := loadAnchor(t, service, "asks", id).Orphaned; where != row.where || orphaned != (row.where == "") {
				t.Errorf("after the upload the ask is marked in %q, and orphaned: %t; want it in %q", where, orphaned, row.where)
			}
		})
	}
}

func withoutLinks(tree *pmdoc.Node) *pmdoc.Node {
	for _, block := range tree.Children {
		block.Children = []*pmdoc.Node{{Type: "text", Text: blockTextOf(block)}}
	}
	return tree
}

func TestTheSearchForAnAlikeBlockEndsAtItsBound(t *testing.T) {
	t.Parallel()
	parse := func(markdown string) *pmdoc.Node {
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	live, uploaded := parse("My blue phrase stands in this line.\n"), parse("My blue phrase stands in that line.\n")
	alike := newAlikeBlocks(uploadAnchors{live: live, target: uploaded})
	own := live.Children[0]
	alike.left = 1
	if _, found := alike.standInFor(own, string(MarkComment), "blue phrase"); !found || alike.undecided[own] {
		t.Errorf("with one word left the search finds a block: %t, and gives up: %t; want the block", found, alike.undecided[own])
	}
	if _, found := alike.standInFor(own, string(MarkComment), "blue phrase"); found || !alike.undecided[own] {
		t.Errorf("with %d words left the search finds a block: %t, and gives up: %t; want it to give up", alike.left, found, alike.undecided[own])
	}

	uploaded.Children = append(uploaded.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("a ", 1<<20)}}})
	placing := uploadAnchors{live: live, target: uploaded, liveQuotes: pmdoc.NewQuoteFinder(live), uploaded: pmdoc.NewQuoteFinder(uploaded)}
	at, err := pmdoc.FindQuote(live, "blue phrase", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, marks := make([]anchoredMark, 80), map[pmdoc.MarkRef]pmdoc.MarkFound{}
	for index := range rows {
		id := uploadCommentID(index)
		rows[index] = anchoredMark{id: id, markType: string(MarkComment), anchor: model.Anchor{MarkID: id, Quote: "blue phrase"}}
		marks[rows[index].markRef()] = pmdoc.MarkFound{Range: at, Quote: "blue phrase"}
	}
	places, _, orphans, err := placing.decide(rows, marks)
	if err != nil {
		t.Fatal(err)
	}
	if len(places) == 0 || orphans == 0 || len(places)+orphans != len(rows) {
		t.Errorf("an upload of a million words places %d of %d comments and counts %d orphans of its bound, want some of each and no other", len(places), len(rows), orphans)
	}
}
