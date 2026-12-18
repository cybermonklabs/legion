package docs

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The renderer's round trip on every write path. The five writers that write their text as it
// stands - a front-matter node's text, an inline HTML node's value, a code block's language, a
// link's title and a code span's text - store a tree markdown spells so it reads back as written,
// and a tree no markdown spells in its nearest spelling, whose tree the room and the write's answer
// then hold, with one log line naming the writer and the shape.

// roundTripLossLine is the line a write that stored a nearest spelling logs.
const roundTripLossLine = "dispatch: a write stored a tree that no markdown spells, in its nearest spelling"

// roundTripLossyRoom is a document a browser's edit can leave in a room, holding six shapes: front
// matter holding a line `---` and a line `- one`, an HTML value `~~~` before a paragraph, a code
// span holding a line `~~~`, a language holding a line feed, a language opening with tildes and
// holding a backtick, and a title holding a blank line.
func roundTripLossyRoom() *pmdoc.Node {
	text := func(value string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: value} }
	paragraph := func(children ...*pmdoc.Node) *pmdoc.Node { return &pmdoc.Node{Type: "paragraph", Children: children} }
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "frontmatter", Children: []*pmdoc.Node{text("---\n---\n- one\n---")}},
		paragraph(&pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("~~~")}}}),
		paragraph(text("after")),
		paragraph(&pmdoc.Node{Type: "text", Text: "a\n~~~\nb", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}),
		{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some("a\nb")}}, Children: []*pmdoc.Node{text("x")}},
		{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some("~~a`b")}}, Children: []*pmdoc.Node{text("x")}},
		paragraph(text("see "), &pmdoc.Node{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some("a\n\nb")}}}}}),
	}}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

// roundTripSpelledRoom is roundTripLossyRoom's nearest spelling: the front matter's inner `---`
// written ` ---`, the HTML value written as its text, the code span's line `~~~` joined to the line
// before by a space, and the three shapes markdown spells as they are.
const roundTripSpelledRoom = "---\n ---\n- one\n---\n\n\\~~~\n\nafter\n\n`a ~~~\nb`\n\n```a&#10;b\nx\n```\n\n~~~\\~~a`b\nx\n~~~\n\nsee [x](https://u.test \"a\n&#10;b\")\n"

// roundTripLosses is each writer and shape roundTripLossyRoom loses.
var roundTripLosses = []string{"writer=frontmatter shape=fence-line", "writer=html shape=not-one-construct", "writer=code shape=line-feed"}

// roundTripSpells is markdown an upload carries holding the shapes markdown spells: a title holding
// a blank line, one holding a carriage return, a language holding a line feed, one opening with
// tildes and holding a backtick, and a level-one heading holding a code span's line feed.
const roundTripSpells = "see [x](https://u.test \"a&#10;&#10;b\")\n\nsee [y](https://u.test \"a&#13;b\")\n\n```a&#10;b\nx\n```\n\n~~~\\~~a`b\nx\n~~~\n\n`c\nd`\n===\n"

// roundTripSpellsStored is how the head stores roundTripSpells.
const roundTripSpellsStored = "see [x](https://u.test \"a\n&#10;b\")\n\nsee [y](https://u.test \"a&#13;b\")\n\n```a&#10;b\nx\n```\n\n~~~\\~~a`b\nx\n~~~\n\n`c\nd`\n===\n"

func roundTripService(t *testing.T) (*Service, string, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	return service, artifactID, logs
}

// roundTripLossLines is the loss lines logged under path.
func roundTripLossLines(logs *storetest.LockedLog, path string) string {
	return linesHolding(linesHolding(logs.String(), roundTripLossLine), "path="+path)
}

// requireLossLines fails unless the loss lines logged under path name exactly each of losses, the
// writer and shape of one line each, with cause.
func requireLossLines(t *testing.T, logs *storetest.LockedLog, path, cause string, losses ...string) {
	t.Helper()
	lines := roundTripLossLines(logs, path)
	if got := strings.Count(lines, roundTripLossLine); got != len(losses) {
		t.Fatalf("%d loss lines with path=%s, want %d:\n%s", got, path, len(losses), logs.String())
	}
	for _, loss := range losses {
		if !strings.Contains(linesHolding(lines, loss), "cause="+cause) {
			t.Fatalf("no loss line with path=%s, %s and cause=%s:\n%s", path, loss, cause, lines)
		}
	}
}

