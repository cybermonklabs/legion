package docs

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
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
// tildes and holding a backtick, and a level-one heading holding a code span's line feed. Each is
// written at a rung its writer lists, so an upload stores it as it stands.
const roundTripSpells = "see [x](https://u.test \"a&#10;&#10;b\")\n\nsee [y](https://u.test \"a&#13;b\")\n\n```a&#10;b\nx\n```\n\n~~~\\~~a`b\nx\n~~~\n\n`c\nd`\n===\n"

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

// lossField is the value of key on a loss line (logLoss), "" where the line holds none.
func lossField(line, key string) string {
	_, value, found := strings.Cut(line, " "+key+"=")
	if !found {
		return ""
	}
	value, _, _ = strings.Cut(strings.TrimSuffix(value, "\n"), " ")
	return value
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
		held := linesHolding(lines, loss)
		if held == "" {
			t.Fatalf("no loss line with path=%s and %s:\n%s", path, loss, lines)
		}
		for line := range strings.Lines(held) {
			if got := lossField(line, "cause"); got != cause {
				t.Fatalf("a loss line with path=%s and %s names cause=%s, want cause=%s:\n%s", path, loss, got, cause, lines)
			}
		}
	}
}

// requireLossCauses fails unless the loss lines logged under path name each node once, and are,
// counted by their writer, shape and cause, want: a key `writer=W shape=S cause=C` for each.
func requireLossCauses(t *testing.T, logs *storetest.LockedLog, path string, want map[string]int) {
	t.Helper()
	lines := linesHolding(linesHolding(logs.String(), roundTripLossLine), "path="+path+" ")
	got := map[string]int{}
	blocks := map[string]bool{}
	for line := range strings.Lines(lines) {
		got["writer="+lossField(line, "writer")+" shape="+lossField(line, "shape")+" cause="+lossField(line, "cause")]++
		blocks[lossField(line, "block")] = true
	}
	if !maps.Equal(got, want) || len(blocks) != strings.Count(lines, roundTripLossLine) {
		t.Fatalf("the loss lines under path=%s are %v over %d blocks, want %v, one line a node:\n%s", path, got, len(blocks), want, lines)
	}
}

// requireBothCauses fails unless the loss lines logged under path are, and are only, one for each
// of a near-cap history's HTML values (nearCapHTML) with cause=decode-cap, and one for a title with
// cause=bound+decode-cap: the bound took the title's fallback for the store, and the decode cap
// left the room and the history the title as written.
func requireBothCauses(t *testing.T, logs *storetest.LockedLog, path string) {
	t.Helper()
	requireLossCauses(t, logs, path, map[string]int{
		"writer=html shape=not-one-construct cause=decode-cap": nearCapHTML,
		"writer=title shape=line-break cause=bound+decode-cap": 1,
	})
}

// requireNamedLossVersion fails unless the latest version of a near-cap room holding the link title
// title reads back as the room's tree with the losses the row names (withNamedLosses), is two bytes
// short of the byte bound, as the base's bytes of the room are, and the room and the stored history
// keep the title, and where html is set the HTML values, as written.
func requireNamedLossVersion(t *testing.T, service *Service, artifactID, title string, html bool) {
	t.Helper()
	room := pmdoc.StripAnchorMarks(liveTree(t, service, artifactID))
	stored := latestVersionMarkdown(t, service, artifactID)
	if back, err := pmdoc.ParseRendering(stored); err != nil || !back.Equal(heldAs(t, withNamedLosses(room))) {
		t.Fatalf("the version of %d bytes reads back otherwise than the room's tree with each HTML value its text and the title's line feeds spaces (%v); it ends %q", len(stored), err, stored[max(0, len(stored)-120):])
	}
	if len(stored) != pmdoc.MaxDocumentBytes-2 {
		t.Fatalf("the version stores %d bytes, want %d, within the bound", len(stored), pmdoc.MaxDocumentBytes-2)
	}
	for name, tree := range map[string]*pmdoc.Node{"room": room, "history": nearCapStoredTree(t, service, artifactID)} {
		if html && !holdsHTML(tree, "~~~") || !holdsTitle(tree, title) {
			t.Fatalf("the %s lost the written HTML value or title", name)
		}
	}
}

