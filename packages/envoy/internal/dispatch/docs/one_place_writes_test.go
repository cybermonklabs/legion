package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestAnAcceptedSuggestionChangesOnlyItsOwnWords(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const twice = "Intro.\n\nblue then , done.\n\nTail.\n"

	t.Run("a delete while a copy carries its mark", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceDelete)
		d.peerEdits(t, copyBlock(1, 0, freshBlockID))
		if err := d.accept(bob); err != nil {
			t.Fatalf("accept the delete: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the accept", "A blue sky. | Intro. | A  sky. | Other. | Tail.")
	})
	t.Run("a delete on two equal texts", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, twice, "blue", onePlaceDelete)
		d.peerEdits(t, copyWords(1, "blue", 1, "then "))
		d.requireRefusedAccept(t, bob)
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | [blue] then [blue], done. | Tail.", quote: "blue"})
		d.requireRefusedAccept(t, bob)
	})
	for _, row := range []struct {
		onePlaceKind
		left string
	}{
		{onePlaceReplace, "Intro. | A green. | Other. | Tail."},
		{onePlaceDelete, "Intro. | A . | Other. | Tail."},
	} {
		torn := func(t *testing.T) *onePlaceDocument {
			d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", row.onePlaceKind)
			d.peerEdits(t, pasteUnmarked(1, "blue", " red"))
			d.requireRefusedAccept(t, bob)
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "Intro. | A [blue] red[ sky]. | Other. | Tail.", quote: "blue sky"})
			return d
		}
		t.Run(row.name+" with unmarked words between the marked ones", func(t *testing.T) {
			d := torn(t)
			d.requireRefusedAccept(t, bob)
			d.peerEdits(t, deleteWords(1, " red"))
			if err := d.accept(bob); err != nil {
				t.Fatalf("accept %s once the other word is gone: %v", row.name, err)
			}
			d.requireDrawnUntilSettled(t, "after the accept", row.left)
		})
		t.Run(row.name+" with one more unmarked word after a settlement", func(t *testing.T) {
			d := torn(t)
			d.peerEdits(t, pasteUnmarked(1, " red", " hot"))
			d.requireDrawn(t, "after the edit", "Intro. | A [blue] red hot[ sky]. | Other. | Tail.")
			d.requireRefusedAccept(t, bob)
		})
	}
	t.Run("a replace with white space typed between the marked words", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceReplace)
		d.peerEdits(t, pasteUnmarked(1, "blue", " "))
		if err := d.accept(bob); err != nil {
			t.Fatalf("accept the replace: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the accept", "Intro. | A green. | Other. | Tail.")
	})
	for _, row := range []struct {
		onePlaceKind
		left string
	}{
		{onePlaceReplace, "Intro. | A green sky. | Other. | Tail."},
		{onePlaceDelete, "Intro. | A  sky. | Other. | Tail."},
	} {
		t.Run(row.name+" with a letter typed under its mark", func(t *testing.T) {
			d := newOnePlaceDocument(t, service, onePlaceText, "blue", row.onePlaceKind)
			d.peerEdits(t, changeWords(1, "blue", "blue!"))
			if err := d.accept(bob); err != nil {
				t.Fatalf("accept %s: %v", row.name, err)
			}
			d.requireDrawnUntilSettled(t, "after the accept", row.left)
		})
	}
	t.Run("the reject of a replace on two equal texts", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, twice, "blue", onePlaceReplace)
		d.peerEdits(t, copyWords(1, "blue", 1, "then "))
		if err := d.reject(bob); err != nil {
			t.Fatalf("reject the replace: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the reject", "Intro. | blue then blue, done. | Tail.")
	})
}

func TestARefusedAcceptNamesTheTextItWouldNotReplaceWhole(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, row := range []struct {
		name, quote string
		edit        onePlaceEdit
		cause       string
	}{
		{"other marked text", "blue", copyWords(1, "blue", 1, "sky"), "other text carries the mark"},
		{"words between its own", "blue sky", pasteUnmarked(1, "blue", " red"), "stands between its words"},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocument(t, service, onePlaceText, row.quote, onePlaceReplace)
			d.peerEdits(t, row.edit)
			var refused *ErrInvalidOp
			if err := d.accept(model.Actor{Kind: "user", ID: "bob"}); !errors.As(err, &refused) || refused.Field != "anchor" || !strings.Contains(refused.Reason, row.cause) {
				t.Errorf("the accept answers %v, want a refusal of the anchor that names the cause %q", err, row.cause)
			}
		})
	}
}

func TestAnAcceptTakesTheWholePhraseWhicheverWordLostTheMark(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const text, phrase = "Intro.\n\nAlpha beta gamma delta end.\n\nTail.\n", "beta gamma delta"
	for _, kind := range []struct {
		onePlaceKind
		left string
	}{
		{onePlaceReplace, "Intro. | Alpha green end. | Tail."},
		{onePlaceDelete, "Intro. | Alpha  end. | Tail."},
	} {
		for _, word := range []string{"beta", "gamma", "delta"} {
			t.Run(kind.name+" without the mark of "+word, func(t *testing.T) {
				d := newOnePlaceDocument(t, service, text, phrase, kind.onePlaceKind)
				d.peerEdits(t, unmarkWords(1, word))
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept %s: %v", kind.name, err)
				}
				d.requireDrawnUntilSettled(t, "after the accept", kind.left)
			})
		}
		t.Run(kind.name+" with a word typed inside the phrase", func(t *testing.T) {
			d := newOnePlaceDocument(t, service, text, phrase, kind.onePlaceKind)
			d.peerEdits(t, pasteUnmarked(1, "gamma", " new"))
			d.requireRefusedAccept(t, bob)
		})
	}
}

