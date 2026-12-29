package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAWriteMayNotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	prose := func(bytes int) string { return strings.Repeat("word ", bytes/5) + "\n" }
	code := func(bytes int) string {
		return "```\n" + strings.Repeat("a line of code, forty bytes long; more\n", bytes/40) + "```\n"
	}
	headings := func(count int) string { return strings.Repeat("# a\n", count) }
	underscores := func(units int) string { return strings.Repeat(")_", units) }
	frontMatter := "---\ntitle: a spec\n---\n\n"
	tooLong := func(before, after string) string {
		return fmt.Sprintf("a markdown document is at most 1 MiB (1048576 bytes), and this change would make the document's markdown %d bytes (it was %d)", len(after), len(before))
	}
	for _, test := range []struct {
		name, before, after string
		refusal             string
	}{
		{"900 KB of prose onto 900 KB", prose(900_000), prose(900_000) + "\n" + prose(900_000), ""},
		{"900 KB of code onto 900 KB", code(900_000), code(1_800_000), ""},
		{"a heading onto 16,384, which weigh the limit", headings(16_384), headings(16_384) + "\nMore.\n",
			"make 65540 elements, past the 65536 one document may hold (it made 65536)"},
		{"front matter and 16,384 headings, new", "", frontMatter + headings(16_384), "-"},
		{"front matter and 16,385 headings, new", "", frontMatter + headings(16_385),
			"make 65540 elements, past the 65536 one document may hold (it made 0)"},
		{"more )_ than the guard reads, onto )_ it read whole", "Before.\n", underscores(150_000),
			"make more than 65536 elements, past the 65536 one document may hold (it made 4)"},
		{"more )_ onto more than the guard reads", underscores(150_000), underscores(160_000),
			"make more than 65536 elements, past the 65536 one document may hold (it made more than 65536)"},
		{"less )_ than a document past the guard held", underscores(160_000), underscores(150_000), "-"},
		{"trimming prose past 1 MiB", prose(1_800_000), prose(1_700_000), "-"},
		{"rewriting prose past 1 MiB as long", prose(1_800_000), "w" + prose(1_800_000)[1:], "-"},
		{"trimming headings past the limit", headings(17_001), headings(17_000), "-"},
		{"a heading's text rewritten as heavy past the limit", headings(17_001), headings(17_000) + "# b\n", "-"},
	} {
		t.Run(test.name, func(t *testing.T) {
			want := test.refusal
			if want == "" {
				want = tooLong(test.before, test.after)
			}
			err := weighRendering(test.before, test.after)
			if want == "-" {
				if err != nil {
					t.Fatalf("refused: %v, want it taken", err)
				}
				return
			}
			if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "shorten the change, or split the document") {
				t.Fatalf("got %v, want ErrDocumentTooLarge saying %q and what to do", err, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAMarginMayNotGrowPastWhatADocumentMayHold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Text.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	suggestion := func(replacement int, replies ...MarkReply) MarkRecord {
		return MarkRecord{Kind: "replace", By: "user:alice", CreatedAt: "2026-10-03T00:00:00Z", Content: strings.Repeat("a", replacement), Status: "pending", Replies: replies}
	}
	refused := func(err error, want string) {
		t.Helper()
		if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want ErrDocumentTooLarge saying %q", err, want)
		}
	}
	refused(joinedProjectMark(service, artifactID, "too-big", suggestion(300_000), alice),
		"holds at most 256 KiB (262144 bytes) of text, and this change would make one hold 300010 bytes (it held 0)")
	for index := range 4 {
		if err := joinedProjectMark(service, artifactID, fmt.Sprintf("s%d", index), suggestion(250_000), alice); err != nil {
			t.Fatalf("suggestion %d of four that fit the margin: %v", index+1, err)
		}
	}
	refused(joinedProjectMark(service, artifactID, "s4", suggestion(250_000), alice),
		"a document's margin holds at most 1 MiB (1048576 bytes) of comment and suggestion text, and this change would make it hold 1250050 bytes (it held 1000040)")
	accepted := suggestion(250_000)
	accepted.Status = "accepted"
	if err := joinedProjectMark(service, artifactID, "s0", accepted, alice); err != nil {
		t.Fatalf("accepting a suggestion in a margin that holds 1,000,040 bytes: %v", err)
	}
	refused(joinedProjectMark(service, artifactID, "s1", suggestion(250_000, MarkReply{By: "user:alice", Text: strings.Repeat("r", 20_000)}), alice),
		"holds at most 256 KiB (262144 bytes) of text, and this change would make one hold 270020 bytes (it held 250010)")

	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		marks := doc.GetMap(marksMapName)
		transact(func(txn *crdt.Transaction) {
			marks.Set(txn, "peer", map[string]any{"text": strings.Repeat("p", 300_000)})
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := joinedProjectMark(service, artifactID, "s1", suggestion(100), alice); err != nil {
		t.Fatalf("trimming a suggestion in a margin past its bound: %v", err)
	}
	refused(joinedProjectMark(service, artifactID, "s2", suggestion(250_001), alice),
		"this change would make it hold 1050141 bytes (it held 1050140)")
}

func seedByWriter(t *testing.T, service *Service, artifactID string, client crdt.ClientID, markdown string) {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(client))
	fragment := doc.GetXmlFragment(fragmentName)
	doc.GetMap(marksMapName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatal(err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		_, err := service.persistence.AppendUpdateTx(ctx, tx, artifactID, crdt.EncodeStateAsUpdateV1(doc, nil), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheAsksOfADocumentPastTheBoundCanStillBeAnsweredAndResolved(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := func(id string) string {
		return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: now\n- No: later\n:::\n", id)
	}
	artifactID := createDocument(t, service.store, "One line.\n")
	seedByWriter(t, service, artifactID, 1, strings.Repeat("word ", 230_000)+"\n\n"+ask("chosen")+"\n"+ask("resolved")+"\n"+ask("worded"))
	settleCurrentGeneration(t, service, artifactID)
	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) <= pmdoc.MaxDocumentBytes {
		t.Fatalf("the document holds %d bytes, want it past the %d one upload may hold, so this test would prove nothing", len(before), pmdoc.MaxDocumentBytes)
	}
	at := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	words := "Ship it now."
	for block, change := range map[string]asks.Change{
		"chosen":   asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: at}),
		"resolved": asks.Resolved(model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: alice, At: at}),
		"worded":   asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, Text: &words, At: at}),
	} {
		change.Who, change.At = alice, at
		settleAskAs(t, service, artifactID, block, blockAskOn(t, service, artifactID, block).ID, alice, change)
	}
	settleCurrentGeneration(t, service, artifactID)
	after, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := renderedWithoutAskServerAttributes(before, after); err != nil || !same ||
		strings.Contains(after, "selected=") || strings.Contains(after, ` answer="`) ||
		strings.Count(after, ` state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z"}`) != 2 ||
		!strings.Contains(after, `#resolved urgency="med" multiple="false" state="resolved"}`) {
		t.Fatalf("answering and resolving left the document %d bytes (%v), want the %d it held but for the kept state of each ask, and no answer's words or selection", len(after), err, len(before))
	}
	text, err := service.TextWithAsks(context.Background(), artifactID, false)
	if err != nil {
		t.Fatal(err)
	}
	requireNoAskServerAttributes(t, artifactID, text.Markdown)
	const want = `#chosen state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z" selected=["Yes"]` + "\n" +
		`#resolved state="resolved"` + "\n" +
		`#worded state="answered" answered_by="alice" answered_at="2026-10-03T00:00:00Z" selected=["Yes"] answer="Ship it now."` + "\n"
	if got := askLines(text.Asks); got != want {
		t.Errorf("the %d-byte document's asks as an agent reads them are\n%s\nwant\n%s", len(text.Markdown), got, want)
	}
	wordsOf := func(text *string) string {
		if text == nil {
			return "none"
		}
		return fmt.Sprintf("%q", *text)
	}
	for block, text := range map[string]*string{"chosen": nil, "worded": &words} {
		held := blockAskOn(t, service, artifactID, block)
		answer := held.Answer
		if held.State != "answered" || answer == nil || answer.User != "alice" || !answer.At.Equal(at) ||
			!slices.Equal(answer.Selected, []string{"Yes"}) || !reflect.DeepEqual(answer.Text, text) {
			t.Errorf("the ask of %s = %s %+v, want answered by alice at %s choosing Yes, with the words %s", block, held.State, answer, at, wordsOf(text))
		}
	}
	if held := blockAskOn(t, service, artifactID, "resolved"); held.State != "resolved" || held.Resolution == nil ||
		held.Resolution.Kind != "resolved" || held.Resolution.Reason != "Waived." {
		t.Errorf("the ask of resolved = %s %+v, want resolved with the reason Waived.", held.State, held.Resolution)
	}
}

const rawTitlesMessage = "stores the line feeds of its titles as they are"

func titlesOf(tree *pmdoc.Node) []string {
	var titles []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if image, ok := node.Attrs.Core.(pmdoc.ImageAttrs); ok {
			titles = append(titles, image.Title.Value())
		}
		for _, mark := range node.Marks {
			if link, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && link.Title.Value() != "" {
				titles = append(titles, link.Title.Value())
			}
		}
		return true
	})
	return titles
}

