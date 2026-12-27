//go:build !race

// These edit-cost rows measure what one agent edit allocates.
// The race build must not compile them: the detector's shadow memory and its instrumented
// allocations change the bytes an operation reports, so the measurement would say nothing about
// the edit, and nothing here exercises concurrency for the detector to catch
// (docs/upload_memory_test.go gives the same reason for its own build tag).
//
// Allocation rows first assert through APIs available in job.sh's comparison checkout,
// using failAsExpectedAtBase, then inspect optional recorder data.

package docs

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkFixturesEnv set to 1, as the edit-cost Job (job.sh) sets it, runs the fork rows and the
// room heap test on the fixtures their Verification checks name. Unset, as in CI's test parts,
// they run smaller fixtures, where what they assert does not depend on the document's size.
const checkFixturesEnv = "DISPATCH_CHECK_FIXTURES"

func checkFixtures() bool { return os.Getenv(checkFixturesEnv) == "1" }

// editCostForkProseBytes is the size of the prose the fork rows edit: the check's 1 MiB, or
// 100 KiB in CI. A row's fork reads, the blocks it reads, copies and renders and its whole
// renders are counts of the edit's own work, the same at either size.
func editCostForkProseBytes() int {
	if checkFixtures() {
		return 1 << 20
	}
	return 100 << 10
}

// editCostAllocated is what one call of run allocates: the least of attempts runs of it, so a
// garbage collection or a pool's first growth inside one run is not read as the call's own cost.
func editCostAllocated(attempts int, run func()) uint64 {
	least := ^uint64(0)
	for range attempts {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		run()
		runtime.ReadMemStats(&after)
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated < least {
			least = allocated
		}
	}
	return least
}

// logEditCostRuntime records the measurement conditions outside allocation sampling. The tests'
// GC restorer runs before their processor restorer, which logs both restored numeric values.
func logEditCostRuntime(t *testing.T, phase string) {
	t.Helper()
	values := [...]metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(values[:])
	t.Logf("allocation-runtime phase=%s go=%s NumCPU=%d GOMAXPROCS=%d GOGC=%d",
		phase, runtime.Version(), runtime.NumCPU(), runtime.GOMAXPROCS(0), int64(values[0].Value.Uint64()))
}

// editCostBlockHolding is the id of the top-level block of the document whose text holds phrase,
// read from the document itself (TextWithBlocks, as index_test.go's editIndexBlockID reads one):
// a parse of the document's markdown mints an id for every block whose markdown names none, and
// those ids are not the document's.
func editCostBlockHolding(t *testing.T, service *Service, artifactID, phrase string) string {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document's blocks: %v", err)
	}
	at := strings.Index(markdown, phrase)
	if at < 0 {
		t.Fatalf("the document holds no %q", phrase)
	}
	for _, block := range blocks {
		if block.From <= at && at < block.To && !editCostHeldByAnother(blocks, block) {
			return block.ID
		}
	}
	t.Fatalf("no top-level block of the document holds %q (%d blocks)", phrase, len(blocks))
	return ""
}

// editCostOnlyBlock fails unless counts holds block alone, with the count want.
func editCostOnlyBlock(t *testing.T, what string, counts map[string]int, block string, want int) {
	t.Helper()
	if got := counts[block]; got != want {
		t.Errorf("%s holds the edited block %d times, want %d (%v)", what, got, want, counts)
	}
	for id, count := range counts {
		if id != block {
			t.Errorf("%s holds the untouched block %s %d times, want none (%v)", what, id, count, counts)
		}
	}
}

// editCostFootnoteAttempts is how many times the footnote rows run the edit they measure, the
// least of them being its cost (editCostAllocated). It is odd, so the attempts, which alternate
// between the edit and its reverse, leave the document the edit alone leaves.
const editCostFootnoteAttempts = 3