func TestNoWordsOfTheNextParagraphAreTheComments(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const text = "Intro.\n\nA blue sky\n\nskyline report.\n\nTail.\n"
	for _, kind := range []struct {
		onePlaceKind
		left string
	}{
		{onePlaceReplace, "Intro. | A green | skyline report. | Tail."},
		{onePlaceDelete, "Intro. | A  | skyline report. | Tail."},
	} {
		for _, settled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, settled before the accept %t", kind.name, settled), func(t *testing.T) {
				d := newOnePlaceDocument(t, service, text, "blue sky", kind.onePlaceKind)
				d.peerEdits(t, deleteWords(1, " sky"))
				if settled {
					d.settle(t)
				}
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept %s: %v", kind.name, err)
				}
				d.requireDrawnUntilSettled(t, "after the accept", kind.left)
			})
		}
	}
	t.Run("comments and asks", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, text, "blue sky", onePlaceOpenComment, onePlaceOpenAsk)
		d.run(t, []onePlaceStep{{[]onePlaceEdit{deleteWords(1, " sky")},
			onePlaceWant{drawn: "Intro. | A [blue] | skyline report. | Tail.", quote: "blue"}}})
	})
	t.Run("an upload of other text, then the accept", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, text, "blue sky", onePlaceDelete)
		d.peerEdits(t, deleteWords(1, " sky"))
		d.upload(t, "Tail.", "Tail, changed.")
		d.requireDrawnUntilSettled(t, "after the upload", "Intro. | A [blue] | skyline report. | Tail, changed.")
		if err := d.accept(bob); err != nil {
			t.Fatalf("accept the delete: %v", err)
		}
		d.requireDrawnUntilSettled(t, "after the accept", "Intro. | A  | skyline report. | Tail, changed.")
	})
}

func TestAnAcceptCutsNoWordInTwo(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const text = "Intro.\n\nA blue sky skyline.\n\nTail.\n"
	for _, kind := range []struct {
		onePlaceKind
		left string
	}{
		{onePlaceReplace, "Intro. | A green skyline. | Tail."},
		{onePlaceDelete, "Intro. | A  skyline. | Tail."},
	} {
		for _, settled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, settled before the accept %t", kind.name, settled), func(t *testing.T) {
				d := newOnePlaceDocument(t, service, text, "blue sky", kind.onePlaceKind)
				d.peerEdits(t, deleteWords(1, " sky"))
				if settled {
					d.settle(t)
				}
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept %s: %v", kind.name, err)
				}
				d.requireDrawnUntilSettled(t, "after the accept", kind.left)
			})
		}
	}
	t.Run("comments and asks", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, text, "blue sky", onePlaceOpenComment, onePlaceOpenAsk)
		d.run(t, []onePlaceStep{{[]onePlaceEdit{deleteWords(1, " sky")},
			onePlaceWant{drawn: "Intro. | A [blue] skyline. | Tail.", quote: "blue"}}})
	})
	for _, row := range []struct{ name, line, quote, deleted, left string }{
		{"signs after the letters", "We use C C++ here.", "use C", "C ", "We C++ here."},
		{"a percent sign after the digits", "Cut it by 10 10% now.", "by 10", "10 ", "Cut it 10% now."},
		{"a minus before the digits", "It costs -5 5 points now.", "5 points", " 5", "It costs -5 now."},
		{"a raised digit after the letter", "Take 5 m m\u00b2 here.", "5 m", "m ", "Take m\u00b2 here."},
		{"a hard line break before the word", "A blue sky\\\nsky is grey.", "blue sky", " sky", "A ⏎sky is grey."},
	} {
		for _, settled := range []bool{false, true} {
			t.Run(fmt.Sprintf("a deletion beside %s, settled before the accept %t", row.name, settled), func(t *testing.T) {
				d := newOnePlaceDocument(t, service, "Intro.\n\n"+row.line+"\n\nTail.\n", row.quote, onePlaceDelete)
				d.peerEdits(t, deleteWords(1, row.deleted))
				if settled {
					d.settle(t)
				}
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept the delete: %v", err)
				}
				d.requireDrawnUntilSettled(t, "after the accept", "Intro. | "+row.left+" | Tail.")
			})
		}
	}
}

func TestAnAcceptAndAnUploadTakeNothingOutOfTheFrontMatter(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, front := range []struct{ name, text string }{{"a title", "---\ntitle: Demo\n---"}, {"nothing", "---\n---"}} {
		for _, kind := range []onePlaceKind{onePlaceReplace, onePlaceDelete} {
			for _, first := range []string{"nothing", "a settlement", "an upload"} {
				t.Run(fmt.Sprintf("front matter with %s, %s, %s before the accept", front.name, kind.name, first), func(t *testing.T) {
					d := newOnePlaceDocument(t, service, front.text+"\n\nSee --- beta remains.\n\nTail.\n", "--- beta", kind)
					d.peerEdits(t, deleteWords(0, "See --- "))
					above := ""
					switch first {
					case "a settlement":
						d.settle(t)
					case "an upload":
						d.upload(t, "beta remains.", "Please wait\n\nbeta remains.")
						above = "Please wait | "
						d.requireDrawn(t, "after the upload", above+"[beta] remains. | Tail.")
					}
					if err := d.accept(model.Actor{Kind: "user", ID: "bob"}); err != nil {
						t.Fatalf("accept %s: %v", kind.name, err)
					}
					d.requireDrawnUntilSettled(t, "after the accept", above+kind.with+" remains. | Tail.")
					if after := liveTree(t, d.service, d.artifactID).Children[0]; after.Type != "frontmatter" || pmdoc.TextContent(after) != front.text {
						t.Errorf("the document begins with the %s %q, want the front matter %q", after.Type, pmdoc.TextContent(after), front.text)
					}
				})
			}
		}
	}
}