// requireStored fails unless the latest version stores markdown, its parse is written where written
// is not nil (the tree the write wrote, for a row whose writers read back), and the room holds the
// stored version's tree and renders its bytes.
func requireStored(t *testing.T, service *Service, artifactID, markdown string, written *pmdoc.Node) {
	t.Helper()
	stored := latestVersionMarkdown(t, service, artifactID)
	if stored != markdown {
		t.Fatalf("the latest version stores %q, want %q", stored, markdown)
	}
	back, err := pmdoc.ParseRendering(stored)
	if err != nil {
		t.Fatalf("the stored version does not read: %v", err)
	}
	if written != nil && !back.Equal(written) {
		got, _ := back.JSON()
		want, _ := written.JSON()
		t.Fatalf("the stored version reads as %s, want the tree written, %s", got, want)
	}
	room := pmdoc.StripAnchorMarks(liveTree(t, service, artifactID))
	if !room.Equal(back) {
		got, _ := room.JSON()
		want, _ := back.JSON()
		t.Fatalf("the room holds %s, want the stored version's tree, %s", got, want)
	}
	if roomMarkdown, err := pmdoc.Render(room); err != nil || roomMarkdown != stored {
		t.Fatalf("the room renders %q, %v, want the stored %q", roomMarkdown, err, stored)
	}
}

// parsed is markdown as the write parse reads it.
func parsed(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("ParseForWrite(%q): %v", markdown, err)
	}
	return tree
}

// seedRoom seeds artifactID's room with markdown and settles it, then writes tree into the room as
// a browser does, unsettled.
func seedRoom(t *testing.T, service *Service, artifactID, markdown string, tree *pmdoc.Node) {
	t.Helper()
	seedServiceText(t, service, artifactID, markdown)
	settleBrowserWrite(t, service, artifactID)
	if tree != nil {
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
		waitForLandedAppends(t, service, artifactID)
	}
}

// snapshot writes the room's version as an edit route does after its write, in one transaction.
func snapshot(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, artifactID, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("snapshot the document: %v", err)
	}
}

