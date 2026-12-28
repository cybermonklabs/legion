package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type stampStep func(ctx context.Context, service *Service, artifactID string) error

func stampReplace(find, with string) stampStep {
	return func(ctx context.Context, service *Service, artifactID string) error {
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, storedOrderAgent, nil)
		return err
	}
}

func stampUpload(markdown string) stampStep {
	return func(ctx context.Context, service *Service, artifactID string) error {
		_, err := service.ReplaceText(ctx, artifactID, markdown, storedOrderAgent, nil)
		return err
	}
}

func stampBrowserParagraph(t *testing.T, service *Service, artifactID string, at int, text, id string) *crdt.YXmlText {
	t.Helper()
	var run *crdt.YXmlText
	writeInRoom(t, service, artifactID, "the browser's paragraph", noOrigin, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		return func(txn *crdt.Transaction) {
			paragraph := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(txn, at, paragraph)
			if id != "" {
				paragraph.SetAttribute(txn, pmdoc.BlockIDAttr, id)
			}
			run = crdt.NewYXmlText()
			paragraph.InsertText(txn, 0, run)
			run.Insert(txn, 0, text, nil)
		}
	})
	return run
}

func stampBrowserTypes(t *testing.T, service *Service, artifactID string, run *crdt.YXmlText, typed string) {
	t.Helper()
	writeInRoom(t, service, artifactID, "the browser's typing", noOrigin, func(*crdt.YXmlFragment) func(*crdt.Transaction) {
		return func(txn *crdt.Transaction) { run.Insert(txn, run.Len(), typed, nil) }
	})
}

func stampRoomBlockID(t *testing.T, service *Service, artifactID, phrase string) string {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	copied := crdt.New()
	if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("copy the room's state: %v", err)
	}
	tree, err := treeOf(copied)
	if err != nil {
		t.Fatalf("read the room's tree: %v", err)
	}
	for _, block := range tree.Children {
		if strings.Contains(pmdoc.TextContent(block), phrase) {
			return block.ID()
		}
	}
	t.Fatalf("no block of the room holds %q", phrase)
	return ""
}

// TestAStampedBlockABrowserTypesInIsNoEditOfTheWrite: a browser's paragraph that carries no block
// id stands above First and Second, and a write's first operation edits First - by an agent edit's
// batch or by an upload of the whole document - giving that paragraph an id and nothing else. The
// browser may then type into its paragraph, and the write's second operation edits Second. The id
// is no edit of the paragraph, so both writers land: the room holds the browser's words and the
// agent's edits, and the write's version holds the agent's edits on the state the write read,
// byte for byte as the base stores it. The last two rows edit Second by an upload whose in-place
// edit gives Second a new id, beside a browser's new paragraph: that edit changes no child of the
// fragment, so both land too.
func TestAStampedBlockABrowserTypesInIsNoEditOfTheWrite(t *testing.T) {
	t.Parallel()
	const (
		typed    = "typed"
		more     = " more"
		appended = "Appended by the browser."
	)
	stamped := typed + "\n\nFirst, agent.\n\nSecond, agent.\n"
	for _, row := range []struct {
		name          string
		paragraph     bool
		remints       bool
		first, second stampStep
		browser       func(t *testing.T, service *Service, artifactID string, run *crdt.YXmlText)
		live          []string
		version       string
	}{
		{
			name:      "the batch's stamp, no browser typing",
			paragraph: true,
			first:     stampReplace("First.", "First, agent."),
			second:    stampReplace("Second.", "Second, agent."),
			live:      []string{typed + "\n", "First, agent.", "Second, agent."},
			version:   stamped,
		},
		{
			name:      "the batch's stamp, the browser typing in the stamped paragraph",
			paragraph: true,
			first:     stampReplace("First.", "First, agent."),
			second:    stampReplace("Second.", "Second, agent."),
			browser: func(t *testing.T, service *Service, artifactID string, run *crdt.YXmlText) {
				stampBrowserTypes(t, service, artifactID, run, more)
			},
			live:    []string{typed + more, "First, agent.", "Second, agent."},
			version: stamped,
		},
		{
			name:      "the upload's stamp, no browser typing",
			paragraph: true,
			first:     stampUpload(typed + "\n\nFirst, agent.\n\nSecond.\n"),
			second:    stampReplace("Second.", "Second, agent."),
			live:      []string{typed + "\n", "First, agent.", "Second, agent."},
			version:   stamped,
		},
		{
			name:      "the upload's stamp, the browser typing in the stamped paragraph",
			paragraph: true,
			first:     stampUpload(typed + "\n\nFirst, agent.\n\nSecond.\n"),
			second:    stampReplace("Second.", "Second, agent."),
			browser: func(t *testing.T, service *Service, artifactID string, run *crdt.YXmlText) {
				stampBrowserTypes(t, service, artifactID, run, more)
			},
			live:    []string{typed + more, "First, agent.", "Second, agent."},
			version: stamped,
		},
		{
			name:    "an upload's in-place edit, no browser paragraph",
			remints: true,
			first:   stampReplace("First.", "First, agent."),
			second:  stampUpload("First, agent.\n\nSecond, agent.\n"),
			live:    []string{"First, agent.", "Second, agent."},
			version: "First, agent.\n\nSecond, agent.\n",
		},
		{
			name:    "an upload's in-place edit, a browser's new paragraph",
			remints: true,
			first:   stampReplace("First.", "First, agent."),
			second:  stampUpload("First, agent.\n\nSecond, agent.\n"),
			browser: func(t *testing.T, service *Service, artifactID string, _ *crdt.YXmlText) {
				stampBrowserParagraph(t, service, artifactID, 2, appended, "")
			},
			live:    []string{"First, agent.", "Second, agent.", appended},
			version: "First, agent.\n\nSecond, agent.\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := storedOrderService(t)
			var run *crdt.YXmlText
			if row.paragraph {
				run = stampBrowserParagraph(t, service, artifactID, 0, typed, "")
			}
			second := stampRoomBlockID(t, service, artifactID, "Second.")
			var version int
			err := joinedWrite(service, func(ctx context.Context) error {
				if err := row.first(ctx, service, artifactID); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				if row.browser != nil {
					row.browser(t, service, artifactID, run)
				}
				if err := row.second(ctx, service, artifactID); err != nil {
					return fmt.Errorf("the second operation: %w", err)
				}
				result, err := service.SnapshotVersion(ctx, artifactID, storedOrderAgent)
				version = result.Version.Number
				return err
			})
			live := documentText(t, service, artifactID)
			if err != nil {
				t.Fatalf("the write was refused: %v", err)
			}
			for _, want := range row.live {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders %q, want %q in it: both writers land", live, want)
				}
			}
			if row.remints && stampRoomBlockID(t, service, artifactID, "Second, agent.") == second {
				t.Errorf("the upload kept Second's id %s, want the in-place edit to mint a new one", second)
			}
			if markdown := storedVersionMarkdown(t, service.store, artifactID, version); markdown != row.version {
				t.Errorf("the write's version %d stores %q, want %q: the agent's edits on the state the write read", version, markdown, row.version)
			}
		})
	}
}