func newOnePlaceOnOneMark(t *testing.T, service *Service, kind onePlaceKind, markdown string, named ...int) (d *onePlaceDocument, mark string) {
	t.Helper()
	d, mark = newOnePlaceText(t, service, markdown), uuid.NewString()
	attrs := testRecordMarkAttrs(mark, "user:alice")
	if kind.suggests != "" {
		attrs = pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some(mark), By: pmdoc.Some("user:alice"), Kind: pmdoc.Some(kind.suggests)}}
	}
	d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
		for _, block := range tree.Children {
			var runs []*pmdoc.Node
			for index, words := range strings.Split(pmdoc.TextContent(block), "blue") {
				if index > 0 {
					runs = append(runs, &pmdoc.Node{Type: "text", Text: "blue", Marks: []pmdoc.Mark{{Type: string(kind.mark), Attrs: attrs}}})
				}
				runs = append(runs, &pmdoc.Node{Type: "text", Text: words})
			}
			block.Children = runs
		}
	})
	tree := liveTree(t, service, d.artifactID)
	for _, block := range named {
		id := uuid.NewString()
		d.record(t, kind, id, Anchored{Quote: "blue", BlockID: tree.Children[block].ID()})
		if _, err := service.store.Pool.Exec(context.Background(),
			`update comments set anchor = jsonb_set(anchor, '{mark_id}', to_jsonb($2::text)) where id = $1`, id, mark); err != nil {
			t.Fatalf("name the shared mark in the row of block %d: %v", block, err)
		}
	}
	return d, mark
}

func TestAnAcceptTakesItsOwnWordWhereTwoSuggestionsShareAMark(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for accepted, want := range []string{"Car  now. | Sky blue today.", "Car blue now. | Sky  today."} {
		for _, settled := range []bool{false, true} {
			t.Run(fmt.Sprintf("the accept of suggestion %d, settled before it %t", accepted+1, settled), func(t *testing.T) {
				d, mark := newOnePlaceOnOneMark(t, service, onePlaceDelete, "Car blue now.\n\nSky blue today.\n", 0, 1)
				if settled {
					d.settle(t)
				}
				if err := joinedWrite(service, func(ctx context.Context) error {
					return service.AcceptSuggestion(ctx, d.artifactID, d.anchors[accepted].id, mark, "", model.Actor{Kind: "user", ID: "bob"})
				}); err != nil {
					t.Fatalf("accept the suggestion: %v", err)
				}
				d.settle(t)
				if drawn := drawPlaces(liveTree(t, service, d.artifactID), MarkSuggestion, mark); drawn != want {
					t.Errorf("after the accept the text and the marks are\n\t%s\nwant\n\t%s", drawn, want)
				}
				if other := d.row(t, d.anchors[1-accepted]); !other.orphaned || other.quote != "blue" {
					t.Errorf("the row of the other suggestion is %s, want an orphan with its quote", other.raw)
				}
			})
		}
	}
}

func TestTwoCommentsOnOneMarkStayInTheirOwnParagraphs(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	const twice = "Car blue then blue.\n\nSky blue.\n"
	for _, row := range []struct {
		name, markdown, drawn string
		named                 []int
	}{
		{"two words for the first comment", twice, "Car [blue] then [blue]. | Sky [blue].", []int{0, 1}},
		{"two words for the second comment", twice, "Car [blue] then [blue]. | Sky [blue].", []int{1, 0}},
		{"one word for each", "Car blue.\n\nSky blue.\n", "Car [blue]. | Sky [blue].", []int{0, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d, mark := newOnePlaceOnOneMark(t, service, onePlaceOpenComment, row.markdown, row.named...)
			d.settle(t)
			if drawn := drawPlaces(liveTree(t, service, d.artifactID), MarkComment, mark); drawn != row.drawn {
				t.Errorf("after the settlement the marks stand on\n\t%s\nwant\n\t%s", drawn, row.drawn)
			}
			for index, comment := range d.anchors {
				if stored := d.row(t, comment); stored.block != comment.block || stored.quote != "blue" || stored.orphaned {
					t.Errorf("the row of comment %d is %s, want the quote and the block %s that it had, and no orphan", index+1, stored.raw, comment.block)
				}
			}
		})
	}
}

func TestAnUnmarkedCopyBetweenTheHalvesOfASplitParagraphIsNotTheComments(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	const text = "Intro.\n\nA blue sky end.\n\nTail.\n"
	for _, row := range []struct{ name, copy string }{
		{"the second half", " sky end."},
		{"the first half", "A blue"},
	} {
		split := []onePlaceEdit{splitBlock(1, " sky end."), writeParagraph(2, row.copy)}
		t.Run(row.name+", comments and asks", func(t *testing.T) {
			d := newOnePlaceDocument(t, service, text, "blue sky", onePlaceOpenComment, onePlaceOpenAsk)
			d.run(t, []onePlaceStep{{split, onePlaceWant{drawn: "Intro. | A [blue] | " + row.copy + " | [ sky] end. | Tail.", quote: "blue", names: "block 1"}}})
		})
		t.Run(row.name+", a suggestion to replace", func(t *testing.T) {
			d := newOnePlaceDocument(t, service, text, "blue sky", onePlaceReplace)
			d.peerEdits(t, split...)
			d.requireRefusedAccept(t, model.Actor{Kind: "user", ID: "bob"})
		})
	}
}

func TestAnAcceptAfterASettlementTakesTheWordThatLostTheMark(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	replace := onePlaceReplace
	replace.with = "foo"
	for _, row := range []struct {
		name  string
		edits []onePlaceEdit
	}{
		{"the mark goes off the last word", []onePlaceEdit{unmarkWords(1, "bi")}},
		{"the last word is deleted and typed again", []onePlaceEdit{deleteWords(1, "bi"), pasteUnmarked(1, "ba be ", "bi")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocument(t, service, "Intro.\n\nSay ba be bi now.\n\nTail.\n", "ba be bi", replace)
			d.peerEdits(t, row.edits...)
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "Intro. | Say [ba be ]bi now. | Tail.", quote: "ba be bi"})
			if err := d.accept(model.Actor{Kind: "user", ID: "bob"}); err != nil {
				t.Fatalf("accept the replace: %v", err)
			}
			d.requireDrawnUntilSettled(t, "after the accept", "Intro. | Say foo now. | Tail.")
		})
	}
}

