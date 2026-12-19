package pmdoc

import (
	"fmt"
	"maps"
	"strings"
	"testing"
)

// alignRow is one upload over one live document and the ids it must leave: keep names a live
// block's path and the path of the uploaded block that keeps that block's id, where a live path
// ending in * keeps the id of each block of its subtree at the same place under the uploaded
// path; fresh names an uploaded block holding an id no live block held. An upload may write
// <<id P>> for the id of the live block at path P.
type alignRow struct {
	name, live, upload string
	keep               [][2]string
	fresh              []string
}

// Each row goes through the upload's parse (ParseForWrite), which carries the live ids over the
// alignment: every block keeps an id of its own, and the ids each row names are where it names
// them.
func TestAnUploadKeepsTheIDsEachAlignmentRowNames(t *testing.T) {
	t.Parallel()
	alignRowsRun(t, func(t *testing.T, row alignRow, live *Node, upload string) map[string]string {
		next, err := ParseForWrite(upload, live)
		if err != nil {
			t.Fatalf("ParseForWrite: %v", err)
		}
		ids := map[string]string{}
		seen := map[string]string{}
		for node, path := range blockPaths(next) {
			id, stored := storedBlockID(node)
			if !stored {
				t.Errorf("uploaded block %s (%s) holds no id", path, node.Type)
			}
			if other, twice := seen[id]; twice {
				t.Errorf("id %q is on uploaded blocks %s and %s", id, other, path)
			}
			seen[id], ids[path] = path, id
		}
		return ids
	})
}

// The same rows hold the reference alignment: the ids its pairs carry (carriedIDs) are the ids
// each row names, so the rows and the reference that the generated test holds the code to read
// the rules alike.
func TestTheReferenceAlignmentKeepsTheIDsEachRowNames(t *testing.T) {
	t.Parallel()
	alignRowsRun(t, func(t *testing.T, row alignRow, live *Node, upload string) map[string]string {
		next, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			t.Fatalf("parse the upload: %v", err)
		}
		ref := newAlignRef(StripAnchorMarks(live), next, writtenBlockIDs(next))
		return ref.expectedIDs(ref.align(alignBudget))
	})
}

// At budget zero every walk falls back: the anchors are the longest increasing run of the unique
// pairs, and a sub-gap pairs its common ends alone. Each row's ids are then the reference's at
// budget zero, through the same steps the upload's parse takes (alignRowsAtBudget).
func TestTheIDsEachAlignmentRowLeavesAtBudgetZeroAreTheReferences(t *testing.T) {
	t.Parallel()
	for _, group := range alignRowGroups() {
		for _, row := range group.rows {
			t.Run(group.name+"/"+row.name, func(t *testing.T) {
				_, _, live, _ := liveMarkdown(t, row.live)
				liveIDs, held := map[string]string{}, map[string]string{}
				for node, path := range blockPaths(live) {
					liveIDs[path], held[node.ID()] = node.ID(), path
				}
				markdown := alignRowUpload(row.upload, liveIDs)
				parsed, written, ref := alignRowsAtBudget(t, live, markdown, 0)
				expected := ref.expectedIDs(ref.align(0))
				for node, path := range blockPaths(parsed) {
					got, want := node.ID(), expected[path]
					switch {
					case want != "" && got != want:
						t.Errorf("uploaded block %s has id %q (%s), the reference's pairs give it %q", path, got, alignRowFrom(held, got), want)
					case want == "" && held[got] != "":
						t.Errorf("uploaded block %s has live %s's id %q, the reference's pairs give it a fresh one", path, held[got], got)
					}
				}
				if t.Failed() {
					t.Logf("live:\n%s\nupload:\n%s\nwritten: %v", row.live, markdown, written)
				}
			})
		}
	}
}

// alignRowsAtBudget takes the steps of the upload's parse within budget: the markdown parsed
// before any id is given, the ids its markdown names, the carry over the alignment within budget
// and the stamp of fresh ids. It answers the parsed tree, the written ids, and the reference
// over the same two trees, before any id was carried.
func alignRowsAtBudget(t *testing.T, live *Node, markdown string, budget int) (*Node, map[string]string, *alignRef) {
	t.Helper()
	unstamped, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	written := writtenBlockIDs(unstamped)
	ref := newAlignRef(StripAnchorMarks(live), unstamped, written)
	parsed, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	carryBlockIDsWithin(parsed, live, written, budget)
	EnsureBlockIDs(parsed)
	return parsed, written, ref
}

// alignStandRow is one upload over one live document and the blocks that stand in: stands maps
// the path of each live block that has a stand-in to the path of the uploaded block standing in,
// and names every one.
type alignStandRow struct {
	name, live, upload string
	stands             map[string]string
}

