package docs

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
		intro, nobody      = "Intro.\n\n", "Nobody wrote this Q before today.\n\n"
		jumps, leaps       = "The red fox Q jumps over it.\n\n", "The red fox Q leaps over it.\n\n"
		cat                = "The red cat Q jumps over it.\n\n"
		counted, shortened = "One two three four five six seven eight nine ten.\n\n", "One two three four five six seven.\n\n"
		long               = "One of the seven people met at six, and five of them took four seats; three left for one hour, two stayed for the whole evening and wrote this down.\n\n"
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
		{name: "changed and moved, and a new paragraph with its quote in its place", quote: "Q", live: intro + jumps,
			upload: leaps + intro + nobody, where: "The red fox Q leaps over it."},
		{name: "changed and moved, and a new paragraph without its quote in its place", quote: "Q", live: jumps + "## Notes\n\n",
			upload: "Nothing to see.\n\n## Notes\n\n" + leaps, where: "The red fox Q leaps over it."},
		{name: "changed and moved to the place of a deleted one, and a new paragraph with its quote in its place", quote: "Q",
			live: "Alpha one two.\n\n" + intro + jumps, upload: leaps + intro + nobody, where: "The red fox Q leaps over it."},
		{name: "rewritten in its place", quote: "Q", live: intro + jumps, upload: intro + nobody, where: "Nobody wrote this Q before today."},
		{name: "rewritten in its place beside an unchanged paragraph like it", quote: "Q", occurrence: new(1),
			live: cat + intro + jumps, upload: cat + intro + nobody, where: "Nobody wrote this Q before today."},
		{name: "rewritten in its place, and an unchanged paragraph of the same words", quote: "Q", occurrence: new(0),
			live: intro + jumps + "## Notes\n\n" + jumps, upload: intro + nobody + "## Notes\n\n" + jumps, where: "Nobody wrote this Q before today."},
		{name: "rewritten in its place, and one of the two paragraphs of the same words moved", quote: "Q", occurrence: new(0),
			live: intro + jumps + "## Notes\n\n" + jumps + third, upload: intro + nobody + "## Notes\n\nNothing to see.\n\n" + third + jumps},
		{name: "rewritten in its place beside a changed paragraph like it", quote: "Q", occurrence: new(1),
			live: cat + intro + jumps, upload: "The red cat Q leaps over it.\n\n" + intro + nobody},
		{name: "changed and moved, and a second paragraph as alike", quote: "Q", live: intro + jumps,
			upload: leaps + "The red fox Q hops over it.\n\n" + intro + nobody},
		{name: "shortened, and an unchanged paragraph shares as many of its words", quote: "One two three", occurrence: new(0),
			live: counted + third + intro + "One two three four five six seven red.\n\n", upload: shortened + thirdEdited + intro + "One two three four five six seven red.\n\n", where: "One two three four five six seven."},
		{name: "changed beside a changed one, and a paragraph like it stays above", quote: "Call the bank", occurrence: new(1),
			live: "Call the bank again\n\nCall the bank\n\nBuy red apples\n\n", upload: "Call the bank again\n\nCall the bank today\n\nBuy green apples\n\n", where: "Call the bank today"},
		{name: "changed beside a changed one and a new one, and a paragraph like it stays above", quote: "Call the bank", occurrence: new(1),
			live: "Call the bank again\n\nCall the bank\n\nBuy red apples\n\n", upload: "Call the bank again\n\nCall the bank today\n\nBuy green apples\n\nWalk home\n\n"},
		{name: "changed and swapped with a changed one, and a paragraph like it stays above", quote: "Call the bank", occurrence: new(1),
			live: "Call the bank again\n\nCall the bank\n\nBuy red apples\n\n", upload: "Call the bank again\n\nBuy green apples\n\nCall the bank today\n\n"},
		{name: "changed beside a changed one under another unchanged one, and a paragraph like it stays above", quote: "Call the bank", occurrence: new(1),
			live:   "Call the bank again\n\nFeed the cat\n\nCall the bank\n\nBuy red apples\n\nWalk home\n\nWater all plants\n\n",
			upload: "Call the bank again\n\nWater all plants\n\nCall the bank today\n\nBuy green apples\n\nWalk home\n\n"},
		{name: "changed in its quote beside a changed one, and a paragraph like it stays above", quote: "Call the bank", occurrence: new(1),
			live: "Call the bank now again\n\nCall the bank now\n\nBuy red apples\n\n", upload: "Call the bank now again\n\nCall a bank now\n\nBuy green apples\n\n"},
		{name: "shortened, and a long unchanged paragraph holds all of its words", quote: "One two three",
			live: counted + third + intro + long, upload: shortened + thirdEdited + intro + long, where: "One two three four five six seven."},
		{name: "deleted, and a new paragraph as alike to an unchanged one", quote: "Q", occurrence: new(0),
			live: jumps + third + cat + fox, upload: third + cat + fox + "The red dog Q jumps over it.\n\n"},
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