func TestAnAcceptedParagraphBreakLeavesTheCommentOnTheWordsOnBothSides(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nA mid B\n\nTail.\n", "A mid B", onePlaceComments...)
	comments := d.anchors
	twoParagraphs := onePlaceReplace
	twoParagraphs.with = "one\n\ntwo"
	d.anchors = nil
	d.anchorOn(t, "mid", twoParagraphs)
	if err := d.accept(model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatalf("accept the replace: %v", err)
	}
	d.anchors = comments
	d.settle(t)
	d.require(t, onePlaceWant{drawn: "Intro. | [A ] | one | two | [ B] | Tail.", quote: "A", names: "block 1"})
}

func TestAnInsertedSuggestionKeepsItsMarksUntilItsDecision(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const (
		parts    = "Intro. | A [blue] red[ sky]. | Other. | Tail."
		copied   = "Intro. | A [blue sky]. | Other.[blue sky] | Tail."
		doubtful = "Intro. | [blue] then [blue], done. | Tail."
	)
	inParts := func(t *testing.T) *onePlaceDocument {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceInsert)
		d.peerEdits(t, pasteUnmarked(1, "blue", " red"))
		d.settle(t)
		d.requireStanding(t, "after the settlement", parts)
		return d
	}
	inTwoBlocks := func(t *testing.T) *onePlaceDocument {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceInsert)
		d.peerEdits(t, copyWords(1, "blue sky", 2, "Other."))
		d.settle(t)
		d.requireStanding(t, "after the settlement", copied)
		return d
	}
	inDoubt := func(t *testing.T) *onePlaceDocument {
		d := newOnePlaceDocument(t, service, "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceInsert)
		d.peerEdits(t, copyWords(1, "blue", 1, "then "))
		d.settle(t)
		d.requireStanding(t, "after the settlement", doubtful)
		return d
	}
	for _, row := range []struct {
		name               string
		pending            func(*testing.T) *onePlaceDocument
		rejected, accepted string
	}{
		{"in two parts of one paragraph", inParts, "Intro. | A  red. | Other. | Tail.", "Intro. | A blue red sky. | Other. | Tail."},
		{"in two blocks", inTwoBlocks, "Intro. | A . | Other. | Tail.", "Intro. | A blue sky. | Other.blue sky | Tail."},
		{"with no own place", inDoubt, "", "Intro. | blue then blue, done. | Tail."},
	} {
		if row.rejected != "" {
			t.Run(row.name+", rejected", func(t *testing.T) {
				d := row.pending(t)
				if err := d.reject(bob); err != nil {
					t.Fatalf("reject the insert: %v", err)
				}
				d.requireDrawnUntilSettled(t, "after the reject", row.rejected)
			})
		}
		t.Run(row.name+", accepted", func(t *testing.T) {
			d := row.pending(t)
			if err := d.accept(bob); err != nil {
				t.Fatalf("accept the insert: %v", err)
			}
			d.requireDrawnUntilSettled(t, "after the accept", row.accepted)
		})
	}
}

func TestARejectedInsertLeavesWhatNoQuoteShows(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	putInline := func(markdown string) onePlaceEdit {
		return func(t *testing.T, tree *pmdoc.Node) {
			parsed, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", markdown, err)
			}
			runs := parsed.Children[0].Children
			putRuns(t, onePlaceTextblocks(tree)[1], "blue", []*pmdoc.Node{copyOfNode(runs[slices.IndexFunc(runs, func(run *pmdoc.Node) bool { return run.Type != "text" })])})
		}
	}
	for _, test := range []struct {
		name, kind, rejected string
		between              []onePlaceEdit
		stands, left         int
	}{
		{"a picture", "image", "A .", []onePlaceEdit{putInline("X ![x](https://example.com/a.png)\n")}, 1, 1},
		{"HTML", "html", "A .", []onePlaceEdit{putInline("X <kbd>\n")}, 1, 1},
		{"a footnote reference", "footnote_reference", "A .", []onePlaceEdit{putInline("X[^1]\n\n[^1]: Note.\n")}, 2, 2},
		{"a divider", "hr", "A  | .", []onePlaceEdit{splitBlock(1, " sky"), putBlockOf(2, "***\n")}, 1, 1},
		{"a check that holds only its fields", "check", "A  |  | .",
			[]onePlaceEdit{splitBlock(1, " sky"), putBlockOf(2, ":::check{#c-first run=\"Press the button.\"}\n:::\n")}, 1, 1},
		{"a line break", "hardbreak", "A .", []onePlaceEdit{putInline("X\\\nY\n")}, 1, 0},
		{"an empty paragraph", "paragraph", "A .", []onePlaceEdit{splitBlock(1, " sky"), writeParagraph(2, "")}, 7, 5},
	} {
		count := func(t *testing.T, d *onePlaceDocument) int {
			held := 0
			pmdoc.Walk(liveTree(t, d.service, d.artifactID), func(node *pmdoc.Node) bool {
				if node.Type == test.kind {
					held++
				}
				return true
			})
			return held
		}
		for _, uploaded := range []bool{false, true} {
			if uploaded && test.kind == "paragraph" {
				continue
			}
			t.Run(fmt.Sprintf("%s, after an upload %t", test.name, uploaded), func(t *testing.T) {
				t.Parallel()
				d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nA blue sky.\n\nOther.\n\nTail.[^1]\n\n[^1]: Note.\n", "blue sky", onePlaceInsert)
				d.peerEdits(t, test.between...)
				d.settle(t)
				if uploaded {
					d.upload(t, "A blue", "The blue")
				}
				if stand := count(t, d); stand != test.stands {
					t.Fatalf("before the reject the document holds %d of %s, want %d", stand, test.kind, test.stands)
				}
				if err := d.reject(bob); err != nil {
					t.Fatalf("reject the insert: %v", err)
				}
				if left := count(t, d); left != test.left {
					t.Errorf("the reject left %d of %s, want %d", left, test.kind, test.left)
				}
				want := "Intro. | " + test.rejected + " | Other. | Tail. | Note."
				if uploaded {
					want = strings.Replace(want, "A ", "The ", 1)
				}
				d.requireDrawnUntilSettled(t, "after the reject", want)
			})
		}
	}
}

