package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type uploadAnchor struct {
	kind  MarkKind
	quote string
}

type placedAnchor struct {
	uploadAnchor
	id     string
	table  string
	range_ pmdoc.Range
	attrs  pmdoc.MarkAttrs
}

func uploadCommentID(index int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+index)
}

func placeUploadAnchors(t *testing.T, service *Service, artifactID string, anchors []uploadAnchor) []placedAnchor {
	t.Helper()
	placed := make([]placedAnchor, 0, len(anchors))
	for index, anchor := range anchors {
		var id, table string
		switch anchor.kind {
		case MarkAsk:
			id, table = insertAnchoredAsk(t, service, artifactID, anchor.quote), "asks"
		case MarkComment:
			id = insertAnchoredCommentWithID(t, service, artifactID, uploadCommentID(index), anchor.quote)
			table = "comments"
		case MarkSuggestion:
			id, table = insertAnchoredSuggestion(t, service, artifactID, uploadCommentID(index), anchor.quote), "comments"
		default:
			t.Fatalf("no row anchors a %s mark", anchor.kind)
		}
		placed = append(placed, placedAnchor{uploadAnchor: anchor, id: id, table: table})
	}
	readPlacedUploadAnchors(t, service, artifactID, placed)
	return placed
}

func insertAnchoredSuggestion(t *testing.T, service *Service, artifactID, id, quote string) string {
	t.Helper()
	if _, err := service.store.Pool.Exec(t.Context(), `
		insert into comments (id, issue_key, author, body, anchor, suggestion)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored suggestion', $2, '{"replace_with":"Another wording."}')
	`, id, markedAnchor(t, service, artifactID, MarkSuggestion, id, quote)); err != nil {
		t.Fatalf("insert anchored suggestion: %v", err)
	}
	return id
}

func readPlacedUploadAnchors(t *testing.T, service *Service, artifactID string, placed []placedAnchor) {
	t.Helper()
	before := liveTree(t, service, artifactID)
	for index := range placed {
		anchor := &placed[index]
		range_, quote, found := pmdoc.FindMark(before, string(anchor.kind), anchor.id)
		if !found || quote != anchor.quote {
			t.Fatalf("%s %s before the upload covers %q found=%t, want %q", anchor.kind, anchor.id, quote, found, anchor.quote)
		}
		attrs, found := pmdoc.FindMarkAttrs(before, string(anchor.kind), anchor.id)
		if !found {
			t.Fatalf("%s %s before the upload has no attributes", anchor.kind, anchor.id)
		}
		anchor.range_, anchor.attrs = range_, attrs
	}
}