func titledTree(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

func rebuildFrom(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatal(err)
	}
	corruptStoredHistory(t, service.store, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, _, err := service.RebuildDocument(ctx, artifactID, &markdown, editingSession, nil)
		return err
	}); err != nil {
		t.Fatalf("the rebuild = %v, want it taken", err)
	}
}

func TestATitlesLineFeedIsStoredOnEveryWritePath(t *testing.T) {
	t.Parallel()
	const titled = `[x](https://u.test "a&#10;b") ![x](https://u.test "a&#10;b") [x](https://u.test "a&#10;&#10;b") ![x](https://u.test "a&#10;&#10;b")`
	const blocks = titled + "\n\n# " + titled + "\n\n| h |\n| --- |\n| " + titled + " |\n\n- " + titled + "\n\n> " + titled + "\n"
	const beside = "Beside.\n\n" + blocks
	insert := func(t *testing.T, service *Service, artifactID string) {
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: blocks}}, editingSession, nil); err != nil {
			t.Fatalf("the edit = %v, want it taken", err)
		}
	}
	typed := func(t *testing.T, service *Service, artifactID string) {
		editLiveTree(t, service, artifactID, func(live *pmdoc.Node) *pmdoc.Node {
			live.Children = append(live.Children, titledTree(t, blocks).Children...)
			return live
		})
	}
	settled := settleCurrentGeneration
	for _, path := range []struct {
		name         string
		write, store func(t *testing.T, service *Service, artifactID string)
		want         string
	}{
		{"an upload", func(t *testing.T, service *Service, artifactID string) {
			if _, err := joinedReplaceText(service, artifactID, blocks, editingSession); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
		}, settled, blocks},
		{"an edit", insert, settled, beside},
		{"a browser's edit, settled", typed, settled, beside},
		{"a browser's edit, in a snapshot", typed, func(t *testing.T, service *Service, artifactID string) {
			snapshotAndCommitVersion(t, service, artifactID, editingSession)
		}, beside},
		{"a browser's edit, in a named version", typed, func(t *testing.T, service *Service, artifactID string) {
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.NamedVersion(ctx, artifactID, "Named.", editingSession)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, beside},
		{"a rebuild", func(t *testing.T, service *Service, artifactID string) {
			rebuildFrom(t, service, artifactID, blocks)
		}, settled, blocks},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Beside.\n")
			service := newTestServiceOn(t, database)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Beside.\n")
			path.write(t, service, artifactID)
			path.store(t, service, artifactID)
			if stored := latestVersionMarkdown(t, service, artifactID); stored != path.want {
				t.Errorf("the stored version is\n%s\nwant\n%s", stored, path.want)
			}
			if held := titlesOf(liveTree(t, service, artifactID)); len(held) != 20 || held[0] != "a\nb" || held[19] != "a\n\nb" {
				t.Errorf("the document holds the titles %q, want 20 with their line feeds", held)
			}
			if _, err := pmdoc.ParseForWrite(path.want, nil); err != nil {
				t.Errorf("an upload of the stored text is refused: %v", err)
			}
		})
	}
}