func TestTheRenderersWritersRoundTripOnEveryWritePath(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}

	t.Run("a seed upload", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		var answer string
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			answer, err = service.SeedText(ctx, artifactID, roundTripSpells, alice)
			return err
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if answer != roundTripSpellsStored {
			t.Fatalf("the seed answers %q, want %q", answer, roundTripSpellsStored)
		}
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpellsStored, parsed(t, roundTripSpells))
		requireLossLines(t, logs, "seed", "")
	})

	t.Run("a replacement upload", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		var answer string
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			answer, err = service.ReplaceText(ctx, artifactID, roundTripSpells, alice, nil)
			return err
		}); err != nil {
			t.Fatalf("replace: %v", err)
		}
		if answer != roundTripSpellsStored {
			t.Fatalf("the replacement answers %q, want %q", answer, roundTripSpellsStored)
		}
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpellsStored, parsed(t, roundTripSpells))
		requireLossLines(t, logs, "replace", "")
	})

	t.Run("an insert over the unsettled room", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
		var outcome EditOutcome
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			if outcome, err = service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}}, alice, nil); err != nil {
				return err
			}
			_, err = service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}); err != nil {
			t.Fatalf("insert: %v", err)
		}
		requireStored(t, service, artifactID, roundTripSpelledRoom+"\nInserted.\n", nil)
		token, err := service.currentToken(context.Background(), artifactID)
		if err != nil || outcome.Token != token {
			t.Fatalf("the insert answers the token %q, want the room's %q (%v)", outcome.Token, token, err)
		}
		if !strings.Contains(outcome.Written, "\\~~~") || strings.Contains(outcome.Written, "\n~~~\nb`") {
			t.Fatalf("the insert reads back %q, want the nearest spelling", outcome.Written)
		}
		requireLossLines(t, logs, "edit", "nearest-spelling", roundTripLosses...)
	})

	t.Run("an inline replace whose text holds a fence line", func(t *testing.T) {
		t.Parallel()
		for _, with := range []string{"x <!--\n~~~\n-->", "`a\n~~~\nb`"} {
			service, artifactID, _ := roundTripService(t)
			seedRoom(t, service, artifactID, "Start here.\n", nil)
			if err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "here", With: with}}, alice, nil); err != nil {
					return err
				}
				_, err := service.SnapshotVersion(ctx, artifactID, alice)
				return err
			}); err != nil {
				t.Fatalf("replace with %q: %v", with, err)
			}
			requireStored(t, service, artifactID, latestVersionMarkdown(t, service, artifactID), nil)
			if stored := latestVersionMarkdown(t, service, artifactID); strings.Contains(stored, "\n~~~\n") {
				t.Fatalf("the replace with %q stored %q, a line ~~~ that opens a fence", with, stored)
			}
		}
	})

	// The line a hard break opens is written four columns in, so HTML that the delete brings to
	// its start stays inline HTML: the tree reads back as written, and nothing is lost.
	t.Run("an inline delete that brings an HTML tag to the line a hard break opens", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "lead"}, {Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(false)}}}, {Type: "text", Text: "x "},
			{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<div>")}}}, {Type: "text", Text: " tail"},
		}}}})
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete", Find: "x "}}, alice, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}); err != nil {
			t.Fatalf("delete: %v", err)
		}
		requireStored(t, service, artifactID, "lead\\\n    <div> tail\n", nil)
		requireLossLines(t, logs, "edit", "")
	})

	t.Run("a suggestion accepted over the unsettled room", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "The quick brown fox\n", nil)
		spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
		if _, err := joinedMarkQuote(service, artifactID, spec, "brown", nil); err != nil {
			t.Fatal(err)
		}
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node { return withHTMLParagraph(tree, "~~~") })
		waitForLandedAppends(t, service, artifactID)
		if err := joinedAcceptSuggestion(service, artifactID, "s1", "red", alice); err != nil {
			t.Fatalf("accept: %v", err)
		}
		snapshot(t, service, artifactID)
		requireStored(t, service, artifactID, "The quick red fox\n\n\\~~~\n", nil)
		requireLossLines(t, logs, "suggestion", "nearest-spelling", "writer=html shape=not-one-construct")
	})

	t.Run("an ask block's write over the unsettled room", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedServiceText(t, service, artifactID, askFixture+"\nContext.\n")
		service.settleRoom(artifactID, 0)
		var askID string
		if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1 and block_id = 'decision'`, artifactID).Scan(&askID); err != nil {
			t.Fatalf("read the indexed ask: %v", err)
		}
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node { return withHTMLParagraph(tree, "~~~") })
		waitForLandedAppends(t, service, artifactID)
		answerDecision(t, service, artifactID, askID, alice)
		room := liveTree(t, service, artifactID)
		last := room.Children[len(room.Children)-1]
		if last.Type != "paragraph" || len(last.Children) != 1 || last.Children[0].Type != "text" || last.Children[0].Text != "~~~" {
			got, _ := last.JSON()
			t.Fatalf("the room's last block is %s after the ask's write, want the HTML value's nearest spelling, its text", got)
		}
		requireLossLines(t, logs, "ask-block", "nearest-spelling", "writer=html shape=not-one-construct")
	})

	t.Run("a browser's write settled", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpelledRoom, nil)
		requireLossLines(t, logs, "settlement-repair", "nearest-spelling", roundTripLosses...)
	})

	t.Run("a peer's edit during settlement", func(t *testing.T) {
		t.Parallel()
		lossyEdit := func(text string) func(*pmdoc.Node) *pmdoc.Node {
			return func(tree *pmdoc.Node) *pmdoc.Node { return withHTMLParagraph(tree, text) }
		}
		t.Run("after the reconciliation", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
			service.afterSettleReconcile = func(room string) {
				if room == artifactID {
					service.afterSettleReconcile = nil
					editAsPeer(t, service, artifactID, lossyEdit("~~~~"))
				}
			}
			settleBrowserWrite(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			requireStored(t, service, artifactID, roundTripSpelledRoom+"\n\\~~~~\n", nil)
			if lines := roundTripLossLines(logs, "settlement-repair"); !strings.Contains(lines, "writer=html") {
				t.Fatalf("no repair line for the peer's HTML value:\n%s", logs.String())
			}
		})
		// A peer's edit lands on every read after the first, so each repair's following read holds a
		// new loss; one landing on the first read leaves the settlement superseded (treePoint) before
		// it repairs anything.
		t.Run("on every read after the first", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
			before := latestVersionMarkdown(t, service, artifactID)
			edits, reads := 0, 0
			service.afterSettleAuthorsTake = func(room string) {
				if room != artifactID {
					return
				}
				if reads++; reads > 1 && edits < 8 {
					edits++
					editAsPeer(t, service, artifactID, lossyEdit(strings.Repeat("~", 3+edits)))
				}
			}
			settleBrowserWrite(t, service, artifactID)
			service.afterSettleAuthorsTake = nil
			waitForLandedAppends(t, service, artifactID)
			if after := latestVersionMarkdown(t, service, artifactID); after != before {
				t.Fatalf("the settlement deferred and wrote the version %q", after)
			}
			var owed bool
			if err := service.store.Pool.QueryRow(context.Background(), `select exists(select 1 from doc_settlements_pending where artifact_id = $1)`, artifactID).Scan(&owed); err != nil || !owed {
				t.Fatalf("the document owes a settlement = %v, %v, want it still owed", owed, err)
			}
			if lines := roundTripLossLines(logs, "settlement-repair"); strings.Count(lines, roundTripLossLine) == 0 {
				t.Fatalf("no repair line for the committed repairs:\n%s", logs.String())
			}
		})
	})

	// The bound rows: each document sits within a few bytes of pmdoc.MaxDocumentBytes. plain(n) is
	// n bytes of paragraphs that every build writes as they are, each ending in a blank line; an
	// upload's own bytes stay within the bound by references (referenced), each usage of which every
	// build writes inline, longer than the upload sends it.
	t.Run("the byte bound", func(t *testing.T) {
		t.Parallel()
		plain := func(n int) string {
			line := strings.Repeat("filler ", 13) + "end"
			paragraphs := n / (len(line) + 2)
			return strings.Repeat(line+"\n\n", paragraphs-1) + line + strings.Repeat("x", n%(len(line)+2)) + "\n\n"
		}
		target := "https://u.test/" + strings.Repeat("a", 45)
		const usages = 40
		referenced := struct{ sent, written string }{
			sent:    "[r]: " + target + "\n\n" + strings.Repeat("[x][r]\n\n", usages),
			written: strings.Repeat("[x]("+target+")\n\n", usages),
		}
		titled := func(title string) string { return "see [x](https://u.test \"" + title + "\")\n" }
		breaks := strings.Repeat("a\n\n", 200) + "b"
		spelledBreaks := strings.Repeat("a\n&#10;", 200) + "b"
		spacedBreaks := strings.Repeat("a  ", 200) + "b"
		t.Run("an upload of a title of many line breaks", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", nil)
			filler := plain(pmdoc.MaxDocumentBytes - 2 - len(referenced.written) - len(titled(breaks)))
			upload := referenced.sent + filler + titled(spelledBreaks)
			if len(upload) > pmdoc.MaxDocumentBytes || len(referenced.written+filler+titled(spelledBreaks)) <= pmdoc.MaxDocumentBytes {
				t.Fatalf("the upload is %d bytes, want it within the bound and its faithful spelling past it", len(upload))
			}
			var answer string
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				answer, err = service.ReplaceText(ctx, artifactID, upload, alice, nil)
				return err
			}); err != nil {
				t.Fatalf("replace: %v", err)
			}
			want := referenced.written + filler + titled(spacedBreaks)
			if answer != want {
				t.Fatalf("the upload answers %d bytes ending %q, want %d bytes, the title's line breaks spaces", len(answer), answer[max(0, len(answer)-80):], len(want))
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, want, nil)
			requireLossLines(t, logs, "replace", "bound", "writer=title shape=line-break")
		})
		t.Run("a browser's edit of a title of many line breaks", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			filler := plain(pmdoc.MaxDocumentBytes - 2 - len(titled(breaks)))
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, filler+titled(spelledBreaks)))
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, filler+titled(spacedBreaks), nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=title shape=line-break")
		})
		t.Run("a seed at the limit holding a title of many line breaks", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			filler := plain(pmdoc.MaxDocumentBytes - 1 - len(referenced.written) - len(titled(breaks)))
			seed := referenced.sent + filler + titled(spelledBreaks)
			if len(seed) > pmdoc.MaxDocumentBytes || len(referenced.written+filler+titled(spelledBreaks)) <= pmdoc.MaxDocumentBytes {
				t.Fatalf("the seed is %d bytes, want it within the bound and its faithful spelling past it", len(seed))
			}
			var answer string
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				answer, err = service.SeedText(ctx, artifactID, seed, alice)
				return err
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			want := referenced.written + filler + titled(spacedBreaks)
			if answer != want {
				t.Fatalf("the seed answers %d bytes, want %d, the title's line breaks spaces", len(answer), len(want))
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, want, nil)
			requireLossLines(t, logs, "seed", "bound", "writer=title shape=line-break")
		})
		t.Run("the shortest spelling of mixed line feeds fits", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			markdown := plain(pmdoc.MaxDocumentBytes-2-len(titled(spelledBreaks))) + titled(spelledBreaks)
			if every := strings.ReplaceAll(markdown, "a\n&#10;", "a&#10;&#10;"); len(every) <= pmdoc.MaxDocumentBytes {
				t.Fatalf("every line feed a reference writes %d bytes, want past the bound", len(every))
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SeedText(ctx, artifactID, markdown, alice)
				return err
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, markdown, parsed(t, markdown))
			requireLossLines(t, logs, "seed", "")
		})
		t.Run("the shortest delimiter fits", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			spelled := "see [x](https://u.test 'a\"\n&#10;b')\n"
			markdown := plain(pmdoc.MaxDocumentBytes-len(spelled)) + spelled
			if len(markdown) != pmdoc.MaxDocumentBytes {
				t.Fatalf("the document is %d bytes, want exactly the bound", len(markdown))
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SeedText(ctx, artifactID, markdown, alice)
				return err
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, markdown, parsed(t, markdown))
			requireLossLines(t, logs, "seed", "")
		})
		t.Run("front matter x", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			filler := strings.TrimSuffix(plain(pmdoc.MaxDocumentBytes-len("x\n\n")-3), "\n")
			tree := parsed(t, filler)
			tree.Children = append([]*pmdoc.Node{{Type: "frontmatter", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}}}, tree.Children...)
			seedRoom(t, service, artifactID, "Start.\n", tree)
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, "x\n\n"+filler, nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=frontmatter shape=paragraph-text")
		})
		t.Run("the rule loses more than the fewest", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			spelled := titled("a\n&#10;b\n&#10;c\n&#10;d")
			filler := plain(pmdoc.MaxDocumentBytes + 1 - len(spelled))
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, filler+spelled))
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, filler+titled("a  b  c  d"), nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=title shape=line-break")
		})
		t.Run("the rule walks from the document's end", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			code := "```a&#10;b\nx\n```\n\n"
			spelled := titled("a\n&#10;b")
			filler := plain(pmdoc.MaxDocumentBytes + 3 - len(code) - len(spelled))
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, code+filler+spelled))
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, code+filler+titled("a  b"), nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=title shape=line-break")
		})
		t.Run("the shrink rule", func(t *testing.T) {
			t.Parallel()
			service, artifactID, _ := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, plain(pmdoc.MaxDocumentBytes+64)+titled("a\n&#10;b")))
			settleBrowserWrite(t, service, artifactID)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "see", With: "so"}}, alice, nil)
				return err
			}); err != nil {
				t.Fatalf("an edit leaving the document no longer: %v", err)
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Grows.\n"}}, alice, nil)
				return err
			}); !errors.Is(err, ErrDocumentTooLarge) {
				t.Fatalf("an edit growing the document = %v, want 413", err)
			}
		})
		t.Run("byte for byte at the bound", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			tail := "```a\tb\nx\n```\n\n" + titled("a\nb")
			markdown := plain(pmdoc.MaxDocumentBytes-len(tail)) + tail
			if len(markdown) != pmdoc.MaxDocumentBytes {
				t.Fatalf("the upload is %d bytes, want exactly the bound", len(markdown))
			}
			seedRoom(t, service, artifactID, "Start.\n", nil)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ReplaceText(ctx, artifactID, markdown, alice, nil)
				return err
			}); err != nil {
				t.Fatalf("replace: %v", err)
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, markdown, parsed(t, markdown))
			if lines := linesHolding(logs.String(), roundTripLossLine); lines != "" {
				t.Fatalf("an upload whose writers read back logged a loss:\n%s", lines)
			}
		})
	})

	// The decode-cap rows hold a history within a few structs of maxUpdateItems each, and run alone:
	// such a history peaked at 535 MiB resident (TestAnUploadPastTheDecodeCapRebuildsTheDocument).
	t.Run("the decode cap", func(t *testing.T) {
		htmlLosses := slices.Repeat([]string{"writer=html shape=not-one-construct"}, nearCapHTML)
		for _, open := range []bool{false, true} {
			name := "no room open"
			if open {
				name = "a room open"
			}
			t.Run("an insert whose spelling would pass the cap, "+name, func(t *testing.T) {
				service, artifactID, logs := roundTripService(t)
				inserted := parsed(t, "Inserted.\n").Children[0]
				written := nearCapHistory(t, service, artifactID, insertRoom(t, inserted))
				if open {
					liveTree(t, service, artifactID)
				}
				head := historyHeadOf(t, service, artifactID)
				var outcome EditOutcome
				if err := joinedWrite(service, func(ctx context.Context) (err error) {
					if outcome, err = service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}}, alice, nil); err != nil {
						return err
					}
					_, err = service.SnapshotVersion(ctx, artifactID, alice)
					return err
				}); err != nil {
					t.Fatalf("insert: %v", err)
				}
				written.Children = append(written.Children, inserted)
				want, err := pmdoc.Render(written)
				if err != nil {
					t.Fatal(err)
				}
				if stored := latestVersionMarkdown(t, service, artifactID); stored != want {
					t.Fatalf("the version stores %q, want the written tree's rendering %q", stored, want)
				}
				room := liveTree(t, service, artifactID)
				if !holdsHTML(room, "~~~") || !holdsHTML(nearCapStoredTree(t, service, artifactID), "~~~") {
					t.Fatal("the room or the history lost the written HTML value")
				}
				if markdown, _, err := renderTreeWithOffsets(room); err != nil || markdown != want {
					t.Fatalf("the room renders %q, %v, want the stored bytes", markdown, err)
				}
				if token, err := service.currentToken(context.Background(), artifactID); err != nil || outcome.Token != token {
					t.Fatalf("the insert answers the token %q, want the room's %q (%v)", outcome.Token, token, err)
				}
				requireLossLines(t, logs, "edit", "decode-cap", htmlLosses...)
				versions := versionNumber(t, service, artifactID)
				settleBrowserWrite(t, service, artifactID)
				if after := versionNumber(t, service, artifactID); after != versions {
					t.Fatalf("the next settlement wrote version %d, want none past %d", after, versions)
				}
				requireHistoryKept(t, service, artifactID, head)
			})
		}
		t.Run("a settlement at the cap", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			written := nearCapHistory(t, service, artifactID, nil)
			want, err := pmdoc.Render(written)
			if err != nil {
				t.Fatal(err)
			}
			head := historyHeadOf(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			if stored := latestVersionMarkdown(t, service, artifactID); stored != want {
				t.Fatalf("the settlement versions %q, want the read's nearest spelling %q", stored, want)
			}
			if !holdsHTML(liveTree(t, service, artifactID), "~~~") {
				t.Fatal("the room lost the written HTML value")
			}
			requireLossLines(t, logs, "settlement", "decode-cap", htmlLosses...)
			versions := versionNumber(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			if after := versionNumber(t, service, artifactID); after != versions {
				t.Fatalf("the next settlement wrote version %d, want none past %d", after, versions)
			}
			requireHistoryKept(t, service, artifactID, head)
		})
		t.Run("a settlement whose estimate passes the cap and whose repair fits", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			deletedText(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			if holdsHTML(liveTree(t, service, artifactID), "~~~") {
				t.Fatal("the room still holds the HTML value, want it repaired")
			}
			if lines := linesHolding(logs.String(), "cause=decode-cap"); lines != "" {
				t.Fatalf("a repair that fits logged the decode cap:\n%s", lines)
			}
			requireLossLines(t, logs, "settlement-repair", "nearest-spelling", "writer=html shape=not-one-construct")
			nearCapStoredTree(t, service, artifactID)
		})
		t.Run("past the cap as written", func(t *testing.T) {
			service, artifactID, _ := roundTripService(t)
			nearCapHistory(t, service, artifactID, nil)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: strings.Repeat("New paragraph.\n\n", 64)}}, alice, nil)
				return err
			}); !errors.Is(err, ErrDocumentTooLarge) {
				t.Fatalf("an edit past the cap as written = %v, want 413", err)
			}
			nearCapStoredTree(t, service, artifactID)
		})
	})
}

