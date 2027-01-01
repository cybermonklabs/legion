package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAWriteTooLargeWithItsImageLinksIsStoredWithoutThem(t *testing.T) {
	t.Parallel()
	const address = "https://u.com/"
	linked := strings.Repeat("[![](i)]("+address+strings.Repeat("a", 9_900)+")\n\n", 104)
	unlinked := strings.Repeat("![](i)\n\n", 104)
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000))
	alice := model.Actor{Kind: "user", ID: "alice"}
	stored := func(t *testing.T, service *Service, artifactID string) (string, string) {
		t.Helper()
		markdown, token, err := service.TextWithToken(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
		if room := docMarkdown(loaded.Doc); room != markdown {
			t.Errorf("the live document renders %d bytes opening %.60q, and its text reads %d opening %.60q", len(room), room, len(markdown), markdown)
		}
		return markdown, token
	}
	underTheOwnersLock := func(t *testing.T, service *Service, artifactID string, write func(ctx context.Context) error) {
		t.Helper()
		ended := make(chan error, 1)
		go func() {
			ended <- joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
					return err
				}
				return write(ctx)
			})
		}()
		err, answered := testwait.Within(ended, time.Minute)
		if !answered {
			t.Fatal("the write holds its owner's lock and has not ended within a minute")
		}
		if err != nil {
			t.Fatalf("the write = %v, want it taken", err)
		}
	}
	const asked, answers = ":::ask{#flip urgency=\"med\" multiple=\"false\"}\n", "\n- Ship: Release it\n- Hold: Wait for review\n:::\n"
	filler := strings.Repeat("a", pmdoc.MaxDocumentBytes-len(linked)-len(asked)-len(answers)-100) + "\n\n"
	question := strings.TrimSpace(strings.Repeat("Ship? ", 40))
	for _, write := range []struct {
		name, before, want string
		write              func(t *testing.T, service *Service, artifactID string) (token string)
	}{
		{"an edit", linked + "Before.\n", unlinked + "Before.\n\n" + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			var outcome EditOutcome
			underTheOwnersLock(t, service, artifactID, func(ctx context.Context) (err error) {
				outcome, err = service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: prose}}, alice, nil)
				return err
			})
			if strings.Contains(outcome.Written, address) || !strings.Contains(outcome.Written, "word word") {
				t.Errorf("the edit's answer reads back %.200q, want the stored text, which holds no link", outcome.Written)
			}
			return outcome.Token
		}},
		{"an accepted suggestion", linked + "Before.\n", unlinked + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: alice}, "Before.", nil); err != nil {
				t.Fatal(err)
			}
			underTheOwnersLock(t, service, artifactID, func(ctx context.Context) error {
				return service.AcceptSuggestion(ctx, artifactID, "", "s1", prose, alice)
			})
			return ""
		}},
		{"an ask's text", linked + filler + asked + "Ship it?\n" + answers, unlinked + filler + asked + question + "\n" + answers, func(t *testing.T, service *Service, artifactID string) string {
			underTheOwnersLock(t, service, artifactID, func(ctx context.Context) error {
				_, err := service.SetAskBlockText(ctx, artifactID, "flip", AskBlockEdit{Question: &question}, alice, nil)
				return err
			})
			return ""
		}},
		{"an upload over the document", "Before.\n", unlinked + prose + "\n", func(t *testing.T, service *Service, artifactID string) string {
			precondition, err := replacementPrecondition(context.Background(), service, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			var answered Stored
			underTheOwnersLock(t, service, artifactID, func(ctx context.Context) (err error) {
				answered, err = service.ReplaceText(ctx, artifactID, linked+prose+"\n", alice, precondition)
				return err
			})
			if answered.Markdown != unlinked+prose+"\n" {
				t.Errorf("the upload answers %d bytes opening %.60q, want the stored text", len(answered.Markdown), answered.Markdown)
			}
			return ""
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			var logged bytes.Buffer
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service := newTestServiceOnTo(t, database, slog.New(slog.NewJSONHandler(&logged, nil)))
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, write.before)
			if markdown, _ := stored(t, service, artifactID); markdown != write.before {
				t.Fatalf("the document before the write reads %d bytes, want its %d with every link", len(markdown), len(write.before))
			}
			token := write.write(t, service, artifactID)
			markdown, stands := stored(t, service, artifactID)
			if markdown != write.want {
				t.Errorf("after the write the document reads %d bytes opening %.60q, want %d opening %.60q", len(markdown), markdown, len(write.want), write.want)
			}
			if token != "" && token != stands {
				t.Errorf("the write answers token %s, and the document's is %s", token, stands)
			}
			if lines := logged.String(); !strings.Contains(lines, `"room":"`+artifactID+`","links":104`) || strings.Contains(lines, address) {
				t.Errorf("the log holds %.600q, want the document and its 104 links with no address", lines)
			}
		})
	}
}

