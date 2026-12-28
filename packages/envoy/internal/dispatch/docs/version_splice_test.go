package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A version written as the version before it with one run of its bytes replaced (spliceRun) is
// the version's markdown byte for byte, and the run it sends is whole UTF-8 characters, also where
// the two texts part inside a character several bytes long, where one is the other's prefix or
// suffix, and where either is empty.
func TestASpliceRunRebuildsTheMarkdown(t *testing.T) {
	t.Parallel()
	rows := [][2]string{
		{"Alpha paragraph.\n\nBravo paragraph.\n", "Alpha paragraph.\n\nCharlie paragraph.\n"},
		{"Café ω.\n", "Café ψ.\n"},
		{"naïve é", "naïve è"},
		{"ẞ€𝄞", "ẞ£𝄞"},
		{"𝄞𝄢", "𝄢𝄞"},
		{"same", "same"},
		{"", "new text"},
		{"old text", ""},
		{"prefix", "prefix and more"},
		{"and the suffix", "the suffix"},
		{"aaaa", "aa"},
	}
	random := rand.New(rand.NewPCG(7430, 2))
	alphabet := []string{"a", "b", "é", "ω", "𝄞", "\n", "€"}
	for range 2000 {
		var read, markdown strings.Builder
		for range random.IntN(12) {
			read.WriteString(alphabet[random.IntN(len(alphabet))])
		}
		for range random.IntN(12) {
			markdown.WriteString(alphabet[random.IntN(len(alphabet))])
		}
		rows = append(rows, [2]string{read.String(), markdown.String()})
	}
	for _, row := range rows {
		read, markdown := row[0], row[1]
		at, cut, with := spliceRun(read, markdown)
		if at < 0 || cut < 0 || at+cut > len(read) {
			t.Fatalf("spliceRun(%q, %q) = %d, %d, %q: the run lies outside the text it replaces in", read, markdown, at, cut, with)
		}
		if rebuilt := read[:at] + with + read[at+cut:]; rebuilt != markdown {
			t.Fatalf("spliceRun(%q, %q) = %d, %d, %q, which rebuilds %q", read, markdown, at, cut, with, rebuilt)
		}
		if !utf8.ValidString(with) {
			t.Fatalf("spliceRun(%q, %q) sends %q, which is no UTF-8", read, markdown, with)
		}
	}
}

// The insert of a version spliced from the version before it (versionInsert with a versionSplice)
// stores the markdown it was given, byte for byte, as the insert that sends that markdown whole
// does. Postgres' overlay on text counts characters, so the insert splices the stored row's UTF-8
// bytes instead (convert_to): each row below is one version written from the one above it, with
// characters of two, three and four bytes before the run, inside it and after it, and with runs at
// the document's start and at its end.
func TestASplicedVersionInsertStoresTheVersionsMarkdown(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	authors := []model.Actor{{Kind: "user", ID: "alice"}}
	insert := func(number int, markdown string, splice versionSplice) {
		t.Helper()
		_, step, err := versionInsert(artifactID, markdown, authors, number, time.Now(), false, nil, 0, RenderStamp{}, pmdoc.SchemaVersion(), splice, nil)
		if err != nil {
			t.Fatalf("make the insert of version %d: %v", number, err)
		}
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { return step(b) }); err != nil {
			t.Fatalf("insert version %d: %v", number, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit version %d: %v", number, err)
		}
	}
	first := "Alpha café ω.\n\nBravo 𝄞 ẞ.\n"
	rows := []struct {
		name     string
		markdown string
		// atStart and atEnd say the run must begin at the document's first byte or end at its last.
		atStart, atEnd bool
	}{
		{name: "a two-byte character inside the run, two- and four-byte characters before and after it", markdown: "Alpha café ψ.\n\nBravo 𝄞 ẞ.\n"},
		{name: "a two-byte character replaced by one byte, so every byte after it moves", markdown: "Alpha cafe ψ.\n\nBravo 𝄞 ẞ.\n"},
		{name: "a four-byte character replaced by a longer run with a three-byte one", markdown: "Alpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.\n"},
		{name: "an insert at the start, multi-byte inside and after", markdown: "Ünï ẞ€ start.\n\nAlpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.\n", atStart: true},
		{name: "an insert at the end, multi-byte before and inside", markdown: "Ünï ẞ€ start.\n\nAlpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.\n\nTail 𝄞 ü €.\n", atEnd: true},
		{name: "a multi-byte delete at the start", markdown: "Alpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.\n\nTail 𝄞 ü €.\n", atStart: true},
		{name: "a multi-byte delete at the end", markdown: "Alpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.\n", atEnd: true},
		{name: "a multi-byte replace of the last character", markdown: "Alpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.€", atEnd: true},
		{name: "a multi-byte replace of the first character", markdown: "Ωlpha cafe ψ.\n\nBravo 𝄢 and € more ẞ.€", atStart: true},
		{name: "the whole text deleted", markdown: "", atStart: true, atEnd: true},
		{name: "a multi-byte text written into the empty one", markdown: "Something else entirely: ẞ€𝄞.\n", atStart: true, atEnd: true},
	}
	number := latestVersionNumber(t, service, artifactID) + 1
	insert(number, first, versionSplice{})
	previous := first
	for _, row := range rows {
		at, cut, with := spliceRun(previous, row.markdown)
		if row.atStart && at != 0 {
			t.Fatalf("%s: the run starts at byte %d, want 0", row.name, at)
		}
		if row.atEnd && at+cut != len(previous) {
			t.Fatalf("%s: the run ends at byte %d, want the end at %d", row.name, at+cut, len(previous))
		}
		if !row.atStart && !row.atEnd && (at == 0 || at+cut == len(previous)) {
			t.Fatalf("%s: the run %d+%d of %d bytes is at the document's start or end, want inside", row.name, at, cut, len(previous))
		}
		number++
		insert(number, row.markdown, versionSplice{previous: number - 1, at: at, cut: cut, with: with})
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != row.markdown {
			t.Fatalf("%s: version %d spliced from %q holds %q, want %q", row.name, number, previous, stored, row.markdown)
		}
		previous = row.markdown
	}
}

