//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// storedVersionRow is how the latest version of a document stands stored, one agent edit of the
// document, whether the edit writes a version, and why it renders the stored version whole. The file
// names nothing that only a tree with the counts of an edit's work has, so its test also runs on a
// tree without them.
type storedVersionRow struct {
	name      string
	respelled bool
	unstamped bool
	renderer  int
	with      string
	wrote     bool
	cause     string
}

func storedVersionRows() []storedVersionRow {
	const same, changed = "holds the words", "now holds the words"
	return []storedVersionRow{
		{name: "another renderer's version, and an edit that changes the text", renderer: pmdoc.RendererVersion - 1, with: changed, wrote: true, cause: "other renderer"},
		{name: "a version without a stamp, and an edit that changes the text", unstamped: true, with: changed, wrote: true, cause: "other renderer"},
		{name: "another renderer's spelling, and an edit of a comment's anchor alone", respelled: true, renderer: pmdoc.RendererVersion - 1, with: same, cause: "other renderer"},
		{name: "a spelling without a stamp, and an edit of a comment's anchor alone", respelled: true, unstamped: true, with: same, cause: "other renderer"},
		{name: "this renderer's version in another spelling, and an edit of a comment's anchor alone", respelled: true, renderer: pmdoc.RendererVersion, with: same, cause: "respelled version"},
		{name: "this renderer's version in another spelling, and an edit that changes the text", respelled: true, renderer: pmdoc.RendererVersion, with: changed, wrote: true},
	}
}

func (row storedVersionRow) document() agentEditRow {
	return agentEditRow{
		name:   row.name,
		blocks: []*pmdoc.Node{inline(words(editedParagraph)), inline(words(untouchedParagraph))},
		ops:    []model.EditOp{{Op: "replace", Find: "holds the words", With: row.with}},
	}
}

// store stores the latest version as the row has it and answers its text.
func (row storedVersionRow) store(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	written := latestVersionMarkdown(t, service, artifactID)
	stored := written
	if row.respelled {
		stored = strings.Replace(written, "rewrites.", `rewrites\.`, 1)
		if again, _, err := pmdoc.RenderingOf(stored); err != nil || again != written || stored == written {
			t.Fatalf("%s: %q renders %q (%v), want another spelling of %q", row.name, stored, again, err, written)
		}
	}
	number := respellLatestVersion(t, service.store, artifactID, stored, row.renderer)
	if row.unstamped {
		if _, err := service.store.Pool.Exec(context.Background(), `
			update artifact_versions set renderer_version = null where artifact_id = $1 and number = $2
		`, artifactID, number); err != nil {
			t.Fatalf("%s: take the stamp off version %d: %v", row.name, number, err)
		}
	}
	return stored
}

// anchor puts a comment on the words that an edit without a text change writes again, so that the
// edit changes the document's anchors and no text.
func (row storedVersionRow) anchor(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if row.wrote {
		return
	}
	mark := MarkSpec{Kind: MarkComment, ID: uuid.NewString(), By: model.Actor{Kind: "user", ID: "alice"}}
	if _, err := joinedMarkQuote(service, artifactID, mark, "holds the words", nil); err != nil {
		t.Fatalf("%s: anchor a comment: %v", row.name, err)
	}
}

func TestAnAgentEditWritesAVersionWhereTheStoredOneReadsOtherwise(t *testing.T) {
	t.Parallel()
	service := newTestServiceOnTo(t, storetest.Open(t), nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	number := 0
	for _, room := range []string{"warm", "cold"} {
		for _, row := range storedVersionRows() {
			number++
			artifactID := row.document().seed(t, service, number)
			want := strings.Replace(documentText(t, service, artifactID), "holds the words", row.with, 1)
			row.anchor(t, service, artifactID)
			latest := row.store(t, service, artifactID)
			version := latestVersionNumber(t, service, artifactID)
			if row.wrote {
				latest, version = want, version+1
			}
			if room == "cold" {
				closeDocumentRoom(t, service, artifactID)
			}
			if answer := row.document().edit(service, artifactID); answer.err != nil || !answer.changed || answer.wrote != row.wrote {
				t.Errorf("%s room, %s: the edit answered %v, changed the document: %t and wrote a version: %t, want a change and %t", room, row.name, answer.err, answer.changed, answer.wrote, row.wrote)
			}
			if got := latestVersionNumber(t, service, artifactID); got != version {
				t.Errorf("%s room, %s: the latest version is %d, want %d", room, row.name, got, version)
			}
			if got := latestVersionMarkdown(t, service, artifactID); got != latest {
				t.Errorf("%s room, %s: the latest version holds %q, want %q", room, row.name, got, latest)
			}
			if got := documentText(t, service, artifactID); got != want {
				t.Errorf("%s room, %s: the document reads %q, want %q", room, row.name, got, want)
			}
		}
	}
}