func TestAnUploadPastTheBoundByItsImageLinksIsWeighedAsTheTextItStores(t *testing.T) {
	t.Parallel()
	renderings := func(t *testing.T, line string) (linked, unlinked string) {
		t.Helper()
		tree, _, _, err := pmdoc.ParseWritten(line, nil)
		if err != nil {
			t.Fatal(err)
		}
		if linked, err = pmdoc.Render(tree); err != nil {
			t.Fatal(err)
		}
		without, _ := pmdoc.WithoutImageLinks(tree)
		if unlinked, err = pmdoc.Render(without); err != nil {
			t.Fatal(err)
		}
		return linked, unlinked
	}
	t.Run("a link whose title ends the HTML tag that the text before it opens", func(t *testing.T) {
		t.Parallel()
		const line = "\\<a b='&[![x](/i)](/`u \"'>\")\n"
		_, unlinked := renderings(t, line)
		filler := strings.Repeat("a", pmdoc.MaxDocumentBytes-len(unlinked)-len("\n\n"))
		if stored, err := SeedRendering(line + "\n" + filler + "\n"); err != nil || stored != unlinked+"\n"+filler+"\n" {
			t.Errorf("a text that fits to the byte without its link is stored as %d bytes opening %.60q (%.200v), want %d opening %q", len(stored), stored, err, pmdoc.MaxDocumentBytes, unlinked)
		}
		if stored, err := SeedRendering(line + "\n" + filler + "a\n"); !errors.Is(err, ErrDocumentTooLarge) {
			t.Errorf("a text one byte too large without its link is stored as %d bytes (%.200v), want ErrDocumentTooLarge", len(stored), err)
		}
	})
	t.Run("a link without which the text before it is an address, and longer", func(t *testing.T) {
		t.Parallel()
		const line = "www.\\][![x](/i)](/u)\n"
		linked, unlinked := renderings(t, line)
		if len(unlinked) <= len(linked) {
			t.Fatalf("%q is no longer than %q", unlinked, linked)
		}
		filler := strings.Repeat("a", pmdoc.MaxDocumentBytes-len(linked)-len("\n"))
		if stored, err := SeedRendering(line + "\n" + filler + "\n"); !errors.Is(err, ErrDocumentTooLarge) {
			t.Errorf("a text too large with its link and larger without is stored as %d bytes (%.200v), want ErrDocumentTooLarge", len(stored), err)
		}
	})
}

func TestAWriteTooLargeWithAndWithoutItsImageLinksIsRefusedAsWithoutThem(t *testing.T) {
	t.Parallel()
	prose := strings.TrimSpace(strings.Repeat("word ", 220_000))
	_, linked := SeedRendering("[![](i)](https://u.com \"t\")\n\n" + prose + "\n")
	_, unlinked := SeedRendering("![](i)\n\n" + prose + "\n")
	if !errors.Is(linked, ErrDocumentTooLarge) || unlinked == nil || linked.Error() != unlinked.Error() {
		t.Fatalf("a document too large either way is refused with its link as %q, want %q", linked, unlinked)
	}
	heavy := strings.Repeat("# a\n", 16_384)
	_, linked = SeedRendering("[![](i)](https://u.com)\n\n" + heavy)
	_, unlinked = SeedRendering("![](i)\n\n" + heavy)
	if !errors.Is(linked, ErrDocumentTooLarge) && !errors.Is(linked, pmdoc.ErrTooManyElements) || unlinked == nil {
		t.Fatalf("a document too heavy either way is refused with its link as %v and without as %v", linked, unlinked)
	}
}

func TestAnUploadPastTheBoundByALinkedImagesTitleIsStoredWithoutTheLink(t *testing.T) {
	t.Parallel()
	const linked = "[![x](i \"a\nb\")](https://u.test)\n\n"
	filler := strings.Repeat("a", pmdoc.MaxDocumentBytes-len(linked)-1) + "\n"
	stored, err := SeedRendering(linked + filler)
	if err != nil {
		t.Fatal(err)
	}
	if want := "![x](i \"a&#10;b\")\n\n" + filler; stored != want {
		t.Errorf("SeedRendering() is %d bytes opening %.60q, want %d opening %.60q", len(stored), stored, len(want), want)
	}
}

