package docs

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// generatedShapeEdit is one API edit of TestAnEditOfAGeneratedShapeStoresWhatAnUploadStores: it
// writes a shape into a document whose text is `Start.`, through the service's own write (ApplyOps,
// or an accept of a suggestion over `Start.`), and result is the text an upload of the edited
// document is sent.
type generatedShapeEdit struct {
	name   string
	apply  func(service *Service, artifactID, markdown string) error
	result func(markdown string) string
}

// generatedShapeEdits are the edits a writer's markdown reaches a document through: an insert of
// it after `Start.`, a replace of `Start.` with it, which goes inline where it is one paragraph of
// text and as blocks otherwise (applyReplace), and an accepted suggestion over `Start.` whose
// replacement it is.
var generatedShapeEdits = []generatedShapeEdit{
	{"an insert", func(service *Service, artifactID, markdown string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, generatedShapeWriter, nil)
		return err
	}, func(markdown string) string { return "Start.\n\n" + markdown }},
	{"a replace", func(service *Service, artifactID, markdown string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Start.", With: strings.TrimSuffix(markdown, "\n")}}, generatedShapeWriter, nil)
		return err
	}, func(markdown string) string { return markdown }},
	{"an accepted suggestion", func(service *Service, artifactID, markdown string) error {
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: generatedShapeWriter}, "Start.", nil); err != nil {
			return err
		}
		return joinedAcceptSuggestion(service, artifactID, "s1", strings.TrimSuffix(markdown, "\n"), model.Actor{Kind: "user", ID: "alice"})
	}, func(markdown string) string { return markdown }},
}

// generatedShapeWriter is the agent each edit is written as.
var generatedShapeWriter = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// An API edit of a text stores what an upload of it stores (R1), over the deep review's shapes
// (reviewshapes.Shapes): each shape whose upload takes a tier of the write path's fallback (its
// rule's tree reads back otherwise), every 100th other shape main stores, and every shape main
// refuses (reviewshapes.MainRefuses); with DOCS_REVIEW_SHAPES_FULL=1, every shape. Each is written
// by each generatedShapeEdit into a document of its own, with and without a comment's anchor over
// `Start.`, and settled. A shape main stores is never refused, and the edit's latest version is
// the text an upload of the edited document stores; one main refuses is refused, or stored so too
// where the upload stores it. The anchor stays wherever main's edit keeps it: an insert leaves
// `Start.` as it is, a replace carries the anchor onto the text it writes, refusing blocks that
// hold no line of text to carry it (markBlockReplacement), and an accept carries it onto text that
// stays in the textblock alone (applySuggestion), so an accept of blocks drops it, as at main. The
// edits run in order, a service of their own for each batch of shapes, on one database.
func TestAnEditOfAGeneratedShapeStoresWhatAnUploadStores(t *testing.T) {
	t.Parallel()
	const shown, batch = 40, 50
	began := time.Now()
	shapes := reviewshapes.Shapes()
	mainRefuses := map[int]bool{}
	for _, index := range reviewshapes.MainRefuses {
		mainRefuses[index] = true
	}
	full := os.Getenv("DOCS_REVIEW_SHAPES_FULL") != ""
	var chosen []int
	for index, shape := range shapes {
		if full || mainRefuses[index] || index%100 == 0 || uploadTakesATier(shape.Markdown) {
			chosen = append(chosen, index)
		}
	}
	failures := 0
	fail := func(format string, args ...any) {
		t.Helper()
		if failures++; failures <= shown {
			t.Errorf(format, args...)
		}
	}
	database := storetest.Open(t)
	var service *Service
	edits, refused, rejected := 0, 0, 0
	for at, index := range chosen {
		if at%batch == 0 {
			service = generatedShapeService(t, database)
		}
		markdown := shapes[index].Markdown
		// blocks says the `with` a replace or an accept writes is blocks, not one textblock's
		// text, and unanchorable that those blocks hold no line of text an anchor can cover.
		fragment, fragmentErr := pmdoc.ParseFragment(strings.TrimSuffix(markdown, "\n"), true, pmdoc.NewWriteBudget())
		blocks := fragmentErr == nil && !pmdoc.EmptyDocument(fragment) && !isInlineDocument(fragment)
		unanchorable := blocks && anchoredBlock(fragment) == nil
		for _, edit := range generatedShapeEdits {
			_, uploaded, uploadErr := pmdoc.ParseWritten(edit.result(markdown), nil)
			for _, anchored := range []bool{false, true} {
				edits++
				artifactID := createDocument(t, database, "# First")
				seedServiceText(t, service, artifactID, "Start.\n")
				settleCurrentGeneration(t, service, artifactID)
				if anchored {
					if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: generatedShapeWriter}, "Start.", nil); err != nil {
						t.Fatalf("anchor a comment over Start.: %v", err)
					}
				}
				err := edit.apply(service, artifactID, markdown)
				switch {
				case err != nil && mainRefuses[index]:
					refused++
					continue
				case err != nil && anchored && unanchorable && edit.name == "a replace" && strings.Contains(err.Error(), "holds no line of text to carry that quote"):
					rejected++
					continue
				case err != nil:
					fail("shape %d: %s of %q (anchored %t), which main stores, is refused: %v", index, edit.name, markdown, anchored, err)
					continue
				}
				settleCurrentGeneration(t, service, artifactID)
				if err := service.roomFailure(artifactID); err != nil {
					fail("shape %d: %s of %q (anchored %t): the settlement failed the room: %v", index, edit.name, markdown, anchored, err)
					continue
				}
				switch got := latestVersionMarkdown(t, service, artifactID); {
				case uploadErr != nil:
					fail("shape %d: %s of %q (anchored %t) stored %q, where an upload of the same text is refused: %v", index, edit.name, markdown, anchored, got, uploadErr)
				case got != uploaded.Markdown:
					fail("shape %d: %s of %q (anchored %t) stored %q, where an upload of the same text stores %q", index, edit.name, markdown, anchored, got, uploaded.Markdown)
				}
				keeps := anchored && !(blocks && edit.name == "an accepted suggestion")
				if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), "c1"); keeps && !ok {
					fail("shape %d: %s of %q dropped the comment's anchor", index, edit.name, markdown)
				}
			}
		}
	}
	t.Logf("%d shapes, %d edits; %d of a shape main refuses refused, %d anchored replaces of blocks with no line of text refused before the fallback; in %v", len(chosen), edits, refused, rejected, time.Since(began))
	if failures > shown {
		t.Errorf("%d failures, the first %d shown", failures, shown)
	}
}

// uploadTakesATier reports whether an upload of markdown takes a tier of the write path's
// fallback: the rule's tree of it reads back otherwise, so the upload stores a tree of a tier, or
// is refused.
func uploadTakesATier(markdown string) bool {
	doc, err := pmdoc.Parse(markdown)
	return err == nil && pmdoc.RefuseMisreadDocument(doc) != nil
}

// generatedShapeService is a service on database whose settlements the test runs itself.
func generatedShapeService(t *testing.T, database *store.Store) *Service {
	t.Helper()
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	return service
}