// An agent edit reads its state once and touches only required blocks. The warm and
// cold rows run both without a precondition and with the document token the edit
// before it answered, on the prose fixture editCostForkProseBytes sizes; the footnote rows
// below hold a definition the edited paragraph refers to, and then a thousand of them beside a
// thousand blocks of another kind holding the same bytes, whose two edits allocate alike.
//
//nolint:paralleltest // it changes GOMAXPROCS and GOGC for allocation measurements.
func TestAnAgentEditReadsTheForkOnceAndTouchesOnlyItsBlocks(t *testing.T) {
	logEditCostRuntime(t, "ambient")
	oldMaxProcs := runtime.GOMAXPROCS(1)
	defer func() {
		runtime.GOMAXPROCS(oldMaxProcs)
		logEditCostRuntime(t, "restored")
	}()
	oldGCPercent := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGCPercent)
	logEditCostRuntime(t, "guarded")
	markdown := proseMarkdown(t, editCostForkProseBytes())
	t.Logf("the fork rows edit %d bytes of prose (%s=%q)", len(markdown), checkFixturesEnv, os.Getenv(checkFixturesEnv))
	service, artifactID := editCostRoom(t, markdown)
	// editCostRoom seeds the fixture over createDocument's placeholder version 1, which no pass
	// indexed: the first edit would be the document's first indexing, which reads that version
	// back with a whole render (refs.textSince). A stored document's version is indexed by the
	// write that wrote it, so the seed is versioned and indexed as a create's seed is first
	// (indexSeededVersion).
	indexSeededVersion(t, service, artifactID)
	// The version createDocument wrote stamps no renderer version, and the first edit after such
	// a version renders it whole with cause `other renderer`.
	// These rows measure the edit's own work, so the latest version is this build's before them.
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	// The rendering's totals are stored, as the index pass of the version an edit starts from
	// records them (recordVersionTotals), so these rows measure the edit and not the owed index of
	// a version holding none (TestAnEditOfAVersionWithNoTotalsIndexesAsTheOwedIndex).
	seedVersionTotals(t, service, artifactID)
	// One record of the document's renders serves every row: the package allows one record at a
	// time and takes it away when the test ends (countRenders), so each row reads the renders
	// made since the row before it.
	renders := countRenders(t)
	for index, row := range []struct {
		name    string
		cold    bool
		guarded bool
		section int
	}{
		{name: "warm", section: 4},
		{name: "warm with a document token", guarded: true, section: 6},
		{name: "cold", cold: true, section: 8},
		{name: "cold with a document token", cold: true, guarded: true, section: 10},
	} {
		phrase := fmt.Sprintf("Paragraph %d holds", row.section)
		var precondition *model.EditPrecondition
		if row.guarded {
			precondition = &model.EditPrecondition{Document: documentToken(t, service, artifactID)}
		}
		if row.cold {
			closeDocumentRoom(t, service, artifactID)
		} else if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("%s: load the document's room: %v", row.name, err)
		}
		edited := editCostBlockHolding(t, service, artifactID, phrase)
		made := len(renders())
		base := readForkReads(service)

		outcome, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: phrase, With: phrase + " firmly"}}, precondition)
		if err != nil {
			t.Fatalf("%s: the edit answered %v, want it taken", row.name, err)
		}
		reads := readForkReads(service).minus(base)
		rendered := renders()[made:]
		if reads.read != 1 {
			failAsExpectedAtBase(t, "fork reads", row.name,
				"the edit, its version and its read-back read the fork %d times, want one (row %d of %d)", reads.read, index+1, 4)
		}
		if !outcome.Changed {
			t.Fatalf("%s: the edit changed nothing", row.name)
		}
		work, held := readBlockWork(t, service)
		if !held {
			t.Fatalf("%s: this tree's *Service holds no BlockWorkForTest method, which the blocks the edit touched are read through", row.name)
		}
		editCostOnlyBlock(t, row.name+": the fork reads", work.Read, edited, 1)
		editCostOnlyBlock(t, row.name+": the copies", work.Copied, edited, 1)
		renderedBlocks := map[string]int{}
		for _, render := range work.Rendered {
			renderedBlocks[render.Block]++
		}
		editCostOnlyBlock(t, row.name+": the renders", renderedBlocks, edited, 1)
		if !row.cold {
			if len(work.Whole) != 0 || len(work.Loaded) != 0 {
				t.Errorf("%s: the warm edit holds whole work %+v and loads %+v, want neither", row.name, work.Whole, work.Loaded)
			}
			if len(rendered) != 0 {
				t.Errorf("%s: the warm edit rendered %d documents whole, want none:\n%s", row.name, len(rendered), renderedList(rendered))
			}
			continue
		}
		if len(work.Loaded) != 1 || work.Loaded[0].Tag != "cold load" {
			t.Errorf("%s: the cold edit holds loads %+v, want the cold load alone", row.name, work.Loaded)
		}
		if len(work.Whole) != 1 || work.Whole[0].Cause != "load" {
			t.Errorf("%s: the cold edit holds whole work %+v, want the one row of its load alone, its read and its render together", row.name, work.Whole)
		}
		if len(rendered) != 1 {
			t.Errorf("%s: the cold edit rendered %d documents whole, want the load's render alone:\n%s", row.name, len(rendered), renderedList(rendered))
		}
	}

	// A large untouched footnote definition the edited paragraph refers to: the edit reads and
	// copies the paragraph alone, and the token and markdown are what this tree's own operations
	// leave. What the bound below holds is that a footnote definition costs an edit no more than
	// any other block does, so it compares the edit beside 1,000 definitions with the edit beside
	// 1,000 blocks of another kind holding the same bytes, where the cost every block carries
	// cancels and a cost the definitions carry alone does not. The edit beside one
	// definition is logged beside them, as the size the other two grew from.
	note := strings.Repeat("the note runs to a paragraph of its own with words enough to be worth not reading. ", 200)
	head := "Alpha paragraph holds a call [^n] the edit rewrites.\n\nBravo paragraph stands untouched.\n\n[^n]: " + note + "\n"
	oneDefinition := head
	// The measured edit and its reverse, which the attempts alternate between so each of them
	// is the same work on the same document: the phrases are of one length, so the document the
	// reverse leaves is the document the edit met, byte for byte, and an odd number of attempts
	// leaves what one attempt leaves (editCostFootnoteAttempts).
	ops := []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph stays"}}
	undo := []model.EditOp{{Op: "replace", Find: "Alpha paragraph stays", With: "Alpha paragraph holds"}}
	measure := func(markdown string) (uint64, int) {
		t.Helper()
		service, artifactID := editCostRoom(t, markdown)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		// editCostRoom seeds the document's text alone (SeedText), which writes no version and
		// so indexes no block, where every route that writes a document's text writes a version
		// and indexes it (WriteDocumentText). One edit before the measured one fills that index,
		// so the measured edit's own index compares its blocks with the rows a version left, as
		// an edit of a stored document does; without it the measurement is the document's first
		// indexing, which writes a row for every block and costs the document, not the change.
		if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands untouched", With: "Bravo paragraph stands aside"}}, nil); err != nil {
			t.Fatalf("the edit that fills the footnote row's block index answered %v, want it taken", err)
		}
		// What is measured is the edit's own allocation: an edit on a version no renderer
		// version stamped reads and renders that version whole, which allocates in proportion
		// to the document and not to the change (wholeCauseOtherRenderer).
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
		seedVersionTotals(t, service, artifactID)
		edited := editCostBlockHolding(t, service, artifactID, "Alpha paragraph holds")
		_, listed, listErr := service.TextWithBlocks(context.Background(), artifactID)
		if listErr != nil {
			t.Fatalf("list the document's rendered blocks: %v", listErr)
		}
		want, wantErr := editCostAnswer(t, documentText(t, service, artifactID), ops...)
		if wantErr != nil {
			t.Fatalf("this tree's own operations refused the footnote row's edit: %v", wantErr)
		}
		var allocated uint64
		var outcome EditOutcome
		var err error
		attempt := 0
		allocated = editCostAllocated(editCostFootnoteAttempts, func() {
			taken := ops
			if attempt%2 == 1 {
				taken = undo
			}
			attempt++
			outcome, err = editCostApply(service, artifactID, taken, nil)
		})
		if err != nil {
			t.Fatalf("the footnote row's edit answered %v, want it taken", err)
		}
		editCostStoredTextIs(t, service, artifactID, want)
		tree, err := parseInput(want)
		if err != nil {
			t.Fatalf("parse the document the operations left: %v", err)
		}
		token, err := nodeToken(tree)
		if err != nil {
			t.Fatalf("token of the document the operations left: %v", err)
		}
		if outcome.Token != token {
			t.Fatalf("the footnote row's edit answered token %q, want %q", outcome.Token, token)
		}
		work, held := readBlockWork(t, service)
		if held {
			editCostOnlyBlock(t, "the footnote row's fork reads", work.Read, edited, 1)
			editCostOnlyBlock(t, "the footnote row's copies", work.Copied, edited, 1)
		}
		return allocated, len(listed)
	}
	// The two fixtures differ in the kind of block alone. `[^u<n>]: ` and `> No<n>: ` are six
	// bytes and the number either way, so every line of one is the length of its fellow; each
	// line is one top-level block; and each is two blocks of the index, the definition or the
	// quote and the paragraph inside it, which a bare paragraph would not be (a footnote
	// definition holds its own paragraph, and the index keys a row for that paragraph as well).
	// The row asserts all three, so no later change of a fixture widens the gap unseen.
	line := "an unrelated line no call of the document names."
	var definitions, quotes strings.Builder
	definitions.WriteString(head)
	quotes.WriteString(head)
	for index := range 1000 {
		fmt.Fprintf(&definitions, "\n[^u%d]: %s\n", index, line)
		fmt.Fprintf(&quotes, "\n> No%d: %s\n", index, line)
	}
	withDefinitions, withQuotes := definitions.String(), quotes.String()
	if len(withDefinitions) != len(withQuotes) {
		t.Fatalf("the footnote row's fixtures hold %d and %d bytes of markdown, want the same", len(withDefinitions), len(withQuotes))
	}
	if ofDefinitions, ofQuotes := editCostTopLevelBlocks(t, withDefinitions), editCostTopLevelBlocks(t, withQuotes); ofDefinitions != ofQuotes {
		t.Fatalf("the footnote row's fixtures hold %d and %d top-level blocks, want the same", ofDefinitions, ofQuotes)
	}
	beside, _ := measure(oneDefinition)
	many, manyBlocks := measure(withDefinitions)
	plain, plainBlocks := measure(withQuotes)
	if manyBlocks != plainBlocks {
		t.Fatalf("the footnote row's fixtures render %d and %d blocks for the index, want the same", manyBlocks, plainBlocks)
	}
	t.Logf("the edit allocated %d bytes beside one definition, %d beside 1,000 definitions and %d beside 1,000 quoted paragraphs of the same top-level block count, the same %d blocks of the index and the same markdown bytes",
		beside, many, plain, manyBlocks)
	if many > plain+64<<10 {
		t.Fatalf("the edit beside 1,000 footnote definitions allocated %d bytes, %d more than beside 1,000 blocks of another kind holding the same bytes and keying the same rows, want it within 64 KiB", many, many-plain)
	}
}