// nearCapHTML is how many paragraphs, each the text x and an HTML value `~~~`, the last tree of a
// history nearCapHistory builds holds: each one's spelling rewrites its paragraph, so the rewrite of
// them all adds that many structs or more. The value follows text so that the release before reads
// it back inside its own paragraph: an API write beside it is then judged as that release judges
// it, and taken. Alone in its paragraph, `~~~` would open a fence there, and that release refuses
// every write that changes the blocks after it.
const nearCapHTML = 20

// nearCapHistory stores a history of artifactID whose state holds maxUpdateItems structs less what
// room answers for its last tree (none for a nil room). It is built as
// TestAnUploadPastTheDecodeCapRebuildsTheDocument builds one - versions of letter paragraphs each
// written over the last in a scratch document (pmdoc.Update), stored as one update - with a last
// tree of nearCapHTML paragraphs each the text x and an HTML value `~~~`, then a paragraph, a
// paragraph of padding text, and filler paragraphs and the deletions of characters of the padding
// that bring the state to the count, one struct at a time at the end. It returns that last tree.
func nearCapHistory(t *testing.T, service *Service, artifactID string, room func(last *pmdoc.Node) int) *pmdoc.Node {
	t.Helper()
	write := func(doc *crdt.Doc, tree *pmdoc.Node) { writeTreeInto(t, doc, tree) }
	var fixed []*pmdoc.Node
	for range nearCapHTML {
		fixed = append(fixed, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}, htmlNode("~~~")}})
	}
	fixed = append(fixed, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}})
	padding := []byte("p" + strings.Repeat("abcdefghij", 10))
	kept := slices.Repeat([]bool{true}, len(padding))
	paddingNode := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text"}}}
	var fillers []*pmdoc.Node
	last := func(fillerCount int) *pmdoc.Node {
		var text strings.Builder
		for index, char := range padding {
			if kept[index] {
				text.WriteByte(char)
			}
		}
		paddingNode.Children[0].Text = text.String()
		for len(fillers) < fillerCount {
			fillers = append(fillers, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "f"}}})
		}
		tree := &pmdoc.Node{Type: "doc", Children: append(append(slices.Clone(fixed), paddingNode), fillers[:fillerCount]...)}
		pmdoc.EnsureBlockIDs(tree)
		return tree
	}
	target := maxUpdateItems
	if room != nil {
		target -= room(last(0))
	}

	writer := crdt.New(crdt.WithClientID(7))
	version := func(index int) *pmdoc.Node {
		return parsed(t, strings.Repeat(string(rune('a'+index%26))+"\n\n", 4096))
	}
	write(writer, version(0))
	first := writer.StructCount()
	write(writer, version(1))
	added := writer.StructCount() - first
	for index := 2; writer.StructCount()+2*added < target; index++ {
		write(writer, version(index))
	}
	fillerCount := 0
	write(writer, last(fillerCount))
	for per := 0; ; {
		gap := target - writer.StructCount()
		if per > 0 && gap < 2*per+8 {
			break
		}
		step := 1
		if per > 0 {
			step = (gap - per - 8) / per
		}
		before := writer.StructCount()
		fillerCount += step
		write(writer, last(fillerCount))
		if per == 0 {
			per = writer.StructCount() - before
		}
	}
	interior := 1
	for steps := 0; writer.StructCount() < target; steps++ {
		if steps == 32 {
			t.Fatalf("the history holds %d structs after %d deletions, want %d", writer.StructCount(), steps, target)
		}
		if target-writer.StructCount() >= 2 {
			kept[interior] = false
			interior += 2
		} else {
			kept[len(kept)-1] = false
		}
		write(writer, last(fillerCount))
	}
	if count := writer.StructCount(); count != target {
		t.Fatalf("the history holds %d structs, want %d", count, target)
	}
	tree := last(fillerCount)
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	writer = nil
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, stored, nil); err != nil {
		t.Fatalf("the history does not decode: %v", err)
	}
	if count := replay.StructCount(); count != target {
		t.Fatalf("the history replays as %d structs, want the %d it was written with", count, target)
	}
	replay = nil
	appendUpdates(t, NewPgVersioned(service.store), artifactID, stored)
	return tree
}