func TestAnUploadWithoutTheLiveWordsOfACommentFindsItsStoredQuote(t *testing.T) {
	t.Parallel()
	const orphan = ""
	for _, row := range []struct{ name, before, live, upload, marked string }{
		{name: "a word typed inside it", live: "own:the [bl NEW ue]", upload: "the blue", marked: "the [blue]"},
		{name: "a word typed inside it, and other words of its paragraph changed", live: "own:the [bl NEW ue]", upload: "that blue", marked: "that [blue]"},
		{name: "a word typed behind it under its mark", live: "own:the [blue NEW]", upload: "the blue", marked: "the [blue]"},
		{name: "the paragraph above changes too", before: "red:One fox jumps over.|own:My phrase reads [blue] in this line.",
			live:   "red:One fox jumps over.|own:My phrase reads [bl NEW ue] in this line.",
			upload: "One fox leaps over.|My phrase reads blue in that line.", marked: "One fox leaps over.|My phrase reads [blue] in that line."},
		{name: "the upload holds the live words", live: "own:the [bl NEW ue]", upload: "that bl NEW ue or blue", marked: "that [bl NEW ue] or blue"},
		{name: "the upload holds it two times", live: "own:the [bl NEW ue]", upload: "the blue or blue", marked: orphan},
		{name: "the upload deletes the live words and keeps another copy of it", live: "own:the [bl NEW ue] or blue", upload: "the red or blue", marked: orphan},
		{name: "the upload holds the live words two times and it once", live: "own:the [bl NEW ue]", upload: "bl NEW ue, bl NEW ue or blue", marked: orphan},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, placesOpenComment, true)
			if row.before != "" {
				document.settles(row.before + "|tail:tail")
			}
			document.peerWrites(row.live + "|tail:tail")
			document.uploads(row.upload + "|tail")
			want := row.marked
			if want == orphan {
				want = row.upload
			}
			got := document.reads()
			if got.marked != want+"|tail" || got.orphaned != (row.marked == orphan) {
				t.Errorf("after the upload the text reads %q, orphaned %t; want %q, %t", got.marked, got.orphaned, want+"|tail", row.marked == orphan)
			}
		})
	}
}

func TestAnUploadThatChangesAWordTypedAgainKeepsAnAnchorOnItsOtherWord(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, upload, marked string }{
			{"the word typed again changes", "the azure sky", "the azure[ sky]"},
			{"the marked word changes", "the blue sea", "the blue sea"},
			{"another word changes", "that blue sky", "that [blue sky]"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				document := newPlacesDocument(t, kind, true)
				document.settles("own:the [blue sky]|tail:tail")
				document.settles("own:the blue[ sky]|tail:tail")
				document.uploads(row.upload + "|tail")
				want := row.marked
				if kind.mark == MarkSuggestion && want == "the azure[ sky]" {
					want = row.upload
				}
				if got := document.reads(); got.marked != want+"|tail" || got.orphaned != !strings.Contains(want, "[") {
					t.Errorf("after the upload the text reads %q, orphaned %t; want %q", got.marked, got.orphaned, want+"|tail")
				}
			})
		}
	}
}

func TestAnUploadLeavesNoSuggestionOnAPartOfALongerWord(t *testing.T) {
	t.Parallel()
	for _, kind := range append(slices.Clone(placesOpen), placesInsertion) {
		for _, row := range []struct{ name, live, upload, marked, suggested string }{
			{"letters behind the word", "you [can] go", "you cannot go", "you [can]not go", ""},
			{"letters before the word", "it is [able] to", "it is unable to", "it is un[able] to", ""},
			{"letters behind the last of two words", "a [blue sky] now", "a blue skyline now", "a [blue sky]line now", ""},
			{"a sign behind the word", "you [can] go", "you can, go", "you [can], go", "you [can], go"},
			{"signs around the word", "you [can] go", "you (can) go", "you ([can]) go", "you ([can]) go"},
			{"a mark inside a word", "the b[lo]w now", "the b[lo]wn now", "the b[lo]wn now", "the b[lo]wn now"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				want := row.marked
				if kind.mark == MarkSuggestion {
					want = row.suggested
				}
				requireUploadMarks(t, kind, row.live, row.live, row.upload, want)
			})
		}
	}
}