func TestAnUploadMarksNoTypedWordsAsAnInsertedSuggestion(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	inParts := func(t *testing.T) *onePlaceDocument {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceInsert)
		d.peerEdits(t, pasteUnmarked(1, "blue", " red"))
		d.settle(t)
		d.requireStanding(t, "before the upload", "Intro. | A [blue] red[ sky]. | Other. | Tail.")
		return d
	}
	for _, row := range []struct{ name, find, with, uploaded, rejected string }{
		{"in two parts of a paragraph it does not change", "Tail.", "Tail, changed.",
			"Intro. | A [blue] red[ sky]. | Other. | Tail, changed.", "Intro. | A  red. | Other. | Tail, changed."},
		{"in two parts of a paragraph it changes elsewhere", "A blue", "The blue",
			"Intro. | The [blue] red[ sky]. | Other. | Tail.", "Intro. | The  red. | Other. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := inParts(t)
			d.upload(t, row.find, row.with)
			d.requireDrawnUntilSettled(t, "after the upload", row.uploaded)
			if err := d.reject(bob); err != nil {
				t.Fatalf("reject the insert: %v", err)
			}
			d.requireDrawnUntilSettled(t, "after the reject", row.rejected)
		})
	}
	for _, row := range []struct{ name, find, with, left string }{
		{"in two parts, one of whose words stand elsewhere in the paragraph after it", "Label: (sky). Forecast: A blue today sky.", "Label: sky. Forecast: A blue today.",
			"Intro. | Label: sky. Forecast: A blue today. | Tail."},
		{"in two parts between which it changes a word", "blue today sky", "blue tomorrow sky",
			"Intro. | Label: (sky). Forecast: A blue tomorrow sky. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocument(t, service, "Intro.\n\nLabel: (sky). Forecast: A blue sky.\n\nTail.\n", "blue sky", onePlaceInsert)
			d.peerEdits(t, pasteUnmarked(1, "blue", " today"))
			d.settle(t)
			d.requireStanding(t, "before the upload", "Intro. | Label: (sky). Forecast: A [blue] today[ sky]. | Tail.")
			d.upload(t, row.find, row.with)
			d.requireDrawnUntilSettled(t, "after the upload", row.left)
			if !d.row(t, d.anchors[0]).orphaned {
				t.Errorf("the suggestion has no mark after the upload, want it an orphan")
			}
			if err := d.reject(bob); !errors.Is(err, ErrAnchorOrphaned) {
				t.Errorf("the reject answers %v, want %v", err, ErrAnchorOrphaned)
			}
			d.requireDrawnUntilSettled(t, "after the reject", row.left)
		})
	}
	t.Run("in one part whose own words the upload does not hold", func(t *testing.T) {
		d := inParts(t)
		d.peerEdits(t, deleteWords(1, " sky"), changeWords(1, "blue", "bluish"))
		waitForLandedAppends(t, service, d.artifactID)
		d.requireDrawn(t, "before the upload", "Intro. | A [bluish] red. | Other. | Tail.")
		d.upload(t, "bluish red", "blue red sky")
		d.requireDrawnUntilSettled(t, "after the upload", "Intro. | A blue red sky. | Other. | Tail.")
	})
}

func TestAnUploadKeepsTheCommentOnItsOwnPlace(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)

	t.Run("while a copy above carries its mark", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceOpenComment)
		d.peerEdits(t, copyWords(1, "blue", 0, "Intro."))
		d.upload(t, "Tail.", "Tail, changed.")
		d.requireDrawn(t, "after the upload", "Intro.blue | A [blue] sky. | Other. | Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro.blue | A [blue] sky. | Other. | Tail, changed.", quote: "blue"})
	})
	for _, row := range []struct {
		name, find, with, drawn string
		cleared                 bool
	}{
		{"on two equal texts of a paragraph it does not change", "Tail.", "Tail, changed.", "Intro. | [blue] then [blue], done. | Tail, changed.", false},
		{"on two equal texts of a paragraph it changes", "done.", "done, changed.", "Intro. | blue then blue, done, changed. | Tail.", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceDocument(t, service, "Intro.\n\nblue then , done.\n\nTail.\n", "blue", onePlaceOpenComment)
			d.peerEdits(t, copyWords(1, "blue", 1, "then "))
			d.upload(t, row.find, row.with)
			d.requireDrawn(t, "after the upload", row.drawn)
			d.settle(t)
			d.require(t, onePlaceWant{drawn: row.drawn, quote: "blue", cleared: row.cleared})
		})
	}
	t.Run("with its mark on other words alone", func(t *testing.T) {
		var held []pmdoc.Mark
		d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceOpenComment, onePlaceOpenAsk)
		d.peerEdits(t, takeMark(1, "blue", &held), putMark(2, "Other", &held))
		d.upload(t, "Tail.", "Tail, changed.")
		d.requireDrawn(t, "after the upload", "Intro. | A blue sky. | Other. | Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | A blue sky. | Other. | Tail, changed.", quote: "blue", cleared: true})
	})
	t.Run("with unmarked words between its words", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceOpenComment)
		d.peerEdits(t, pasteUnmarked(1, "blue", " red"))
		d.settle(t)
		d.upload(t, "Tail.", "Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | A [blue] red[ sky]. | Other. | Tail, changed.", quote: "blue sky"})
	})
	t.Run("with a word inside that lost the mark", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, "Intro.\n\nAlpha beta gamma delta end.\n\nTail.\n", "beta gamma delta", onePlaceOpenComment)
		d.peerEdits(t, unmarkWords(1, "gamma"))
		d.upload(t, "Tail.", "Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | Alpha [beta gamma delta] end. | Tail, changed.", quote: "beta gamma delta"})
	})
	t.Run("edited directly below a copy that holds the quote", func(t *testing.T) {
		d := newOnePlaceDocument(t, service, "Intro.\n\nblue\n\nTail.\n", "blue", onePlaceOpenComment)
		d.peerEdits(t, copyBlock(1, 1, freshBlockID), changeWords(2, "blue", "azure"))
		d.upload(t, "Tail.", "Tail, changed.")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | [blue] | [azure] | Tail, changed.", quote: "blue", names: "block 2"})
	})
	t.Run("on the part of two that the upload keeps", func(t *testing.T) {
		d := newOnePlaceOverTwoParagraphs(t, service, "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", 1, onePlaceOpenComment)
		d.peerEdits(t, writeParagraph(2, "Between."))
		d.settle(t)
		d.upload(t, "blue sky\n\n", "")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | Between. | [green sea] | Tail.", quote: "green sea"})
	})
	t.Run("on none of two parts that the upload deletes", func(t *testing.T) {
		d := newOnePlaceOverTwoParagraphs(t, service, "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", 1, onePlaceOpenComment)
		d.peerEdits(t, writeParagraph(2, "Between."))
		d.settle(t)
		quote := d.row(t, d.anchors[0]).quote
		d.upload(t, "blue sky\n\nBetween.\n\ngreen sea\n\n", "")
		d.settle(t)
		d.require(t, onePlaceWant{drawn: "Intro. | Tail.", quote: quote})
	})
}