func placeUploadComments(t *testing.T, service *Service, artifactID string, quotes []string) []placedAnchor {
	t.Helper()
	placed := make([]placedAnchor, 0, len(quotes))
	for index, quote := range quotes {
		placed = append(placed, placedAnchor{
			uploadAnchor: uploadAnchor{kind: MarkComment, quote: quote},
			id:           uploadCommentID(index),
			table:        "comments",
		})
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		for _, anchor := range placed {
			if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: anchor.id, By: alice}, anchor.quote, nil); err != nil {
				return fmt.Errorf("mark %q with comment %s: %w", anchor.quote, anchor.id, err)
			}
		}
		tx, _ := txFromContext(ctx)
		for _, anchor := range placed {
			encoded, err := json.Marshal(storedAnchor{ArtifactID: artifactID, MarkID: anchor.id, Version: 1, Quote: anchor.quote})
			if err != nil {
				return fmt.Errorf("encode comment anchor %s: %w", anchor.id, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, anchor)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
			`, anchor.id, encoded); err != nil {
				return fmt.Errorf("insert anchored comment %s: %w", anchor.id, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("place upload comments: %v", err)
	}
	readPlacedUploadAnchors(t, service, artifactID, placed)
	return placed
}

func treeMarkdown(tree *pmdoc.Node) string {
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		return fmt.Sprintf("(does not render: %v)", err)
	}
	return markdown
}

func sameMarkAttrs(t *testing.T, markType string, got, want pmdoc.MarkAttrs) bool {
	t.Helper()
	encoded := func(attrs pmdoc.MarkAttrs) string {
		node := pmdoc.Node{Type: "text", Marks: []pmdoc.Mark{{Type: markType, Attrs: attrs}}}
		raw, err := node.JSON()
		if err != nil {
			t.Fatalf("encode mark attributes: %v", err)
		}
		return string(raw)
	}
	return encoded(got) == encoded(want)
}

func TestAnUploadLeavesTheAnchorsOnTheTextItKeeps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload string
		anchors            []uploadAnchor
		orphaned           []string
		keeps              []int
		holders            map[string]string
		unchanged          []string
		fresh              []string
		pin                bool
	}{
		{
			name:   "anchors in table cells",
			seed:   "Intro.\n\n| Name | Value |\n| --- | --- |\n| alpha | first cell |\n| beta | second cell |\n",
			upload: "Intro, revised.\n\n| Name | Value |\n| --- | --- |\n| alpha | first cell |\n| beta | other cell |\n",
			anchors: []uploadAnchor{
				{kind: MarkComment, quote: "first cell"},
				{kind: MarkComment, quote: "beta"},
				{kind: MarkAsk, quote: "alpha"},
			},
		},
		{
			name:   "two overlapping anchors of one type",
			seed:   "The quick brown fox jumps over the lazy dog\n",
			upload: "The quick brown fox leaps over the lazy dog\n",
			anchors: []uploadAnchor{
				{kind: MarkComment, quote: "quick brown fox"},
				{kind: MarkComment, quote: "brown"},
			},
		},
		{
			name:   "a quote that moved",
			seed:   "The quick brown fox\n\nA slow brown cat\n",
			upload: "A new first paragraph.\n\nThe very quick brown fox\n\nA slow brown cat\n",
			anchors: []uploadAnchor{
				{kind: MarkComment, quote: "brown fox"},
				{kind: MarkAsk, quote: "slow brown"},
			},
			holders: map[string]string{"brown fox": "The very quick brown fox", "slow brown": "A slow brown cat"},
		},
		{
			name:   "a quote the upload deletes",
			seed:   "The quick brown fox jumps\n",
			upload: "The quick brown cat jumps\n",
			anchors: []uploadAnchor{
				{kind: MarkComment, quote: "fox"},
				{kind: MarkComment, quote: "quick"},
			},
			orphaned: []string{"fox"},
		},
		{
			name:   "a comment whose quote now lands in a code block",
			seed:   "Intro.\n\nrun the tests\n",
			upload: "Intro.\n\n```\nrun the tests\n```\n",
			anchors: []uploadAnchor{
				{kind: MarkComment, quote: "run the tests"},
			},
		},
		{
			name: "an edited paragraph in a plan task before an unchanged separator and a new paragraph",
			seed: ":::plan_task{#t1}\nThe amber lantern keeps the sapphire phrase beside a copper dial.\n\n" +
				"The bronze gate marks the end of the lantern instructions.\n:::\n",
			upload: ":::plan_task{#t1}\nThe amber lantern keeps the sapphire phrase beside a polished copper dial.\n\n" +
				"The bronze gate marks the end of the lantern instructions.\n\n" +
				"A new violet compass points toward the glass observatory.\n:::\n",
			anchors:   []uploadAnchor{{kind: MarkComment, quote: "sapphire phrase"}},
			holders:   map[string]string{"sapphire phrase": "The amber lantern keeps the sapphire phrase beside a polished copper dial."},
			unchanged: []string{"The bronze gate marks the end of the lantern instructions."},
			fresh: []string{
				"The amber lantern keeps the sapphire phrase beside a polished copper dial.",
				"A new violet compass points toward the glass observatory.",
			},
			keeps: []int{0},
			pin:   true,
		},
		{
			name: "an edited paragraph and an adjacent new paragraph in a plan task",
			seed: ":::plan_task{#t1}\nThe amber lantern keeps the sapphire phrase beside a copper dial.\n:::\n",
			upload: ":::plan_task{#t1}\nThe amber lantern keeps the sapphire phrase beside a polished copper dial.\n\n" +
				"A new violet compass points toward the glass observatory.\n:::\n",
			anchors: []uploadAnchor{{kind: MarkComment, quote: "sapphire phrase"}},
			holders: map[string]string{"sapphire phrase": "The amber lantern keeps the sapphire phrase beside a polished copper dial."},
			fresh: []string{
				"The amber lantern keeps the sapphire phrase beside a polished copper dial.",
				"A new violet compass points toward the glass observatory.",
			},
			keeps: []int{0},
			pin:   true,
		},
		{
			name:    "a supplied comment span on the quote, and a copy of its paragraph",
			seed:    "# Original\n\nred Q\n\n# Copies\n",
			upload:  "# Original\n\nred " + suppliedCommentSpan + "\n\n# Copies\n\nred Q\n",
			anchors: []uploadAnchor{{kind: MarkComment, quote: "Q"}},
			keeps:   []int{1},
		},
		{
			name:    "a supplied suggestion span on the quote, and a copy of its paragraph",
			seed:    "# Original\n\nred Q\n\n# Copies\n",
			upload:  "# Original\n\nred " + suppliedSuggestionSpan + "\n\n# Copies\n\nred Q\n",
			anchors: []uploadAnchor{{kind: MarkComment, quote: "Q"}},
			keeps:   []int{1},
		},
		{
			name:    "a supplied ask span on the quote, and a copy of its paragraph",
			seed:    "# Original\n\nred Q\n\n# Copies\n",
			upload:  "# Original\n\nred " + suppliedAskSpan + "\n\n# Copies\n\nred Q\n",
			anchors: []uploadAnchor{{kind: MarkComment, quote: "Q"}},
			keeps:   []int{1},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			var placed []placedAnchor
			if test.pin {
				for index, anchor := range test.anchors {
					id := uploadCommentID(index)
					anchorUploadThread(t, service, artifactID, uploadThread{id: id, quote: anchor.quote})
					placed = append(placed, placedAnchor{uploadAnchor: anchor, id: id, table: "comments"})
				}
				readPlacedUploadAnchors(t, service, artifactID, placed)
			} else {
				placed = placeUploadAnchors(t, service, artifactID, test.anchors)
			}
			before := liveTree(t, service, artifactID)
			target, err := parseReplacing(before, test.upload)
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("upload: %v", err)
			}
			after := liveTree(t, service, artifactID)
			if got, want := pmdoc.StripAnchorMarks(after), pmdoc.StripAnchorMarks(target); !got.Equal(want) {
				t.Fatalf("the room after the upload, its anchors stripped =\n%s\nwant the upload's tree\n%s", treeMarkdown(got), treeMarkdown(want))
			}
			for _, index := range test.keeps {
				if index >= len(before.Children) || index >= len(after.Children) {
					t.Fatalf("the case keeps top-level block %d, but the room holds %d blocks before the upload and %d after",
						index, len(before.Children), len(after.Children))
				}
				if got, want := after.Children[index].ID(), before.Children[index].ID(); got != want {
					t.Errorf("top-level block %d holds the id %q after the upload, want its live id %q:\n%s",
						index, got, want, treeMarkdown(after))
				}
			}
			if len(test.unchanged)+len(test.fresh) > 0 {
				beforeIDs, afterIDs := blockIDsByContent(t, before), blockIDsByContent(t, after)
				for _, text := range test.unchanged {
					key := "paragraph:" + text
					if got, want := afterIDs[key], beforeIDs[key]; got == "" || got != want {
						t.Errorf("the unchanged paragraph %q has id %q, want its live id %q", text, got, want)
					}
				}
				seen := map[string]bool{}
				liveIDs := blockIDsOfTree(before)
				for _, text := range test.fresh {
					id := afterIDs["paragraph:"+text]
					if id == "" || seen[id] || slices.Contains(liveIDs, id) {
						t.Errorf("the paragraph %q has id %q, want a distinct fresh id", text, id)
					}
					seen[id] = true
				}
			}
			orphaned := map[string]bool{}
			for _, quote := range test.orphaned {
				orphaned[quote] = true
			}
			for _, anchor := range placed {
				if orphaned[anchor.quote] {
					if _, _, found := pmdoc.FindMark(after, string(anchor.kind), anchor.id); found {
						t.Errorf("%s %s over %q is still in the room, want no mark on either paragraph",
							anchor.kind, anchor.id, anchor.quote)
					}
					if test.pin {
						original, err := pmdoc.BlockIDForRange(before, anchor.range_)
						if err != nil {
							t.Fatal(err)
						}
						block, cleared := anchorBlockAndClear(t, service, anchor.table, anchor.id)
						if original == "" || block != "" || cleared != original {
							t.Errorf("%s %s upload anchor names %q and clears %q, want no block and cleared live block %q",
								anchor.kind, anchor.id, block, cleared, original)
						}
					}
					continue
				}
				from := anchor.range_.From
				want, err := pmdoc.FindQuote(target, anchor.quote, nil, &from)
				if errors.Is(err, pmdoc.ErrTargetNotFound) {
					t.Fatalf("the upload drops %q, which the case does not expect to orphan", anchor.quote)
				}
				if err != nil {
					t.Fatalf("find %q in the upload: %v", anchor.quote, err)
				}
				got, quote, found := pmdoc.FindMark(after, string(anchor.kind), anchor.id)
				if !found || got != want || quote != anchor.quote {
					t.Errorf("%s %s after the upload covers %q at %+v found=%t, want %q at %+v",
						anchor.kind, anchor.id, quote, got, found, anchor.quote, want)
				}
				if attrs, found := pmdoc.FindMarkAttrs(after, string(anchor.kind), anchor.id); !found || !sameMarkAttrs(t, string(anchor.kind), attrs, anchor.attrs) {
					t.Errorf("%s %s attributes after the upload = %v, want %v", anchor.kind, anchor.id, attrs, anchor.attrs)
				}
				if text, checksHolder := test.holders[anchor.quote]; checksHolder {
					holder, holdsMark := pmdoc.ContainingTextblock(after, got.From)
					if !found || !holdsMark || got.From < holder.Content.From || holder.Content.To < got.To || pmdoc.TextContent(holder.Node) != text {
						t.Errorf("%s %s over %q is not on the edited paragraph %q:\n%s",
							anchor.kind, anchor.id, anchor.quote, text, treeMarkdown(after))
					}
					pmdoc.Walk(after, func(node *pmdoc.Node) bool {
						if node.Type != "paragraph" || pmdoc.TextContent(node) == text {
							return true
						}
						if _, _, marked := pmdoc.FindMark(node, string(anchor.kind), anchor.id); marked {
							t.Errorf("%s %s also marks the other paragraph %q", anchor.kind, anchor.id, pmdoc.TextContent(node))
						}
						return false
					})
				}
			}

			settleCurrentGeneration(t, service, artifactID)
			for _, anchor := range placed {
				if stored := loadAnchor(t, service, anchor.table, anchor.id); stored.Orphaned != orphaned[anchor.quote] {
					t.Errorf("%s %s row after settlement orphaned=%t, want %t", anchor.kind, anchor.id, stored.Orphaned, orphaned[anchor.quote])
				}
				if orphaned[anchor.quote] {
					if block := anchorBlockID(t, service, anchor.table, anchor.id); block != "" {
						t.Errorf("%s %s orphaned anchor names block %q, want none", anchor.kind, anchor.id, block)
					}
				}
				if text, checksHolder := test.holders[anchor.quote]; checksHolder {
					tree := liveTree(t, service, artifactID)
					block := blockIDsByContent(t, tree)["paragraph:"+text]
					if block == "" {
						t.Fatalf("the uploaded document has no paragraph %q", text)
					}
					if got := anchorBlockID(t, service, anchor.table, anchor.id); got != block {
						t.Errorf("%s %s row names block %q, want the edited paragraph's block %q",
							anchor.kind, anchor.id, got, block)
					}
					verified, err := service.VerifyMark(context.Background(), artifactID, anchor.kind, anchor.id)
					if err != nil || verified.BlockID != block || verified.Quote != anchor.quote {
						t.Errorf("%s %s server read = %+v, %v, want block %q with quote %q",
							anchor.kind, anchor.id, verified, err, block, anchor.quote)
					}
					if stored := loadAnchor(t, service, anchor.table, anchor.id); stored.Quote != anchor.quote {
						t.Errorf("%s %s row quote = %q, want %q", anchor.kind, anchor.id, stored.Quote, anchor.quote)
					}
				}
			}
		})
	}
}

const (
	suppliedCommentSpan    = `<span data-proof="comment" data-id="x" data-by="user:alice">Q</span>`
	suppliedSuggestionSpan = `<span data-proof="suggestion" data-id="x" data-by="user:alice" data-kind="replace">Q</span>`
	suppliedAskSpan        = `<span data-dispatch="ask" data-id="x" data-by="user:alice">Q</span>`
)

func TestAnUploadMovingAnAnchorsQuoteWhereItsMarkIsNotAllowedIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload, quote, want string
		kind                            MarkKind
	}{
		{
			name: "an ask into a code block", kind: MarkAsk, quote: "run the tests",
			seed: "Intro.\n\nrun the tests\n", upload: "Intro.\n\n```\nrun the tests\n```\n",
			want: `the open ask anchored on "run the tests" would land in a code block`,
		},
		{
			name: "an ask into the front matter and a code block", kind: MarkAsk, quote: "run the tests",
			seed:   "Intro.\n\nrun the tests\n",
			upload: "---\ntitle: run the tests\n---\n\nIntro.\n\n```\nrun the tests\n```\n",
			want:   `the open ask anchored on "run the tests" would land in a code block`,
		},
		{
			name: "an ask into a code block where it stood and the front matter far above", kind: MarkAsk, quote: "run the tests",
			seed: "Filler one opens the document and says nothing of the tests.\n\nFiller two says as little, at as much length.\n\nFiller three carries on in the same vein.\n\nrun the tests\n",
			upload: "---\ntitle: run the tests\n---\n\nFiller one opens the document and says nothing of the tests.\n\n" +
				"Filler two says as little, at as much length.\n\nFiller three carries on in the same vein.\n\n```\nrun the tests\n```\n",
			want: `the open ask anchored on "run the tests" would land in a code block`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			placeUploadAnchors(t, service, artifactID, []uploadAnchor{{kind: test.kind, quote: test.quote}})
			before := liveTree(t, service, artifactID)

			_, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"})
			if !errors.Is(err, ErrInvalidMarkdown) || errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocOutsideSchema) ||
				!strings.Contains(err.Error(), test.want) {
				t.Fatalf("the upload = %v, want ErrInvalidMarkdown saying %q", err, test.want)
			}
			if got := liveTree(t, service, artifactID); !got.EqualWithBlockIDs(before) {
				t.Fatalf("the room after the refused upload =\n%s\nwant the tree it held\n%s", treeMarkdown(got), treeMarkdown(before))
			}
		})
	}
}

func TestAnUploadThatLeavesNoStandInForAnAnchorOrphansIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload, quote string
		kind                      MarkKind
	}{
		{
			name:   "an ask into two code blocks",
			seed:   "Intro.\n\nrun the tests\n",
			quote:  "run the tests",
			upload: "Intro.\n\n```\nrun the tests\n```\n\nAnd again:\n\n```\nrun the tests\n```\n",
			kind:   MarkAsk,
		},
		{
			name:   "an ask into one code block twice",
			seed:   "Intro.\n\nrun the tests\n",
			quote:  "run the tests",
			upload: "Intro.\n\n```\nrun the tests\nand run the tests\n```\n",
			kind:   MarkAsk,
		},
		{
			name:   "a comment's paragraph rewritten as front matter",
			seed:   "Hello world\n\nIntro.\n",
			quote:  "Hello world",
			upload: "---\ntitle: Hello world\n---\n\nIntro.\n",
			kind:   MarkComment,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			placed := placeUploadAnchors(t, service, artifactID, []uploadAnchor{{kind: test.kind, quote: test.quote}})
			settleCurrentGeneration(t, service, artifactID)
			held, _ := anchorBlockAndClear(t, service, placed[0].table, placed[0].id)

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}

			if _, quote, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(test.kind), placed[0].id); found {
				t.Errorf("the %s on %q is marked again over %q after the upload, want no mark", test.kind, test.quote, quote)
			}
			settleCurrentGeneration(t, service, artifactID)
			if stored := loadAnchor(t, service, placed[0].table, placed[0].id); !stored.Orphaned {
				t.Errorf("the %s on %q after settlement is not orphaned, want it orphaned", test.kind, test.quote)
			}
			if block, cleared := anchorBlockAndClear(t, service, placed[0].table, placed[0].id); block != "" || held == "" || cleared != held {
				t.Errorf("the %s on %q names the block %q and records cleared_block_id %q after settlement, want none and the clear of %q",
					test.kind, test.quote, block, cleared, held)
			}
		})
	}
}

func TestAnUploadKeepsTheCommentsOfRepeatedParagraphsWhosePlacesAreCertainAndOrphansTheOthers(t *testing.T) {
	t.Parallel()
	const same = "Same paragraph."
	copies := strings.Repeat(same+"\n\n", 16)
	listed := "Other text.\n\n- " + same + "\n"
	callout := func(id string) string {
		return ":::callout{#" + id + " kind=\"note\" title=\"\"}\n" + same + "\n:::\n\n"
	}
	for _, test := range []struct {
		name, seed, upload string
		kept, oneID        bool
		inserted           int
	}{
		{name: "a paragraph inserted before sixteen copies", seed: copies, upload: "Inserted.\n\n" + copies, kept: true, inserted: 1},
		{
			name: "a paragraph inserted before sixteen copies, other text and a list holding one more copy",
			seed: copies + listed, upload: "Inserted.\n\n" + copies + listed, kept: true, inserted: 1,
		},
		{
			name: "two unchanged callouts holding one id in the shared start, a paragraph added at the end",
			seed: callout("c1") + callout("c2") + "Other text.\n", upload: callout("c1") + callout("c1") + "Other text.\n\nAdded text.\n",
			kept: true, oneID: true,
		},
		{name: "a paragraph uploaded twice", seed: same + "\n", upload: same + "\n\n" + same + "\n"},
		{
			name: "two copies before other text, the other text moved between them",
			seed: same + "\n\n" + same + "\n\nOther text.\n", upload: same + "\n\nOther text.\n\n" + same + "\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			threads := make([]uploadThread, strings.Count(test.seed, same))
			for index := range threads {
				occurrence := index
				threads[index] = uploadThread{id: uploadCommentID(index), quote: same, occurrence: &occurrence}
				anchorUploadThread(t, service, artifactID, threads[index])
			}
			settleCurrentGeneration(t, service, artifactID)
			if test.oneID {
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].SetID(tree.Children[0].ID())
					return tree
				})
			}
			anchorRows := func() (map[string]string, int) {
				t.Helper()
				rows := map[string]string{}
				for _, thread := range threads {
					var anchor string
					if err := service.store.Pool.QueryRow(context.Background(), `select anchor::text from comments where id = $1`, thread.id).Scan(&anchor); err != nil {
						t.Fatalf("read the anchor of the comment %s: %v", thread.id, err)
					}
					rows[thread.id] = anchor
				}
				var refreshed int
				if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events where type = 'comment.anchor_refreshed'`).Scan(&refreshed); err != nil {
					t.Fatalf("count the anchor refresh events: %v", err)
				}
				return rows, refreshed
			}
			rowsBefore, refreshedBefore := anchorRows()
			before := liveTree(t, service, artifactID)

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			after := liveTree(t, service, artifactID)
			rowsAfter, refreshedAfter := anchorRows()
			if !test.kept {
				for _, thread := range threads {
					if _, quote, found := pmdoc.FindMark(after, string(MarkComment), thread.id); found {
						t.Errorf("the comment %s is marked over %q after the upload, want no mark", thread.id, quote)
					}
					if stored := loadAnchor(t, service, "comments", thread.id); !stored.Orphaned {
						t.Errorf("the comment %s after settlement is not orphaned, want it orphaned", thread.id)
					}
				}
				return
			}
			if !maps.Equal(rowsAfter, rowsBefore) || refreshedAfter != refreshedBefore {
				t.Errorf("the anchor rows after the upload are %v with %d anchor refresh events, want them unchanged as %v with %d",
					rowsAfter, refreshedAfter, rowsBefore, refreshedBefore)
			}
			for index, held := range before.Children {
				got, want := blockIDsOfTree(after.Children[index+test.inserted]), blockIDsOfTree(held)
				if test.oneID && held.Type == "callout" {
					got, want = got[1:], want[1:]
				}
				if !slices.Equal(got, want) {
					t.Errorf("top-level block %d moved to %d holds the ids %v after the upload, want %v", index, index+test.inserted, got, want)
				}
			}
			for _, thread := range threads {
				at, quote, found := pmdoc.FindMark(after, string(MarkComment), thread.id)
				if !found || quote != same {
					t.Errorf("the comment %s after the upload covers %q found=%t, want %q", thread.id, quote, found, same)
					continue
				}
				block, err := pmdoc.BlockIDForRange(after, at)
				if err != nil {
					t.Fatal(err)
				}
				if named, _ := anchorBlockAndClear(t, service, "comments", thread.id); named != block {
					t.Errorf("the comment %s is marked in the block %q, want the block %q its anchor names", thread.id, block, named)
				}
			}
		})
	}
}