// A changed block stands in only for the live block it changed in place: two changed blocks that
// changed places stand in for nothing, whatever their types, while a block that moved unchanged
// still stands in where it went. Each row goes through the upload's parse (ParseWritten) and
// StandInBlocks, and through the reference's pairs that stand in.
func TestAnUploadStandsInOnlyForBlocksInPlaceEachRowNames(t *testing.T) {
	t.Parallel()
	for _, row := range alignStandRows() {
		t.Run(row.name, func(t *testing.T) {
			_, _, live, _ := liveMarkdown(t, row.live)
			next, written, _, err := ParseWritten(row.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			if got := alignStandPaths(live, next, StandInBlocks(live, next, written)); !maps.Equal(got, row.stands) {
				t.Errorf("the blocks standing in are %v, want %v", standInPaths(got), standInPaths(row.stands))
			}
			_, _, ref := alignRowsAtBudget(t, live, row.upload, alignBudget)
			if reference := alignRefStands(ref, ref.align(alignBudget)); !maps.Equal(reference, row.stands) {
				t.Errorf("the reference's blocks standing in are %v, want %v", standInPaths(reference), standInPaths(row.stands))
			}
		})
	}
}

// At budget zero the stand-ins of each row are the reference's at budget zero.
func TestTheStandInsOfEachRowAtBudgetZeroAreTheReferences(t *testing.T) {
	t.Parallel()
	for _, row := range alignStandRows() {
		t.Run(row.name, func(t *testing.T) {
			_, _, live, _ := liveMarkdown(t, row.live)
			parsed, written, ref := alignRowsAtBudget(t, live, row.upload, 0)
			got := alignStandPaths(live, parsed, standInBlocksWithin(live, parsed, written, 0))
			if reference := alignRefStands(ref, ref.align(0)); !maps.Equal(got, reference) {
				t.Errorf("the blocks standing in are %v, the reference's %v", standInPaths(got), standInPaths(reference))
			}
		})
	}
}

// alignStandPaths is stands, keyed by live's blocks, as the path of each live block and of the
// block of next standing in for it.
func alignStandPaths(live, next *Node, stands map[*Node]*Node) map[string]string {
	livePaths, nextPaths := blockPaths(live), blockPaths(next)
	paths := map[string]string{}
	for held, stand := range stands {
		paths[livePaths[held]] = nextPaths[stand]
	}
	return paths
}

// alignRefStands is the reference's pairs that stand in, by the paths of their two blocks.
func alignRefStands(ref *alignRef, pairs map[*Node]alignedPair) map[string]string {
	paths := map[string]string{}
	for held, paired := range pairs {
		if paired.standsIn {
			paths[ref.path[held]] = ref.path[paired.next]
		}
	}
	return paths
}

func alignStandRows() []alignStandRow {
	return []alignStandRow{
		{
			name:   "a changed paragraph and a changed heading left in place both stand in",
			live:   alignRowDoc("Intro words.", "Alpha beta gamma.", "## Old head", "Outro words."),
			upload: alignRowDoc("Intro words.", "Alpha beta gamma changed.", "## New head", "Outro words."),
			stands: map[string]string{"0": "0", "1": "1", "2": "2", "3": "3"},
		},
		{
			name:   "a changed paragraph and a changed heading that changed places: neither stands in",
			live:   alignRowDoc("Intro words.", "Alpha beta gamma.", "## Old head", "Outro words."),
			upload: alignRowDoc("Intro words.", "## New head", "Alpha beta gamma changed.", "Outro words."),
			stands: map[string]string{"0": "0", "3": "3"},
		},
		{
			name:   "a changed paragraph and a changed list that changed places: neither stands in, the list's unchanged item does",
			live:   alignRowDoc("Intro words.", "Alpha beta gamma.", "- item one\n- item two", "Outro words."),
			upload: alignRowDoc("Intro words.", "- item one\n- item three", "Alpha beta gamma changed.", "Outro words."),
			stands: map[string]string{"0": "0", "2/0": "1/0", "2/0/0": "1/0/0", "3": "3"},
		},
		{
			name:   "a changed heading moved past a paragraph changed in place: the heading does not stand in",
			live:   alignRowDoc("Intro words.", "## Old head", "First para.", "Second para.", "Outro words."),
			upload: alignRowDoc("Intro words.", "- new item", "First para changed.", "## New head", "Outro words."),
			stands: map[string]string{"0": "0", "4": "4"},
		},
	}
}

// alignRowGroup is a named set of rows.
type alignRowGroup struct {
	name string
	rows []alignRow
}

func alignRowGroups() []alignRowGroup {
	return []alignRowGroup{
		{"moves within parents", alignRowsMovesWithinParents()},
		{"moves across parents", alignRowsCrossParentMoves()},
		{"swaps and edits", alignRowsSwapsAndEdits()},
		{"inserts", alignRowsInserts()},
		{"repeated paragraphs", alignRowsRepeatedParagraphs()},
		{"typed blocks whose id changes", alignRowsTypedIDChanges()},
		{"plan tasks reordered", alignRowsPlanReorder()},
		{"repeated blocks around unique ones", alignRowsRepeatedAroundUniques()},
		{"copies kept in order", alignRowsRotations()},
		{"blocks that differ in one attribute alone", alignRowsAttributeOnly()},
	}
}

// alignRowUpload is a row's upload with each <<id P>> written as the id of live block P.
func alignRowUpload(upload string, liveIDs map[string]string) string {
	for path, id := range liveIDs {
		upload = strings.ReplaceAll(upload, "<<id "+path+">>", id)
	}
	return upload
}

// alignRowsRun writes each row's live document (liveMarkdown), uploads its markdown over it by
// upload, which answers each uploaded block's id by path ("" for one the parse mints), and checks
// the ids the row names.
func alignRowsRun(t *testing.T, upload func(t *testing.T, row alignRow, live *Node, markdown string) map[string]string) {
	t.Helper()
	for _, group := range alignRowGroups() {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range group.rows {
				t.Run(row.name, func(t *testing.T) {
					_, _, live, _ := liveMarkdown(t, row.live)
					liveIDs := map[string]string{}
					held := map[string]string{}
					for node, path := range blockPaths(live) {
						liveIDs[path] = node.ID()
						held[node.ID()] = path
					}
					markdown := alignRowUpload(row.upload, liveIDs)
					ids := upload(t, row, live, markdown)
					for _, kept := range row.keep {
						for _, pair := range alignRowSubtree(liveIDs, kept[0], kept[1]) {
							want := liveIDs[pair[0]]
							got, uploaded := ids[pair[1]]
							switch {
							case !uploaded:
								t.Errorf("the upload holds no block at %s to keep live %s's id", pair[1], pair[0])
							case got != want:
								t.Errorf("uploaded block %s has id %q (%s), want live %s's %q", pair[1], got, alignRowFrom(held, got), pair[0], want)
							}
						}
					}
					for _, path := range row.fresh {
						got, uploaded := ids[path]
						if !uploaded {
							t.Errorf("the upload holds no block at %s", path)
						} else if from, live := held[got]; live && got != "" {
							t.Errorf("uploaded block %s has live %s's id %q, want a fresh one", path, from, got)
						}
					}
					if t.Failed() {
						t.Logf("live:\n%s\nupload:\n%s\nids by path: %v", row.live, markdown, ids)
					}
				})
			}
		})
	}
}