func TestAnUploadReadsTheWordsUnderTheMarkOfACodeBlock(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceInsert} {
		for _, row := range []struct{ name, language, code, left string }{
			{"its language on two lines", "go\nrest", "rest\nalpha beta gamma", "rest\nalpha  gamma"},
			{"its language on one line", "go", "alpha beta gamma", "alpha  gamma"},
		} {
			t.Run(kind.name+", "+row.name, func(t *testing.T) {
				d := newOnePlaceDocument(t, service, "Intro.\n\n```go\nalpha beta gamma\n```\n\nTail.\n", "beta", kind)
				d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
					tree.Children[1].Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some(row.language)}
				})
				d.upload(t, "Tail.", "Tail, changed.")
				tree := liveTree(t, service, d.artifactID)
				ref := pmdoc.MarkRef{Type: string(kind.mark), ID: d.anchors[0].id}
				if code, marked := pmdoc.TextContent(tree.Children[1]), pmdoc.FindMarks(tree, []pmdoc.MarkRef{ref})[ref].Quote; code != row.code || marked != "beta" {
					t.Fatalf("after the upload the code is %q and the mark stands on %q, want %q and %q", code, marked, row.code, "beta")
				}
				if kind.suggests == "" {
					return
				}
				if err := d.reject(model.Actor{Kind: "user", ID: "bob"}); err != nil {
					t.Fatalf("reject the insert: %v", err)
				}
				if code := pmdoc.TextContent(liveTree(t, service, d.artifactID).Children[1]); code != row.left {
					t.Errorf("after the reject the code is %q, want %q", code, row.left)
				}
			})
		}
	}
}

func TestAnUploadThatMakesCodeOfAnAsksWordsIsTakenAndLeavesTheMarkOffThem(t *testing.T) {
	t.Parallel()
	const three = "Intro.\n\nblue sky\n\ngreen sea\n\nred sun\n\nTail.\n"
	code := func(words string) string { return strings.Replace(three, words+"\n", "```\n"+words+"\n```\n", 1) }
	const one, oneAsCode = "Intro.\n\nrun the tests\n\nTail.\n", "Intro.\n\n```\nrun the tests\n```\n\nTail.\n"
	for _, row := range []struct {
		name, markdown string
		blocks         []int
		typed          []onePlaceEdit
		upload         string
		want           onePlaceWant
	}{
		{"the middle paragraph of three", three, []int{1, 2, 3}, nil, code("green sea"),
			onePlaceWant{drawn: "Intro. | [blue sky] | [red sun] | Tail.", quote: "blue sky green sea red sun"}},
		{"the first paragraph of three", three, []int{1, 2, 3}, nil, code("blue sky"),
			onePlaceWant{drawn: "Intro. | [green sea] | [red sun] | Tail.", quote: "green sea red sun"}},
		{"the last paragraph of three", three, []int{1, 2, 3}, nil, code("red sun"),
			onePlaceWant{drawn: "Intro. | [blue sky] | [green sea] | Tail.", quote: "blue sky green sea"}},
		{"the second of two paragraphs apart", three, []int{1, 3}, []onePlaceEdit{changeWords(2, "green sea", "Between.")},
			strings.Replace(code("red sun"), "green sea", "Between.", 1), onePlaceWant{drawn: "Intro. | [blue sky] | Between. | Tail.", quote: "blue sky"}},
		{"words typed inside, and the upload holds the ones of before", one, []int{1}, []onePlaceEdit{changeWords(1, "the tests", "all the tests")}, oneAsCode,
			onePlaceWant{drawn: "Intro. | Tail.", quote: "run the tests"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), row.markdown)
			d.anchorOnBlocks(t, onePlaceOpenAsk, row.blocks...)
			d.peerEdits(t, row.typed...)
			for _, tail := range []string{"Tail.", "Tail, changed.", "Tail, changed again."} {
				if _, err := joinedReplaceText(d.service, d.artifactID, strings.Replace(row.upload, "Tail.", tail, 1), model.Actor{Kind: "user", ID: "alice"}); err != nil {
					t.Fatalf("upload the text that ends in %q: %v", tail, err)
				}
				d.settle(t)
				want := row.want
				want.drawn = strings.Replace(want.drawn, "Tail.", tail, 1)
				d.require(t, want)
			}
		})
	}
}

