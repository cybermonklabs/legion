package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// uploadAnchor is one open anchor a test places before an upload: a comment, or the one ask a
// document may hold in these tests (insertAnchoredAsk's fixed id).
type uploadAnchor struct {
	kind  MarkKind
	quote string
}

// placedAnchor is an open anchor as the room held it before the upload: its row, its mark's range
// and its mark's attributes.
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

// placeUploadAnchors marks each of anchors in the room with an open row behind it, as a comment or
// an ask anchors itself, and returns them as the room then holds them.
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
		default:
			t.Fatalf("no row anchors a %s mark", anchor.kind)
		}
		placed = append(placed, placedAnchor{uploadAnchor: anchor, id: id, table: table})
	}
	readPlacedUploadAnchors(t, service, artifactID, placed)
	return placed
}

// readPlacedUploadAnchors checks the marks and records their ranges and attributes before any upload.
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

// placeUploadComments places the size test's disjoint comment marks through MarkQuote
// and inserts their rows in the same transaction. The size test takes its baseline after this.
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

// treeMarkdown is tree rendered for a failure message, or why it does not render.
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

// An upload over open anchors leaves the room the text it uploaded with each anchor on the text
// it re-anchors to: the occurrence of its quote standing for the marked one, in the block
// standing for the block that held the mark, under the attributes the anchor had. An anchor
// whose quote the upload deleted leaves the document, and its row orphans at settlement.
func TestAnUploadLeavesTheAnchorsOnTheTextItKeeps(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload string
		anchors            []uploadAnchor
		orphaned           []string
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
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			placed := placeUploadAnchors(t, service, artifactID, test.anchors)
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
			orphaned := map[string]bool{}
			for _, quote := range test.orphaned {
				orphaned[quote] = true
			}
			for _, anchor := range placed {
				from := anchor.range_.From
				want, err := pmdoc.FindQuote(target, anchor.quote, nil, &from)
				if errors.Is(err, pmdoc.ErrTargetNotFound) {
					if !orphaned[anchor.quote] {
						t.Fatalf("the upload drops %q, which the case does not expect to orphan", anchor.quote)
					}
					if _, _, found := pmdoc.FindMark(after, string(anchor.kind), anchor.id); found {
						t.Errorf("%s %s over the deleted %q is still in the room", anchor.kind, anchor.id, anchor.quote)
					}
					continue
				}
				if err != nil {
					t.Fatalf("find %q in the upload: %v", anchor.quote, err)
				}
				if orphaned[anchor.quote] {
					t.Fatalf("the upload keeps %q, which the case expects to orphan", anchor.quote)
				}
				got, _, found := pmdoc.FindMark(after, string(anchor.kind), anchor.id)
				if !found || got != want {
					t.Errorf("%s %s over %q after the upload = %+v found=%t, want %+v", anchor.kind, anchor.id, anchor.quote, got, found, want)
				}
				if attrs, found := pmdoc.FindMarkAttrs(after, string(anchor.kind), anchor.id); !found || !sameMarkAttrs(t, string(anchor.kind), attrs, anchor.attrs) {
					t.Errorf("%s %s attributes after the upload = %v, want %v", anchor.kind, anchor.id, attrs, anchor.attrs)
				}
			}

			settleCurrentGeneration(t, service, artifactID)
			for _, anchor := range placed {
				if stored := loadAnchor(t, service, anchor.table, anchor.id); stored.Orphaned != orphaned[anchor.quote] {
					t.Errorf("%s %s row after settlement orphaned=%t, want %t", anchor.kind, anchor.id, stored.Orphaned, orphaned[anchor.quote])
				}
			}
		})
	}

	// One live paragraph uploaded as two that hold the quote stands for neither of them: the
	// paragraph type occurs once in the live run and twice in the upload's, so the comment on it
	// is orphaned, where an anchor of a block the upload leaves alone stays where it stood. The
	// row stands apart from the table above, which reads where each anchor lands from the
	// quote's place in the uploaded tree.
	t.Run("a quote that moved", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "The quick brown fox\n\nA slow brown cat\n")
		placed := placeUploadAnchors(t, service, artifactID, []uploadAnchor{
			{kind: MarkComment, quote: "brown fox"},
			{kind: MarkAsk, quote: "slow brown"},
		})
		moved, kept := placed[0], placed[1]

		if _, err := joinedReplaceText(service, artifactID,
			"A new first paragraph.\n\nThe very quick brown fox\n\nA slow brown cat\n",
			model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("upload: %v", err)
		}

		after := liveTree(t, service, artifactID)
		if _, quote, found := pmdoc.FindMark(after, string(moved.kind), moved.id); found {
			t.Errorf("the comment on %q is marked again over %q, want no mark: no uploaded block stands for the paragraph it stood in",
				moved.quote, quote)
		}
		if _, quote, found := pmdoc.FindMark(after, string(kept.kind), kept.id); !found || quote != kept.quote {
			t.Errorf("the ask on %q after the upload covers %q found=%t, want the paragraph the upload left alone",
				kept.quote, quote, found)
		}
		settleCurrentGeneration(t, service, artifactID)
		if stored := loadAnchor(t, service, moved.table, moved.id); !stored.Orphaned {
			t.Errorf("the comment on %q after settlement is not orphaned, want it orphaned", moved.quote)
		}
		if stored := loadAnchor(t, service, kept.table, kept.id); stored.Orphaned {
			t.Errorf("the ask on %q after settlement is orphaned, want it on the text the upload kept", kept.quote)
		}
	})
}