// alignRowSubtree is the pairs of paths one keep names: the live path and the uploaded path, or,
// for a live path ending in *, each block of that live subtree and the block at the same place
// under the uploaded path.
func alignRowSubtree(liveIDs map[string]string, livePath, uploadedPath string) [][2]string {
	root, whole := strings.CutSuffix(livePath, "*")
	if !whole {
		return [][2]string{{livePath, uploadedPath}}
	}
	var pairs [][2]string
	for path := range liveIDs {
		if path == root || strings.HasPrefix(path, root+"/") {
			pairs = append(pairs, [2]string{path, uploadedPath + strings.TrimPrefix(path, root)})
		}
	}
	return pairs
}

// alignRowFrom names where an uploaded block's id came from, for a failure.
func alignRowFrom(held map[string]string, id string) string {
	if id == "" {
		return "fresh"
	}
	if path, live := held[id]; live {
		return "live " + path + "'s"
	}
	return "no live block's"
}

func alignRowDoc(blocks ...string) string { return strings.Join(blocks, "\n\n") + "\n" }

func alignRowCallout(id string, body ...string) string {
	named := `kind="note" title=""`
	if id != "" {
		named = "#" + id + " " + named
	}
	return ":::callout{" + named + "}\n" + strings.Join(body, "\n\n") + "\n:::"
}

func alignRowTyped(kind, id string, body ...string) string {
	open := ":::" + kind + "{}"
	if id != "" {
		open = ":::" + kind + "{#" + id + "}"
	}
	return open + "\n" + strings.Join(body, "\n\n") + "\n:::"
}

const alignRowFence = "```"

func alignRowTable(rows ...string) string {
	var table strings.Builder
	table.WriteString("| Name | Value |\n| --- | --- |")
	for _, row := range rows {
		table.WriteString("\n| " + row + " | v-" + row + " |")
	}
	return table.String()
}