func TestAnUploadOfTheOlderTextAsCodeKeepsTheMarkOnItsWords(t *testing.T) {
	t.Parallel()
	const words = "run the tests"
	service := newOnePlaceService(t)
	for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceReplace, onePlaceDelete} {
		t.Run(kind.name, func(t *testing.T) {
			d := newOnePlaceText(t, service, "Intro.\n\n"+words+"\n\nTail.\n")
			d.anchorOnBlocks(t, kind, 1)
			d.peerEdits(t, changeWords(1, "the tests", "all the tests"))
			if _, err := joinedReplaceText(service, d.artifactID, "Intro.\n\n```\n"+words+"\n```\n\nTail.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("upload the older text as code: %v", err)
			}
			d.settle(t)

			tree := persistedProofTree(t, service.store, d.artifactID)
			ref := pmdoc.MarkRef{Type: string(kind.mark), ID: d.anchors[0].id}
			if marked := pmdoc.FindMarks(tree, []pmdoc.MarkRef{ref})[ref].Quote; marked != words || tree.Children[1].Type != "code_block" {
				t.Errorf("the mark stands on %q beside a %s, want %q in a code block", marked, tree.Children[1].Type, words)
			}
			if row := d.row(t, d.anchors[0]); row.orphaned || row.quote != words || row.block != tree.Children[1].ID() {
				t.Errorf("the row is %s, want the quote %q and the block %s", row.raw, words, tree.Children[1].ID())
			}
		})
	}
}

func TestAnUploadThatMakesCodeOfAllOfAnAsksWordsIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edits []onePlaceEdit
		drawn string
	}{
		{"its one marked paragraph", nil, "Intro. | [run the tests] | Tail."},
		{"a marked word of it stands in another paragraph too", []onePlaceEdit{copyWords(1, "run", 0, "Intro.")}, "Intro.[run] | [run the tests] | Tail."},
		{"a word without the mark was pasted inside", []onePlaceEdit{pasteUnmarked(1, "run", " all")}, "Intro. | [run] all[ the tests] | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), "Intro.\n\nrun the tests\n\nTail.\n")
			d.anchorOnBlocks(t, onePlaceOpenAsk, 1)
			d.peerEdits(t, row.edits...)
			d.settle(t)
			d.requireDrawn(t, "before the upload", row.drawn)
			paragraphs := strings.Split(strings.NewReplacer("[", "", "]", "").Replace(row.drawn), " | ")
			paragraphs[1] = "```\n" + paragraphs[1] + "\n```"
			_, err := joinedReplaceText(d.service, d.artifactID, strings.Join(paragraphs, "\n\n")+"\n", model.Actor{Kind: "user", ID: "alice"})
			if !errors.Is(err, ErrInvalidMarkdown) || !strings.Contains(err.Error(), "would land in a code block") {
				t.Errorf("the upload answers %v, want a refusal that names the code block", err)
			}
			d.requireDrawnUntilSettled(t, "after the refused upload", row.drawn)
		})
	}
}

func TestAnUploadThatMakesCodeOfAnAskOnSeveralParagraphsIsTaken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, find, upload string
		edits              []onePlaceEdit
		want               onePlaceWant
	}{
		{"both, which stand apart", "blue sky\n\nBetween.\n\ngreen sea", "```\nblue sky\n```\n\nBetween.\n\n```\ngreen sea\n```", []onePlaceEdit{writeParagraph(2, "Between.")},
			onePlaceWant{drawn: "Intro. | Between. | Tail.", quote: "blue sky green sea"}},
		{"both, which stand side by side", "blue sky\n\ngreen sea", "```\nblue sky\n```\n\n```\ngreen sea\n```", nil,
			onePlaceWant{drawn: "Intro. | Tail.", quote: "blue sky green sea"}},
		{"one of two that stand apart", "blue sky\n\nBetween.", "```\nblue sky\n```\n\nBetween.", []onePlaceEdit{writeParagraph(2, "Between.")},
			onePlaceWant{drawn: "Intro. | Between. | [green sea] | Tail.", quote: "green sea"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n")
			d.anchorOnBlocks(t, onePlaceOpenAsk, 1, 2)
			d.peerEdits(t, row.edits...)
			d.settle(t)
			d.upload(t, row.find, row.upload)
			d.settle(t)
			d.require(t, row.want)
		})
	}
}

func refreshesToldOf(t *testing.T, d *onePlaceDocument, anchor onePlaceAnchor) int {
	t.Helper()
	var told int
	if err := d.service.store.Pool.QueryRow(context.Background(),
		`select count(*) from events where type like '%.anchor_refreshed' and strpos(payload::text, $1) > 0`, anchor.id).Scan(&told); err != nil {
		t.Fatalf("count the refreshes of %s: %v", anchor.name, err)
	}
	return told
}