// writeTreeInto writes tree into doc's document fragment in one transaction (pmdoc.Update).
func writeTreeInto(t *testing.T, doc *crdt.Doc, tree *pmdoc.Node) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write a tree: %v", err)
	}
}

// insertRoom is the room nearCapHistory leaves for an insert of inserted after its last tree: the
// structs a write of that tree with inserted after it adds, and half of nearCapHTML more, so the
// insert as written fits and its spelling's rewrite of every HTML value too does not.
func insertRoom(t *testing.T, inserted *pmdoc.Node) func(*pmdoc.Node) int {
	return func(last *pmdoc.Node) int {
		pmdoc.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{inserted}})
		scratch := crdt.New()
		writeTreeInto(t, scratch, last)
		before := scratch.StructCount()
		writeTreeInto(t, scratch, &pmdoc.Node{Type: "doc", Children: append(slices.Clone(last.Children), inserted)})
		return scratch.StructCount() - before + nearCapHTML/2
	}
}

// deletedText stores a history of artifactID whose clock sum passes maxUpdateItems through long
// text written and deleted, while its structs stay far under it, its tree holding an HTML value
// `~~~` before a paragraph, each block with its id.
func deletedText(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	long := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("long ", maxUpdateItems/5+1024)}}}}}
	pmdoc.EnsureBlockIDs(long)
	storeTrees(t, service, artifactID, long, htmlBeforeAParagraph())
}