func alignRowsMovesWithinParents() []alignRow {
	mixed := []string{
		"# Title",
		"Mover paragraph.",
		"Para one.",
		"- item a\n- item b",
		"> quoted line",
		alignRowTable("c1", "c2"),
		alignRowFence + "go\ncode()\n" + alignRowFence,
		"---",
		alignRowCallout("c1", "Callout body."),
		alignRowTyped("plan_task", "t1", "Task body."),
		alignRowTyped("requirement", "r1", "Req body."),
		"Para last.",
	}
	moveToEnd := append(append([]string{mixed[0]}, mixed[2:]...), mixed[1])
	keepEnd := [][2]string{{"0*", "0"}}
	for index := 2; index < len(mixed); index++ {
		keepEnd = append(keepEnd, [2]string{fmt.Sprintf("%d*", index), fmt.Sprint(index - 1)})
	}
	keepEnd = append(keepEnd, [2]string{"1*", fmt.Sprint(len(mixed) - 1)})

	toFront := append([]string{mixed[len(mixed)-1]}, mixed[:len(mixed)-1]...)
	var keepFront [][2]string
	for index := range len(mixed) - 1 {
		keepFront = append(keepFront, [2]string{fmt.Sprintf("%d*", index), fmt.Sprint(index + 1)})
	}
	keepFront = append(keepFront, [2]string{fmt.Sprintf("%d*", len(mixed)-1), "0"})

	items := func(order ...int) string {
		var lines []string
		for _, at := range order {
			lines = append(lines, fmt.Sprintf("- a%d", at))
		}
		return strings.Join(lines, "\n")
	}
	quote := func(order ...int) string {
		var lines []string
		for _, at := range order {
			lines = append(lines, fmt.Sprintf("> b%d", at))
		}
		return strings.Join(lines, "\n>\n")
	}
	rows := func(order ...int) string {
		var names []string
		for _, at := range order {
			names = append(names, fmt.Sprintf("r%d", at))
		}
		return alignRowTable(names...)
	}
	paras := func(order ...int) []string {
		var out []string
		for _, at := range order {
			out = append(out, fmt.Sprintf("q%d inside.", at))
		}
		return out
	}
	// The container stands at path 1, holding q0 to q4, and the upload writes q0 q2 q3 q4 q1.
	inner := [][2]string{{"0", "0"}, {"2", "2"}, {"1/0*", "1/0"}, {"1/2*", "1/1"}, {"1/3*", "1/2"}, {"1/4*", "1/3"}, {"1/1*", "1/4"}}
	ask := func(options ...string) string {
		return ":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose?\n\n" + strings.Join(options, "\n") + "\n:::"
	}
	rest, grpc, soap := "- REST: Matches the existing platform", "- gRPC: Adds streaming", "- SOAP: Legacy clients"
	return []alignRow{
		{name: "a top-level paragraph moved to the end past one block of every kind", live: alignRowDoc(mixed...), upload: alignRowDoc(moveToEnd...), keep: keepEnd},
		{name: "the last top-level block moved to the front", live: alignRowDoc(mixed...), upload: alignRowDoc(toFront...), keep: keepFront},
		{name: "a list item moved to the list's end", live: alignRowDoc("Intro.", items(0, 1, 2, 3, 4), "Outro."), upload: alignRowDoc("Intro.", items(0, 2, 3, 4, 1), "Outro."),
			keep: [][2]string{{"0", "0"}, {"2", "2"}, {"1", "1"}, {"1/0*", "1/0"}, {"1/2*", "1/1"}, {"1/3*", "1/2"}, {"1/4*", "1/3"}, {"1/1*", "1/4"}}},
		{name: "a blockquote's paragraph moved to the quote's end", live: alignRowDoc("Intro.", quote(0, 1, 2, 3, 4), "Outro."), upload: alignRowDoc("Intro.", quote(0, 2, 3, 4, 1), "Outro."),
			keep: [][2]string{{"0", "0"}, {"2", "2"}, {"1", "1"}, {"1/0", "1/0"}, {"1/2", "1/1"}, {"1/3", "1/2"}, {"1/4", "1/3"}, {"1/1", "1/4"}}},
		{name: "a table row moved to the table's end", live: alignRowDoc("Intro.", rows(0, 1, 2, 3, 4), "Outro."), upload: alignRowDoc("Intro.", rows(0, 2, 3, 4, 1), "Outro."),
			keep: [][2]string{{"0", "0"}, {"2", "2"}, {"1", "1"}, {"1/0*", "1/0"}, {"1/1*", "1/1"}, {"1/3*", "1/2"}, {"1/4*", "1/3"}, {"1/5*", "1/4"}, {"1/2*", "1/5"}}},
		{name: "a paragraph moved within a named plan_task", live: alignRowDoc("Intro.", alignRowTyped("plan_task", "t1", paras(0, 1, 2, 3, 4)...), "Outro."),
			upload: alignRowDoc("Intro.", alignRowTyped("plan_task", "t1", paras(0, 2, 3, 4, 1)...), "Outro."), keep: inner},
		{name: "a paragraph moved within a named callout", live: alignRowDoc("Intro.", alignRowCallout("c1", paras(0, 1, 2, 3, 4)...), "Outro."),
			upload: alignRowDoc("Intro.", alignRowCallout("c1", paras(0, 2, 3, 4, 1)...), "Outro."), keep: inner},
		{name: "a paragraph moved within a named requirement", live: alignRowDoc("Intro.", alignRowTyped("requirement", "r1", paras(0, 1, 2, 3, 4)...), "Outro."),
			upload: alignRowDoc("Intro.", alignRowTyped("requirement", "r1", paras(0, 2, 3, 4, 1)...), "Outro."), keep: inner},
		{name: "an ask's option moved to the end", live: alignRowDoc("Intro.", ask(rest, grpc, soap), "Outro."), upload: alignRowDoc("Intro.", ask(grpc, soap, rest), "Outro."),
			keep: [][2]string{{"0", "0"}, {"2", "2"}, {"1/0", "1/0"}, {"1/1/1*", "1/1/0"}, {"1/1/2*", "1/1/1"}, {"1/1/0*", "1/1/2"}}},
		{name: "a repeated paragraph moved past unique blocks: the unique ones keep their ids", live: alignRowDoc("Same.", "A0", "A1", "A2", "Same."), upload: alignRowDoc("A0", "A1", "A2", "Same.", "Same."),
			keep: [][2]string{{"1", "0"}, {"2", "1"}, {"3", "2"}}},
		{name: "plan_tasks naming no id keep their ids when a paragraph moves past them",
			live:   alignRowDoc("Mover.", alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), alignRowTyped("plan_task", "t2", "Status: open.", "Do Y."), "End."),
			upload: alignRowDoc(alignRowTyped("plan_task", "", "Status: open.", "Do X."), alignRowTyped("plan_task", "", "Status: open.", "Do Y."), "End.", "Mover."),
			keep:   [][2]string{{"1*", "0"}, {"2*", "1"}, {"3", "2"}, {"0", "3"}}},
	}
}

func alignRowsCrossParentMoves() []alignRow {
	return []alignRow{
		{name: "a top-level paragraph moved into a named callout", live: alignRowDoc("Mover.", "A", alignRowCallout("c1", "Inside.")), upload: alignRowDoc("A", alignRowCallout("c1", "Inside.", "Mover.")),
			keep: [][2]string{{"1", "0"}, {"2", "1"}, {"2/0", "1/0"}, {"0", "1/1"}}},
		{name: "a paragraph moved out of a named plan_task", live: alignRowDoc("A", alignRowTyped("plan_task", "t1", "Inside.", "Mover."), "B"), upload: alignRowDoc("A", alignRowTyped("plan_task", "t1", "Inside."), "Mover.", "B"),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"1/0", "1/0"}, {"1/1", "2"}, {"2", "3"}}},
		{name: "a paragraph moved into a list item", live: alignRowDoc("Mover.", "- item one\n- item two"), upload: alignRowDoc("- item one\n\n  Mover.\n- item two"),
			keep: [][2]string{{"0", "0/0/1"}, {"1/0/0", "0/0/0"}, {"1/1/0", "0/1/0"}}},
		{name: "a paragraph moved out of a list item", live: alignRowDoc("- item one\n\n  Mover.\n- item two"), upload: alignRowDoc("Mover.", "- item one\n- item two"),
			keep: [][2]string{{"0/0/1", "0"}, {"0/0/0", "1/0/0"}, {"0/1/0", "1/1/0"}}},
		{name: "a paragraph moved into a blockquote", live: alignRowDoc("Mover.", "A", "> Quoted."), upload: alignRowDoc("A", "> Quoted.\n>\n> Mover."),
			keep: [][2]string{{"0", "1/1"}, {"1", "0"}, {"2/0", "1/0"}}},
		{name: "a paragraph moved out of a blockquote", live: alignRowDoc("A", "> Quoted.\n>\n> Mover."), upload: alignRowDoc("Mover.", "A", "> Quoted."),
			keep: [][2]string{{"1/1", "0"}, {"0", "1"}, {"1/0", "2/0"}}},
		{name: "a repeated paragraph moved into a callout while a copy stays", live: alignRowDoc("Same.", "A", alignRowCallout("c1", "Inside."), "Same."), upload: alignRowDoc("A", alignRowCallout("c1", "Inside.", "Same."), "Same."),
			keep: [][2]string{{"1", "0"}, {"2", "1"}, {"2/0", "1/0"}, {"3", "2"}}},
		{name: "a paragraph moved into a new typed block naming no id", live: alignRowDoc("Mover.", "A"), upload: alignRowDoc("A", alignRowCallout("", "Mover.")),
			keep: [][2]string{{"0", "1/0"}, {"1", "0"}}},
		{name: "a paragraph moved from one named callout into another", live: alignRowDoc(alignRowCallout("ca", "Inside A.", "Mover."), alignRowCallout("cb", "Inside B.")), upload: alignRowDoc(alignRowCallout("ca", "Inside A."), alignRowCallout("cb", "Inside B.", "Mover.")),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"0/0", "0/0"}, {"1/0", "1/0"}, {"0/1", "1/1"}}},
		{name: "a paragraph moved into a table cell", live: alignRowDoc("Mover.", "| H | G |\n| --- | --- |\n| x | y |"), upload: alignRowDoc("| H | G |\n| --- | --- |\n| x | Mover. |"),
			keep: [][2]string{{"0", "0/1/1/0"}, {"1/1/0*", "0/1/0"}}},
		{name: "a list moved into a named callout", live: alignRowDoc("- la\n- lb", "A", alignRowCallout("c1", "Inside.")), upload: alignRowDoc("A", alignRowCallout("c1", "Inside.", "- la\n- lb")),
			keep: [][2]string{{"0*", "1/1"}, {"1", "0"}, {"2/0", "1/0"}}},
	}
}