func TestADocumentOverTheBoundWithItsTitlesReferencesIsStoredWithoutThem(t *testing.T) {
	t.Parallel()
	edit := func(find, with string) func(*testing.T, *Service, string, string) {
		return func(t *testing.T, service *Service, artifactID, _ string) {
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, editingSession, nil); err != nil {
				t.Fatalf("the edit = %v, want it taken", err)
			}
		}
	}
	for _, row := range []struct {
		name, head, title string
		readsBack         bool
		write             func(t *testing.T, service *Service, artifactID, over string)
	}{
		{"one line feed in a paragraph, an upload", "[x](https://u.test \"a&#10;b\")\n\n", "a\nb", true, func(t *testing.T, service *Service, artifactID, over string) {
			if _, err := joinedReplaceText(service, artifactID, over, editingSession); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
		}},
		{"one line feed in a paragraph, a rebuild", "[x](https://u.test \"a&#10;b\")\n\n", "a\nb", true, func(t *testing.T, service *Service, artifactID, over string) {
			rebuildFrom(t, service, artifactID, over)
		}},
		{"a blank line in a paragraph, an edit", "[x](https://u.test \"a&#10;&#10;b\")\n\n", "a\n\nb", false, edit("The end.", "The end..")},
		{"a heading above an address with the same words, an edit", "# [x](u \"a&#10;b\")\n\n[y](<v \"a&#10;b\">)\n\n", "a\nb", false, edit("The end.", "The end..")},
		{"a table cell, a browser's edit", "| h |\n| --- |\n| [x](https://u.test \"a&#10;b\") |\n\n", "a\nb", false, func(t *testing.T, service *Service, artifactID, _ string) {
			editLiveTree(t, service, artifactID, replaceRun("The end.", "The end.."))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			within := row.head + "```\n%s\n```\n\nThe end.\n"
			within = fmt.Sprintf(within, strings.Repeat("w", pmdoc.MaxDocumentBytes-len(within)+len("%s")))
			over := strings.TrimSuffix(within, "\n") + ".\n"
			raw := strings.Replace(over, "&#10;", "\n", strings.Count(row.title, "\n"))
			logs, logger := testLogger(slog.LevelWarn)
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "First.\n")
			service := newTestServiceOnTo(t, database, logger)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, within)
			row.write(t, service, artifactID, over)
			settleCurrentGeneration(t, service, artifactID)
			stored := latestVersionMarkdown(t, service, artifactID)
			if stored != raw {
				t.Errorf("the stored version is %d bytes opening %.60q, want %d opening %.60q", len(stored), stored, len(raw), raw)
			}
			if row.readsBack {
				if read, err := pmdoc.ParseRendering(stored); err != nil || !slices.Equal(titlesOf(read), []string{row.title}) {
					t.Errorf("the stored version reads with the titles %q (%v), want %q", titlesOf(read), err, row.title)
				}
			}
			lines := logs.Lines(rawTitlesMessage)
			if strings.Count(lines, rawTitlesMessage) != 1 || !strings.Contains(lines, "artifact="+artifactID+" titles=1") || strings.Contains(lines, "u.test") {
				t.Errorf("the log holds %q, want one line with the document and its one title", lines)
			}
			if held := titlesOf(liveTree(t, service, artifactID)); !slices.Equal(held, []string{row.title}) {
				t.Errorf("the document holds the titles %q, want %q", held, row.title)
			}
			if row.readsBack {
				return
			}
			edit("The end..", "The end.")(t, service, artifactID, "")
			settleCurrentGeneration(t, service, artifactID)
			if stored := latestVersionMarkdown(t, service, artifactID); stored != within {
				t.Errorf("the shorter document is stored as %d bytes opening %.60q, want %d opening %.60q", len(stored), stored, len(within), within)
			}
			if again := logs.Lines(rawTitlesMessage); again != lines {
				t.Errorf("the shorter document's version logs %q", strings.TrimPrefix(again, lines))
			}
		})
	}
}