func TestAnUploadCopyingAnAnchorsQuoteWhereItsMarkIsNotAllowedKeepsTheAnchorOnTheOriginal(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload, quote, holder string
		kind                              MarkKind
	}{
		{
			name: "a heading's comment copied into the front matter", kind: MarkComment, quote: "Rollout plan",
			seed: "# Rollout plan\n\nShip it.\n", upload: "---\ntitle: Rollout plan\n---\n\n# Rollout plan\n\nShip it.\n",
			holder: "heading",
		},
		{
			name: "an ask's quote copied into a code block above it", kind: MarkAsk, quote: "run the tests",
			seed: "Intro.\n\nrun the tests\n", upload: "Intro.\n\n```\nrun the tests\n```\n\nrun the tests\n",
			holder: "paragraph",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			placed := placeUploadAnchors(t, service, artifactID, []uploadAnchor{{kind: test.kind, quote: test.quote}})

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
			tree := liveTree(t, service, artifactID)
			range_, quote, found := pmdoc.FindMark(tree, string(test.kind), placed[0].id)
			if !found || quote != test.quote {
				t.Fatalf("the %s after the upload covers %q found=%t, want %q", test.kind, quote, found, test.quote)
			}
			at, ok := pmdoc.ContainingTextblock(tree, range_.From)
			if !ok || at.Node.Type != test.holder {
				t.Fatalf("the %s after the upload stands in a textblock found=%t of type %q, want the original %s", test.kind, ok, holderType(at), test.holder)
			}
		})
	}
}