func alignRowsSwapsAndEdits() []alignRow {
	unique := func(order ...int) []string {
		var out []string
		for _, at := range order {
			out = append(out, fmt.Sprintf("P%d unique.", at))
		}
		return out
	}
	return []alignRow{
		{name: "six unique paragraphs reversed", live: alignRowDoc(unique(0, 1, 2, 3, 4, 5)...), upload: alignRowDoc(unique(5, 4, 3, 2, 1, 0)...),
			keep: [][2]string{{"0", "5"}, {"1", "4"}, {"2", "3"}, {"3", "2"}, {"4", "1"}, {"5", "0"}}},
		{name: "three pairs of unique paragraphs swapped", live: alignRowDoc(unique(0, 1, 2, 3, 4, 5)...), upload: alignRowDoc(unique(1, 0, 3, 2, 5, 4)...),
			keep: [][2]string{{"0", "1"}, {"1", "0"}, {"2", "3"}, {"3", "2"}, {"4", "5"}, {"5", "4"}}},
		{name: "a unique paragraph moved and its new neighbour edited", live: alignRowDoc(unique(0, 1, 2, 3, 4)...), upload: alignRowDoc("P0 unique.", "P2 unique.", "P3 unique, edited.", "P1 unique.", "P4 unique."),
			keep: [][2]string{{"0", "0"}, {"2", "1"}, {"1", "3"}, {"4", "4"}}, fresh: []string{"2"}},
		{name: "a list of unique items moved", live: alignRowDoc("A", "- a\n- b", "B", "C"), upload: alignRowDoc("A", "B", "C", "- a\n- b"),
			keep: [][2]string{{"0", "0"}, {"1*", "3"}, {"2", "1"}, {"3", "2"}}},
		{name: "a list moved and changed: its unchanged item keeps its id", live: alignRowDoc("A", "- a\n- b", "B", "C"), upload: alignRowDoc("A", "B", "C", "- a\n- b2"),
			keep: [][2]string{{"0", "0"}, {"2", "1"}, {"3", "2"}, {"1/0*", "3/0"}}, fresh: []string{"3/1/0"}},
		{name: "a blockquote holding a list moved", live: alignRowDoc("A", "> Q head.\n>\n> - qa\n> - qb", "B", "C"), upload: alignRowDoc("B", "C", "A", "> Q head.\n>\n> - qa\n> - qb"),
			keep: [][2]string{{"0", "2"}, {"1*", "3"}, {"2", "0"}, {"3", "1"}}},
		{name: "a unique paragraph swapped with the repeated one after it: the repeated one takes a fresh id", live: alignRowDoc("X unique.", "TBD.", "Other.", "TBD."), upload: alignRowDoc("TBD.", "X unique.", "Other.", "TBD."),
			keep: [][2]string{{"0", "1"}, {"2", "2"}, {"3", "3"}}, fresh: []string{"0"}},
		{name: "a big section moved past a small one: the small section's repeated paragraph takes a fresh id",
			live:   alignRowDoc("## Big", "b1", "b2", "b3", "b4", "## Small", "TBD.", "## End", "TBD."),
			upload: alignRowDoc("## Small", "TBD.", "## Big", "b1", "b2", "b3", "b4", "## End", "TBD."),
			keep:   [][2]string{{"5", "0"}, {"0", "2"}, {"1", "3"}, {"2", "4"}, {"3", "5"}, {"4", "6"}, {"7", "7"}, {"8", "8"}}, fresh: []string{"1"}},
		{name: "a paragraph moved past an edited list: the list takes a fresh id, and so do its items, the repeated one included",
			live:   alignRowDoc("Intro.", "Mover.", "- gamma\n- TBD", "Outro.", "1. TBD"),
			upload: alignRowDoc("Intro.", "- gamma two\n- TBD", "Mover.", "Outro.", "1. TBD"),
			keep:   [][2]string{{"0", "0"}, {"1", "2"}, {"3", "3"}, {"4*", "4"}}, fresh: []string{"1", "1/0", "1/0/0", "1/1", "1/1/0"}},
		{name: "a paragraph moved past an edited named plan_task holding a repeated paragraph",
			live:   alignRowDoc("Intro.", "Mover.", alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			upload: alignRowDoc("Intro.", alignRowTyped("plan_task", "t1", "Status: open.", "Do X now."), "Mover.", alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			keep:   [][2]string{{"0", "0"}, {"1", "2"}, {"3*", "3"}, {"2", "1"}, {"2/0", "1/0"}}, fresh: []string{"1/1"}},
		{name: "a named plan_task moved and edited: its unchanged repeated paragraph keeps its id",
			live:   alignRowDoc(alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), "A", "B", alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			upload: alignRowDoc("A", "B", alignRowTyped("plan_task", "t1", "Status: open.", "Do X now."), alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			keep:   [][2]string{{"1", "0"}, {"2", "1"}, {"3*", "3"}, {"0", "2"}, {"0/0", "2/0"}}, fresh: []string{"2/1"}},
		{name: "a named plan_task edited in place while a paragraph moves from above it to below it",
			live:   alignRowDoc("Mover.", alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), "End.", alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			upload: alignRowDoc(alignRowTyped("plan_task", "t1", "Status: open.", "Do X now."), "End.", "Mover.", alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			keep:   [][2]string{{"2", "1"}, {"0", "2"}, {"3*", "3"}, {"1", "0"}, {"1/0", "0/0"}}, fresh: []string{"0/1"}},
	}
}

func alignRowsInserts() []alignRow {
	tasks := []string{
		alignRowTyped("plan_task", "t1", "Status: open.", "Do X."),
		alignRowTyped("plan_task", "t2", "Status: open.", "Do Y."),
		alignRowTyped("plan_task", "t3", "Status: open.", "Do Z."),
	}
	inserted := []string{"## Summary"}
	for index := range 30 {
		inserted = append(inserted, fmt.Sprintf("Inserted %d.", index))
	}
	inserted = append(inserted, "- ins a\n- ins b", alignRowCallout("", "Status: open."), alignRowTyped("plan_task", "t9", "Status: open.", "Do W."), "Status: open.")
	head := []string{"# Plan", "Intro."}
	doc := func(parts ...[]string) string {
		var blocks []string
		for _, part := range parts {
			blocks = append(blocks, part...)
		}
		return alignRowDoc(blocks...)
	}
	live := doc(head, tasks)
	at := len(head) + len(inserted)
	keepTasks := [][2]string{{"0", "0"}, {"1", "1"}, {"2*", fmt.Sprint(at)}, {"3*", fmt.Sprint(at + 1)}, {"4*", fmt.Sprint(at + 2)}}
	unnamed := []string{
		alignRowTyped("plan_task", "", "Status: open.", "Do X."),
		alignRowTyped("plan_task", "", "Status: open.", "Do Y."),
		alignRowTyped("plan_task", "", "Status: open.", "Do Z."),
	}
	edited := []string{tasks[0], alignRowTyped("plan_task", "t2", "Status: open.", "Do Y twice."), tasks[2]}
	insideFirst := []string{alignRowTyped("plan_task", "t1", "New first.", "Status: open.", "Do X."), tasks[1], tasks[2]}
	unnamedEdited := []string{unnamed[0], alignRowTyped("plan_task", "", "Status: open.", "Do Y twice.", "Keep me unique."), unnamed[2]}
	liveUnique := doc(head, []string{tasks[0], alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.", "Keep me unique."), tasks[2]})
	return []alignRow{
		{name: "many blocks inserted before named plan_tasks", live: live, upload: doc(head, inserted, tasks), keep: keepTasks},
		{name: "many blocks inserted before plan_tasks the upload names no id for", live: live, upload: doc(head, inserted, unnamed), keep: keepTasks},
		{name: "blocks inserted before, and an edit inside the second plan_task", live: live, upload: doc(head, inserted, edited),
			keep:  [][2]string{{"2*", fmt.Sprint(at)}, {"4*", fmt.Sprint(at + 2)}, {"3", fmt.Sprint(at + 1)}, {"3/0", fmt.Sprintf("%d/0", at+1)}},
			fresh: []string{fmt.Sprintf("%d/1", at+1)}},
		{name: "blocks inserted before, and inside the first plan_task", live: live, upload: doc(head, inserted, insideFirst),
			keep: [][2]string{{"2", fmt.Sprint(at)}, {"2/0", fmt.Sprintf("%d/1", at)}, {"2/1", fmt.Sprintf("%d/2", at)}, {"3*", fmt.Sprint(at + 1)}, {"4*", fmt.Sprint(at + 2)}}},
		{name: "blocks inserted before an edited plan_task naming no id: its unique unchanged paragraph keeps its id", live: liveUnique, upload: doc(head, inserted, unnamedEdited),
			keep:  [][2]string{{"2*", fmt.Sprint(at)}, {"4*", fmt.Sprint(at + 2)}, {"3/2", fmt.Sprintf("%d/2", at+1)}},
			fresh: []string{fmt.Sprintf("%d/1", at+1)}},
	}
}

func alignRowsRepeatedParagraphs() []alignRow {
	return []alignRow{
		{name: "a paragraph inserted between equal paragraphs", live: alignRowDoc("A", "S", "S", "S", "B"), upload: alignRowDoc("A", "S", "X", "S", "S", "B"),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"2", "3"}, {"3", "4"}, {"4", "5"}}, fresh: []string{"2"}},
		{name: "one of three equal paragraphs deleted", live: alignRowDoc("A", "S", "S", "S", "B"), upload: alignRowDoc("A", "S", "S", "B"),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"2", "2"}, {"4", "3"}}},
		{name: "an equal paragraph inserted at the front", live: alignRowDoc("A", "S", "S", "S", "B"), upload: alignRowDoc("S", "A", "S", "S", "S", "B"),
			keep: [][2]string{{"0", "1"}, {"1", "2"}, {"2", "3"}, {"3", "4"}, {"4", "5"}}, fresh: []string{"0"}},
		{name: "two unique paragraphs swapped among equal ones: only the first equal paragraph keeps its own id", live: alignRowDoc("S", "A", "S", "B", "S"), upload: alignRowDoc("S", "B", "S", "A", "S"),
			keep: [][2]string{{"0", "0"}, {"1", "3"}, {"3", "1"}}},
		{name: "the middle of three equal paragraphs edited: the outer two keep their own ids", live: alignRowDoc("A", "S", "S", "S", "B"), upload: alignRowDoc("A", "S", "S2", "S", "B"),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"3", "3"}, {"4", "4"}}, fresh: []string{"2"}},
		{name: "an equal paragraph deleted at the front and one added at the end", live: alignRowDoc("S", "A", "S", "B"), upload: alignRowDoc("A", "S", "B", "S"),
			keep: [][2]string{{"1", "0"}, {"2", "1"}, {"3", "2"}}},
		{name: "equal paragraphs under three parents, with a unique paragraph moved", live: alignRowDoc("S", alignRowCallout("c1", "S", "In."), "> S", "U"), upload: alignRowDoc("U", alignRowCallout("c1", "S", "In."), "S", "> S"),
			keep: [][2]string{{"1*", "1"}, {"3", "0"}}},
		{name: "a unique paragraph moved past the equal one after it: it stays, and that equal one takes a fresh id", live: alignRowDoc("S", "U", "S"), upload: alignRowDoc("S", "S", "U"),
			keep: [][2]string{{"0", "0"}, {"1", "2"}}, fresh: []string{"1"}},
		{name: "a unique paragraph moved past the equal one after it, between unique ends", live: alignRowDoc("A", "S", "U", "S", "B"), upload: alignRowDoc("A", "S", "S", "U", "B"),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"2", "3"}, {"4", "4"}}, fresh: []string{"2"}},
	}
}