func TestAWriteTooLargeWithItsImageLinksKeepsItsTitlesLineFeeds(t *testing.T) {
	t.Parallel()
	const text = "[![x](i \"a&#10;b\")](https://u.test) and [y](https://u.test \"c&#10;d\")\n\n"
	const unlinked = "![x](i \"a&#10;b\") and [y](https://u.test \"c&#10;d\")\n\n"
	filler := strings.Repeat("a", pmdoc.MaxDocumentBytes-len(unlinked)-1)
	want := unlinked + filler + "\n"
	if stored, err := SeedRendering(text + filler + "\n"); err != nil || stored != want {
		t.Errorf("an upload is stored as %d bytes opening %.80q (%.300v), want %d opening %.80q", len(stored), stored, err, len(want), want)
	}
	if _, err := SeedRendering(text + filler + "a\n"); !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("one byte more = %.300v, want ErrDocumentTooLarge", err)
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, text)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: filler}}, editingSession, nil); err != nil {
		t.Fatalf("the edit = %.300v, want it taken", err)
	}
	if stored := liveMarkdownOf(t, service, artifactID); stored != want {
		t.Errorf("an edit is stored as %d bytes opening %.80q, want %d opening %.80q", len(stored), stored, len(want), want)
	}
}

func TestAnEditBesideALinkedImageCrossesTheBoundBothWays(t *testing.T) {
	t.Parallel()
	const prefix = "[![x](i.png)](https://u.test)\n\nsee https://w.test/x now\n\n"
	const suffix = "\n\nThe end..\n"
	past := prefix + strings.Repeat("a", pmdoc.MaxDocumentBytes+1-len(prefix)-len(suffix)) + suffix
	within := strings.TrimSuffix(past, "The end..\n") + "The end.\n"
	for _, row := range []struct{ name, before, find, with string }{
		{"back within", past, "The end..", "The end."},
		{"out past", within, "The end.", "The end.."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, row.before)
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[1].Children = []*pmdoc.Node{{Type: "text", Text: "see https://w.test/x now"}}
				return tree
			})
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: row.find, With: row.with}}, editingSession, nil); err != nil {
				t.Fatalf("the edit = %.600v, want it taken", err)
			}
			stored, _, err := service.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(stored, row.with+"\n") {
				t.Errorf("the stored text does not end with %q", row.with)
			}
		})
	}
}

func TestAByteMoreInTheOnlyBlockTakesTheLinkOutAtTheBound(t *testing.T) {
	t.Parallel()
	const prefix = "[![x](i.png)](https://u.test) "
	const suffix = " The end.\n"
	markdown := prefix + strings.Repeat("a", pmdoc.MaxDocumentBytes-len(prefix)-len(suffix)) + suffix
	for _, method := range []string{"replace", "suggestion"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, markdown)
			var answer EditOutcome
			var err error
			if method == "replace" {
				answer, err = joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "The end.", With: "The end.."}}, editingSession, nil)
			} else {
				if _, err = joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "one-byte", By: editingSession}, "The end.", nil); err != nil {
					t.Fatal(err)
				}
				err = joinedAcceptSuggestion(service, artifactID, "one-byte", "The end..", editingSession)
			}
			if err != nil {
				t.Fatalf("the %s = %.600v, want it taken", method, err)
			}
			stored, token, err := service.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if method == "replace" && (answer.Token != token || strings.Contains(answer.Written, "https://u.test")) {
				t.Errorf("the replace answers the token %q and %d bytes with link=%t, want the stored document's %q and no link", answer.Token, len(answer.Written), strings.Contains(answer.Written, "https://u.test"), token)
			}
			if len(stored) > pmdoc.MaxDocumentBytes || !strings.HasSuffix(stored, "The end..\n") || strings.Contains(stored, "https://u.test") {
				t.Errorf("the %s stores %d bytes with link=%t and ending %.20q, want the edit without the picture's link", method, len(stored), strings.Contains(stored, "https://u.test"), stored[max(0, len(stored)-20):])
			}
		})
	}
}