// An upload that moves an open anchor's quote into the one block standing for the block that
// held its mark, where the schema allows no mark of its type - an ask's into a code block - is
// refused as the caller's markdown (ErrInvalidMarkdown, which the routes answer 400), naming the
// anchor and the place its text landed in, never as a document outside its schema (a 500 or a
// repair), and the room keeps the tree it held. The place named is the one block the mark could
// have stood in: another block holding the quote stands for no block of the live document, so the
// mark could never land there.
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
			// The front matter stands before the unchanged paragraph, where the live run is
			// empty, so it stands for nothing; the code block stands for the marked paragraph,
			// one against one.
			want: `the open ask anchored on "run the tests" would land in a code block`,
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

// An upload that leaves an open anchor no block standing for the one its mark lay in, or that
// block no occurrence standing for the marked one, is taken: the anchor keeps no mark, and the
// refresh of the upload's own write orphans it and clears its block id. It is refused only where
// the one place the mark would stand allows no mark of its type (an ask's in a code block, above).
func TestAnUploadThatLeavesNoStandInForAnAnchorOrphansIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, upload, quote string
		kind                      MarkKind
	}{
		{
			// After the unchanged Intro., one live block faces three uploaded ones, so none
			// stands for the paragraph the ask's mark lay in.
			name:   "an ask into two code blocks",
			seed:   "Intro.\n\nrun the tests\n",
			quote:  "run the tests",
			upload: "Intro.\n\n```\nrun the tests\n```\n\nAnd again:\n\n```\nrun the tests\n```\n",
			kind:   MarkAsk,
		},
		{
			// The code block stands for the paragraph, one against one, but the quote stands
			// once in the live block and twice in it, so no occurrence stands for the marked one.
			name:   "an ask into one code block twice",
			seed:   "Intro.\n\nrun the tests\n",
			quote:  "run the tests",
			upload: "Intro.\n\n```\nrun the tests\nand run the tests\n```\n",
			kind:   MarkAsk,
		},
		{
			// A paragraph and a front matter block differ in type and in text, so no reading
			// pairs them, and nothing stands for the paragraph the comment's mark lay in.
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

// An upload that copies an open anchor's quote where its mark is not allowed - into the front
// matter, into a code block - and keeps the block the mark stood in is taken, and the anchor
// stays on that block: the copy stands for no block of the live document, so no mark could land
// there, however near the anchor it stands.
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

// Only marks the schema allows nowhere their quote stands are the caller's, and the refusal names
// each kind of place it stands in with how many such places, the kinds in the order they were
// tried, so one pass over the markdown resolves the upload; any other refusal to re-anchor -
// one among places the schema allows no mark, and a mark type no open anchor carries - is the
// server's or the stored anchor's: a plain ErrDocSchema, which the routes answer 500 and log, never
// a document outside its schema that a route would offer to repair, and never an invalid-markdown
// answer.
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

// durableHistory is the document's stored history once every update its room applied is durable:
// its rows and their bytes, each update kept as the room applied it until a fold.
func durableHistory(t *testing.T, service *Service, artifactID string) (rows, bytes int) {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	return storedUpdateCount(t, service.store, artifactID), storedUpdateBytes(t, service.store, artifactID)
}

// An upload that changes one token far from every open anchor writes the room an update little
// larger than that token: the anchored text it leaves unchanged keeps its anchors as they were,
// rather than losing and regaining each, a re-formatting per anchor that the room and its stored
// history would keep for the document's life.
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

// uploadOccurrence is one comment an occurrence row places before its upload: the row's id, the
// quote its mark covers and the block id MarkQuote gave that mark, which the row's anchor holds
// as a create through the API holds it (insertAnchoredCommentWithID writes none).
type uploadOccurrence struct {
	id, quote, held string
}

// newUploadOccurrenceService is a service holding one document of seed, settling only when a test
// asks it to.
func newUploadOccurrenceService(t *testing.T, seed string) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, seed)
	return service, artifactID
}