// requireStored fails unless the latest version stores markdown, its parse is written where written
// is not nil (the tree the write wrote, for a row whose writers read back), and the room holds the
// stored version's tree and renders its bytes, each block it holds unchanged at the stored
// version's spelling, as the room's next write starts it (pmdoc.Seeds).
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
	if seeds, err := pmdoc.StoredSeeds(stored); err == nil {
		seeds.Seed(room)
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

// roundTripGroups splits roundTripRows between top-level tests, each within one small Bazel target:
// the rows of the byte bound run a few to a test, and each row of the decode cap is a test of its
// own.
var roundTripGroups = rowGroups{
	"TestTheRenderersWritersRoundTripOnEveryWritePath": {
		"a seed upload",
		"a replacement upload",
		"an insert over the unsettled room",
		"an inline replace whose text holds a fence line",
		"an inline delete that brings an HTML tag to the line a hard break opens",
		"a suggestion accepted over the unsettled room",
		"an ask block's write over the unsettled room",
		"a browser's write settled",
		"a snapshot of the unsettled room",
		"a named-version of the unsettled room",
		"a peer's edit during settlement",
	},
	"TestTheRenderersWritersRoundTripTheShrinkRuleAtTheByteBound": {
		"the byte bound/the shrink rule",
		"the byte bound/front matter x",
	},
	"TestTheRenderersWritersRoundTripANamedVersionOfATitleAtTheByteBound": {
		"the byte bound/a named-version of a browser's title of many line breaks",
		"the byte bound/a browser's edit of a title of many line breaks",
		"the byte bound/a seed at the limit holding a title of many line breaks",
	},
	"TestTheRenderersWritersRoundTripASnapshotOfATitleAtTheByteBound": {
		"the byte bound/a snapshot of a browser's title of many line breaks",
		"the byte bound/an upload of a title of many line breaks",
		"the byte bound/byte for byte at the bound",
	},
	"TestTheRenderersWritersRoundTripTheShortestSpellingsAtTheByteBound": {
		"the byte bound/the shortest delimiter fits",
		"the byte bound/the rule walks from the document's end",
		"the byte bound/the shortest spelling of mixed line feeds fits",
	},
	"TestTheRenderersWritersRoundTripTheRulesLossesAtTheByteBound": {
		"the byte bound/the rule loses more than the fewest",
		"the byte bound/a browser's edit the fit brings within by writing a stepped title raw",
		"the byte bound/an upload spelled at no rung loses near the bound",
	},
	"TestTheRenderersWritersRoundTripAnInsertPastTheCapWithNoRoomOpen": {
		"the decode cap/an insert whose spelling would pass the cap, no room open",
	},
	"TestTheRenderersWritersRoundTripAnInsertPastTheCapWithARoomOpen": {
		"the decode cap/an insert whose spelling would pass the cap, a room open",
	},
	"TestTheRenderersWritersRoundTripAnInsertAtTheByteBoundPastTheCapWithNoRoomOpen": {
		"the decode cap/an insert at the byte bound whose spelling would pass the cap, no room open",
	},
	"TestTheRenderersWritersRoundTripAnInsertAtTheByteBoundPastTheCapWithARoomOpen": {
		"the decode cap/an insert at the byte bound whose spelling would pass the cap, a room open",
	},
	"TestTheRenderersWritersRoundTripAnHTMLFallbackThenASnapshotAtTheCap": {
		"the decode cap/an insert at the byte bound whose HTML value takes its fallback, then a snapshot",
	},
	"TestTheRenderersWritersRoundTripAnHTMLFallbackThenANamedVersionAtTheCap": {
		"the decode cap/an insert at the byte bound whose HTML value takes its fallback, then a named-version",
	},
	"TestTheRenderersWritersRoundTripATitleOnlyFallbackPastTheCap": {
		"the decode cap/an insert at the byte bound whose only shape is a title, its fallback past the cap",
	},
	"TestTheRenderersWritersRoundTripASettlementAtTheCap": {
		"the decode cap/a settlement at the cap",
		"the decode cap/a settlement whose history's clocks pass the cap and whose repair fits",
	},
	"TestTheRenderersWritersRoundTripASettlementAtTheCapPastTheByteBound": {
		"the decode cap/a settlement at the cap of a document past the byte bound",
	},
	"TestTheRenderersWritersRoundTripAnEditPastTheCapAsWritten": {
		"the decode cap/past the cap as written",
	},
}

func TestTheRenderersWritersRoundTripOnEveryWritePath(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

func TestTheRenderersWritersRoundTripTheShrinkRuleAtTheByteBound(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

func TestTheRenderersWritersRoundTripANamedVersionOfATitleAtTheByteBound(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

func TestTheRenderersWritersRoundTripASnapshotOfATitleAtTheByteBound(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

func TestTheRenderersWritersRoundTripTheShortestSpellingsAtTheByteBound(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

func TestTheRenderersWritersRoundTripTheRulesLossesAtTheByteBound(t *testing.T) {
	t.Parallel()
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnInsertPastTheCapWithNoRoomOpen(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnInsertPastTheCapWithARoomOpen(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnInsertAtTheByteBoundPastTheCapWithNoRoomOpen(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnInsertAtTheByteBoundPastTheCapWithARoomOpen(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnHTMLFallbackThenASnapshotAtTheCap(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnHTMLFallbackThenANamedVersionAtTheCap(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripATitleOnlyFallbackPastTheCap(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripASettlementAtTheCap(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripASettlementAtTheCapPastTheByteBound(t *testing.T) {
	roundTripRows(t)
}

//nolint:paralleltest // the decode-cap rows run alone (roundTripRows).
func TestTheRenderersWritersRoundTripAnEditPastTheCapAsWritten(t *testing.T) {
	roundTripRows(t)
}

// roundTripRows runs t's rows of roundTripGroups.
func roundTripRows(t *testing.T) {
	rows := roundTripGroups.runner(t)
	alice := model.Actor{Kind: "user", ID: "alice"}

	rows.run(t, "a seed upload", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		var written WrittenText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			written, err = WriteDocumentText(ctx, service, artifactID, roundTripSpells, alice, nil, true, nil)
			return err
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if written.Markdown != roundTripSpells {
			t.Fatalf("the seed answers %q, want %q", written.Markdown, roundTripSpells)
		}
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpells, parsed(t, roundTripSpells))
		requireLossLines(t, logs, "seed", "")
	})

	rows.run(t, "a replacement upload", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		var written WrittenText
		if err := joinedWrite(service, func(ctx context.Context) (err error) {
			written, err = WriteDocumentText(ctx, service, artifactID, roundTripSpells, alice, nil, false, nil)
			return err
		}); err != nil {
			t.Fatalf("replace: %v", err)
		}
		if written.Markdown != roundTripSpells {
			t.Fatalf("the replacement answers %q, want %q", written.Markdown, roundTripSpells)
		}
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpells, parsed(t, roundTripSpells))
		requireLossLines(t, logs, "replace", "")
	})

	rows.run(t, "an insert over the unsettled room", func(t *testing.T) {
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

	rows.run(t, "an inline replace whose text holds a fence line", func(t *testing.T) {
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
	rows.run(t, "an inline delete that brings an HTML tag to the line a hard break opens", func(t *testing.T) {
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

	rows.run(t, "a suggestion accepted over the unsettled room", func(t *testing.T) {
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

	rows.run(t, "an ask block's write over the unsettled room", func(t *testing.T) {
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

	rows.run(t, "a browser's write settled", func(t *testing.T) {
		t.Parallel()
		service, artifactID, logs := roundTripService(t)
		seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
		settleBrowserWrite(t, service, artifactID)
		requireStored(t, service, artifactID, roundTripSpelledRoom, nil)
		requireLossLines(t, logs, "settlement-repair", "nearest-spelling", roundTripLosses...)
	})

	// The version writes that take the room as it stands, with no write of their transaction: each
	// logs what it stores otherwise than as written under its own path.
	versionWrites := []struct {
		path  string
		write func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"snapshot", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}},
		{"named-version", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named.", alice)
			return err
		}},
	}

	// A version of a room no settlement has repaired yet stores the room's shapes no markdown spells
	// in their nearest spelling.
	for _, version := range versionWrites {
		rows.run(t, "a "+version.path+" of the unsettled room", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
			if err := joinedWrite(service, func(ctx context.Context) error { return version.write(ctx, service, artifactID) }); err != nil {
				t.Fatalf("%s: %v", version.path, err)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != roundTripSpelledRoom {
				t.Fatalf("the %s stores %q, want the room's nearest spelling %q", version.path, stored, roundTripSpelledRoom)
			}
			requireLossLines(t, logs, version.path, "nearest-spelling", roundTripLosses...)
		})
	}

	rows.run(t, "a peer's edit during settlement", func(t *testing.T) {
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
	rows.within(t, "the byte bound", func(t *testing.T, rows rowRunner) {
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
		rows.run(t, "an upload of a title of many line breaks", func(t *testing.T) {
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
				answer, err = markdownOf(service.ReplaceText(ctx, artifactID, upload, alice, nil))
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
		rows.run(t, "a browser's edit of a title of many line breaks", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			filler := plain(pmdoc.MaxDocumentBytes - 2 - len(titled(breaks)))
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, filler+titled(spelledBreaks)))
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, filler+titled(spacedBreaks), nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=title shape=line-break")
		})
		// A version of the room the browser left, which no settlement has repaired, stores it within
		// the bound as the settlement would, the room as written.
		for _, version := range versionWrites {
			rows.run(t, "a "+version.path+" of a browser's title of many line breaks", func(t *testing.T) {
				t.Parallel()
				service, artifactID, logs := roundTripService(t)
				filler := plain(pmdoc.MaxDocumentBytes - 2 - len(titled(breaks)))
				seedRoom(t, service, artifactID, "Start.\n", parsed(t, filler+titled(spelledBreaks)))
				if err := joinedWrite(service, func(ctx context.Context) error { return version.write(ctx, service, artifactID) }); err != nil {
					t.Fatalf("%s: %v", version.path, err)
				}
				if stored, want := latestVersionMarkdown(t, service, artifactID), filler+titled(spacedBreaks); stored != want {
					t.Fatalf("the %s stores %d bytes, want %d, the title's line breaks spaces", version.path, len(stored), len(want))
				}
				if !holdsTitle(liveTree(t, service, artifactID), strings.Repeat("a\n\n", 200)+"b") {
					t.Fatal("the room lost the written title, want it as the browser wrote it")
				}
				requireLossLines(t, logs, version.path, "bound", "writer=title shape=line-break")
			})
		}
		rows.run(t, "a seed at the limit holding a title of many line breaks", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			filler := plain(pmdoc.MaxDocumentBytes - 1 - len(referenced.written) - len(titled(breaks)))
			seed := referenced.sent + filler + titled(spelledBreaks)
			if len(seed) > pmdoc.MaxDocumentBytes || len(referenced.written+filler+titled(spelledBreaks)) <= pmdoc.MaxDocumentBytes {
				t.Fatalf("the seed is %d bytes, want it within the bound and its faithful spelling past it", len(seed))
			}
			var answer string
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				answer, err = markdownOf(service.SeedText(ctx, artifactID, seed, alice))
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
		rows.run(t, "the shortest spelling of mixed line feeds fits", func(t *testing.T) {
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
		rows.run(t, "the shortest delimiter fits", func(t *testing.T) {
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
		// A browser's edit whose titles a reading stepped to their references beside a code span,
		// though each reads back raw once that code span stands at its own rung, after a title
		// holding a blank line, which this build writes with a reference and the base writes raw,
		// four bytes shorter. The render with no bound, which reads back as written too, passes the
		// bound by three bytes while the base's bytes are within it, so an upload of the same tree,
		// which like the room holds no seed of a parse, is spelled within the bound (seedInForm):
		// the fit writes the last stepped title raw again, which loses nothing. The settlement
		// versions that spelling, the bytes the upload stores.
		rows.run(t, "a browser's edit the fit brings within by writing a stepped title raw", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			stepped := titled("a\n&#10;b") + "\n" + strings.Repeat("` &\n`` ` [x](https://u.test \"a\nb\")\n\n", 10)
			// seedless is markdown's tree as a room holds it once written, with no seed of a parse.
			seedless := func(markdown string) *pmdoc.Node {
				scratch := crdt.New()
				writeTreeInto(t, scratch, parsed(t, markdown))
				fragment := scratch.GetXmlFragment(fragmentName)
				var tree *pmdoc.Node
				if err := scratch.TransactE(func(txn *crdt.Transaction) (err error) {
					tree, err = treeOfTransaction(txn, fragment)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return tree
			}
			render := func(tree *pmdoc.Node) int {
				markdown, _, err := pmdoc.RenderWithBlockOffsets(tree)
				if err != nil {
					t.Fatal(err)
				}
				return len(markdown)
			}
			filler := pmdoc.MaxDocumentBytes / 2
			filler += pmdoc.MaxDocumentBytes + 3 - render(seedless(plain(filler)+stepped))
			tree := seedless(plain(filler) + stepped)
			if got := render(tree); got != pmdoc.MaxDocumentBytes+3 {
				t.Fatalf("the render with no bound is %d bytes, want three past the bound", got)
			}
			if base, err := pmdoc.BaseBytes(tree); err != nil || len(base) > pmdoc.MaxDocumentBytes {
				t.Fatalf("the base's bytes are %d, %v: want them within the bound", len(base), err)
			}
			spelling, err := pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes).Spell(tree)
			if err != nil || !spelling.Fitted || !spelling.Fits || len(spelling.Losses) != 0 {
				t.Fatalf("Spell() within the bound is fitted %v, fits %v, losing %v, %v: want a raw title within it, losing nothing", spelling.Fitted, spelling.Fits, spelling.Losses, err)
			}
			seedRoom(t, service, artifactID, "Start.\n", tree)
			room := liveTree(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			stored := latestVersionMarkdown(t, service, artifactID)
			if len(stored) > pmdoc.MaxDocumentBytes {
				t.Fatalf("the version stores %d bytes, want the spelling within the bound", len(stored))
			}
			if back, err := pmdoc.ParseRendering(stored); err != nil || !back.Equal(room) {
				t.Fatalf("the version reads back otherwise than the room, %v", err)
			}
			if after := liveTree(t, service, artifactID); !after.Equal(room) {
				t.Fatal("the settlement wrote a repair into the room, want none")
			}
			if strings.Contains(logs.String(), "writer=") {
				t.Fatalf("the settlement logged a loss:\n%s", logs.String())
			}
			seeded, _, _, err := service.seedInForm(context.Background(), artifactID, pathSeed, room)
			if err != nil || seeded.markdown != stored {
				t.Fatalf("an upload of the room's tree stores %d bytes, %v, want the version's %d", len(seeded.markdown), err, len(stored))
			}
		})
		// A parsed node starts at the rung its own bytes are (pmdoc's sourceRungs), so an upload whose
		// faithful spelling of a node is no rung of its ladder starts that node at its first choice:
		// here a title of double quotes and a raw line feed, in single quotes, whose first choice is
		// the release before's double quotes, two bytes longer. The release before takes the upload,
		// since it writes the two titles after it a byte shorter each, as they misread, and near the
		// bound those two titles lose their line breaks, though the upload fit and read back.
		rows.run(t, "an upload spelled at no rung loses near the bound", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			heading := titled("a\n\\# b")
			spelled := "see [x](https://u.test 'say \"hi\"\nthere')\n\n" + heading + "\n" + heading
			filler := plain(pmdoc.MaxDocumentBytes - len(spelled))
			if len(filler+spelled) != pmdoc.MaxDocumentBytes {
				t.Fatalf("the upload is %d bytes, want exactly the bound", len(filler+spelled))
			}
			if back := parsed(t, filler+spelled); !holdsTitle(back, "say \"hi\"\nthere") || !holdsTitle(back, "a\n# b") {
				t.Fatal("the upload does not read back as written")
			}
			seedRoom(t, service, artifactID, "Start.\n", nil)
			var answer string
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				answer, err = markdownOf(service.ReplaceText(ctx, artifactID, filler+spelled, alice, nil))
				return err
			}); err != nil {
				t.Fatalf("replace: %v", err)
			}
			spaced := titled("a # b")
			want := filler + "see [x](https://u.test \"say \\\"hi\\\"\nthere\")\n\n" + spaced + "\n" + spaced
			if answer != want {
				t.Fatalf("the upload answers %d bytes ending %q, want %d bytes, the last two titles' line breaks spaces", len(answer), answer[max(0, len(answer)-120):], len(want))
			}
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, want, nil)
			requireLossLines(t, logs, "replace", "bound", "writer=title shape=line-break", "writer=title shape=line-break")
		})
		rows.run(t, "front matter x", func(t *testing.T) {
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
		rows.run(t, "the rule loses more than the fewest", func(t *testing.T) {
			t.Parallel()
			service, artifactID, logs := roundTripService(t)
			spelled := titled("a\n&#10;b\n&#10;c\n&#10;d")
			filler := plain(pmdoc.MaxDocumentBytes + 1 - len(spelled))
			seedRoom(t, service, artifactID, "Start.\n", parsed(t, filler+spelled))
			settleBrowserWrite(t, service, artifactID)
			requireStored(t, service, artifactID, filler+titled("a  b  c  d"), nil)
			requireLossLines(t, logs, "settlement-repair", "bound", "writer=title shape=line-break")
		})
		rows.run(t, "the rule walks from the document's end", func(t *testing.T) {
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
		rows.run(t, "the shrink rule", func(t *testing.T) {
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
		rows.run(t, "byte for byte at the bound", func(t *testing.T) {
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
	rows.within(t, "the decode cap", func(t *testing.T, rows rowRunner) {
		htmlLosses := slices.Repeat([]string{"writer=html shape=not-one-construct"}, nearCapHTML)
		for _, open := range []bool{false, true} {
			name := "no room open"
			if open {
				name = "a room open"
			}
			rows.run(t, "an insert whose spelling would pass the cap, "+name, func(t *testing.T) {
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
		// A browser wrote a link title holding a blank line, which this build spells `a\n&#10;b`, four
		// bytes longer than the base's `a\n\nb`. The insert takes the base's bytes of the document to
		// two short of the bound, so this build's faithful spelling passes it and the title's fallback
		// brings it within, and its spelling's rewrite of the title and of every HTML value passes the
		// cap where the insert as written does not. The base's bytes of the document it leaves fit the
		// bound, so the write keeps the tree as written within the bound: the history keeps the
		// written tree, and the store holds the rendering the fallbacks bring within the bound. A
		// version in the base's bytes fits, so the next settlement, whose repair would pass the cap
		// too, versions that rendering of its read.
		for _, open := range []bool{false, true} {
			name := "no room open"
			if open {
				name = "a room open"
			}
			rows.run(t, "an insert at the byte bound whose spelling would pass the cap, "+name, func(t *testing.T) {
				service, artifactID, logs := roundTripService(t)
				const title = "a\n\nb"
				written := nearCapHistory(t, service, artifactID, insertRoom(t, parsed(t, "Inserted.\n").Children[0]), nearBoundText(), titledParagraph(title))
				inserted := paddedParagraph(t, written, "Inserted", pmdoc.MaxDocumentBytes-2, namedLossRendering)
				if open {
					liveTree(t, service, artifactID)
				}
				head := historyHeadOf(t, service, artifactID)
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: inserted + "\n"}}, alice, nil); err != nil {
						return err
					}
					_, err := service.SnapshotVersion(ctx, artifactID, alice)
					return err
				}); err != nil {
					t.Fatalf("insert: %v", err)
				}
				requireNamedLossVersion(t, service, artifactID, title, true)
				requireBothCauses(t, logs, "edit")
				// A browser's edit of the inserted paragraph, which keeps the document's bytes, leaves
				// the next settlement a read whose repair would pass the cap: it versions the read's
				// spelling within the bound, and the room and the history keep the written tree.
				versions := versionNumber(t, service, artifactID)
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					text := tree.Children[len(tree.Children)-1].Children[0]
					text.Text = strings.TrimSuffix(text.Text, "x") + "y"
					return tree
				})
				settleBrowserWrite(t, service, artifactID)
				if after := versionNumber(t, service, artifactID); after != versions+1 {
					t.Fatalf("the next settlement wrote version %d, want %d", after, versions+1)
				}
				requireNamedLossVersion(t, service, artifactID, title, true)
				requireBothCauses(t, logs, "settlement")
				requireHistoryKept(t, service, artifactID, head)
			})
		}
		// The same insert where an HTML value after the title is the document's last shape: from the
		// document's end the bound takes that value's fallback, which writes nothing, and the title
		// keeps its faithful spelling. The write logs that value once, as removed, and a version in
		// its transaction stores the write's rendering, so it logs no node the write logged.
		for _, version := range versionWrites {
			rows.run(t, "an insert at the byte bound whose HTML value takes its fallback, then a "+version.path, func(t *testing.T) {
				service, artifactID, logs := roundTripService(t)
				written := nearCapHistory(t, service, artifactID, insertRoom(t, parsed(t, "Inserted.\n").Children[0]), nearBoundText(), titledParagraph("a\n\nb"), htmlAfterText())
				inserted := paddedParagraph(t, written, "Inserted", pmdoc.MaxDocumentBytes-2, namedLossRendering)
				head := historyHeadOf(t, service, artifactID)
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: inserted + "\n"}}, alice, nil); err != nil {
						return err
					}
					return version.write(ctx, service, artifactID)
				}); err != nil {
					t.Fatalf("insert and %s: %v", version.path, err)
				}
				requireLossCauses(t, logs, version.path, nil)
				requireLossCauses(t, logs, "edit", map[string]int{
					"writer=html shape=not-one-construct cause=decode-cap": nearCapHTML,
					"writer=html shape=removed cause=bound+decode-cap":     1,
				})
				requireHistoryKept(t, service, artifactID, head)
			})
		}
		// A browser wrote a link title holding a blank line, the document's only shape. The insert
		// takes the base's bytes of the document to two short of the bound, so the title's fallback
		// brings this build's faithful spelling within it, and that fallback's rewrite of the title
		// passes the cap where the insert as written does not: the write keeps the tree as written
		// within the bound, and the next settlement, whose repair would rewrite the title past the
		// cap too, versions that rendering of its read. Each logs the title once with both causes:
		// the bound gave the store the fallback, and the decode cap left the room and the history the
		// title as written.
		rows.run(t, "an insert at the byte bound whose only shape is a title, its fallback past the cap", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			const title = "a\n\nb"
			written := nearCapHistoryHolding(t, service, artifactID, 0, titleFallbackRoom(t, parsed(t, "Inserted.\n").Children[0]), nearBoundText(), titledParagraph(title))
			inserted := paddedParagraph(t, written, "Inserted", pmdoc.MaxDocumentBytes-2, namedLossRendering)
			head := historyHeadOf(t, service, artifactID)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: inserted + "\n"}}, alice, nil)
				return err
			}); err != nil {
				t.Fatalf("insert: %v", err)
			}
			titleLoss := map[string]int{"writer=title shape=line-break cause=bound+decode-cap": 1}
			requireLossCauses(t, logs, "edit", titleLoss)
			versions := versionNumber(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			if after := versionNumber(t, service, artifactID); after != versions+1 {
				t.Fatalf("the next settlement wrote version %d, want %d", after, versions+1)
			}
			requireNamedLossVersion(t, service, artifactID, title, false)
			requireLossCauses(t, logs, "settlement", titleLoss)
			requireHistoryKept(t, service, artifactID, head)
		})
		rows.run(t, "a settlement at the cap", func(t *testing.T) {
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
		// A browser's paragraph takes this build's faithful spelling of the document two bytes past
		// the byte bound, so the read's spelling within it takes the title's fallback. The capped
		// settlement versions that spelling, which fits as the base's own bytes do, the room as
		// written, and logs what it stores: each HTML value at the decode cap, the title at both the
		// bound and the decode cap.
		rows.run(t, "a settlement at the cap of a document past the byte bound", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			written := nearCapHistory(t, service, artifactID, func(*pmdoc.Node) int { return 16 }, nearBoundText(), titledParagraph("a\n\nb"))
			typed := paddedParagraph(t, written, "Typed", pmdoc.MaxDocumentBytes-2, namedLossRendering)
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: typed}}})
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
			waitForLandedAppends(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			requireNamedLossVersion(t, service, artifactID, "a\n\nb", true)
			requireBothCauses(t, logs, "settlement")
		})
		rows.run(t, "a settlement whose history's clocks pass the cap and whose repair fits", func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			deletedText(t, service, artifactID)
			settleBrowserWrite(t, service, artifactID)
			if holdsHTML(liveTree(t, service, artifactID), "~~~") {
				t.Fatal("the room still holds the HTML value, want it repaired")
			}
			if lines := linesHolding(linesHolding(logs.String(), roundTripLossLine), "decode-cap"); lines != "" {
				t.Fatalf("a repair that fits logged the decode cap:\n%s", lines)
			}
			requireLossLines(t, logs, "settlement-repair", "nearest-spelling", "writer=html shape=not-one-construct")
			nearCapStoredTree(t, service, artifactID)
		})
		// An edit whose tree as written passes the cap is stored as a fresh history where no room of
		// the document may be open, as the base stores it (rebuildUpload).
		rows.run(t, "past the cap as written", func(t *testing.T) {
			service, artifactID, _ := roundTripService(t)
			nearCapHistory(t, service, artifactID, nil)
			head := historyHeadOf(t, service, artifactID)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: strings.Repeat("New paragraph.\n\n", 64)}}, alice, nil)
				return err
			}); err != nil {
				t.Fatalf("an edit past the cap as written = %v, want it rebuilt as the base rebuilds it", err)
			}
			if now := historyHeadOf(t, service, artifactID); now.retired <= head.retired || now.first <= head.first {
				t.Fatalf("the stored history's head is %+v after an edit past the cap as written, was %+v: want it rebuilt", now, head)
			}
			nearCapStoredTree(t, service, artifactID)
		})
	})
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