func alignRowsTypedIDChanges() []alignRow {
	return []alignRow{
		{name: "a callout renamed: its unique paragraph keeps its id", live: alignRowDoc(alignRowCallout("ca", "Unique inside.", "Same."), "Same."), upload: alignRowDoc(alignRowCallout("cb", "Unique inside.", "Same."), "Same."),
			keep: [][2]string{{"0/0", "0/0"}, {"1", "1"}}, fresh: []string{"0/1"}},
		{name: "a plan_task renamed: its unique paragraphs keep their ids", live: alignRowDoc("A", alignRowTyped("plan_task", "t1", "C one.", "C two."), "B"), upload: alignRowDoc("A", alignRowTyped("plan_task", "t9", "C one.", "C two."), "B"),
			keep: [][2]string{{"0", "0"}, {"1/0", "1/0"}, {"1/1", "1/1"}, {"2", "2"}}},
		{name: "two callouts swap their ids: each paragraph keeps its own", live: alignRowDoc(alignRowCallout("ca", "X body."), alignRowCallout("cb", "Y body.")), upload: alignRowDoc(alignRowCallout("cb", "X body."), alignRowCallout("ca", "Y body.")),
			keep: [][2]string{{"0/0", "0/0"}, {"1/0", "1/0"}}},
		{name: "a plan_task renamed and moved: its unique paragraph keeps its id", live: alignRowDoc(alignRowTyped("plan_task", "t1", "C one."), "A", "B"), upload: alignRowDoc("A", "B", alignRowTyped("plan_task", "t9", "C one.")),
			keep: [][2]string{{"0/0", "2/0"}, {"1", "0"}, {"2", "1"}}},
		{name: "a renamed callout holding a list: the list keeps its ids", live: alignRowDoc(alignRowCallout("r1", "Req text.", "- ra\n- rb")), upload: alignRowDoc(alignRowCallout("r2", "Req text.", "- ra\n- rb")),
			keep: [][2]string{{"0/0", "0/0"}, {"0/1*", "0/1"}}},
		{name: "a callout writing a moved paragraph's id keeps that id, and the paragraph takes a fresh one", live: alignRowDoc("Mover.", "A", "B"), upload: alignRowDoc("A", alignRowCallout("<<id 0>>", "Note."), "B", "Mover."),
			keep: [][2]string{{"1", "0"}, {"0", "1"}, {"2", "2"}}, fresh: []string{"3"}},
	}
}