func holderType(at pmdoc.TextblockAt) string {
	if at.Node == nil {
		return ""
	}
	return at.Node.Type
}

func TestAReanchorErrorIsTheCallersOnlyWhenTheMarkIsNotAllowed(t *testing.T) {
	t.Parallel()
	ask := anchoredMark{markType: string(MarkAsk), anchor: model.Anchor{Quote: "run the tests"}}
	notAllowed := &pmdoc.MarkNotAllowedError{Mark: string(MarkAsk), Textblock: "code_block", At: 40}
	inAnotherCodeBlock := &pmdoc.MarkNotAllowedError{Mark: string(MarkAsk), Textblock: "code_block", At: 70}
	inFrontMatter := &pmdoc.MarkNotAllowedError{Mark: string(MarkAsk), At: 1}
	serverFault := fmt.Errorf("%w: unsupported Yjs text embed", pmdoc.ErrSchema)
	for _, test := range []struct {
		name   string
		causes []error
		want   string
	}{
		{
			name:   "one place",
			causes: []error{notAllowed},
			want:   `the open ask anchored on "run the tests" would land in a code block, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of it, or resolve the ask first`,
		},
		{
			name:   "two places, the nearer first",
			causes: []error{inFrontMatter, notAllowed},
			want:   `the open ask anchored on "run the tests" would land in the front matter and a code block, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of them, or resolve the ask first`,
		},
		{
			name:   "two places of one kind",
			causes: []error{notAllowed, inAnotherCodeBlock},
			want:   `the open ask anchored on "run the tests" would land in two code blocks, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of them, or resolve the ask first`,
		},
		{
			name:   "one place its quote stands in twice",
			causes: []error{notAllowed, notAllowed},
			want:   `the open ask anchored on "run the tests" would land in a code block, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of it, or resolve the ask first`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := reanchorError(ask, test.causes...)
			if !errors.Is(err, ErrInvalidMarkdown) || errors.Is(err, ErrDocSchema) {
				t.Fatalf("reanchorError(not allowed) = %v, want ErrInvalidMarkdown alone", err)
			}
			if got := strings.TrimPrefix(err.Error(), ErrInvalidMarkdown.Error()+": "); got != test.want {
				t.Fatalf("reanchorError said %q, want %q", got, test.want)
			}
		})
	}
	for _, test := range []struct {
		name   string
		mark   anchoredMark
		causes []error
	}{
		{name: "a mark the writer refuses as a mark", mark: ask, causes: []error{fmt.Errorf("%w: mark %q", pmdoc.ErrSchema, "bogus")}},
		{name: "a fragment the writer cannot read", mark: ask, causes: []error{serverFault}},
		{name: "a mark type no open anchor carries", mark: anchoredMark{markType: "proofAuthored"}, causes: []error{notAllowed}},
		{name: "a place that allows no mark and a refusal the server owns", mark: ask, causes: []error{notAllowed, serverFault}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := reanchorError(test.mark, test.causes...)
			if !errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrInvalidMarkdown) {
				t.Fatalf("reanchorError = %v, want a plain ErrDocSchema", err)
			}
		})
	}
}