func TestAnUploadLeavesNoSuggestionOnAPartOfItsWords(t *testing.T) {
	t.Parallel()
	const pasted, apart = "a [blue] red[ sky]", "[blue]|separator:separator|own:[sky]"
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, settled, live, upload, marked, suggested string }{
			{"letters behind its last word", "a [blue sky]", pasted, "a blue red skyline", "a [blue] red[ sky]line", ""},
			{"letters behind its first word", "a [blue sky]", pasted, "a bluest red sky", "a [blue]st red[ sky]", ""},
			{"another word", "a [blue sky]", pasted, "that blue red sky", "that [blue] red[ sky]", "that [blue] red[ sky]"},
			{"letters behind its word in the last paragraph", "[blue sky]", apart, "blue|separator|skyline", "[blue]|separator|[sky]line", ""},
			{"letters behind its word in the first paragraph", "[blue sky]", apart, "bluest|separator|sky", "[blue]st|separator|[sky]", ""},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				want := row.marked
				if kind.mark == MarkSuggestion {
					want = row.suggested
				}
				requireUploadMarks(t, kind, row.settled, row.live, row.upload, want)
			})
		}
	}
}

func TestAnUploadLeavesNoTornSuggestionOnItsOtherWord(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ upload, marked string }{
			{"bluest|separator|sky", "[blue]st|separator|[sky]"},
			{"blue|separator|skyline", "[blue]|separator|[sky]line"},
			{"blue|separator|that sky", "[blue]|separator|that [sky]"},
		} {
			t.Run(kind.name+"/"+row.upload, func(t *testing.T) {
				t.Parallel()
				document := newPlacesDocument(t, kind, true)
				document.settles("own:[blue sky]|tail:tail")
				document.settles("red:[blue]|separator:separator|own:[sky]|tail:tail")
				document.uploads(row.upload + "|tail")
				want, orphaned := row.marked, kind.mark == MarkSuggestion && !strings.Contains(row.upload, "that")
				if orphaned {
					want = row.upload
				}
				if got := document.reads(); got.marked != want+"|tail" || got.orphaned != orphaned {
					t.Errorf("after the upload the text reads %q, orphaned %t; want %q, %t", got.marked, got.orphaned, want+"|tail", orphaned)
				}
			})
		}
	}
}

func TestAnUploadLeavesNoSuggestionOnItsOldWordsBesideTheAddedOnes(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, live, upload, marked, suggested string }{
			{"the added word moved before them", "a [blue sky now]", "now a blue sky", "now a [blue sky]", ""},
			{"the added word gone", "a [blue sky now]", "that blue sky", "that [blue sky]", "that [blue sky]"},
			{"the added word stood there before", "now a [blue sky now]", "now that blue sky", "now that [blue sky]", "now that [blue sky]"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				want := row.marked
				if kind.mark == MarkSuggestion {
					want = row.suggested
				}
				requireUploadMarks(t, kind, strings.Replace(row.live, "sky now]", "sky]", 1), row.live, row.upload, want)
			})
		}
	}
}

func TestAnUploadLeavesPastedWordsOfOneBlockUnmarked(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, first string }{
			{"an upload of the same words", "the [green] big [sky]"},
			{"an upload that changes another word of the block", "that [green] big [sky]"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				requireUploadMarks(t, kind, "the [green sky]|own:[green big sky today]", "the [green] big [sky]|own:[green big sky today]",
					row.first+"|green big sky today", row.first+"|[green big sky today]")
			})
		}
	}
}

