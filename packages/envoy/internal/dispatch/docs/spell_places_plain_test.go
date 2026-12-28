package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSpellingPlacesAreAtMostHalfOfTheCPULimit(t *testing.T) {
	t.Parallel()
	const period = 100_000
	for _, limit := range []struct {
		quota int64
		want  int
	}{
		{50_000, 1}, {100_000, 1}, {350_000, 1}, {400_000, 2}, {550_000, 2}, {900_000, 4},
	} {
		if places := spellPlacesUnder(limit.quota, period); places != limit.want {
			t.Errorf("a limit of %.1f CPU gives %d places, want %d", float64(limit.quota)/period, places, limit.want)
		}
	}
}

func TestAWriteTakesAPlaceOnlyWhereItsTreeIsSearched(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	service.SetSpellPlacesForTest(1, time.Hour)
	seedServiceText(t, service, artifactID, "- one\n- two\n- three\n\nAlpha **bold words** omega.\n\n| A | B |\n| --- | --- |\n| c1 | c2 |\n| d1 | d2 |\n\nLast.\n")
	settleBrowserWrite(t, service, artifactID)
	doc, err := service.docTree(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	id := func(kind, text string) string {
		found := ""
		pmdoc.Walk(doc, func(node *pmdoc.Node) bool {
			if found == "" && node.Type == kind && strings.HasPrefix(pmdoc.TextContent(node), text) {
				found = node.ID()
			}
			return true
		})
		if found == "" {
			t.Fatalf("the document holds no %s that starts with %q", kind, text)
		}
		return found
	}
	edit := func(op model.EditOp) (prelock func(context.Context), try func(context.Context) error) {
		ops := []model.EditOp{op}
		return func(ctx context.Context) { service.SpellEditBeforeLock(ctx, artifactID, ops, nil) },
			func(ctx context.Context) error { return editInTry(ctx, service, artifactID, ops) }
	}
	before := func(prelock func(context.Context)) (func(context.Context), func(context.Context) error) {
		return prelock, func(context.Context) error { return nil }
	}
	type write struct {
		name    string
		prelock func(context.Context)
		try     func(context.Context) error
	}
	named := func(name string) func(prelock func(context.Context), try func(context.Context) error) write {
		return func(prelock func(context.Context), try func(context.Context) error) write {
			return write{name, prelock, try}
		}
	}
	place, err := service.places.take(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer place.release()
	for _, write := range []write{
		named("an edit that replaces words")(edit(model.EditOp{Op: "replace", Find: "omega", With: "end"})),
		named("an edit that inserts a paragraph")(edit(model.EditOp{Op: "insert", After: "end", Markdown: "New."})),
		named("an edit that deletes words")(edit(model.EditOp{Op: "delete", Find: "bold words"})),
		named("an edit that deletes a table row")(edit(model.EditOp{Op: "delete_row", Block: id("table", "A"), Index: []byte("1")})),
		named("an edit that moves a paragraph")(edit(model.EditOp{Op: "move", Block: id("paragraph", "Last."), Before: "start"})),
		named("an edit that moves a list item")(edit(model.EditOp{Op: "move", Block: id("list_item", "one"), After: "block:" + id("list_item", "three")})),
		named("an upload over the document")(before(func(ctx context.Context) { service.SpellUploadBeforeLock(ctx, artifactID, "Plain text.\n", false) })),
		named("an upload of a new document")(before(func(ctx context.Context) { service.SpellUploadBeforeLock(ctx, artifactID, "Plain text.\n", true) })),
		named("a rebuild from an upload")(before(func(ctx context.Context) {
			markdown := "Plain text.\n"
			service.SpellRebuildBeforeLock(ctx, artifactID, &markdown)
		})),
		named("a rebuild from the latest version")(before(func(ctx context.Context) { service.SpellRebuildBeforeLock(ctx, artifactID, nil) })),
		named("a named version")(before(func(ctx context.Context) { service.SpellCaptureBeforeLock(ctx, artifactID) })),
		named("a preview of an edit, in no run")(nil, func(ctx context.Context) error {
			token, err := service.DocumentToken(ctx, artifactID)
			if err != nil {
				return err
			}
			_, _, _, err = service.PreviewEdit(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Last.", With: "End."}}, model.EditPrecondition{Document: token})
			return err
		}),
		named("a preview of a suggestion, in no run")(nil, func(ctx context.Context) error {
			_, _, _, err := service.PreviewSuggestion(ctx, artifactID, "Alpha", "Beta", nil)
			return err
		}),
	} {
		ctx, cancel := context.WithCancel(context.Background())
		var tryErr error
		done := make(chan error, 1)
		go func() {
			if write.prelock == nil {
				done <- write.try(ctx)
				return
			}
			done <- service.SpellingTries(ctx, write.prelock, func(ctx context.Context) { tryErr = write.try(ctx) })
		}()
		waited := false
		testwait.Until(t, write.name+" to end or to wait for a place", func() (string, bool) {
			waited = service.SpellPlacesWaitingForTest() > 0
			return "it still runs", waited || len(done) == 1
		})
		cancel()
		if err := <-done; waited {
			t.Errorf("%s waits for the occupied place, and its document holds no node that is searched", write.name)
		} else if err != nil || tryErr != nil {
			t.Errorf("%s ended with %v, its last try with %v", write.name, err, tryErr)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.SpellingTries(ctx, func(ctx context.Context) {
			service.SpellUploadBeforeLock(ctx, artifactID, craftedDocument, false)
		}, func(context.Context) {})
	}()
	testwait.Until(t, "an upload whose tree is searched to wait for the occupied place", func() (string, bool) {
		return "no write waits", service.SpellPlacesWaitingForTest() == 1
	})
	cancel()
	<-done
}