func durableHistory(t *testing.T, service *Service, artifactID string) (rows, bytes int) {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	return storedUpdateCount(t, service.store, artifactID), storedUpdateBytes(t, service.store, artifactID)
}

func TestAnUploadChangingOneTokenWritesASmallUpdateOverOpenAnchors(t *testing.T) {
	t.Parallel()
	const anchors, uploads, perUploadBound = 20, 3, 2048
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	paragraphs := make([]string, 0, anchors)
	quotes := make([]string, 0, anchors)
	for index := range anchors {
		paragraphs = append(paragraphs, fmt.Sprintf("Paragraph %d says topic%02d plainly and moves on.", index, index))
		quotes = append(quotes, fmt.Sprintf("topic%02d plainly", index))
	}
	document := func(revision int) string {
		return fmt.Sprintf("Revision token r%d\n\n%s\n", revision, strings.Join(paragraphs, "\n\n"))
	}
	seedServiceText(t, service, artifactID, document(0))
	placed := placeUploadComments(t, service, artifactID, quotes)

	rowsBefore, bytesBefore := durableHistory(t, service, artifactID)
	for revision := 1; revision <= uploads; revision++ {
		if _, err := joinedReplaceText(service, artifactID, document(revision), model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("upload revision %d: %v", revision, err)
		}
	}
	rowsAfter, bytesAfter := durableHistory(t, service, artifactID)
	if rowsAfter < rowsBefore+uploads {
		t.Fatalf("the stored history went from %d rows to %d over %d uploads: a fold ran, and the bytes no longer measure the uploads", rowsBefore, rowsAfter, uploads)
	}
	perUpload := (bytesAfter - bytesBefore) / uploads
	t.Logf("each upload of one token over %d open anchors wrote %d bytes", anchors, perUpload)
	if perUpload >= perUploadBound {
		t.Fatalf("each upload of one token over %d open anchors wrote %d bytes, want under %d", anchors, perUpload, perUploadBound)
	}
	after := liveTree(t, service, artifactID)
	for _, anchor := range placed {
		if got, quote, found := pmdoc.FindMark(after, string(anchor.kind), anchor.id); !found || got != anchor.range_ || quote != anchor.quote {
			t.Errorf("comment %s after the uploads = %+v %q found=%t, want %+v %q", anchor.id, got, quote, found, anchor.range_, anchor.quote)
		}
	}
}

type uploadOccurrence struct {
	id, quote, held string
}

func newUploadOccurrenceService(t *testing.T, seed string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, seed)
	return service, artifactID
}

func markOccurrence(t *testing.T, service *Service, artifactID, id, quote string, occurrence *int) uploadOccurrence {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: id, By: model.Actor{Kind: "user", ID: "alice"},
	}, quote, occurrence)
	if err != nil {
		t.Fatalf("mark %q with the comment %s: %v", quote, id, err)
	}
	encoded, err := json.Marshal(map[string]any{
		"artifact_id": artifactID, "mark_id": id, "version": 1,
		"quote": quote, "orphaned": false, "block_id": anchored.BlockID,
	})
	if err != nil {
		t.Fatalf("encode the anchor of the comment %s: %v", id, err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, id, encoded); err != nil {
		t.Fatalf("insert the comment %s: %v", id, err)
	}
	return uploadOccurrence{id: id, quote: quote, held: anchored.BlockID}
}

func uploadOver(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if _, err := joinedReplaceText(service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)
}

func markPlace(t *testing.T, tree *pmdoc.Node, placed uploadOccurrence) (string, string, bool) {
	t.Helper()
	range_, _, found := pmdoc.FindMark(tree, string(MarkComment), placed.id)
	if !found {
		return "", "", false
	}
	at, ok := pmdoc.ContainingTextblock(tree, range_.From)
	if !ok || at.Node == nil {
		t.Fatalf("the mark of the comment %s lies in no textblock of\n%s", placed.id, treeMarkdown(tree))
	}
	block, err := pmdoc.BlockIDForRange(tree, range_)
	if err != nil {
		t.Fatalf("the block of the comment %s's mark: %v", placed.id, err)
	}
	return blockTextOf(at.Node), block, true
}

func blockTextOf(block *pmdoc.Node) string {
	var text strings.Builder
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if node.Type == "text" {
			text.WriteString(node.Text)
		}
		return true
	})
	return text.String()
}

func requireMarkedIn(t *testing.T, service *Service, artifactID string, placed uploadOccurrence, when, where string) {
	t.Helper()
	tree := liveTree(t, service, artifactID)
	text, block, found := markPlace(t, tree, placed)
	if !found || text != where {
		t.Errorf("%s: the comment %s on %q is marked in %q (found=%t), want it on the %q of %q",
			when, placed.id, placed.quote, text, found, placed.quote, where)
		return
	}
	if named := anchorBlockID(t, service, "comments", placed.id); named != block {
		t.Errorf("%s: the comment %s's row names the block %q, want %q, the block its mark lies in",
			when, placed.id, named, block)
	}
}

func requireMarkedAcrossBlocks(t *testing.T, service *Service, artifactID string, placed uploadOccurrence) {
	t.Helper()
	_, block, found := markPlace(t, liveTree(t, service, artifactID), placed)
	if !found || block != "" {
		t.Errorf("the comment %s on %q is marked (found=%t) in the one block %q, want its mark across the top-level blocks",
			placed.id, placed.quote, found, block)
	}
	if named := anchorBlockID(t, service, "comments", placed.id); named != placed.held {
		t.Errorf("the comment %s's row names the block %q after the upload, want the %q it held", placed.id, named, placed.held)
	}
	requireClearRecorded(t, service, placed, nil)
}

func requireClearedByTheUpload(t *testing.T, service *Service, artifactID string, placed uploadOccurrence) {
	t.Helper()
	if text, _, found := markPlace(t, liveTree(t, service, artifactID), placed); found {
		t.Errorf("the comment %s on %q is marked again in %q after the upload, want no mark", placed.id, placed.quote, text)
	}
	if stored := loadAnchor(t, service, "comments", placed.id); !stored.Orphaned {
		t.Errorf("the comment %s's row after the upload is not orphaned, want it orphaned", placed.id)
	}
	if block := anchorBlockID(t, service, "comments", placed.id); block != "" {
		t.Errorf("the comment %s's row names the block %q after the upload, want none", placed.id, block)
	}
	var cleared []string
	if placed.held != "" {
		cleared = []string{placed.held}
	}
	requireClearRecorded(t, service, placed, cleared)
}