// A plan whose tasks share their first and last lines: each task names its id, so each keeps it,
// and its unchanged lines keep theirs.
func alignRowsPlanReorder() []alignRow {
	task := func(id, do string) string {
		return alignRowTyped("plan_task", id, "Status: open.", do, "Verify: run the tests.")
	}
	live := alignRowDoc("# Plan", task("t1", "Do one."), task("t2", "Do two."), task("t3", "Do three."), task("t4", "Do four."))
	return []alignRow{
		{name: "two tasks swapped, none edited", live: live,
			upload: alignRowDoc("# Plan", task("t2", "Do two."), task("t1", "Do one."), task("t3", "Do three."), task("t4", "Do four.")),
			keep:   [][2]string{{"1*", "2"}, {"2*", "1"}, {"3*", "3"}, {"4*", "4"}}},
		{name: "two tasks swapped, the moved one edited", live: live,
			upload: alignRowDoc("# Plan", task("t2", "Do two."), task("t1", "Do one, revised."), task("t3", "Do three."), task("t4", "Do four.")),
			keep:   [][2]string{{"1/0", "2/0"}, {"1/2", "2/2"}, {"2*", "1"}, {"3*", "3"}, {"4*", "4"}}, fresh: []string{"2/1"}},
		{name: "one task edited in place, another moved past it", live: live,
			upload: alignRowDoc("# Plan", task("t2", "Do two, revised."), task("t3", "Do three."), task("t1", "Do one."), task("t4", "Do four.")),
			keep:   [][2]string{{"2/0", "1/0"}, {"2/2", "1/2"}, {"1*", "3"}, {"3*", "2"}, {"4*", "4"}}, fresh: []string{"1/1"}},
		{name: "a task edited in place, a paragraph inserted and another task moved to the end", live: live,
			upload: alignRowDoc("# Plan", "New note.", task("t2", "Do two, revised."), task("t3", "Do three."), task("t4", "Do four."), task("t1", "Do one.")),
			keep:   [][2]string{{"2/0", "2/0"}, {"2/2", "2/2"}, {"1*", "5"}, {"3*", "3"}, {"4*", "4"}}, fresh: []string{"2/1"}},
	}
}