func TestADocumentOverTheBoundIsWeighedWithoutItsTitlesReferences(t *testing.T) {
	t.Parallel()
	prose := strings.Repeat("word ", pmdoc.MaxDocumentBytes/len("word ")) + "word\n"
	_, titled := SeedRendering("[x](https://u.test \"a&#10;b\")\n\n" + prose)
	_, plain := SeedRendering("[x](https://u.test \"a b\")\n\n" + prose)
	if !errors.Is(titled, ErrDocumentTooLarge) || plain == nil || titled.Error() != plain.Error() {
		t.Fatalf("a new document too large without its title's reference is refused as %v, and with a space there as %v", titled, plain)
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nTwenty-eight letters go here.\n")
	editLiveTree(t, service, artifactID, replaceRun("First.", strings.TrimSpace(prose)))
	edit := func(with string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Twenty-eight letters go here.", With: with}}, editingSession, nil)
		return err
	}
	if err := edit("[x](https://u.test \"a&#10;b\") and more words"); !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("an edit that makes the document longer = %v, want it refused", err)
	}
	if err := edit("[xy](https://u.test \"a&#10;b\")"); err != nil {
		t.Errorf("an edit that is longer only by its title's reference = %v, want it taken", err)
	}
}

func TestAnEditPastTheElementLimitIsWeighedAsItsTitlesStandWithoutReferences(t *testing.T) {
	t.Parallel()
	const titled = "[x](https://u.test \"a&#10;&#10;b&#10;&#10;c&#10;&#10;d\")\n\n"
	const last = "The end.\n"
	headings := strings.Repeat("# a\n\n", pmdoc.MaxDocumentElements/4+100)
	for _, row := range []struct {
		name, with string
		taken      bool
	}{
		{"heavier than the title, lighter than its broken block", "*b* *c* *d*", true},
		{"heavier than its broken block", strings.Repeat("*b* ", 20) + "c", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			after := headings + last + "\n" + row.with + "\n"
			raw := weighRendering(strings.ReplaceAll(titled, "&#10;", "\n")+headings+last, after)
			if referenced := weighRendering(titled+headings+last, after); referenced == nil || (raw == nil) != row.taken {
				t.Fatalf("with references the edit is weighed as %v and without them as %v, want it refused and taken=%v", referenced, raw, row.taken)
			}
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n")
			tree := titledTree(t, titled+headings+last)
			tree.Children[0].Attrs.BlockID = pmdoc.Some("titled")
			editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
			settleCurrentGeneration(t, service, artifactID)
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{
				{Op: "insert", After: "The end.", Markdown: row.with},
				{Op: "delete", Block: "titled"},
			}, editingSession, nil)
			if !row.taken {
				if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), raw.Error()) {
					t.Fatalf("the edit = %v, want %v", err, raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("the edit = %v, want it taken", err)
			}
			settleCurrentGeneration(t, service, artifactID)
			if stored := latestVersionMarkdown(t, service, artifactID); stored != after {
				t.Errorf("the stored version is %d bytes ending %q, want %d ending %q", len(stored), stored[max(0, len(stored)-40):], len(after), after[len(after)-40:])
			}
		})
	}
}