func TestAClosedAnchorIsAnOrphanOnlyOnceItsTextIsGone(t *testing.T) {
	t.Parallel()
	upload := func(find, with string) func(*testing.T, *onePlaceDocument) {
		return func(t *testing.T, d *onePlaceDocument) { d.upload(t, find, with) }
	}
	edit := func(edits ...onePlaceEdit) func(*testing.T, *onePlaceDocument) {
		return func(t *testing.T, d *onePlaceDocument) { d.peerEdits(t, edits...) }
	}
	another := upload("Tail.", "End.")
	for _, row := range []struct {
		name           string
		writes         []func(*testing.T, *onePlaceDocument)
		orphaned, open bool
		block          string
		told           int
	}{
		{"an upload changes another paragraph", []func(*testing.T, *onePlaceDocument){another}, false, false, "block 1", 0},
		{"an upload changes nothing", []func(*testing.T, *onePlaceDocument){upload("Tail.", "Tail.")}, false, false, "block 1", 0},
		{"a page changes another paragraph", []func(*testing.T, *onePlaceDocument){edit(changeWords(3, "Tail.", "End."))}, false, false, "block 1", 0},
		{"a page changes its paragraph after an upload", []func(*testing.T, *onePlaceDocument){another, edit(changeWords(1, "A ", "The "))}, false, false, "block 1", 0},
		{"an upload puts another block in place of its paragraph", []func(*testing.T, *onePlaceDocument){upload("A blue sky.", "A blue sky today.")}, true, false, "no block of the document", 1},
		{"an upload deletes its paragraph", []func(*testing.T, *onePlaceDocument){upload("A blue sky.\n\n", "")}, true, true, "no block of the document", 1},
		{"a page deletes its words", []func(*testing.T, *onePlaceDocument){edit(deleteWords(1, "blue sky"))}, true, true, "block 1", 0},
		{"a page deletes its words after an upload", []func(*testing.T, *onePlaceDocument){another, edit(changeWords(1, "blue", "red"), changeWords(1, "sky", "sea"))}, true, false, "block 1", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), onePlaceText, "blue sky", onePlaceResolvedComment, onePlaceAnsweredAsk, onePlaceOpenComment)
			for _, write := range append(slices.Clone(row.writes), edit(changeWords(0, "Intro.", "Start."))) {
				write(t, d)
				d.settle(t)
			}
			tree := persistedProofTree(t, d.service.store, d.artifactID)
			for _, anchor := range d.anchors {
				stored := d.row(t, anchor)
				if !anchor.closed {
					if stored.orphaned != row.open {
						t.Errorf("%s is an orphan = %t, want %t: %s", anchor.name, stored.orphaned, row.open, stored.raw)
					}
					continue
				}
				if block := namedBlock(tree, stored.block); stored.orphaned != row.orphaned || block != row.block {
					t.Errorf("%s is an orphan = %t and names %s, want %t and %s", anchor.name, stored.orphaned, block, row.orphaned, row.block)
				}
				if told := refreshesToldOf(t, d, anchor); told != row.told {
					t.Errorf("%d events tell a refresh of %s, want %d", told, anchor.name, row.told)
				}
			}
		})
	}
}

func TestASettlementMarksClosedAnchorsWhoseTextWentBeforeWithoutAnEvent(t *testing.T) {
	t.Parallel()
	d := newOnePlaceText(t, newOnePlaceService(t), onePlaceText)
	d.anchorOn(t, "blue sky", onePlaceResolvedComment)
	d.anchorOn(t, "Other", onePlaceResolvedComment)
	d.anchorOn(t, "blue sky", onePlaceAnsweredAsk)
	d.anchorOn(t, "Tail", onePlaceResolvedComment)
	d.peerEdits(t, deleteWords(1, "blue sky"), deleteWords(2, "Other"))
	d.settle(t)
	for _, table := range []string{"comments", "asks"} {
		if _, err := d.service.store.Pool.Exec(context.Background(), `update `+table+` set anchor = jsonb_set(anchor, '{orphaned}', 'false')`); err != nil {
			t.Fatalf("leave the rows of %s as a release without the flag did: %v", table, err)
		}
	}
	d.peerEdits(t, changeWords(0, "Intro.", "Start."))
	d.settle(t)
	for _, anchor := range d.anchors {
		if stored := d.row(t, anchor); stored.orphaned != (anchor.quote != "Tail") || stored.block != anchor.block {
			t.Errorf("the row of %s on %q is %s, want an orphan unless its text stands, in the block it named", anchor.name, anchor.quote, stored.raw)
		}
		if told := refreshesToldOf(t, d, anchor); told != 0 {
			t.Errorf("%d events tell a refresh of %s on %q, want none", told, anchor.name, anchor.quote)
		}
	}
}

func TestTheAnchorBlockBackfillPinsOnlyTheCommentsOwnPlace(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	documents := map[string]*onePlaceDocument{}
	for name, row := range map[string]struct {
		quote string
		edit  onePlaceEdit
	}{
		"two places in two blocks": {"blue", copyWords(1, "blue", 0, "Intro.")},
		"two pieces in one block":  {"blue sky", pasteUnmarked(1, "blue", " red")},
		"one place":                {"blue", pasteUnmarked(3, "Tail.", " More.")},
	} {
		d := newOnePlaceDocument(t, service, onePlaceText, row.quote, onePlaceComments...)
		for _, anchor := range d.anchors {
			if _, err := service.store.Pool.Exec(context.Background(), `update comments set anchor = anchor - 'block_id' where id = $1`, anchor.id); err != nil {
				t.Fatalf("leave %s with no block id: %v", anchor.name, err)
			}
		}
		d.peerEdits(t, row.edit)
		waitForLandedAppends(t, service, d.artifactID)
		documents[name] = d
	}
	backfilled, err := service.BackfillAnchorBlocks(context.Background())
	if err != nil {
		t.Fatalf("backfill the anchors' blocks: %v", err)
	}
	if want := (AnchorBlockBackfill{Comments: 4, Skipped: 2}); backfilled != want {
		t.Errorf("the backfill reports %+v, want %+v", backfilled, want)
	}
	for name, want := range map[string]string{
		"two places in two blocks": "no block of the document",
		"two pieces in one block":  "block 1",
		"one place":                "block 1",
	} {
		d := documents[name]
		tree := persistedProofTree(t, service.store, d.artifactID)
		for _, anchor := range d.anchors {
			if block := namedBlock(tree, d.row(t, anchor).block); block != want {
				t.Errorf("%s: the backfill pinned %s to %s, want %s", name, anchor.name, block, want)
			}
		}
		d.settle(t)
	}
}