func TestAnUploadThatRepeatsTheWordsOfOneBlockKeepsTheMarkWhereTheyStood(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, live, upload, want string }{
			{"behind them", "[yes]", "yes, but yes to all", "[yes], but yes to all"},
			{"before them", "[yes]", "a yes and yes", "a yes and [yes]"},
			{"at both ends", "[yes]", "yes and yes", "yes and yes"},
			{"at both ends, where they stood at the start alone", "[yes] to all", "yes to some, yes to all, and yes", "yes to some, yes to all, and yes"},
			{"at the start, where they stood at the start alone", "[yes] to all", "yes to some, and yes to all", "[yes] to some, and yes to all"},
			{"at the end, where they stood at the start alone", "[yes] to all", "a yes to all, and yes", "a yes to all, and yes"},
			{"in the middle alone", "[yes]", "a yes or yes now", "a yes or yes now"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				live := "[no]|separator:separator|own:" + row.live
				requireUploadMarks(t, kind, live, live, "no|separator|"+row.upload, "[no]|separator|"+row.want)
			})
		}
	}
}

func TestAnUploadOfTheOlderTextOfOneBlockKeepsTheMarkOnItsStoredWords(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		for _, row := range []struct{ name, live, upload, want string }{
			{"typed in the last block", "[azure sky]|separator:separator|own:the [green NEW sea]", "azure sky|separator|that green sea", "[azure sky]|separator|that [green sea]"},
			{"typed in the first block", "[azure NEW sky]|separator:separator|own:the [green sea]", "an azure sky|separator|the green sea", "an [azure sky]|separator|the [green sea]"},
		} {
			t.Run(kind.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				requireUploadMarks(t, kind, "[azure sky]|separator:separator|own:the [green sea]", row.live, row.upload, row.want)
			})
		}
	}
}

func TestAnAnchorInPiecesWhoseBlockReadsThemIsAnOrphanAtTheFirstSettlement(t *testing.T) {
	t.Parallel()
	for _, kind := range placesOpen {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, kind, true)
			document.settles("own:a [redfox] and red fox|tail:tail")
			document.peerWrites("own:a and red fox|red:[red]|separator:[fox]|tail:tail")
			for settlement := 1; settlement <= 2; settlement++ {
				settleCurrentGeneration(t, document.service, document.artifactID)
				if got := document.reads(); got.marked != "a and red fox|red|fox|tail" || !got.orphaned || got.quote != "redfox" {
					t.Errorf("settlement %d leaves %q, orphaned %t, with the quote %q; want no mark, an orphan and %q", settlement, got.marked, got.orphaned, got.quote, "redfox")
				}
			}
		})
	}
}