func TestAnEditBesideTitlesPastTwiceTheBoundWithTheirReferencesIsStored(t *testing.T) {
	t.Parallel()
	const titles, lines = 300, 1_200
	title := strings.TrimSuffix(strings.Repeat("a\n", lines), "\n")
	links := strings.Repeat("[x](https://u.test \""+title+"\")\n\n", titles)
	if referenced := len(strings.ReplaceAll(links, "a\n", "a&#10;")); len(links) > pmdoc.MaxDocumentBytes || referenced <= 2*pmdoc.MaxDocumentBytes {
		t.Fatalf("the titles make %d bytes, and %d with references, want them within the bound and past twice the bound", len(links), referenced)
	}
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "The end..\n")
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The end..\n")
	editLiveTree(t, service, artifactID, func(live *pmdoc.Node) *pmdoc.Node {
		link := pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}
		blocks := make([]*pmdoc.Node, titles, titles+1)
		for index := range blocks {
			blocks[index] = &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x", Marks: []pmdoc.Mark{link}}}}
		}
		live.Children = append(blocks, live.Children...)
		return live
	})
	requireStored := func(end string) {
		t.Helper()
		settleCurrentGeneration(t, service, artifactID)
		if stored, want := latestVersionMarkdown(t, service, artifactID), links+end+"\n"; stored != want {
			t.Errorf("the stored version is %d bytes ending %q, want %d ending %q", len(stored), stored[max(0, len(stored)-20):], len(want), end)
		}
	}
	requireStored("The end..")
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "The end..", With: "The end."}}, editingSession, nil); err != nil {
		t.Fatalf("the edit = %.300v, want it taken", err)
	}
	requireStored("The end.")
	if held := logs.Lines(rawTitlesMessage); strings.Count(held, fmt.Sprintf("artifact=%s titles=%d", artifactID, titles)) != 2 {
		t.Errorf("the log holds %q, want one line for each of the two versions", held)
	}
}

func TestEachUploadPastTheBoundLogsItsRawTitles(t *testing.T) {
	t.Parallel()
	const head = "[x](https://u.test \"a\nb\")\n\n"
	text := head + strings.Repeat("w", pmdoc.MaxDocumentBytes-len(head)-len("\n")) + "\n"
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "First.\n")
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	for upload := 1; upload <= 2; upload++ {
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := WriteDocumentText(ctx, service, artifactID, text, editingSession, nil, false, nil)
			return err
		}); err != nil {
			t.Fatalf("upload %d of the text = %v, want it taken", upload, err)
		}
		if stored := latestVersionMarkdown(t, service, artifactID); stored != text {
			t.Errorf("upload %d is stored as %d bytes opening %.60q, want the %d sent", upload, len(stored), stored, len(text))
		}
		if lines := strings.Count(logs.Lines(rawTitlesMessage), "artifact="+artifactID+" titles=1"); lines != upload {
			t.Errorf("after %d uploads the log holds %d lines on the document's title, want one for each version", upload, lines)
		}
	}
}