// A committed version releases the previous latest version's re-read rendering, even if the
// new version needs no re-read. An approved version is retained independently, and a compare
// that started before the commit cannot install the old latest version again afterward.
func TestACommittedVersionReleasesThePreviousLatestReread(t *testing.T) {
	t.Parallel()
	var cache rereadCache
	schema := pmdoc.CurrentSchemaContext()
	first := &rereadEntry{version: 1, schema: schema}
	second := &rereadEntry{version: 2, schema: schema}
	held := func(number int) *rereadEntry {
		entry, _ := cache.entry(number, schema)
		return entry
	}
	cache.keep(first, false)
	cache.advanceLatest(2)
	if got := held(1); got != nil {
		t.Fatal("the committed version retained the previous latest rendering")
	}
	cache.keep(first, false)
	if got := held(1); got != nil {
		t.Fatal("a late compare installed the previous latest rendering after the commit")
	}
	cache.keep(first, true)
	if got := held(1); got != first {
		t.Fatal("the latest-version advance prevented caching the approved version")
	}
	cache.keep(second, false)
	if got := held(2); got != second {
		t.Fatal("the committed version's re-read was not cached")
	}
	cache.advanceLatest(1)
	cache.keep(first, false)
	if got := held(2); got != second {
		t.Fatal("an older commit or compare displaced the latest rendering")
	}
	cache.advanceLatest(3)
	if got := held(2); got != nil {
		t.Fatal("the next commit retained the previous latest rendering")
	}
	if got := held(1); got != first {
		t.Fatal("the next commit discarded the independent approved rendering")
	}
}