func requireUploadMarks(t *testing.T, kind placesKind, settled, live, upload, want string) {
	t.Helper()
	laidOut := func(layout string) string {
		if strings.Contains(layout, "|own:") {
			return "red:" + layout + "|tail:tail"
		}
		return "own:" + layout + "|tail:tail"
	}
	document := newPlacesDocument(t, kind, !strings.Contains(settled, "|own:"))
	if kind.name == placesInsertion.name {
		document.mark.Attrs = testInsertMarkAttrs(placesMarkID, "user:alice")
	}
	document.settles(laidOut(settled))
	if live != settled {
		document.peerWrites(laidOut(live))
	}
	document.uploads(strings.NewReplacer("[", "", "]", "").Replace(upload) + "|tail")
	orphaned := want == ""
	if orphaned {
		want = upload
	}
	if got := document.reads(); got.marked != want+"|tail" || got.orphaned != orphaned {
		t.Errorf("after the upload the text reads %q, orphaned %t; want %q, %t", got.marked, got.orphaned, want+"|tail", orphaned)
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
	placing := uploadAnchors{live: live, target: uploaded, liveQuotes: pmdoc.NewQuoteFinder(live), uploaded: pmdoc.NewQuoteFinder(uploaded), unchanged: (&Service{codec: doctext.Go()}).unchangedInUpload(t.Context())}
	at, err := pmdoc.FindQuote(live, "blue phrase", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows, chosen := make([]anchoredMark, 80), map[pmdoc.PlaceRow]uploadPlace{}
	for index := range rows {
		id := uploadCommentID(index)
		rows[index] = anchoredMark{id: id, markType: string(MarkComment), anchor: model.Anchor{MarkID: id, Quote: "blue phrase"}}
		chosen[placeRowOf(rows[index], nil)] = uploadPlace{parts: []uploadPart{{PlacePart: pmdoc.PlacePart{Range: at, Quote: "blue phrase"}, kind: placePart}}}
	}
	places, _, orphans, err := placing.decide(rows, chosen)
	if err != nil {
		t.Fatal(err)
	}
	if len(places) == 0 || orphans == 0 || len(places)+orphans != len(rows) {
		t.Errorf("an upload of a million words places %d of %d comments and counts %d orphans of its bound, want some of each and no other", len(places), len(rows), orphans)
	}
}

func TestAnOldBlockWithItsOwnUploadedBlockRefusesFromThreeQuartersOfTheWords(t *testing.T) {
	t.Parallel()
	const uploadedOwn = "One two three four five six seven eight nine ten eleven."
	const own = "One two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty more."
	const drawnOwn = "[One two three] four five six seven eight nine ten eleven."
	const eight, eightNow = "Red blue green grey five six seven eight nine ten eleven.", "Rose blue green grey five six seven eight nine ten eleven."
	const nine, nineNow = "Red blue green four five six seven eight nine ten eleven.", "Rose blue green four five six seven eight nine ten eleven."
	live := func(rival string) string {
		return "Start.\n\n" + own + "\n\nBeside it.\n\nKept.\n\n" + rival + "\n\nEnd.\n"
	}
	next := func(rival string) string {
		return "Start.\n\n" + uploadedOwn + "\n\nAnother text.\n\nA new one.\n\nKept.\n\n" + rival + "End.\n"
	}
	want := func(place, rival string) string {
		return "Start. | " + place + " | Another text. | A new one. | Kept. | " + rival + "End."
	}
	for _, row := range []struct{ name, live, uploaded, want string }{
		{"8 of 12 words shared, changed in its own place", live(eight), next(eightNow + "\n\n"), want(drawnOwn, eightNow+" | ")},
		{"8 of 12 words shared, unchanged", live(eight), next(eight + "\n\n"), want(drawnOwn, eight+" | ")},
		{"9 of 12 words shared, changed in its own place", live(nine), next(nineNow + "\n\n"), want(uploadedOwn, nineNow+" | ")},
		{"9 of 12 words shared, unchanged", live(nine), next(nine + "\n\n"), want(uploadedOwn, nine+" | ")},
		{"8 of 12 words shared, with no uploaded block of its own", live(eight), next(""), want(uploadedOwn, "")},
		{"no other block shares words", live("Nothing here."), next("Nothing here.\n\n"), want(drawnOwn, "Nothing here. | ")},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocument(t, newOnePlaceService(t), row.live, "One two three", onePlaceOpenComment)
			if _, err := joinedReplaceText(d.service, d.artifactID, row.uploaded, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatal(err)
			}
			anchor := d.anchors[0]
			drawn := drawPlaces(liveTree(t, d.service, d.artifactID), anchor.mark, anchor.id)
			if drawn != row.want {
				t.Errorf("the comment stands on\n\t%s\nwant\n\t%s", drawn, row.want)
			}
		})
	}
}

func TestAnUploadTellsACommentsParagraphFromOneWithTheSameWords(t *testing.T) {
	t.Parallel()
	const (
		own, ownNow     = "One two three four five six seven eight nine ten eleven twelve.", "One two three four five six seven eight nine ten eleven more."
		rival, rivalNow = "Red blue green grey five six seven eight nine ten eleven twelve.", "Rose blue green grey five six seven eight nine ten eleven twelve."
	)
	service := newOnePlaceService(t)
	for _, row := range []struct{ name, live, quote, find, with, drawn string }{
		{"the first of two equal paragraphs, and an upload that changes another one", "Intro.\n\nblue sky\n\nblue sky\n\nTail.\n", "blue",
			"Tail.", "Tail, changed.", "Intro. | [blue] sky | blue sky | Tail, changed."},
		{"changed and moved to the end, and a paragraph with most of its words changed too", "Intro.\n\n" + own + "\n\n" + rival + "\n\nTail.\n", "One two",
			own + "\n\n" + rival + "\n\nTail.", rivalNow + "\n\nTail.\n\n" + ownNow,
			"Intro. | " + rivalNow + " | Tail. | [One two] three four five six seven eight nine ten eleven more."},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocumentOnOccurrence(t, service, row.live, row.quote, 0, onePlaceOpenComment)
			d.upload(t, row.find, row.with)
			d.requireDrawn(t, "after the upload", row.drawn)
			for range 2 {
				d.settle(t)
				d.require(t, onePlaceWant{drawn: row.drawn, quote: row.quote})
			}
		})
	}
}