// editCostTopLevelBlocks is how many top-level blocks markdown reads as, which a fixture of the
// footnote row is held to sharing with its fellow.
func editCostTopLevelBlocks(t *testing.T, markdown string) int {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse a footnote row fixture: %v", err)
	}
	return len(tree.Children)
}

// editCostPointerDocument is a plan of count tasks beside two the pointer row names: `t-first`,
// which `t-second` needs. Its blocks are the unrelated ones a pointer check must not read.
func editCostPointerDocument(count int) string {
	var markdown strings.Builder
	markdown.WriteString(":::plan_task{#t-first}\nThe first task.\n:::\n\n")
	for index := range count {
		fmt.Fprintf(&markdown, "Paragraph %d stands unrelated to the pointer.\n\n", index)
	}
	markdown.WriteString(":::plan_task{#t-second}\nThe second task.\n:::\n")
	return markdown.String()
}

// editCostBlockReference is how a `block[]` attribute names block of this document: the one
// spelling text.FormatBlockRef writes, built from the document's own reference key, which the
// 0071 trigger fills as `<issue or project key>/<slug>`. refs.BlockTargets compares a target's
// document part with that key, so a pointer written this way resolves against the blocks the
// write itself leaves and reads no row of another document.
func editCostBlockReference(t *testing.T, service *Service, artifactID, block string) string {
	t.Helper()
	var key string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select ref_key from artifacts where id = $1
	`, artifactID).Scan(&key); err != nil {
		t.Fatalf("read the document's reference key: %v", err)
	}
	owner, slug, found := strings.Cut(key, "/")
	if !found {
		t.Fatalf("the document's reference key %q names no owner and slug", key)
	}
	return "dispatch://" + owner + "/artifact/" + slug + "#b-" + block
}

// The pointer check of one edit allocates in proportion to the pointers it checks, not to the
// document it checks them in: the same `needs` pointer, resolved on a layout of 100 unrelated
// blocks and on one of 10,000, allocates within a kibibyte of the same. A pass building a
// map of every block would instead allocate in proportion to the document.
//
//nolint:paralleltest // it changes GOMAXPROCS and GOGC for allocation measurements.
func TestAnEditsPointerCheckAllocatesInProportion(t *testing.T) {
	logEditCostRuntime(t, "ambient")
	oldMaxProcs := runtime.GOMAXPROCS(1)
	defer func() {
		runtime.GOMAXPROCS(oldMaxProcs)
		logEditCostRuntime(t, "restored")
	}()
	oldGCPercent := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGCPercent)
	logEditCostRuntime(t, "guarded")
	measured := map[int]uint64{}
	allocs := map[int]float64{}
	for _, blocks := range []int{100, 10_000} {
		service, artifactID := editCostRoom(t, editCostPointerDocument(blocks))
		reference := editCostBlockReference(t, service, artifactID, "t-first")
		held := documentText(t, service, artifactID)
		before, err := parseInput(held)
		if err != nil {
			t.Fatalf("parse the pointer row's document: %v", err)
		}
		after, err := parseInput(strings.Replace(held, ":::plan_task{#t-second}", ":::plan_task{#t-second needs=\""+reference+"\"}", 1))
		if err != nil {
			t.Fatalf("parse the pointer row's document with its pointer: %v", err)
		}
		_, offsets, err := documentMarkdownWithOffsets(after)
		if err != nil {
			t.Fatalf("render the pointer row's document: %v", err)
		}
		check := func() {
			err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				return refuseTreeBlockPointers(ctx, tx, artifactID, after, before, offsets)
			})
			if err != nil {
				t.Fatalf("the pointer check on %d blocks answered %v, want the pointer taken", blocks, err)
			}
		}
		check()
		measured[blocks] = editCostAllocated(3, check)
		allocs[blocks] = testing.AllocsPerRun(3, check)
	}
	t.Logf("the pointer check allocated %d bytes on 100 blocks and %d on 10,000, in %.0f and %.0f allocations",
		measured[100], measured[10_000], allocs[100], allocs[10_000])
	if grew := int64(measured[10_000]) - int64(measured[100]); grew > 1<<10 {
		failAsExpectedAtBase(t, "pointer check allocation", "100 blocks against 10,000",
			"the check allocated %d bytes more on 10,000 blocks than on 100, want it within 1 KiB", grew)
	}

	// End to end: the edit that adds the pointer is taken, and the same edit pointing at an id
	// the document lacks is refused, each as this tree's own operations answer.
	service, artifactID := editCostRoom(t, editCostPointerDocument(4))
	for _, row := range []struct {
		name, block string
		refused     bool
	}{
		{name: "a task the document holds", block: "t-first"},
		{name: "an id the document lacks", block: "t-absent", refused: true},
	} {
		target := editCostBlockReference(t, service, artifactID, row.block)
		ops := []model.EditOp{{Op: "replace", Find: "The second task.", With: ":::plan_task{#t-second needs=\"" + target + "\"}\nThe second task.\n:::"}}
		_, err := editCostApply(service, artifactID, ops, nil)
		if row.refused {
			if err == nil {
				t.Errorf("the edit pointing at %s was taken, want it refused", row.name)
			} else {
				t.Logf("the edit pointing at %s answered %v", row.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("the edit pointing at %s answered %v, want it taken", row.name, err)
		}
	}
}

// A warm edit of a document whose clocks sum past the cap ygo decodes in one update, and whose
// state one encode still writes, copies no state: it allocates less than half the length of the
// state the document holds. The next row exceeds the encode cap and must be refused.
//
//nolint:paralleltest // it changes GOMAXPROCS and GOGC for allocation measurements.
func TestADecodableStatePastTheClockThresholdIsNotCopied(t *testing.T) {
	logEditCostRuntime(t, "ambient")
	oldMaxProcs := runtime.GOMAXPROCS(1)
	defer func() {
		runtime.GOMAXPROCS(oldMaxProcs)
		logEditCostRuntime(t, "restored")
	}()
	oldGCPercent := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGCPercent)
	logEditCostRuntime(t, "guarded")
	service, artifactID := editCostCreatedRoom(t, proseFixture100KiB(t))
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	// A browser's typing past the threshold: text inserted and taken out again in one
	// transaction, which advances the document's clocks and leaves its rendering as it was.
	editCostAdvanceClocks(t, service, artifactID, 1_100_000)
	// Retained margin records make an actual whole-state copy larger than the edit's own
	// allocation. Each is a valid comment record under the per-record and total margin limits;
	// none changes the edited paragraph or pads the state with discarded writes.
	const retainedComments = 16_384
	record, err := toPlain(MarkRecord{
		Kind: "comment", By: ActorRef(editCostBrowser), CreatedAt: "2026-01-01T00:00:00Z",
		Text: "An untouched margin comment.",
	})
	if err != nil {
		t.Fatalf("build the retained margin record: %v", err)
	}
	if size := marginText(record); size > maxMarginRecordBytes || retainedComments*size > maxMarginBytes {
		t.Fatalf("%d retained comments of %d bytes exceed the margin limits", retainedComments, size)
	}
	if err := editCostBrowserWrite(service, artifactID, "Paragraph 0 holds", func(txn *crdt.Transaction, _ *crdt.YXmlText) {
		marks := txn.GetMap(marksMapName)
		for index := range retainedComments {
			marks.Set(txn, fmt.Sprintf("00000000-0000-4000-8000-%012d", index), record)
		}
	}); err != nil {
		t.Fatalf("retain untouched margin records: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room holds the document")
	}
	var clocks uint64
	for _, clock := range live.StateVector() {
		clocks += clock
	}
	if clocks <= maxUpdateItems {
		t.Fatalf("the document's clocks sum to %d, want them past the %d one update decodes", clocks, maxUpdateItems)
	}
	encoded := crdt.EncodeStateAsUpdateV1(live, nil)
	if err := crdt.ApplyUpdateV1(newDocumentCopy(), encoded, nil); err != nil {
		t.Fatalf("the retained state does not decode within the production limits: %v", err)
	}
	state := len(encoded)
	if got := len(live.GetMap(marksMapName).Entries()); got != retainedComments {
		t.Fatalf("the document retains %d margin records, want %d", got, retainedComments)
	}
	versions := latestVersionNumber(t, service, artifactID)
	ops := []model.EditOp{{Op: "replace", Find: "Paragraph 4 holds", With: "Paragraph 4 firmly holds"}}

	var outcome EditOutcome
	allocated := editCostAllocated(1, func() { outcome, err = editCostApply(service, artifactID, ops, nil) })
	if err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	t.Logf("the edit allocated %d bytes beside a state of %d bytes", allocated, state)
	if allocated >= uint64(state/2) {
		failAsExpectedAtBase(t, "stored state copy", "a decodable state past the clock threshold",
			"the edit allocated %d bytes, want less than half the %d bytes of the state it never copies", allocated, state)
	}
	if !outcome.Changed || latestVersionNumber(t, service, artifactID) != versions+1 {
		t.Fatalf("the edit changed %t and left version %d, want it committed as a version of its own", outcome.Changed, latestVersionNumber(t, service, artifactID))
	}
	work, held := readBlockWork(t, service)
	if held && (len(work.Whole) != 0 || len(work.Loaded) != 0) {
		t.Errorf("the edit holds whole work %+v and loads %+v, want neither: nothing copied the document", work.Whole, work.Loaded)
	}

	// A document whose encode would pass the cap: refused with this tree's own text.
	refused, refusedID := editCostRoom(t, editCostBody)
	if err := refused.warmLiveDocument(context.Background(), refusedID); err != nil {
		t.Fatalf("load the second document's room: %v", err)
	}
	editCostUndecodableState(t, refused, refusedID)
	refusalOps := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
	fixtureTree, fixtureErr := treeOf(refused.srv.GetDoc(refusedID))
	if fixtureErr != nil {
		t.Fatalf("read the refusal fixture's schema: %v", fixtureErr)
	}
	intendedTree, intendedMarkdown, fixtureErr := editCostAnswerOf(t, fixtureTree, refusalOps...)
	if fixtureErr != nil {
		t.Fatalf("the intended edit fails before the state-count guard: %v", fixtureErr)
	}
	if _, fixtureErr := pmdoc.ValidateDocument(intendedTree, "the refusal fixture's intended edit"); fixtureErr != nil {
		t.Fatalf("the intended edit is outside the document schema: %v", fixtureErr)
	}
	intendedSize := pmdoc.MeasureDocument(intendedMarkdown)
	marginBytes := 0
	for _, entry := range refused.srv.GetDoc(refusedID).GetMap(marksMapName).Entries() {
		if size := marginText(entry); size > maxMarginRecordBytes {
			t.Fatalf("the refusal fixture's margin record holds %d bytes, max %d", size, maxMarginRecordBytes)
		} else {
			marginBytes += size
		}
	}
	anchorBytes := anchorText(intendedTree)
	t.Logf("undecodable-state intended_schema=valid markdown_bytes=%d max_bytes=%d elements=%d max_elements=%d margin_bytes=%d max_margin=%d anchor_bytes=%d max_anchor=%d",
		intendedSize.Bytes, pmdoc.MaxDocumentBytes, intendedSize.Elements, pmdoc.MaxDocumentElements,
		marginBytes, maxMarginBytes, anchorBytes, maxAnchorBytes)
	if intendedSize.TooLong() || intendedSize.TooHeavy() || marginBytes > maxMarginBytes || anchorBytes > maxAnchorBytes {
		t.Fatal("the refusal fixture's intended edit exceeds a limit other than the state-count cap")
	}
	_, err = editCostApply(refused, refusedID, refusalOps, nil)
	if !IsTooLarge(err) {
		t.Fatalf("the edit of a document whose state passes the cap answered %v, want the refusal this tree gives", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprint(maxUpdateItems)) {
		t.Errorf("the refusal says %q, want it to name the cap", err)
	}
}

// editCostAdvanceClocks has a browser write and take out length characters in one transaction, so
// the document's clocks advance by that much and its rendering is what it was.
func editCostAdvanceClocks(t *testing.T, service *Service, artifactID string, length int) {
	t.Helper()
	if err := editCostBrowserWrite(service, artifactID, "Paragraph 0 holds", func(txn *crdt.Transaction, text *crdt.YXmlText) {
		text.Insert(txn, 0, strings.Repeat("x", length), nil)
		text.Delete(txn, 0, length)
	}); err != nil {
		t.Fatalf("advance the document's clocks: %v", err)
	}
}

// editCostUndecodableState has a browser write more items into one paragraph than one update
// decodes. Each insert at the text's start keeps its item separate. The browser sends two
// individually decodable updates, rather than a server write that would refuse and roll back
// the fixture itself. Deleting separated characters keeps the text within its byte bound without
// letting the deleted items merge into one. The room's full state alone exceeds the item cap.
func editCostUndecodableState(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	for chunk := range 2 {
		var update []byte
		var writeErr error
		if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
			before := doc.StateVector()
			transact(func(txn *crdt.Transaction) {
				text := openingTextInTransaction(txn, "")
				if text == nil {
					writeErr = fmt.Errorf("the document holds no paragraph")
					return
				}
				for range maxUpdateItems/2 + 8 {
					text.Insert(txn, 0, "x", nil)
				}
				if chunk == 1 {
					for at := 2 * (4096 - 1); at >= 0; at -= 2 {
						text.Delete(txn, at, 1)
					}
				}
			})
			update = crdt.EncodeStateAsUpdateV1(doc, before)
		}); err != nil {
			t.Fatalf("write a browser update below the item cap: %v", err)
		}
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		items, counted := updateItems(update)
		t.Logf("undecodable-state component=%d items=%d maxUpdateItems=%d bytes=%d", chunk+1, items, maxUpdateItems, len(update))
		if !counted || items > maxUpdateItems {
			t.Fatalf("component %d declares %d items (counted=%t), max %d", chunk+1, items, counted, maxUpdateItems)
		}
		if err := validateUpdate(update, maxUpdateItems); err != nil {
			t.Fatalf("component %d cannot decode under the update budget: %v", chunk+1, err)
		}
		awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
		awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room holds the document whose state passes the cap")
	}
	var structs int
	_, countErr := live.Speculate(0, nil, func(*crdt.Transaction) error { return nil },
		crdt.WithoutFormatCleanup(), crdt.WithoutPendingRetry(),
		crdt.WithEncodeStructCount(func(count int) { structs = count }))
	if countErr != nil {
		t.Fatalf("count the installed full state as the production guard does: %v", countErr)
	}
	t.Logf("undecodable-state whole_structs=%d maxUpdateItems=%d", structs, maxUpdateItems)
	if structs <= maxUpdateItems {
		t.Fatalf("the document holds %d structs, want more than maxUpdateItems=%d", structs, maxUpdateItems)
	}
	if err := crdt.ApplyUpdateV1(newDocumentCopy(), crdt.EncodeStateAsUpdateV1(live, nil), nil); err == nil {
		t.Fatal("the document's state decodes into one update, so the row's fixture never reached the cap")
	}
}

// What one unselected match of a repeated phrase costs an edit: the same edit beside 10
// unselected matches and beside 10,000, at equal markdown lengths, allocates within a kibibyte
// of the same.
//
// This recorder-specific row has no EDITCOST-EXPECTED comparison marker: a whole edit's
// unrelated allocations can mask its per-match cost. TestARepeatedPhraseReadsOnlyTheChosenOccurrence
// checks the answer, and TestAgentEditsTouchOnlyTheirBlocks checks block work.
// A control that retains every match range must exceed this allocation bound on the same fixture,
// or the bound does not detect the fault it is meant to catch.
//
//nolint:paralleltest // it changes GOMAXPROCS and GOGC for allocation measurements.
func TestARepeatedPhraseAllocatesNothingPerUnselectedMatch(t *testing.T) {
	const childEnv = "DISPATCH_REPEATED_PHRASE_ALLOCATION_CHILD"
	const resultPrefix = "repeated-phrase-allocation-result "
	arm, child := os.LookupEnv(childEnv)
	if child && arm != "10" && arm != "10000" {
		t.Fatalf("%s is %q, want 10 or 10000", childEnv, arm)
	}
	if !child {
		storetest.SkipWithoutDatabase(t)
		measure := func(arm string) uint64 {
			t.Helper()
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], 2*time.Minute,
				"^TestARepeatedPhraseAllocatesNothingPerUnselectedMatch$", childEnv+"="+arm)
			t.Logf("allocation child arm=%s:\n%sstderr:\n%s", arm, stdout, stderr)
			if err != nil {
				t.Fatalf("the allocation child for %s unselected matches failed: %v", arm, err)
			}
			var allocated uint64
			found := false
			for line := range strings.Lines(stdout) {
				line = strings.TrimSuffix(line, "\n")
				if !strings.HasPrefix(line, resultPrefix) {
					continue
				}
				if found {
					t.Fatalf("the allocation child for %s unselected matches reported more than one result", arm)
				}
				sample, ok := strings.CutPrefix(line, resultPrefix+arm+" ")
				if !ok {
					t.Fatalf("the allocation child for %s unselected matches reported %q, want its own arm and sample", arm, line)
				}
				allocated, err = strconv.ParseUint(sample, 10, 64)
				if err != nil || strconv.FormatUint(allocated, 10) != sample {
					t.Fatalf("the allocation child for %s unselected matches reported invalid bytes %q", arm, sample)
				}
				found = true
			}
			if !found {
				t.Fatalf("the allocation child for %s unselected matches reported no result", arm)
			}
			return allocated
		}
		beside10 := measure("10")
		beside10000 := measure("10000")
		t.Logf("the edit allocated %d bytes beside 10 unselected matches and %d beside 10,000", beside10, beside10000)
		if grew := int64(beside10000) - int64(beside10); grew > 1<<10 {
			t.Fatalf("the edit allocated %d bytes more beside 10,000 unselected matches than beside 10, want it within 1 KiB", grew)
		}
		return
	}
	logEditCostRuntime(t, "ambient")
	oldMaxProcs := runtime.GOMAXPROCS(1)
	defer func() {
		runtime.GOMAXPROCS(oldMaxProcs)
		logEditCostRuntime(t, "restored")
	}()
	oldGCPercent := debug.SetGCPercent(20)
	defer debug.SetGCPercent(oldGCPercent)
	logEditCostRuntime(t, "guarded")
	const phrase = "the shared phrase"
	const selected = "Alpha paragraph holds " + phrase + " the edit rewrites.\n"
	first := 0
	ops := []model.EditOp{{Op: "replace", Find: phrase, With: "another phrase", Occurrence: &first}}
	matches := func(count int) string {
		var paragraph strings.Builder
		paragraph.WriteString("Bravo paragraph holds ")
		for range count {
			paragraph.WriteString(phrase + " ")
		}
		return paragraph.String()
	}
	many := matches(10_000)
	few := matches(10)
	few += strings.Repeat("padding words that match nothing of it ", (len(many)-len(few))/39)
	few += strings.Repeat("x", max(0, len(many)-len(few)))
	if len(few) != len(many) {
		t.Fatalf("the two untouched paragraphs are %d and %d bytes, want them of one length", len(few), len(many))
	}
	untouched := few
	if arm == "10000" {
		untouched = many
	}
	service, artifactID := editCostCreatedRoom(t, selected+"\n"+untouched+"\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	var err error
	allocated := editCostAllocated(1, func() { _, err = editCostApply(service, artifactID, ops, nil) })
	if err != nil {
		t.Fatalf("the edit beside the unselected matches answered %v, want it taken", err)
	}
	fmt.Printf("%s%s %d\n", resultPrefix, arm, allocated)
}