// markOccurrence marks one occurrence of quote with a comment mark of its own and inserts the
// comment row behind it, its anchor holding the block id the mark landed in. occurrence is nil
// for the only match; a quote that stands twice needs its own, since two matches are ambiguous.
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

// uploadOver uploads markdown over the document, as a person replacing the whole text does, and
// settles the room afterwards, so the row each anchor is left with is the one the upload and the
// settlement that follows it leave.
func uploadOver(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if _, err := joinedReplaceText(service, artifactID, markdown, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)
}

// markPlace is where a comment's mark stands in tree: the text of the textblock its first
// character lies in, the id of the one block that holds the whole mark ("" for a mark across
// top-level blocks, which no one block holds), and whether the document holds the mark at all.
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

// blockTextOf is the text a textblock holds, its runs joined in document order.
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

// requireMarkedIn holds a comment the upload marked again: its mark lying in the textblock whose
// text is where, and its row naming the block that holds the mark.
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

// requireMarkedAcrossBlocks holds a comment whose mark spans top-level blocks, which no one block
// holds: the mark stands, and the row still names the block id it held, which the upload neither
// moved nor cleared.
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

// requireClearedByTheUpload holds a comment the upload could leave no mark: the mark gone, the row
// orphaned and naming no block, and the clear of the id it held recorded on the row and in its
// refresh event. A row that held no block id records no clear, since an empty block id names no
// block.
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

// requireClearRecorded holds the record of the clears a row took: the id the row's anchor records
// as cleared, which is the last of want, and the id each of the row's events carries, oldest
// first. An empty want asks that no clear is recorded at all.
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

// calloutHoldingText is the markdown of a callout under id holding text and no mark; an empty id
// writes a callout that names none, whose id the parse mints.
func calloutHoldingText(id, text string) string {
	named := "kind=\"note\" title=\"\""
	if id != "" {
		named = "#" + id + " " + named
	}
	return ":::callout{" + named + "}\n" + text + "\n:::\n"
}