func requireClearRecorded(t *testing.T, service *Service, placed uploadOccurrence, want []string) {
	t.Helper()
	onTheRow := ""
	if len(want) > 0 {
		onTheRow = want[len(want)-1]
	}
	var recorded string
	if err := service.store.Pool.QueryRow(context.Background(),
		`select coalesce(anchor->>'cleared_block_id', '') from comments where id = $1`, placed.id).Scan(&recorded); err != nil {
		t.Fatalf("read the cleared block id of the comment %s: %v", placed.id, err)
	}
	if recorded != onTheRow {
		t.Errorf("the comment %s's row records cleared_block_id %q, want %q", placed.id, recorded, onTheRow)
	}
	rows, err := service.store.Pool.Query(context.Background(), `
		select payload->>'cleared_block_id' from events
		where payload->>'id' = $1 and payload ? 'cleared_block_id' order by id
	`, placed.id)
	if err != nil {
		t.Fatalf("read the clear events of the comment %s: %v", placed.id, err)
	}
	defer rows.Close()
	var carried []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan a clear event of the comment %s: %v", placed.id, err)
		}
		carried = append(carried, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the clear events of the comment %s: %v", placed.id, err)
	}
	if !slices.Equal(carried, want) {
		t.Errorf("the comment %s's events carry the cleared block ids %v, want %v", placed.id, carried, want)
	}
}

func calloutHoldingText(id, text string) string {
	named := "kind=\"note\" title=\"\""
	if id != "" {
		named = "#" + id + " " + named
	}
	return ":::callout{" + named + "}\n" + text + "\n:::\n"
}

func TestAnUploadMarksAQuoteAgainOnlyAtTheOccurrenceThatStandsForIt(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, seed, quote, upload string
		occurrence                *int
	}{
		{name: "Q then Q uploaded as Q", seed: "Q then Q\n", quote: "Q", occurrence: new(0), upload: "Q\n"},
		{name: "Q then Q uploaded changed", seed: "Q then Q\n", quote: "Q", occurrence: new(0), upload: "Q then Q!\n"},
		{
			name: "two links swapped", seed: "[red Q](/red); [blue Q](/blue)\n", quote: "Q", occurrence: new(0),
			upload: "[blue Q](/blue); [red Q](/red)\n",
		},
		{name: "Q uploaded as Q Q", seed: "Q\n", quote: "Q", upload: "Q Q\n"},
		{name: "a mark across top-level blocks, the second deleted", seed: "A\n\nB\n", quote: "A B", upload: "A\n"},
		{
			name: "red Q deleted, blue Q changed and a paragraph added", seed: "red Q\n\nblue Q\n", quote: "Q", occurrence: new(0),
			upload: "blue Q!\n\nUnrelated.\n",
		},
		{
			name: "two items swapped and edited", seed: "- TBD\n\n  see alpha\n- TBD\n\n  see beta\n", quote: "see", occurrence: new(0),
			upload: "- TBD\n\n  see beta!\n- TBD\n\n  see alpha!\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newUploadOccurrenceService(t, row.seed)
			placed := markOccurrence(t, service, artifactID, uploadCommentID(0), row.quote, row.occurrence)
			uploadOver(t, service, artifactID, row.upload)
			requireClearedByTheUpload(t, service, artifactID, placed)
		})
	}

	t.Run("a callout under the paragraph's id holding one Q", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "Q then Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		uploadOver(t, service, artifactID, calloutHoldingText(placed.held, "Q"))
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("a mark across top-level blocks, both kept", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "A\n\nB\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "A B", nil)
		if placed.held != "" {
			t.Fatalf("the mark across the top-level blocks pinned the block %q, want none", placed.held)
		}
		uploadOver(t, service, artifactID, "A\n\nB\n")
		requireMarkedAcrossBlocks(t, service, artifactID, placed)
	})

	t.Run("two paragraphs holding one block id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "red Q\n\nblue Q\n")
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[1].Attrs.BlockID = tree.Children[0].Attrs.BlockID
			return tree
		})
		red := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		blue := markOccurrence(t, service, artifactID, uploadCommentID(1), "Q", new(1))
		before := liveTree(t, service, artifactID)
		for _, placed := range []struct {
			comment uploadOccurrence
			where   string
		}{{red, "red Q"}, {blue, "blue Q"}} {
			if text, _, found := markPlace(t, before, placed.comment); !found || text != placed.where {
				t.Fatalf("before the upload the comment %s is marked in %q (found=%t), want %q",
					placed.comment.id, text, found, placed.where)
			}
		}

		uploadOver(t, service, artifactID, "red Q\n\nblue Q\n\nDelta.\n")

		requireMarkedIn(t, service, artifactID, red, "after the upload", "red Q")
		requireMarkedIn(t, service, artifactID, blue, "after the upload", "blue Q")
	})

	t.Run("a new callout in the marked paragraphs' place", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t,
			"::::callout{#k kind=\"note\" title=\"\"}\nAlpha X\n\nY omega\n::::\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "X Y", nil)
		if placed.held != "k" {
			t.Fatalf("the mark across the callout's paragraphs pinned the block %q, want the callout k", placed.held)
		}
		uploadOver(t, service, artifactID,
			"::::callout{#k kind=\"note\" title=\"\"}\n"+calloutHoldingText("new", "X Y")+"::::\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("an uploaded callout that writes the repeated id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, repeatedCalloutSeed)
		repeatTheCalloutID(t, service, artifactID)
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", nil)
		uploadOver(t, service, artifactID, calloutHoldingText("k", "A")+"\n"+calloutHoldingText("k", "Q"))
		requireMarkedIn(t, service, artifactID, placed, "after the upload", "Q")
	})

	t.Run("an uploaded callout that names no id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, repeatedCalloutSeed)
		repeatTheCalloutID(t, service, artifactID)
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", nil)
		uploadOver(t, service, artifactID,
			calloutHoldingText("k", "A")+"\n"+calloutHoldingText("", "Q!")+"\n"+calloutHoldingText("k", "B"))
		requireMarkedIn(t, service, artifactID, placed, "after the upload", "Q!")
	})

	t.Run("two uploaded callouts that write the repeated id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, calloutHoldingText("k", "Q"))
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			nested, err := pmdoc.Parse("- Item.\n\n" + calloutHoldingText("nested", "Inside."))
			if err != nil {
				t.Fatalf("parse the list and the nested callout: %v", err)
			}
			list, callout := nested.Children[0], nested.Children[1]
			callout.SetID("k")
			item := list.Children[0]
			item.Children = append(item.Children, callout)
			tree.Children = append(tree.Children, list)
			return tree
		})
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", nil)
		uploadOver(t, service, artifactID, calloutHoldingText("k", "Q!")+"\n"+calloutHoldingText("k", "Q!"))
		requireClearedByTheUpload(t, service, artifactID, placed)
	})
}

var repeatedCalloutSeed = calloutHoldingText("k", "A") + "\n" +
	calloutHoldingText("old", "Q") + "\n" + calloutHoldingText("second", "B")

func repeatTheCalloutID(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[len(tree.Children)-1].SetID("k")
		return tree
	})
}

