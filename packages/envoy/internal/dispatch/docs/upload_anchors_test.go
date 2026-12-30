package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
}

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
			name: "a comment into the front matter", kind: MarkComment, quote: "Hello world",
			seed: "Hello world\n\nIntro.\n", upload: "---\ntitle: Hello world\n---\n\nIntro.\n",
			want: `the open comment anchored on "Hello world" would land in the front matter`,
		},
		{
			name: "an ask into the front matter and a code block", kind: MarkAsk, quote: "run the tests",
			seed:   "Intro.\n\nrun the tests\n",
			upload: "---\ntitle: run the tests\n---\n\nIntro.\n\n```\nrun the tests\n```\n",
			want:   `the open ask anchored on "run the tests" would land in the front matter and a code block`,
		},
		{
			name: "an ask into a code block where it stood and the front matter far above", kind: MarkAsk, quote: "run the tests",
			seed: "Filler one opens the document and says nothing of the tests.\n\nFiller two says as little, at as much length.\n\nFiller three carries on in the same vein.\n\nrun the tests\n",
			upload: "---\ntitle: run the tests\n---\n\nFiller one opens the document and says nothing of the tests.\n\n" +
				"Filler two says as little, at as much length.\n\nFiller three carries on in the same vein.\n\n```\nrun the tests\n```\n",
			want: `the open ask anchored on "run the tests" would land in a code block and the front matter`,
		},
		{
			name: "an ask into two code blocks", kind: MarkAsk, quote: "run the tests",
			seed:   "Intro.\n\nrun the tests\n",
			upload: "Intro.\n\n```\nrun the tests\n```\n\nAnd again:\n\n```\nrun the tests\n```\n",
			want: `the open ask anchored on "run the tests" would land in two code blocks, where its mark is not allowed, ` +
				`and the upload leaves its quote nowhere it may stand; move that text out of them, or resolve the ask first`,
		},
		{
			name: "an ask into one code block twice", kind: MarkAsk, quote: "run the tests",
			seed:   "Intro.\n\nrun the tests\n",
			upload: "Intro.\n\n```\nrun the tests\nand run the tests\n```\n",
			want: `the open ask anchored on "run the tests" would land in a code block, where its mark is not allowed, ` +
				`and the upload leaves its quote nowhere it may stand; move that text out of it, or resolve the ask first`,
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
			var written WrittenText
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				written, err = WriteDocumentText(ctx, service, artifactID, test.upload, alice, nil, false, nil)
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
			_, err := WriteDocumentText(ctx, service, artifactID, "The first paragraph.\n\nThe second paragraph.\n\nUploaded.\n", alice, nil, false, nil)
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