// A settlement commits its version outside Ledger.Commit (commitSettlement), and that version
// releases the previous latest version's re-read rendering as every committed version does, so
// the settled room holds no second rendering of its document.
func TestASettledVersionReleasesThePreviousLatestReread(t *testing.T) {
	t.Parallel()
	service, artifactID := editCostCreatedRoom(t, "Alpha paragraph holds words.\n\nBravo paragraph holds more.\n")
	holdRoomsResident(t, service)
	// No renderer version stamps version 1, so the settlement's compare renders it again and
	// keeps what it made in the room's cache (holdsVersionRendering).
	if _, err := service.store.Pool.Exec(context.Background(), `update artifact_versions set renderer_version = null where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("unstamp version 1: %v", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	editAsPeer(t, service, artifactID, replaceRun("Alpha paragraph holds", "Alpha paragraph now holds"))
	settleCurrentGeneration(t, service, artifactID)
	if number := latestVersionNumber(t, service, artifactID); number != 2 {
		t.Fatalf("the settlement left version %d, want version 2", number)
	}
	cache := service.rereadRoom(artifactID)
	if cache == nil {
		t.Fatal("the document's room is not resident after its settlement")
	}
	if entry, dropped := cache.entry(1, pmdoc.CurrentSchemaContext()); entry != nil || dropped {
		t.Fatal("the room keeps version 1's re-read rendering after its settlement committed version 2")
	}
}

// A text-only read borrows the room's current markdown without retaining the block projection
// that only a blocks read needs. A later blocks read still installs that projection normally.
func TestATextReadKeepsNoResidentBlockProjection(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	holdRoomsResident(t, service)
	const markdown = "Alpha paragraph.\n\nBravo paragraph.\n"
	seedServiceText(t, service, artifactID, markdown)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	builds := service.ResidentReadBuildsForTest()
	for range 2 {
		if got, err := service.Text(context.Background(), artifactID); err != nil || got != markdown {
			t.Fatalf("text-only read = %q, %v; want %q", got, err, markdown)
		}
	}
	if got := service.ResidentReadBuildsForTest(); got != builds {
		t.Fatalf("text-only reads built %d resident block projections, want none", got-builds)
	}
	blocks, err := service.Blocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("Blocks read on %s: %v", artifactID, err)
	}
	if len(blocks) == 0 {
		t.Fatalf("Blocks read on %s returned no blocks", artifactID)
	}
	if got := service.ResidentReadBuildsForTest(); got != builds+1 {
		t.Fatalf("the following blocks read built %d projections, want one", got-builds)
	}
}

func TestAnIDStampSplicesOnlyTheBlocksItChanges(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name string
		body string
		edit func(*pmdoc.Node)
	}{
		{"missing paragraph ID", "Browser paragraph.\n", func(block *pmdoc.Node) {
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}},
		{"duplicate paragraph ID", "Browser paragraph.\n", func(block *pmdoc.Node) {
			block.Attrs.BlockID = pmdoc.Some("edited")
		}},
		{"duplicate typed ID", ":::callout{#browser kind=\"note\" title=\"\"}\nBrowser paragraph.\n:::\n", func(block *pmdoc.Node) {
			block.Attrs.BlockID = pmdoc.Some("edited")
		}},
		{"missing nested ID", ":::callout{#browser kind=\"note\" title=\"\"}\nBrowser paragraph.\n:::\n", func(block *pmdoc.Node) {
			block.Children[0].Attrs.BlockID = pmdoc.Attr[string]{}
		}},
		{"missing IDs beside stale spread", "- one\n- two\n", func(block *pmdoc.Node) {
			item := block.Children[1]
			attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
			attrs.Spread = pmdoc.Some(true)
			item.Attrs.Core = attrs
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				node.Attrs.BlockID = pmdoc.Attr[string]{}
				return true
			})
		}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%t", fixture.name, conditional), func(t *testing.T) {
				t.Parallel()
				service, artifactID := editCostRoom(t, ":::callout{#held kind=\"note\" title=\"\"}\nKept opening.\n:::\n\n"+
					":::callout{#edited kind=\"note\" title=\"\"}\nEdit this paragraph.\n:::\n\n"+fixture.body+"\nKept ending.\n")
				indexSeededVersion(t, service, artifactID)
				stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
				seedVersionTotals(t, service, artifactID)
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					fixture.edit(tree.Children[2])
					return tree
				})
				seedVersionTotals(t, service, artifactID)
				before := liveTree(t, service, artifactID)
				if pmdoc.BlockIDRepairCount(before) == 0 {
					t.Fatal("the browser change left no ID for the agent edit to stamp")
				}
				kept := []string{before.Children[0].ID(), before.Children[3].ID()}
				var precondition *model.EditPrecondition
				if conditional {
					precondition = &model.EditPrecondition{Document: documentToken(t, service, artifactID)}
				}
				outcome, err := editCostApply(service, artifactID,
					[]model.EditOp{{Op: "replace", Find: "Edit this paragraph.", With: "Changed this paragraph."}}, precondition)
				if err != nil || !outcome.Changed {
					t.Fatalf("edit with an ID stamp: changed=%t, error=%v", outcome.Changed, err)
				}
				work, held := readBlockWork(t, service)
				if !held {
					t.Fatal("the document service records no block work")
				}
				editWorkNoWhole(t, "the edit with an ID stamp", work)
				rendered := editWorkRenderedBlocks(work)
				for _, id := range kept {
					if work.Read[id] != 0 || work.Copied[id] != 0 || work.ReadBackRendered[id] != 0 ||
						rendered[id] != 0 {
						t.Errorf("the ID stamp touched kept block %q: %+v", id, work)
					}
				}
				after := liveTree(t, service, artifactID)
				if repairs := pmdoc.BlockIDRepairCount(after); repairs != 0 {
					t.Errorf("the edit left %d IDs to stamp", repairs)
				}
				if after.Children[0].ID() != kept[0] || after.Children[3].ID() != kept[1] {
					t.Fatal("the stamp renamed a kept block")
				}
				whole, err := pmdoc.Render(after)
				if err != nil {
					t.Fatal(err)
				}
				requireLatestVersionMarkdown(t, service, artifactID, whole)
				if !strings.Contains(whole, "Changed this paragraph.") {
					t.Fatalf("the version lost the edit: %q", whole)
				}
			})
		}
	}
}