func TestAnUploadKeepsAClosedAnchorsBlockIDWhileABlockHoldsIt(t *testing.T) {
	t.Parallel()
	for _, closed := range []struct {
		name, table, insert string
		kind                MarkKind
	}{
		{name: "a resolved comment", table: "comments", kind: MarkComment, insert: resolvedCommentInsert},
		{name: "an answered ask", table: "asks", kind: MarkAsk, insert: answeredAskInsert},
	} {
		for _, mark := range []struct {
			name   string
			marked bool
		}{
			{name: "its mark already gone", marked: false},
			{name: "its mark removed by the upload", marked: true},
		} {
			t.Run(closed.name+", "+mark.name, func(t *testing.T) {
				t.Parallel()
				service, artifactID, first := newTwoEqualParagraphsService(t)
				const id = "00000000-0000-4000-8000-0000000000d1"
				if mark.marked {
					markFirstSame(t, service, artifactID, closed.kind, id, first)
				}
				insertUploadRow(t, service, closed.table, closed.insert, id, map[string]any{
					"artifact_id": artifactID, "mark_id": id, "version": 1,
					"quote": "Same.", "orphaned": !mark.marked, "block_id": first,
				})

				uploadOver(t, service, artifactID, "Same.\n\nOther.\n")

				after := requireUploadedSameHolds(t, service, artifactID, first)
				if _, _, found := pmdoc.FindMark(after, string(closed.kind), id); found {
					t.Errorf("the upload wrote the mark of %s again, want no mark", closed.name)
				}
				if block, cleared := anchorBlockAndClear(t, service, closed.table, id); block != first || cleared != "" {
					t.Errorf("%s names the block %q and records cleared_block_id %q after the upload, want %q, which the uploaded Same. holds, and no clear",
						closed.name, block, cleared, first)
				}
			})
		}
	}
}

func TestAClosedRowOnAnOpenRowsMarkKeepsItsBlockIDWhereTheUploadClearsTheOpenRows(t *testing.T) {
	t.Parallel()
	const (
		markID   = "m1"
		openID   = "00000000-0000-4000-8000-0000000000e1"
		closedID = "00000000-0000-4000-8000-0000000000e2"
	)
	for _, open := range []struct {
		name, table, insert string
		kind                MarkKind
	}{
		{name: "an open comment", table: "comments", kind: MarkComment, insert: openCommentInsert},
		{name: "an open ask", table: "asks", kind: MarkAsk, insert: openAskInsert},
	} {
		t.Run(open.name+" and a resolved comment on its mark", func(t *testing.T) {
			t.Parallel()
			service, artifactID, first := newTwoEqualParagraphsService(t)
			markFirstSame(t, service, artifactID, open.kind, markID, first)
			anchor := map[string]any{
				"artifact_id": artifactID, "mark_id": markID, "version": 1,
				"quote": "Same.", "orphaned": false, "block_id": first,
			}
			insertUploadRow(t, service, open.table, open.insert, openID, anchor)
			insertUploadRow(t, service, "comments", resolvedCommentInsert, closedID, anchor)

			uploadOver(t, service, artifactID, "Same.\n\nOther.\n")

			requireUploadedSameHolds(t, service, artifactID, first)
			if stored := loadAnchor(t, service, open.table, openID); !stored.Orphaned {
				t.Errorf("%s is not orphaned after the upload left its mark no place, want it orphaned", open.name)
			}
			if block, cleared := anchorBlockAndClear(t, service, open.table, openID); block != "" || cleared != first {
				t.Errorf("%s names the block %q and records cleared_block_id %q after the upload, want none and the clear of %q",
					open.name, block, cleared, first)
			}
			if block, cleared := anchorBlockAndClear(t, service, "comments", closedID); block != first || cleared != "" {
				t.Errorf("the resolved comment names the block %q and records cleared_block_id %q after the upload, want %q, which the uploaded Same. holds, and no clear",
					block, cleared, first)
			}
		})
	}
}

func TestAnUploadDecidesEachRowOnAMarkByItsOwnBlockID(t *testing.T) {
	t.Parallel()
	anchorOn := func(artifactID, markID, quote string, block any) map[string]any {
		anchor := map[string]any{"artifact_id": artifactID, "mark_id": markID, "version": 1, "quote": quote, "orphaned": false}
		if block != nil {
			anchor["block_id"] = block
		}
		return anchor
	}

	t.Run("a row naming the marked block beside an earlier row naming none", func(t *testing.T) {
		t.Parallel()
		const (
			namesNone  = "00000000-0000-4000-8000-0000000000f1"
			namesFirst = "00000000-0000-4000-8000-0000000000f2"
		)
		service, artifactID, first := newTwoEqualParagraphsService(t)
		markFirstSame(t, service, artifactID, MarkComment, "m1", first)
		insertUploadRow(t, service, "comments", openCommentInsert, namesNone, anchorOn(artifactID, "m1", "Same.", nil))
		insertUploadRow(t, service, "comments", openCommentInsert, namesFirst, anchorOn(artifactID, "m1", "Same.", first))

		uploadOver(t, service, artifactID, "Same.\n\nOther.\n")

		requireUploadedSameHolds(t, service, artifactID, first)
		if block, cleared := anchorBlockAndClear(t, service, "comments", namesFirst); block != "" || cleared != first {
			t.Errorf("the comment naming the first Same. names the block %q and records cleared_block_id %q after the upload, want none and the clear of %q: the upload gives its mark no place",
				block, cleared, first)
		}
		if block, cleared := anchorBlockAndClear(t, service, "comments", namesNone); block != "" || cleared != "" {
			t.Errorf("the comment naming no block names the block %q and records cleared_block_id %q after the upload, want neither", block, cleared)
		}
	})

	t.Run("a row whose block stands beside an earlier row naming a block none holds", func(t *testing.T) {
		t.Parallel()
		const (
			namesGone  = "00000000-0000-4000-8000-0000000000f3"
			namesAlpha = "00000000-0000-4000-8000-0000000000f4"
		)
		service, artifactID := newUploadOccurrenceService(t, "Alpha.\n\nBeta.\n")
		alpha := liveTree(t, service, artifactID).Children[0].ID()
		if alpha == "" {
			t.Fatal("the paragraph Alpha. carries no block id")
		}
		insertUploadRow(t, service, "comments", openCommentInsert, namesGone, anchorOn(artifactID, "m-gone", "Alpha.", "no-such-block"))
		insertUploadRow(t, service, "comments", openCommentInsert, namesAlpha, anchorOn(artifactID, "m-gone", "Alpha.", alpha))

		uploadOver(t, service, artifactID, "Alpha.\n\nGamma.\n")

		if after := liveTree(t, service, artifactID); after.Children[0].ID() != alpha {
			t.Fatalf("the uploaded Alpha. holds the id %q, want the live Alpha.'s %q", after.Children[0].ID(), alpha)
		}
		if block, _ := anchorBlockAndClear(t, service, "comments", namesAlpha); block != alpha {
			t.Errorf("the comment naming Alpha. names the block %q after the upload, want %q, which the uploaded Alpha. stands for and holds", block, alpha)
		}
		if block, cleared := anchorBlockAndClear(t, service, "comments", namesGone); block != "" || cleared != "no-such-block" {
			t.Errorf("the comment naming a block no block holds names the block %q and records cleared_block_id %q after the upload, want none and the clear of %q",
				block, cleared, "no-such-block")
		}
	})
}

const (
	openCommentInsert = `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Open comment', $2)
	`
	resolvedCommentInsert = `
		insert into comments (id, issue_key, author, body, anchor, resolved, resolved_by, resolved_at)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Resolved comment', $2, true,
			'{"kind":"user","id":"alice"}', now())
	`
	openAskInsert = `
		insert into asks (id, issue_key, author, question, anchor, state)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Open ask', $2, 'open')
	`
	answeredAskInsert = `
		insert into asks (id, issue_key, author, question, anchor, state, answer)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Answered ask', $2, 'answered', '{"text":"Yes."}')
	`
)