// TestALaterEditOfAStampedBlockABrowserTypedInIsReleased: a browser's paragraph stands above First
// and Second carrying no block id, or the id of a paragraph above it, and a write's first operation
// edits First, its batch giving the browser's paragraph an id of its own and changing nothing else
// of it. The browser then types into its paragraph. A second operation that edits the paragraph is
// released with errForkReleased and the write commits no version: the room names the paragraph by
// what it carried before that id, and so does the write's later operation. A second operation that
// edits Second lands beside the browser's words.
func TestALaterEditOfAStampedBlockABrowserTypedInIsReleased(t *testing.T) {
	t.Parallel()
	const (
		shared = "browser-shared-id"
		typed  = "typed"
		more   = " more"
	)
	for _, row := range []struct {
		name      string
		duplicate bool
		edits     bool
	}{
		{name: "a paragraph with no id, a second operation of Second"},
		{name: "a paragraph with no id, a second operation of the paragraph", edits: true},
		{name: "a paragraph holding another's id, a second operation of Second", duplicate: true},
		{name: "a paragraph holding another's id, a second operation of the paragraph", duplicate: true, edits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := storedOrderService(t)
			at, id := 0, ""
			if row.duplicate {
				stampBrowserParagraph(t, service, artifactID, 0, "Kept by the browser.", shared)
				at, id = 1, shared
			}
			run := stampBrowserParagraph(t, service, artifactID, at, typed, id)
			versions := latestVersionNumber(t, service, artifactID)
			second := stampReplace("Second.", "Second, agent.")
			if row.edits {
				second = stampReplace(typed, typed+", agent")
			}
			err := joinedWrite(service, func(ctx context.Context) error {
				if err := stampReplace("First.", "First, agent.")(ctx, service, artifactID); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				stampBrowserTypes(t, service, artifactID, run, more)
				if err := second(ctx, service, artifactID); err != nil {
					return err
				}
				if row.edits {
					return errTookTheOperation
				}
				return nil
			})
			if row.edits {
				readPointRequireReleased(t, "the release of a later edit of a stamped paragraph",
					"TestALaterEditOfAStampedBlockABrowserTypedInIsReleased/"+row.name, err)
				readPointGuardReleasedWriteLeftNothing(t, service, artifactID, versions, typed+more, "First, agent.", typed+", agent")
				return
			}
			if err != nil {
				t.Fatalf("the write of First and Second was refused: %v", err)
			}
			live := documentText(t, service, artifactID)
			for _, want := range []string{typed + more, "First, agent.", "Second, agent."} {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders %q, want %q in it: both writers land", live, want)
				}
			}
		})
	}
}