// An upload marks an anchor's quote again only at the one occurrence that stands for the marked
// one: in the block of the uploaded text that stands for the block that held the mark, and there
// only where the quote stands once on each side. Where the block changed and holds the quote
// twice, where the live block holds it twice, where the occurrences cannot be paired, or where no
// uploaded block stands for the marked one, the anchor gets no mark and loses its block id, which
// the upload records as a clear.
func TestAnUploadMarksAQuoteAgainOnlyAtTheOccurrenceThatStandsForIt(t *testing.T) {
	t.Parallel()

	t.Run("Q then Q uploaded as Q", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "Q then Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		uploadOver(t, service, artifactID, "Q\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("a callout under the paragraph's id holding one Q", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "Q then Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		// The callout stands for the paragraph by the id its markdown writes, and the
		// occurrences still do not pair: the live block holds the quote twice.
		uploadOver(t, service, artifactID, calloutHoldingText(placed.held, "Q"))
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("Q then Q uploaded changed", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "Q then Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		uploadOver(t, service, artifactID, "Q then Q!\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("two links swapped", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "[red Q](/red); [blue Q](/blue)\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		uploadOver(t, service, artifactID, "[blue Q](/blue); [red Q](/red)\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("Q uploaded as Q Q", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", nil)
		uploadOver(t, service, artifactID, "Q Q\n")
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

	t.Run("a mark across top-level blocks, the second deleted", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "A\n\nB\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "A B", nil)
		uploadOver(t, service, artifactID, "A\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("red Q deleted, blue Q changed and a paragraph added", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "red Q\n\nblue Q\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", new(0))
		// Deleted, changed and added paragraphs of one run pair in any order, so the text cannot
		// tell which block blue Q! was: no block stands for red Q.
		uploadOver(t, service, artifactID, "blue Q!\n\nUnrelated.\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("two items swapped and edited", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "- TBD\n\n  see alpha\n- TBD\n\n  see beta\n")
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "see", new(0))
		// Swapping the items and editing both is the same upload as editing each in place.
		uploadOver(t, service, artifactID, "- TBD\n\n  see beta!\n- TBD\n\n  see alpha!\n")
		requireClearedByTheUpload(t, service, artifactID, placed)
	})

	t.Run("two paragraphs holding one block id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, "red Q\n\nblue Q\n")
		// Peers' merged edits leave one id on two blocks until a settlement repairs it, and the
		// stored anchor names no path that tells the two apart.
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
		// The callout holding A stands for its live block, and the uploaded callout writing #k a
		// second time is left out of the runs, so the marked callout faces no uploaded block; its
		// paragraph, unique in both texts, keeps its id under the uploaded callout and stands for
		// its live block there.
		uploadOver(t, service, artifactID, calloutHoldingText("k", "A")+"\n"+calloutHoldingText("k", "Q"))
		requireMarkedIn(t, service, artifactID, placed, "after the upload", "Q")
	})

	t.Run("an uploaded callout that names no id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, repeatedCalloutSeed)
		repeatTheCalloutID(t, service, artifactID)
		placed := markOccurrence(t, service, artifactID, uploadCommentID(0), "Q", nil)
		// A and B pair with themselves, and the callout naming no id stands for the marked one,
		// one against one.
		uploadOver(t, service, artifactID,
			calloutHoldingText("k", "A")+"\n"+calloutHoldingText("", "Q!")+"\n"+calloutHoldingText("k", "B"))
		requireMarkedIn(t, service, artifactID, placed, "after the upload", "Q!")
	})

	t.Run("two uploaded callouts that write the repeated id", func(t *testing.T) {
		service, artifactID := newUploadOccurrenceService(t, calloutHoldingText("k", "Q"))
		// The second holder of #k is a callout nested inside a list, which no markdown may write.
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

// repeatedCalloutSeed is a document of three callouts: one writing #k, one holding the quote a
// comment is written about, and one whose id a test moves to #k, so that two live blocks hold it.
var repeatedCalloutSeed = calloutHoldingText("k", "A") + "\n" +
	calloutHoldingText("old", "Q") + "\n" + calloutHoldingText("second", "B")

// repeatTheCalloutID gives the last callout of repeatedCalloutSeed the id the first holds, as
// peers' merged edits leave one id on two blocks.
func repeatTheCalloutID(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[len(tree.Children)-1].SetID("k")
		return tree
	})
}

// An upload writes no closed anchor's mark again - a resolved comment's, an ask's no longer open -
// and gives the row the clear's rule: it keeps its block id while a block of the document holds
// that id, and takes none otherwise, whether the live document still held its mark or a peer had
// taken it before. The stand-in rule an open anchor's block follows would clear the id here: of
// two equal live paragraphs and one uploaded, no block stands for either, though the uploaded one
// keeps the first one's id.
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

// A closed row that names the mark an open row names takes the clear's rule all the same, never
// the verdict the upload gives the open row: a browser-made mark's id is not its row's id, so two
// rows can name one mark. The upload leaves the open row's mark no place, so the open row loses
// its block id, while the uploaded Same. holds the id the closed row holds, which the closed row
// keeps. A refresh reads what a write knows of a mark by its type and id, so only a closed row of
// the open row's own kind reads the open row's verdict; a resolved comment beside an open ask on
// one mark id reads none.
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

// The rows the closed-anchor upload tests insert, each taking its id ($1) and its anchor ($2).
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

// newTwoEqualParagraphsService is a service holding one document of two paragraphs reading
// Same., and the id the first of them holds.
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

// markFirstSame marks the first Same. with a kind mark of id, which lies in the block first.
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

// insertUploadRow inserts the row insert writes into table under id with anchor, and gives an ask
// the event that opened it, which an ask's refresh builds its own event from.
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

// requireUploadedSameHolds holds an upload of Same. and Other. over newTwoEqualParagraphsService's
// document to its uploaded Same. holding the first live Same.'s id, and answers the tree it left.
func requireUploadedSameHolds(t *testing.T, service *Service, artifactID, first string) *pmdoc.Node {
	t.Helper()
	after := liveTree(t, service, artifactID)
	if len(after.Children) != 2 || after.Children[0].ID() != first {
		t.Fatalf("the upload left\n%s\nunder the ids %v, want the uploaded Same. first, holding the first live Same.'s id %q",
			treeMarkdown(after), blockIDsOfTree(after), first)
	}
	return after
}