// Blocks of one content between unique blocks: the unique headings fix where each repeated block
// stands.
func alignRowsRepeatedAroundUniques() []alignRow {
	sections := alignRowDoc("## A", "TBD.", "## B", "TBD.", "## C", "TBD.")
	return []alignRow{
		{name: "a section inserted at the top", live: sections, upload: alignRowDoc("## Z", "TBD.", "## A", "TBD.", "## B", "TBD.", "## C", "TBD."),
			keep: [][2]string{{"0", "2"}, {"1", "3"}, {"2", "4"}, {"3", "5"}, {"4", "6"}, {"5", "7"}}, fresh: []string{"1"}},
		{name: "the first section deleted", live: sections, upload: alignRowDoc("## B", "TBD.", "## C", "TBD."),
			keep: [][2]string{{"2", "0"}, {"3", "1"}, {"4", "2"}, {"5", "3"}}},
		{name: "an hr inserted after the title, among other hrs", live: alignRowDoc("# Title", "Intro.", "---", "Body.", "---", "End."), upload: alignRowDoc("# Title", "---", "Intro.", "---", "Body.", "---", "End."),
			keep: [][2]string{{"0", "0"}, {"1", "2"}, {"2", "3"}, {"3", "4"}, {"4", "5"}, {"5", "6"}}, fresh: []string{"1"}},
		{name: "two sections swapped, each holding a repeated paragraph: the heading left in place keeps its section's paragraph",
			live: alignRowDoc("## A", "TBD.", "## B", "TBD.", "## C", "Done."), upload: alignRowDoc("## B", "TBD.", "## A", "TBD.", "## C", "Done."),
			keep: [][2]string{{"0", "2"}, {"2", "0"}, {"1", "3"}, {"4", "4"}, {"5", "5"}}, fresh: []string{"1"}},
		{name: "a plan_task inserted before named plan_tasks sharing a line",
			live:   alignRowDoc(alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			upload: alignRowDoc(alignRowTyped("plan_task", "t0", "Status: open.", "Do W."), alignRowTyped("plan_task", "t1", "Status: open.", "Do X."), alignRowTyped("plan_task", "t2", "Status: open.", "Do Y.")),
			keep:   [][2]string{{"0*", "1"}, {"1*", "2"}}, fresh: []string{"0/0"}},
		{name: "a second repeated paragraph inserted under the first heading", live: sections, upload: alignRowDoc("## A", "TBD.", "TBD.", "## B", "TBD.", "## C", "TBD."),
			keep: [][2]string{{"0", "0"}, {"1", "1"}, {"2", "3"}, {"3", "4"}, {"4", "5"}, {"5", "6"}}, fresh: []string{"2"}},
	}
}

// Equal copies whose ids must not rotate: each keeps its own where the unique blocks around it
// stand in place.
func alignRowsRotations() []alignRow {
	return []alignRow{
		{name: "the first of three sections moved to the end: the other two sections' repeated paragraphs keep their ids",
			live:   alignRowDoc("## A", "TBD.", "## B", "TBD.", "## C", "TBD."),
			upload: alignRowDoc("## B", "TBD.", "## C", "TBD.", "## A", "TBD."),
			keep:   [][2]string{{"2", "0"}, {"3", "1"}, {"4", "2"}, {"5", "3"}, {"0", "4"}}, fresh: []string{"5"}},
		{name: "an equal paragraph inserted before the first unique one: the three between the unique ones keep theirs",
			live:   alignRowDoc("A", "S", "S", "S", "B"),
			upload: alignRowDoc("S", "A", "S", "S", "S", "B"),
			keep:   [][2]string{{"0", "1"}, {"1", "2"}, {"2", "3"}, {"3", "4"}, {"4", "5"}}, fresh: []string{"0"}},
		{name: "an hr inserted between a heading and its paragraph, before another hr further on",
			live:   alignRowDoc("# Title", "Intro.", "Body.", "---", "End."),
			upload: alignRowDoc("# Title", "---", "Intro.", "Body.", "---", "End."),
			keep:   [][2]string{{"0", "0"}, {"1", "2"}, {"2", "3"}, {"3", "4"}, {"4", "5"}}, fresh: []string{"1"}},
	}
}

// Blocks of one text that differ in one attribute alone are told apart by it: code blocks in
// distinct languages keep their own ids where the upload swaps two of them, which a key without
// the attribute would give to the code block of the other language at that place.
func alignRowsAttributeOnly() []alignRow {
	code := func(languages ...string) string {
		var blocks []string
		for _, language := range languages {
			blocks = append(blocks, alignRowFence+language+"\nsame()\n"+alignRowFence)
		}
		return alignRowDoc(blocks...)
	}
	return []alignRow{
		{name: "code blocks of one text in distinct languages, the first and the last swapped", live: code("go", "py", "sh", "ts", "rb"), upload: code("rb", "py", "sh", "ts", "go"),
			keep: [][2]string{{"0", "4"}, {"1", "1"}, {"2", "2"}, {"3", "3"}, {"4", "0"}}},
	}
}