func newTwoEqualParagraphsService(t *testing.T) (*Service, string, string) {
	t.Helper()
	service, artifactID := newUploadOccurrenceService(t, "Same.\n\nSame.\n")
	live := liveTree(t, service, artifactID)
	first, second := live.Children[0].ID(), live.Children[1].ID()
	if first == "" || first == second {
		t.Fatalf("the two paragraphs hold the ids %q and %q, want an id of each one's own", first, second)
	}
	return service, artifactID, first
}

func markFirstSame(t *testing.T, service *Service, artifactID string, kind MarkKind, id, first string) {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: kind, ID: id, By: model.Actor{Kind: "user", ID: "alice"},
	}, "Same.", new(0))
	if err != nil {
		t.Fatalf("mark the first Same. with the %s mark %s: %v", kind, id, err)
	}
	if anchored.BlockID != first {
		t.Fatalf("the %s mark %s lies in the block %q, want the first Same.'s %q", kind, id, anchored.BlockID, first)
	}
}

func insertUploadRow(t *testing.T, service *Service, table, insert, id string, anchor map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(anchor)
	if err != nil {
		t.Fatalf("encode the anchor of the %s row %s: %v", table, id, err)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert of the %s row %s: %v", table, id, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, insert, id, encoded); err != nil {
		t.Fatalf("insert the %s row %s: %v", table, id, err)
	}
	if table == "asks" {
		if _, err := service.events.Append(ctx, tx, model.Event{
			IssueKey: new("DOC-1"), Type: "ask.opened", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.NewAskEventPayload(model.Ask{ID: id}, model.ReferenceChanges{}, ""),
		}); err != nil {
			t.Fatalf("append the event that opened the ask %s: %v", id, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s row %s: %v", table, id, err)
	}
}

func requireUploadedSameHolds(t *testing.T, service *Service, artifactID, first string) *pmdoc.Node {
	t.Helper()
	after := liveTree(t, service, artifactID)
	if len(after.Children) != 2 || after.Children[0].ID() != first {
		t.Fatalf("the upload left\n%s\nunder the ids %v, want the uploaded Same. first, holding the first live Same.'s id %q",
			treeMarkdown(after), blockIDsOfTree(after), first)
	}
	return after
}

func versionTokens(t *testing.T, service *Service, artifactID string, number int) (stored, held string) {
	t.Helper()
	var head int64
	if err := service.store.Pool.QueryRow(t.Context(), `
		select coalesce(document_token, ''), head_version from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, number).Scan(&stored, &head); err != nil {
		t.Fatalf("read the token of version %d: %v", number, err)
	}
	rows, err := service.store.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1 and version <= $2 order by version`, artifactID, head)
	if err != nil {
		t.Fatalf("read the document at version %d: %v", number, err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the document at version %d: %v", number, err)
	}
	doc := newDocumentCopy()
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply an update of version %d: %v", number, err)
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the tree of version %d: %v", number, err)
	}
	if held, err = nodeToken(tree); err != nil {
		t.Fatalf("take the token of version %d: %v", number, err)
	}
	return stored, held
}

func TestAnUploadsVersionHoldsTheTokenOfTheDocumentItWrote(t *testing.T) {
	t.Parallel()
	const seed = "The first paragraph.\n\nThe second paragraph.\n\nThe third paragraph.\n"
	const edited = "The first paragraph.\n\nAnother paragraph.\n\nThe third paragraph.\n"
	for _, test := range []struct {
		name, upload string
		anchors      []uploadAnchor
		unchanged    bool
	}{
		{name: "beside a comment", upload: edited, anchors: []uploadAnchor{{MarkComment, "first"}}},
		{name: "beside an ask", upload: edited, anchors: []uploadAnchor{{MarkAsk, "first"}}},
		{name: "beside a suggestion", upload: edited, anchors: []uploadAnchor{{MarkSuggestion, "first"}}},
		{name: "beside two comments, the quote of one gone", upload: edited, anchors: []uploadAnchor{{MarkComment, "second"}, {MarkComment, "third"}}},
		{name: "with no anchor", upload: edited},
		{name: "of the text the document holds", upload: seed, anchors: []uploadAnchor{{MarkComment, "first"}}, unchanged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newResidentReadService(t, seed)
			placeUploadAnchors(t, service, artifactID, test.anchors)
			alice := model.Actor{Kind: "user", ID: "alice"}
			base := liveDocumentToken(t, service, artifactID)
			var written WrittenText
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				written, err = WriteDocumentText(ctx, service, artifactID, test.upload, alice, nil, false, base)
				return err
			}); err != nil {
				t.Fatalf("upload: %v", err)
			}
			for _, when := range []string{"after the upload", "after its settlement"} {
				stored, held := versionTokens(t, service, artifactID, written.Version.Number)
				if test.unchanged && stored != "" {
					t.Errorf("%s version %d holds the token %s, want none, since the upload wrote nothing", when, written.Version.Number, stored)
				}
				if !test.unchanged && stored != held {
					t.Errorf("%s version %d holds the token %s, want the one of the document at that version, %s", when, written.Version.Number, stored, held)
				}
				markdown, token, err := service.TextWithToken(t.Context(), artifactID)
				if err != nil || markdown != test.upload || token != held {
					t.Errorf("%s the document reads %q under the token %s (%v), want %q under %s", when, markdown, token, err, test.upload, held)
				}
				settleCurrentGeneration(t, service, artifactID)
			}
			_, token, err := service.TextWithToken(t.Context(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "An added paragraph."}}, alice, &model.EditPrecondition{Document: token}); err != nil {
				t.Errorf("an edit that names the token read after the upload answered %v, want it taken", err)
			}
		})
	}
}

func TestEachStoredVersionHoldsTheTokenOfItsDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newResidentReadService(t, "The first paragraph.\n\nThe second paragraph.\n")
	placeUploadAnchors(t, service, artifactID, []uploadAnchor{{MarkComment, "first"}, {MarkAsk, "second"}})
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	add := func(markdown string) {
		t.Helper()
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, alice, nil); err != nil {
			t.Fatalf("add %q: %v", markdown, err)
		}
	}
	newest := func() (number int) {
		t.Helper()
		if err := service.store.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
			t.Fatalf("read the newest version: %v", err)
		}
		return number
	}
	for _, write := range []struct {
		name  string
		store func(ctx context.Context) error
	}{
		{"a settlement", nil},
		{"a named version", func(ctx context.Context) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named", alice)
			return err
		}},
		{"an upload", func(ctx context.Context) error {
			_, err := WriteDocumentText(ctx, service, artifactID, "The first paragraph.\n\nThe second paragraph.\n\nUploaded.\n", alice, nil, false, liveDocumentToken(t, service, artifactID))
			return err
		}},
		{"a close", func(ctx context.Context) error {
			return service.PrepareIssueClose(ctx, "DOC-1", nil)
		}},
	} {
		before := newest()
		add("Added before " + write.name + ".")
		if write.store == nil {
			settleCurrentGeneration(t, service, artifactID)
		} else if err := joinedWrite(service, write.store); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		after := newest()
		if after == before {
			t.Fatalf("%s stored no version", write.name)
		}
		for number := before + 1; number <= after; number++ {
			if stored, held := versionTokens(t, service, artifactID, number); stored != held {
				t.Errorf("version %d, of %s, holds the token %q, want the one of the document at that version, %s", number, write.name, stored, held)
			}
		}
	}
}
