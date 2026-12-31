//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() { pmdoc.CreateImageLinksForTest(true) }

type lockedLog struct {
	mu    sync.Mutex
	lines bytes.Buffer
}

func (l *lockedLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.Write(line)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

// This build stores a new picture without the link around it, and the log says so. A write to a
// document that holds a linked picture keeps that link, also where it writes the picture's text
// again: within a line, in an accepted suggestion, in an ask's question or its options, and in the
// text of a rebuild, which replaces a history that no reader can load.
//
//nolint:paralleltest // it turns off what the whole process creates (pmdoc.CreateImageLinksForTest).
func TestAWriteStoresNoNewPicturesLinkAndLosesNone(t *testing.T) {
	const (
		linked = "[![x](i.png \"t\")](https://u.com \"lt\")"
		plain  = "![x](i.png \"t\")"
		ask    = ":::ask{#flip urgency=\"med\" multiple=\"false\"}\n%s\n\n- Ship: %s\n- Hold: Wait for review\n:::\n"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	var logged lockedLog
	database := storetest.Open(t)
	service := newTestServiceOnTo(t, database, slog.New(slog.NewJSONHandler(&logged, nil)))
	service.settle = time.Hour
	documents := 0
	newDocument := func(t *testing.T, markdown string) string {
		t.Helper()
		documents++
		return createIssueDocument(t, database, documents, markdown)
	}
	replaceText := func(find, with string) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, artifactID string) {
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, alice, nil); err != nil {
				t.Fatalf("replace %q: %v", find, err)
			}
		}
	}
	replaceLine := func(with string) func(*testing.T, *Service, string) { return replaceText("Before  after.", with) }
	for _, way := range []struct {
		name          string
		before, after string
		loads         bool
		write         func(t *testing.T, service *Service, artifactID string)
	}{
		{name: "a replace within a line", before: "Before PICTURE after.\n", after: "Before PICTURE later.\n", loads: true, write: replaceLine("Before " + linked + " later.")},
		{name: "a replace within a line that refers to a footnote", before: "Before PICTURE after.[^a]\n\n[^a]: Note.\n", after: "Before PICTURE later[^a].[^a]\n\n[^a]: Note.\n", loads: true,
			write: replaceLine("Before " + linked + " later[^a].")},
		{name: "a replace in a block beside the picture's", before: "Before after.\n\nBeside PICTURE it.\n", after: "Before PICTURE later.\n\nBeside PICTURE it.\n", loads: true,
			write: replaceText("Before after.", "Before "+linked+" later.")},
		{name: "an accepted suggestion", before: "Before PICTURE after.\n", after: "Before PICTURE later.\n", loads: true,
			write: func(t *testing.T, service *Service, artifactID string) {
				if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice}, "Before  after.", nil); err != nil {
					t.Fatalf("suggest another line: %v", err)
				}
				if err := joinedWrite(service, func(ctx context.Context) error {
					return service.AcceptSuggestion(ctx, artifactID, "", "s1", "Before "+linked+" later.", alice)
				}); err != nil {
					t.Fatalf("accept the suggestion: %v", err)
				}
			}},
		{name: "an ask's question", before: fmt.Sprintf(ask, "PICTURE Ship it?", "Release it"), after: fmt.Sprintf(ask, "PICTURE Ship it now?", "Release it"), loads: true,
			write: func(t *testing.T, service *Service, artifactID string) {
				question := linked + " Ship it now?"
				if err := sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &question, QuestionMarkdown: true}); err != nil {
					t.Fatalf("write the ask's question: %v", err)
				}
			}},
		{name: "a rebuild from given Markdown", before: "Before PICTURE after.\n", after: "Before PICTURE rebuilt.\n",
			write: func(t *testing.T, service *Service, artifactID string) {
				markdown := "Before " + linked + " rebuilt.\n"
				if _, _, err := rebuildDocument(t, service, artifactID, &markdown); err != nil {
					t.Fatalf("rebuild the document: %v", err)
				}
			}},
	} {
		for _, held := range []struct {
			name, picture string
			dropped       int
		}{{"a linked picture", linked, 0}, {"the picture without a link", plain, 1}} {
			t.Run(way.name+" of a document that holds "+held.name, func(t *testing.T) {
				before := strings.ReplaceAll(way.before, "PICTURE", held.picture)
				artifactID := newDocument(t, before)
				if way.loads {
					seedServiceText(t, service, artifactID, before)
				} else if _, err := database.Pool.Exec(context.Background(), `
					insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
				`, artifactID, refusedDeleteRangeUpdate(7, 1<<53, 2)); err != nil {
					t.Fatalf("store a history that cannot load: %v", err)
				}
				restore := pmdoc.CreateImageLinksForTest(false)
				t.Cleanup(restore)
				way.write(t, service, artifactID)
				restore()

				want := strings.ReplaceAll(way.after, "PICTURE", held.picture)
				if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != want {
					t.Errorf("after the write the document reads %q (%v), want %q", stored, err, want)
				}
				line := fmt.Sprintf(`"room":%q,"links":%d`, artifactID, held.dropped)
				if lines := logged.String(); strings.Contains(lines, line) != (held.dropped > 0) || strings.Contains(lines, "https://u.com") {
					t.Errorf("the log names the document and its dropped links: %t, want %t, and never the address:\n%.900q", strings.Contains(lines, line), held.dropped > 0, lines)
				}
			})
		}
	}

	t.Run("an ask's option that holds a linked picture", func(t *testing.T) {
		before := fmt.Sprintf(ask, "Ship it?", "Release it") + "\n" + linked + "\n"
		before = strings.Replace(before, "- Hold: Wait for review\n", "- Hold: Wait for review\n\n  "+linked+"\n", 1)
		artifactID := newDocument(t, before)
		seedServiceText(t, service, artifactID, before)
		restore := pmdoc.CreateImageLinksForTest(false)
		t.Cleanup(restore)
		options := []model.AskOption{{Label: "Ship", Description: "Release it"}, {Label: "Hold", Description: "Wait for one more review"}}
		if err := sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Options: &options}); err != nil {
			t.Fatalf("write the ask's options: %v", err)
		}
		if stored, err := service.Text(context.Background(), artifactID); err != nil || strings.Count(stored, linked) != 2 || !strings.Contains(stored, "Wait for one more review") {
			t.Errorf("after the write the document reads %q (%v), want the new wording and both links", stored, err)
		}
	})
	t.Run("an edit that also deletes content the strict reader refuses", func(t *testing.T) {
		before := "Before " + linked + " after.\n\nBeside the embed.\n\nThe end.\n"
		artifactID := newDocument(t, before)
		service := newTestServiceOnTo(t, database, slog.New(slog.DiscardHandler))
		service.settle = time.Hour
		holdRoomsResident(t, service)
		seedServiceText(t, service, artifactID, before)
		warmRooms(t, service, []string{artifactID})
		readPointGuardBrowserWrites(t, service, artifactID, "Beside the embed.", func(txn *crdt.Transaction, run *crdt.YXmlText) {
			run.InsertEmbed(txn, 0, "an embedded string", nil)
		})
		embedded := blockIDOfText(t, liveTree(t, service, artifactID), "Beside the embed.")
		restore := pmdoc.CreateImageLinksForTest(false)
		t.Cleanup(restore)
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: embedded}, {Op: "replace", Find: "after.", With: "later."}}, alice, nil); err != nil {
			t.Fatalf("delete the embed's block and edit the picture's: %v", err)
		}
		if stored, err := service.Text(context.Background(), artifactID); err != nil || stored != "Before "+linked+" later.\n\nThe end.\n" {
			t.Errorf("after the edit the document reads %q (%v), want the picture's link kept", stored, err)
		}
	})
	// kept for one release: decisions-step
	t.Run("a decision that the server writes again", func(t *testing.T) {
		held := fmt.Sprintf(":::decision{#d1 replaced=\"false\"}\nWe chose %s first.\n:::\n", linked)
		tree, err := pmdoc.Parse(held)
		if err != nil {
			t.Fatalf("read the decision: %v", err)
		}
		restore := pmdoc.CreateImageLinksForTest(false)
		t.Cleanup(restore)
		written, err := parsedTypedBlock(tree.Children[0])
		if err != nil {
			t.Fatalf("write the decision again: %v", err)
		}
		if text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{written}}); err != nil || text != held {
			t.Errorf("the decision written again reads %q (%v), want %q", text, err, held)
		}
	})
}