// storeTrees stores a history of artifactID that writes each of trees in turn in a scratch document
// of client 7, as one update.
func storeTrees(t *testing.T, service *Service, artifactID string, trees ...*pmdoc.Node) {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	for _, tree := range trees {
		writeTreeInto(t, writer, tree)
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
}

// htmlNode is an inline HTML node of value.
func htmlNode(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

// htmlBeforeAParagraph is a tree holding an HTML value `~~~` before a paragraph, with block ids.
func htmlBeforeAParagraph() *pmdoc.Node {
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{htmlNode("~~~")}},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}},
	}}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

// withHTMLParagraph is tree with a paragraph holding an HTML node of value after its blocks, given
// a block id as a browser's editor gives each block it adds.
func withHTMLParagraph(tree *pmdoc.Node, value string) *pmdoc.Node {
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{htmlNode(value)}})
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

// holdsHTML reports whether tree holds an HTML node of value.
func holdsHTML(tree *pmdoc.Node, value string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		html, ok := node.Attrs.Core.(pmdoc.HTMLAttrs)
		held = node.Type == "html" && ok && html.Value.Value() == value
		return !held
	})
	return held
}

// nearCapStoredTree is the stored history's tree, read in newDocumentCopy, which fails unless it
// decodes.
func nearCapStoredTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	loaded, err := NewPgVersioned(service.store).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("the stored history does not decode: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// historyHead is the lowest stored update version of a document and the count of its retired
// clients, which a rebuild would replace and add to.
type historyHead struct{ first, retired int }

func historyHeadOf(t *testing.T, service *Service, artifactID string) historyHead {
	t.Helper()
	var head historyHead
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(min(version), 0), (select count(*) from doc_retired_clients where artifact_id = $1)
		from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head.first, &head.retired); err != nil {
		t.Fatalf("read the stored history's head: %v", err)
	}
	return head
}