func TestAWriteThatDropsItsImageLinksKeepsItsBlocksIDsAndComments(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	const intro, leaver, beside = "Intro unique words.\n\n", "Leaver unique words.\n\n", "Beside unique words "
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000)) + "\n"
	picture := func(index int) string {
		return fmt.Sprintf("[![](i%d)](https://u.com/%s)", index, strings.Repeat("a", 9_900))
	}
	var pictures strings.Builder
	for index := range 101 {
		pictures.WriteString(picture(index) + "\n\n")
	}
	kept := beside + picture(101) + "\n\n" +
		":::callout{kind=\"note\" title=\"T\"}\nInside " + picture(102) + " words.\n:::\n\n" +
		":::ask{urgency=\"med\" multiple=\"false\"}\nShip " + picture(103) + " it?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n\n" +
		pictures.String()
	blocks := func(tree *pmdoc.Node) (ids map[string]string, links int) {
		ids = map[string]string{}
		for _, block := range tree.Children {
			key := block.Type + " " + pmdoc.TextContent(block)
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				if image, ok := node.Attrs.Core.(pmdoc.ImageAttrs); ok {
					key += " " + image.Src.Value()
				}
				return true
			})
			ids[key] = block.ID()
		}
		return ids, pmdoc.ImageLinks(tree)
	}
	upload := func(service *Service, artifactID string) error {
		_, err := joinedReplaceText(service, artifactID, intro+kept+prose, alice)
		return err
	}
	for _, write := range []struct {
		name string
		run  func(service *Service, artifactID, leaverID string) error
	}{
		{"an upload that leaves out a block", func(service *Service, artifactID, _ string) error { return upload(service, artifactID) }},
		{"an edit that deletes a block", func(service *Service, artifactID, leaverID string) error {
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{
				{Op: "delete", Block: leaverID}, {Op: "insert", After: "end", Markdown: prose},
			}, alice, nil)
			return err
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, intro+kept+leaver)
			settleCurrentGeneration(t, service, artifactID)
			before, links := blocks(liveTree(t, service, artifactID))
			if links != 104 {
				t.Fatalf("the document before the write holds %d linked images, want 104", links)
			}
			on := func(quote string) string {
				for block, id := range before {
					if strings.Contains(block, quote) {
						return id
					}
				}
				t.Fatalf("no block holds %q", quote)
				return ""
			}
			comments := map[string]string{"Intro unique": "00000000-0000-4000-8000-0000000000c1", "Beside unique": "00000000-0000-4000-8000-0000000000c2"}
			for quote, id := range comments {
				insertAnchoredCommentWithID(t, service, artifactID, id, quote)
			}
			gone := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-0000000000c3", "Leaver unique")
			leaverID := on("Leaver unique")
			requireKept := func(tree *pmdoc.Node) {
				t.Helper()
				after, links := blocks(tree)
				if links != 0 {
					t.Errorf("the document holds %d linked images, want none", links)
				}
				for block, id := range before {
					if id != leaverID && after[block] != id {
						t.Errorf("the block %.60q has the id %q after the write, want the %q it held", block, after[block], id)
					}
				}
				for quote, id := range comments {
					var marked []string
					for _, block := range tree.Children {
						if _, found := pmdoc.FindMarkAttrs(block, string(MarkComment), id); found {
							marked = append(marked, block.ID())
						}
					}
					if orphaned := loadCommentAnchor(t, service, id).Orphaned; orphaned || !slices.Equal(marked, []string{on(quote)}) {
						t.Errorf("the comment on %q marks the blocks %q, orphaned=%t; want the block %q alone", quote, marked, orphaned, on(quote))
					}
				}
			}

			if err := write.run(service, artifactID, leaverID); err != nil {
				t.Fatalf("the write = %v, want it taken without its links", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			requireKept(liveTree(t, service, artifactID))
			if !loadCommentAnchor(t, service, gone).Orphaned {
				t.Error("the comment on the block that is gone is not orphaned")
			}

			updates := func() (count int) {
				if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			stored := updates()
			if err := upload(service, artifactID); err != nil {
				t.Fatalf("the upload of the text with its links over the document stored without them = %v, want it taken", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			requireKept(liveTree(t, service, artifactID))
			if wrote := updates() - stored; wrote != 0 {
				t.Errorf("the second upload of the same text wrote %d updates, want none", wrote)
			}
		})
	}
}

func TestAnUploadTooLargeInBothReadingsIsRefused(t *testing.T) {
	t.Parallel()
	callout := func(id, picture string) string {
		return ":::callout{" + id + "kind=\"note\" title=\"T\"}\nSee " + picture + " here.\n:::\n\n"
	}
	held := callout("#"+strings.Repeat("c", 64)+" ", "![](i)")
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, held+"Before.\n")
	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	filler := strings.Repeat("a", pmdoc.MaxDocumentBytes+20-len(held)-1) + "\n"
	stored, err := joinedReplaceText(service, artifactID, callout("", "[![](i)](https://u.c)")+filler, model.Actor{Kind: "user", ID: "alice"})
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("the upload answers %d bytes opening %.120q (%v), want it refused: with the id that its callout holds it is 20 bytes too large without its link", len(stored), stored, err)
	}
	if after, err := service.Text(context.Background(), artifactID); err != nil || after != before {
		t.Errorf("after the refused upload the document reads %d bytes opening %.120q (%v), want it as before", len(after), after, err)
	}
}