// requireHistoryKept fails unless artifactID's stored history was neither replaced nor given a
// retired client since head, and it decodes.
func requireHistoryKept(t *testing.T, service *Service, artifactID string, head historyHead) {
	t.Helper()
	if now := historyHeadOf(t, service, artifactID); now != head {
		t.Fatalf("the stored history's head is %+v, was %+v: it was rebuilt", now, head)
	}
	nearCapStoredTree(t, service, artifactID)
}

func versionNumber(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var number int
	if err := service.store.Pool.QueryRow(context.Background(), `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version's number: %v", err)
	}
	return number
}

// TestEveryWriteOfALiveTreeSpellsIt is the inventory of every write's spelling: every pmdoc.Update, UpdateDocument and
// UpdateHolding call in this package's non-test files writes a tree that came from a write's
// spelling (spellWrite, pmdoc.Form.Spell, pmdoc.Spell, or a function of this package that calls
// one), or is a function a table below names with the reason it may write the tree it does.
func TestEveryWriteOfALiveTreeSpellsIt(t *testing.T) {
	t.Parallel()
	exempt := map[string]string{
		"rebuildUpload": "an upload's rebuild writes as a fresh history the fork's own tree, which the upload's callback wrote spelled (ReplaceText)",
	}
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	var decls []*ast.FuncDecl
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, path, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[fn.Name.Name] = append(funcs[fn.Name.Name], fn)
				decls = append(decls, fn)
			}
		}
	}
	callee := func(call *ast.CallExpr) string {
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			return fun.Name
		case *ast.SelectorExpr:
			return fun.Sel.Name
		}
		return ""
	}
	calls := func(fn *ast.FuncDecl, visit func(*ast.CallExpr)) {
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				visit(call)
			}
			return true
		})
	}
	// spells is every function of the package that spells a tree: one that calls Spell or
	// spellWrite, or calls one that does.
	spells := map[string]bool{"spellWrite": true, "Spell": true}
	for changed := true; changed; {
		changed = false
		for _, fn := range decls {
			if spells[fn.Name.Name] {
				continue
			}
			calls(fn, func(call *ast.CallExpr) {
				if spells[callee(call)] && !spells[fn.Name.Name] {
					spells[fn.Name.Name], changed = true, true
				}
			})
		}
	}
	var spelled func(fn *ast.FuncDecl, expr ast.Expr, depth int) bool
	param := func(fn *ast.FuncDecl, name string) int {
		index := 0
		for _, field := range fn.Type.Params.List {
			for _, ident := range field.Names {
				if ident.Name == name {
					return index
				}
				index++
			}
		}
		return -1
	}
	spelled = func(fn *ast.FuncDecl, expr ast.Expr, depth int) bool {
		if depth > 8 {
			return false
		}
		switch current := expr.(type) {
		case *ast.CallExpr:
			// A tree validated for its write (pmdoc.ValidateDocument) is the tree it validated.
			if callee(current) == "ValidateDocument" && len(current.Args) > 0 {
				return spelled(fn, current.Args[0], depth+1)
			}
			return spells[callee(current)]
		case *ast.SelectorExpr:
			return spelled(fn, current.X, depth+1)
		case *ast.Ident:
			if at := param(fn, current.Name); at >= 0 {
				callers := 0
				ok := true
				for _, caller := range decls {
					calls(caller, func(call *ast.CallExpr) {
						if callee(call) != fn.Name.Name || at >= len(call.Args) {
							return
						}
						callers++
						if _, exempted := exempt[caller.Name.Name]; !exempted && !spelled(caller, call.Args[at], depth+1) {
							ok = false
						}
					})
				}
				return ok
			}
			found := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				assign, isAssign := node.(*ast.AssignStmt)
				if !isAssign || found {
					return !found
				}
				for index, lhs := range assign.Lhs {
					// A field a write sets (batchWrite.valid) is set on its holder's name.
					for selector, ok := lhs.(*ast.SelectorExpr); ok; selector, ok = lhs.(*ast.SelectorExpr) {
						lhs = selector.X
					}
					if ident, ok := lhs.(*ast.Ident); !ok || ident.Name != current.Name {
						continue
					}
					rhs := assign.Rhs[0]
					if len(assign.Rhs) == len(assign.Lhs) {
						rhs = assign.Rhs[index]
					}
					if spelled(fn, rhs, depth+1) {
						found = true
					}
				}
				return !found
			})
			return found
		}
		return false
	}
	writes := 0
	for _, fn := range decls {
		calls(fn, func(call *ast.CallExpr) {
			name := callee(call)
			if (name != "Update" && name != "UpdateDocument" && name != "UpdateHolding") || len(call.Args) < 3 {
				return
			}
			if _, ok := call.Fun.(*ast.SelectorExpr); !ok {
				return
			}
			writes++
			position := fset.Position(call.Pos())
			if _, exempted := exempt[fn.Name.Name]; exempted || strings.HasSuffix(fn.Name.Name, "ForTest") {
				return
			}
			if !spelled(fn, call.Args[2], 0) {
				t.Errorf("%s: %s writes a tree that came from no spelling (spellWrite)", position, fn.Name.Name)
			}
		})
	}
	if writes == 0 {
		t.Fatal("the inventory found no write of a live tree")
	}
}
