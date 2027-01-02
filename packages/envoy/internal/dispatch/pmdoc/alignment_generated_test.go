//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/encoding"
)

func theWholeSearchAgrees(live, next *Node, written map[string]string, got *alignedUpload) (string, bool) {
	if got.fellBack || got.degraded > 0 {
		return "", false
	}
	input, sets, fits := oracleWholeInput(live, next, written)
	if !fits {
		return "", false
	}
	liveTree, nextTree := input.liveTree, input.nextTree
	pathOf := func(uploaded *Node) string {
		if at, known := nextTree.index[uploaded]; known {
			return nextTree.paths[at]
		}
		return "no uploaded block"
	}
	for i, held := range liveTree.nodes {
		want := "none"
		if j, agreed := sets.agreed(liveTree, nextTree, i); agreed {
			want = nextTree.paths[j]
		}
		have := "none"
		if pair, paired := got.pairs[held]; paired && pair.standsIn {
			have = pathOf(pair.next)
		}
		if have != want {
			return fmt.Sprintf("live %s stands in at %s, where the readings of the whole normalized trees give %s: %s", liveTree.paths[i], have, want, oracleDescribe(sets.strict, liveTree, nextTree, i)), true
		}
	}
	carried := map[string]string{}
	for i, held := range liveTree.nodes {
		if carry := got.pairs[held].carry; carry != nil {
			carried[liveTree.paths[i]] = pathOf(carry)
		}
	}
	if failure := oracleIDMismatch(carried, input.expected(input.choose(false, false))); failure != "" {
		return "the carries differ from the tie choice among the strict readings of the whole normalized trees: " + failure, true
	}
	return "", true
}

func alignHoldsTypedBlock(roots ...*Node) bool {
	typed := false
	for _, root := range roots {
		alignRefWalk(root, func(node *Node) { typed = typed || IsTypedBlock(node.Type) })
	}
	return typed
}

func oracleWholeInput(live, next *Node, written map[string]string) (*readingIDChoiceInput, oracleSets, bool) {
	if alignHoldsTypedBlock(live, next) {
		return nil, oracleSets{}, false
	}
	ref := newAlignRef(live, next, written)
	keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}, same: ref.sameWritten}
	var liveTypes, nextTypes []int
	liveTree, nextTree := readOracleTree(live, keys, &liveTypes), readOracleTree(next, keys, &nextTypes)
	sets, fits := oracleReadingsWithin(liveTree, nextTree, liveTypes, nextTypes, len(keys.held), oracleStandsLimit, false)
	if !fits || len(sets.strict) == 0 || len(sets.loose) == 0 || len(sets.edited) == 0 {
		return nil, oracleSets{}, false
	}
	input := &readingIDChoiceInput{live: live, next: next, liveTree: liveTree, nextTree: nextTree, strict: sets.strict,
		liveNodes: liveTree.nodes, nextNodes: nextTree.nodes, sameWhole: ref.sameClass}
	input.livePrevious, input.nextPrevious = readingIDPrevious(liveTree), readingIDPrevious(nextTree)
	input.whole, input.carries = make([][]bool, len(input.liveNodes)), make([][]bool, len(input.liveNodes))
	for i, held := range input.liveNodes {
		input.whole[i], input.carries[i] = make([]bool, len(input.nextNodes)), make([]bool, len(input.nextNodes))
		for j, uploaded := range input.nextNodes {
			input.whole[i][j] = ref.sameClass(held, uploaded)
			input.carries[i][j] = input.whole[i][j] || readingIDSameContainer(held, uploaded)
		}
	}
	return input, sets, true
}

func partOrderAgrees(live, next *Node, written map[string]string, got *alignedUpload) string {
	reversed := alignProbedForTest(live, next, written, alignBudget, alignOptions{reversed: true})
	if got.fellBack || got.degraded > 0 || reversed.fellBack || reversed.degraded > 0 {
		return ""
	}
	describe := func(pair alignedPair, known bool) string {
		if !known {
			return "no pair"
		}
		return fmt.Sprintf("%s %q, stands in %t, carries %t", pair.next.Type, TextContent(pair.next), pair.standsIn, pair.carry != nil)
	}
	for held, want := range got.pairs {
		if have, known := reversed.pairs[held]; !known || have.next != want.next || have.standsIn != want.standsIn || have.carry != want.carry {
			return fmt.Sprintf("live %s %q pairs as %s with its parts decided in reverse order, as %s in order", held.Type, TextContent(held), describe(have, known), describe(want, true))
		}
	}
	for held, have := range reversed.pairs {
		if _, known := got.pairs[held]; !known {
			return fmt.Sprintf("live %s %q pairs as %s with its parts decided in reverse order, with nothing in order", held.Type, TextContent(held), describe(have, true))
		}
	}
	return ""
}

const alignGenSeeds = 1_500

const (
	alignGenUploads        = "uploads at the code's budget"
	alignGenWholeUploads   = "uploads at the code's budget that the whole search reads"
	alignGenCertainUploads = "uploads at the code's budget whose certain places the whole search judges"
	alignGenWholeOneIn     = 3
)

type alignedUpload struct {
	live, next                         *Node
	pairs                              map[*Node]alignedPair
	classes                            map[*Node]int
	charged                            int
	fellBack                           bool
	undecided                          map[*Node]bool
	unread                             map[*Node]bool
	capped, capContents, degraded      int
	prepared                           bool
	preparationShare, preparationSpent int
	parts                              []alignedPart
	owners                             []string
}

type alignedPhase struct {
	name         readingPhase
	complete     bool
	share, spent int
	reading      *readingSet
}

type alignedPart struct {
	id, share, spent           int
	strictComplete, degraded   bool
	strict                     *readingSet
	live, next                 []*Node
	scopeLive, scopeNext       []*Node
	residualLive, residualNext []*Node
	phases                     []alignedPhase
}

type alignOptions struct {
	unrestricted, reversed, reversedPooled, owners, noShortcuts, noCertainPairs bool
	preset                                                                      func(pairs int)
	edited                                                                      func(r *readings, part *readingPart)
	walks                                                                       *readingWalks
}

type alignedWrites struct {
	live                          map[int]bool
	forced, forcedBy, chosen      []int
	standing, undecided, withheld []bool
	match, inverse                []int
}

func alignedWritesOf(r *readings, part *readingPart) alignedWrites {
	w := alignedWrites{live: make(map[int]bool, len(part.live)), forced: slices.Clone(r.forced), forcedBy: slices.Clone(r.forcedBy), chosen: slices.Clone(r.chosen),
		standing: slices.Clone(r.standing), undecided: slices.Clone(r.undecided), withheld: slices.Clone(r.withheld)}
	for _, i := range part.live {
		w.live[i] = true
	}
	if r.scopes != nil {
		w.match, w.inverse = slices.Clone(r.searcher.match), slices.Clone(r.searcher.inverse)
	}
	return w
}

func (w alignedWrites) outside(r *readings, part int) []string {
	var found []string
	wrote := func(what string, block int) {
		found = append(found, fmt.Sprintf("part %d changed %s of block %d", part, what, block))
	}
	for i := range r.chosen {
		if !w.live[i] && (r.chosen[i] != w.chosen[i] || r.standing[i] != w.standing[i] || r.undecided[i] != w.undecided[i] || r.withheld[i] != w.withheld[i]) {
			wrote("the decision, outside its own free blocks,", i)
		}
		if r.forced[i] != w.forced[i] {
			wrote("the live forced context", i)
		}
	}
	for j := range r.forcedBy {
		if r.forcedBy[j] != w.forcedBy[j] {
			wrote("the uploaded forced context", j)
		}
	}
	for i := range w.match {
		if r.searcher.match[i] != w.match[i] {
			wrote("the search's live forced context", i)
		}
	}
	for j := range w.inverse {
		if r.searcher.inverse[j] != w.inverse[j] {
			wrote("the search's uploaded forced context", j)
		}
	}
	return found
}

func alignForTest(live, next *Node, written map[string]string, budget int) *alignedUpload {
	return alignProbedForTest(live, next, written, budget, alignOptions{})
}

func alignProbedForTest(live, next *Node, written map[string]string, budget int, options alignOptions) *alignedUpload {
	a := newAligner(live, next, written, budget)
	r := a.newReadings(live, next)
	r.unrestricted, r.reverseParts, r.reversePooled, r.walks, r.noShortcuts, r.noCertainPairs = options.unrestricted, options.reversed, options.reversedPooled, options.walks, options.noShortcuts, options.noCertainPairs
	got := &alignedUpload{live: live, next: next, undecided: map[*Node]bool{}}
	phases := map[int][]alignedPhase{}
	original := map[int]*alignedPart{}
	var before alignedWrites
	nodes := func(tree *readingTree, indices []int) []*Node {
		result := make([]*Node, len(indices))
		for at, index := range indices {
			result[at] = tree.blocks[index]
		}
		return result
	}
	r.trace = func(_ *readings, event readingEvent) {
		switch event.kind {
		case readingEventPreparation:
			got.prepared, got.preparationShare, got.preparationSpent = event.complete, event.share, event.spent
			for side, tree := range []*readingTree{r.live, r.next} {
				scopes, taken := r.scope, r.forced
				if side == 1 {
					scopes, taken = r.nextScope, r.forcedBy
				}
				for i, id := range scopes {
					if id < 0 {
						continue
					}
					part := original[id]
					if part == nil {
						part = &alignedPart{id: id}
						original[id] = part
					}
					if side == 0 {
						part.scopeLive = append(part.scopeLive, tree.blocks[i])
						if taken[i] < 0 {
							part.live = append(part.live, tree.blocks[i])
						}
					} else {
						part.scopeNext = append(part.scopeNext, tree.blocks[i])
						if taken[i] < 0 {
							part.next = append(part.next, tree.blocks[i])
						}
					}
				}
			}
		case readingEventStart:
			if options.owners {
				before = alignedWritesOf(r, event.part)
			}
		case readingEventPhase:
			phase := alignedPhase{name: event.phase, complete: event.complete, share: event.share, spent: event.spent, reading: event.reading}
			if event.phase == readingPhaseEdited && options.edited != nil {
				options.edited(r, event.part)
			}
			phases[event.part.id] = append(phases[event.part.id], phase)
		case readingEventPart:
			part := event.part
			if options.owners {
				got.owners = append(got.owners, before.outside(r, part.id)...)
			}
			captured := alignedPart{id: part.id, share: event.share, spent: event.spent, strictComplete: event.strict != nil, degraded: event.degraded, strict: event.strict,
				residualLive: nodes(r.live, part.live), residualNext: nodes(r.next, part.next), phases: phases[part.id]}
			if first := original[part.id]; first != nil {
				captured.live, captured.next = first.live, first.next
				captured.scopeLive, captured.scopeNext = first.scopeLive, first.scopeNext
			}
			got.parts = append(got.parts, captured)
			if event.degraded {
				got.degraded++
			}
		case readingEventPreset:
			if options.preset != nil {
				options.preset(event.count)
			}
		case readingEventCapped:
			got.capped++
			got.capContents = max(got.capContents, event.count)
		}
	}
	r.force()
	r.decide()
	r.apply()
	got.pairs, got.classes, got.unread = a.pairs, a.classes, a.unread
	if got.prepared {
		got.charged = got.preparationSpent
	}
	for _, part := range got.parts {
		got.charged += part.spent
		got.fellBack = got.fellBack || !part.strictComplete
	}
	for i, past := range r.undecided {
		if past {
			got.undecided[r.live.blocks[i]] = true
		}
	}
	return got
}

func pastWithinShare(got *alignedUpload, live, next *Node, written map[string]string) string {
	hasFailing := slices.ContainsFunc(got.parts, func(part alignedPart) bool { return !part.strictComplete || part.degraded })
	if !hasFailing {
		if got.fellBack || got.degraded > 0 || !got.prepared {
			return fmt.Sprintf("upload reports fallback=%t degraded=%d prepared=%t without failing part evidence", got.fellBack, got.degraded, got.prepared)
		}
		return ""
	}
	lifted := alignForTest(live, next, written, 2*alignBudget*max(1, len(got.parts)))
	if !got.prepared {
		if !lifted.prepared || lifted.preparationSpent <= got.preparationShare {
			return fmt.Sprintf("scope preparation refused %d units, but lifted preparation spent %d (complete %t)", got.preparationShare, lifted.preparationSpent, lifted.prepared)
		}
		return ""
	}
	for _, part := range got.parts {
		if part.strictComplete && !part.degraded {
			continue
		}
		at := slices.IndexFunc(lifted.parts, func(other alignedPart) bool { return other.id == part.id })
		if at < 0 {
			return fmt.Sprintf("lifting the budget lost original joined part %d", part.id)
		}
		proved := false
		for _, phase := range part.phases {
			if phase.complete {
				continue
			}
			if !part.strictComplete && phase.name != readingPhaseStrict {
				return fmt.Sprintf("part %d reports strict fallback but only %s failed", part.id, phase.name)
			}
			if part.strictComplete && phase.name == readingPhaseStrict {
				return fmt.Sprintf("part %d reports free-order degradation with an incomplete strict phase", part.id)
			}
			stage := slices.IndexFunc(lifted.parts[at].phases, func(other alignedPhase) bool { return other.name == phase.name })
			if stage < 0 {
				return fmt.Sprintf("part %d failed %s, absent from the lifted run", part.id, phase.name)
			}
			work := lifted.parts[at].phases[stage]
			if work.spent <= phase.share {
				return fmt.Sprintf("part %d %s failed its %d-unit share, but lifted same-phase work spent %d (complete %t)", part.id, phase.name, phase.share, work.spent, work.complete)
			}
			proved = true
		}
		if !proved {
			return fmt.Sprintf("part %d reports strict completion %t, degradation %t without a failing-phase record", part.id, part.strictComplete, part.degraded)
		}
	}
	return ""
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheFirstTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 0)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheSecondTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 1)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheThirdTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 2)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheFourthTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 3)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheFifthTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 4)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheSixthTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 5)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheSeventhTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 6)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheEighthTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 7)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheNinthTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 8)
}

func TestTheUploadAlignmentHoldsItsInvariantsAndTheReadingsOnTheLastTenthOfTheDrawnDocuments(t *testing.T) {
	t.Parallel()
	alignGenDrawTenth(t, 9)
}

// The floors are over every seed: a tenth of the seeds reaches the moves path within caps too seldom to hold a
// tenth of each floor. The code's alignment alone decides a reach, so this runs none of the checks of the tenths.
func TestTheDrawnDocumentsReachTheMovesPathWithinCaps(t *testing.T) {
	t.Parallel()
	tally := map[string]int{}
	align := func(draw alignGenDrawn, upload string) {
		next, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			t.Fatalf("seed %d: parse the upload: %v\n%s", draw.seed, err, upload)
		}
		alignGenTallyCapped(tally, alignForTest(StripAnchorMarks(draw.live), next, writtenBlockIDs(next), alignBudget), "the code's budget")
	}
	for seed := range uint64(alignGenSeeds) {
		draw := alignGenDrawLive(t, seed, alignGenCaps)
		align(draw, draw.markdown)
		_, _, _, upload := draw.edit(t)
		align(draw, upload)
	}
	alignGenCapsReached(t, tally)
}

type alignGenCapped struct {
	places, rows int
}

var alignGenCaps = alignGenCapped{places: 3, rows: 2}

func alignGenDrawTenth(t *testing.T, tenth uint64) {
	alignGenDrawSeeds(t, alignGenCaps, tenth*alignGenSeeds/10, (tenth+1)*alignGenSeeds/10)
}

func alignGenDraws(t *testing.T, capped alignGenCapped) {
	alignGenCapsReached(t, alignGenDrawSeeds(t, capped, 0, alignGenSeeds))
}

func alignGenDrawSeeds(t *testing.T, capped alignGenCapped, from, to uint64) map[string]int {
	failed := 0
	tally := map[string]int{}
	for seed := from; seed < to; seed++ {
		passed := t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			draw := alignGenDrawLive(t, seed, capped)
			for _, spot := range alignGenSpots(draw.live) {
				tally["drawn "+spot.block().Type]++
			}
			alignRefWalk(draw.live, func(node *Node) {
				if _, drawn := node.Attrs.carried[alignGenObjectAttr]; drawn {
					tally[fmt.Sprintf("drawn %T values of an attribute no markdown writes", node.Attrs.carried[alignGenObjectAttr])]++
				}
				for _, mark := range node.Marks {
					if _, drawn := mark.Attrs.carried[alignGenObjectAttr]; drawn {
						tally["marks drawn holding an attribute no markdown writes"]++
					}
				}
			})
			check := alignGenCheck{t: t, seed: seed, live: draw.live, liveMarkdown: draw.markdown, tally: tally}
			check.upload(draw.markdown, nil, draw.live, alignGenOrigins(draw.live, draw.live))
			edited, origins, edits, upload := draw.edit(t)
			for _, edit := range edits {
				tally["edit: "+edit.kind]++
			}
			check.upload(upload, edits, edited, origins)
		})
		if !passed {
			if failed++; failed == 5 {
				t.Fatalf("stopped after %d failing seeds", failed)
			}
		}
	}
	t.Logf("drawn uploads exercised %v", tally)
	if uploads, read := tally[alignGenUploads], tally[alignGenWholeUploads]; read*alignGenWholeOneIn < uploads {
		t.Errorf("on seeds %d to %d the whole search reads %d of the %d uploads at the code's budget, fewer than one in %d: it skips an upload that holds a typed block, falls back or degrades, or whose readings the oracle cannot fit", from, to-1, read, uploads, alignGenWholeOneIn)
	}
	return tally
}

func alignGenCapsReached(t *testing.T, tally map[string]int) {
	t.Helper()
	for reached, floor := range map[string]int{
		"uploads the moves path decided within caps at the code's budget":                          20,
		"uploads the moves path decided within caps of more than one content at the code's budget": 5,
	} {
		if tally[reached] < floor {
			t.Errorf("%d drawn uploads reached what the tally names %q, want at least %d", tally[reached], reached, floor)
		}
	}
}

func alignGenTallyCapped(tally map[string]int, got *alignedUpload, at string) {
	if got.capped > 0 && !got.fellBack && got.degraded == 0 {
		tally["uploads the moves path decided within caps at "+at]++
		if got.capContents > 1 {
			tally["uploads the moves path decided within caps of more than one content at "+at]++
		}
	}
}

type alignGenDrawn struct {
	g          *alignGen
	seed       uint64
	cappedDraw bool
	live       *Node
	markdown   string
}

func alignGenDrawLive(t *testing.T, seed uint64, capped alignGenCapped) alignGenDrawn {
	t.Helper()
	g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439)), budget: 4 + int(seed%37), capped: capped}
	cappedDraw := seed%4 == 3
	drawn := g.document()
	if cappedDraw {
		drawn = g.cappedDocument()
	}
	tree, err := Parse(drawn)
	if err != nil {
		t.Fatalf("seed %d: parse the drawn document: %v\n%s", seed, err, drawn)
	}
	g.decorate(tree)
	g.objects(tree)
	_, _, live := writeLiveDocument(t, tree)
	rendered, err := Render(live)
	if err != nil {
		t.Fatalf("seed %d: render the live document: %v", seed, err)
	}
	return alignGenDrawn{g: g, seed: seed, cappedDraw: cappedDraw, live: live, markdown: rendered}
}

func (d alignGenDrawn) edit(t *testing.T) (*Node, map[*Node]*Node, []alignGenEdit, string) {
	t.Helper()
	edited := cloneNode(d.live)
	origins := alignGenOrigins(d.live, edited)
	var edits []alignGenEdit
	if d.cappedDraw {
		edits = d.g.cappedEdit(edited)
	} else {
		edits = d.g.edit(edited)
	}
	rendered, err := Render(edited)
	if err != nil {
		t.Fatalf("seed %d: render the edited document (%v): %v", d.seed, edits, err)
	}
	return edited, origins, edits, alignGenUnnamed.ReplaceAllString(rendered, "")
}

func TestTheReferenceClassesAgreeWithUnchangedNode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live string
		upload     func(rendered string) string
		exception  bool
		objects    []any
		pageIDs    []string
		classes    []string
	}{
		{
			name:   "a document with marks no markdown writes, uploaded again",
			live:   "Plain words stand here.\n\n- item one here\n- item two here\n\n:::plan_task{#t1}\nStatus: open.\n\nDo the thing now.\n:::\n",
			upload: func(rendered string) string { return rendered },
		},
		{
			name: "an answered ask uploaded with its server state reset",
			live: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option now?\n\n- Opt A: first\n- Opt B: second\n:::\n",
			upload: func(string) string {
				return ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option now?\n\n- Opt A: first\n- Opt B: second\n:::\n"
			},
		},
		{
			name: "a callout whose id the upload names on another callout",
			live: ":::callout{#k}\nBody words.\n:::\n\n:::callout{#m}\nOther words.\n:::\n",
			upload: func(string) string {
				return ":::callout{}\nBody words.\n:::\n\n:::callout{#k}\nOther words.\n:::\n"
			},
			exception: true,
		},
		{
			name:   "paragraphs of one text holding object- and list-valued attributes, equal and not",
			live:   strings.Repeat("Same.\n\n", 16),
			upload: func(rendered string) string { return rendered },
			objects: []any{
				map[string]any{"n": float64(1)}, map[string]any{"n": float64(1)},
				map[string]any{"n": int64(1)},
				map[string]any{"n": float64(1), "o": nil},
				map[string]any{"n": math.Copysign(0, -1)}, map[string]any{"n": float64(0)},
				[]any{"a", float64(1)}, []any{"a", int64(1)},
				float64(2), int64(2),
				math.NaN(), math.NaN(),
				nil, alignGenNoObject{},
				[]any{map[string]any{"k": "v"}, []any{}}, []any{map[string]any{"k": "v"}, []any{}},
			},
			classes: []string{"one", "one", "an int64 inside", "a nil inside", "zero", "zero", "a list", "a list", "two", "two", "NaN", "NaN", "none", "none", "nested", "nested"},
		},
		{
			name:   "paragraphs of one text holding the integers and bytes a read from Yjs makes, equal and not",
			live:   strings.Repeat("Same.\n\n", 12),
			upload: func(rendered string) string { return rendered },
			objects: []any{
				map[string]any{"n": int64(1)}, map[string]any{"n": int64(1)},
				map[string]any{"n": int64(2)},
				map[string]any{"n": encoding.BigInt(1)}, map[string]any{"n": encoding.BigInt(1)},
				map[string]any{"n": []byte{1}}, map[string]any{"n": []byte{1}},
				map[string]any{"n": []byte{2}},
				[]byte{1}, []byte{1},
				encoding.BigInt(2), encoding.BigInt(2),
			},
			classes: []string{"int64 one", "int64 one", "int64 two", "bigint one", "bigint one", "bytes one", "bytes one", "bytes two",
				"bytes", "bytes", "bigint", "bigint"},
		},
		{
			name:    "headings that a page named, two of one text and one of them in a callout",
			live:    "## Steps\n\n## Steps\n\n### Steps\n\n:::callout{#k}\n## Steps\n:::\n",
			upload:  func(rendered string) string { return rendered },
			pageIDs: []string{"steps", "steps-2", "steps-3", "steps-4"},
			classes: []string{"two", "two", "three", "callout", "two"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse(row.live)
			if err != nil {
				t.Fatal(err)
			}
			(&alignGen{rng: rand.New(rand.NewPCG(1, 2))}).decorate(tree)
			for index, value := range row.objects {
				tree.Children[index].Attrs.carried = nil
				if _, none := value.(alignGenNoObject); !none {
					tree.Children[index].Attrs.carried = carriedAttrs{alignGenObjectAttr: value}
				}
			}
			if row.pageIDs != nil {
				nameHeadings(tree, row.pageIDs...)
			}
			_, _, live := writeLiveDocument(t, tree)
			rendered, err := Render(live)
			if err != nil {
				t.Fatal(err)
			}
			next, err := parseUnstamped(row.upload(rendered), NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			compared, written := StripAnchorMarks(live), writtenBlockIDs(next)
			ref := newAlignRef(compared, next, written)
			exceptions := 0
			for _, held := range ref.liveBlocks {
				for _, uploaded := range ref.nextBlocks {
					same, unchanged := referenceKeysEqual(compared, next, written, held, uploaded), unchangedNode(uploaded, held)
					switch {
					case same == unchanged:
					case unchanged && alignGenOnlyLiveIDTerms(ref, held, uploaded):
						exceptions++
					default:
						t.Errorf("live %s %s and uploaded %s %s: one class %t, unchangedNode %t", ref.path[held], held.Type, ref.path[uploaded], uploaded.Type, same, unchanged)
					}
				}
			}
			if row.exception != (exceptions > 0) {
				t.Errorf("the row holds %d blocks of the one case where a class and unchangedNode differ, want some: %t", exceptions, row.exception)
			}
			got := alignForTest(compared, next, written, alignBudget)
			blocks := slices.Concat(ref.liveBlocks, ref.nextBlocks)
			side := func(index int) string {
				if index < len(ref.liveBlocks) {
					return "live " + ref.path[blocks[index]]
				}
				return "uploaded " + ref.path[blocks[index]]
			}
			for i, a := range blocks {
				for j := i + 1; j < len(blocks); j++ {
					if code, want := got.classes[a] == got.classes[blocks[j]], ref.sameClass(a, blocks[j]); code != want {
						t.Errorf("%s and %s: the code's classes say one class %t, the reference's %t", side(i), side(j), code, want)
					}
				}
			}
			for i := range row.classes {
				for j := i + 1; j < len(row.classes); j++ {
					a, b := ref.liveBlocks[i], ref.liveBlocks[j]
					want := row.classes[i] == row.classes[j]
					if ref.sameClass(a, b) != want || (got.classes[a] == got.classes[b]) != want {
						t.Errorf("live blocks %d (%s) and %d (%s): the reference says one class %t, the code %t, want %t",
							i, row.classes[i], j, row.classes[j], ref.sameClass(a, b), got.classes[a] == got.classes[b], want)
					}
				}
			}
		})
	}
}

type alignGenNoObject struct{}

type alignGen struct {
	rng    *rand.Rand
	serial int
	budget int
	capped alignGenCapped
}

func (g *alignGen) unique() int {
	g.serial++
	return g.serial
}

func (g *alignGen) document() string {
	g.budget = min(g.budget, 40)
	var blocks []string
	for g.budget > 0 {
		if block := g.block(0); block != "---" || len(blocks) > 0 {
			blocks = append(blocks, block)
		}
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func (g *alignGen) block(depth int) string {
	switch roll := g.rng.IntN(26); {
	case roll < 7:
		return g.paragraph()
	case roll < 10:
		g.budget--
		if g.rng.IntN(3) == 0 {
			return "## Notes"
		}
		return fmt.Sprintf("%s Section %d", strings.Repeat("#", 2+g.rng.IntN(2)), g.unique())
	case roll < 12:
		return g.list(depth, false)
	case roll < 13:
		return g.list(depth, true)
	case roll < 15:
		return g.code()
	case roll < 16:
		g.budget--
		return "---"
	case roll < 17 && depth == 0:
		return g.table()
	case roll < 19:
		return g.callout(depth)
	case roll < 21:
		return g.planTask()
	case roll < 22:
		return g.ask()
	default:
		if g.rng.IntN(2) == 0 {
			g.budget -= 3
			return "> " + g.line() + "\n>\n> " + g.line()
		}
		g.budget -= 2
		return "> " + g.line()
	}
}

func (g *alignGen) line() string {
	switch roll := g.rng.IntN(10); {
	case roll < 2:
		return "TBD."
	case roll < 3:
		return "Status: open."
	case roll < 4:
		return "Same words here."
	case roll < 6:
		n := g.unique()
		return fmt.Sprintf("See [note %d](https://notes.example/%d \"Note %d\") before the change.", n, n, n)
	default:
		return fmt.Sprintf("Unique words %d stand here.", g.unique())
	}
}

func (g *alignGen) paragraph() string {
	g.budget--
	return g.line()
}

func (g *alignGen) list(depth int, ordered bool) string {
	if !ordered && g.rng.IntN(3) == 0 {
		g.budget -= 5
		return "- TBD\n- Same words here."
	}
	if !ordered && g.rng.IntN(4) == 0 {
		g.budget--
		var items []string
		for range 2 + g.rng.IntN(2) {
			g.budget -= 3
			items = append(items, "- "+alignGenCounts[g.rng.IntN(len(alignGenCounts))]+"\n\n  "+alignGenCounts[g.rng.IntN(len(alignGenCounts))])
		}
		return strings.Join(items, "\n")
	}
	g.budget--
	var lines []string
	for item := range 2 + g.rng.IntN(3) {
		g.budget -= 2
		if ordered {
			lines = append(lines, fmt.Sprintf("%d. %s", item+1, g.line()))
			continue
		}
		line := g.line()
		lines = append(lines, "- "+line)
		switch roll := g.rng.IntN(5); {
		case roll == 0 && depth < 2:
			g.budget -= 5
			sub, serial := "TBD", g.unique()
			if serial%2 == 0 {
				sub = line
			}
			lines = append(lines, fmt.Sprintf("  - Sub item %d\n  - %s", serial, sub))
		case roll == 1:
			g.budget--
			lines = append(lines, "\n  "+g.line())
		}
	}
	return strings.Join(lines, "\n")
}

var alignGenLanguages = []string{"go", "py", "sh", "ts", "rb"}

func (g *alignGen) code() string {
	g.budget--
	body := "same()"
	if g.rng.IntN(3) == 0 {
		body = fmt.Sprintf("call(%d)", g.unique())
	}
	return "```" + alignGenLanguages[g.rng.IntN(len(alignGenLanguages))] + "\n" + body + "\n```"
}

var alignGenCounts = []string{"0", "1", "2"}

func (g *alignGen) table() string {
	if g.rng.IntN(2) == 0 {
		return g.countTable(3)
	}
	rows := []string{"| Name | Value |", "| --- | --- |"}
	g.budget -= 6
	for range 1 + g.rng.IntN(2) {
		g.budget -= 5
		if g.rng.IntN(2) == 0 {
			rows = append(rows, "| TBD | TBD |")
			continue
		}
		n := g.unique()
		rows = append(rows, fmt.Sprintf("| row %d | value %d |", n, n))
	}
	return strings.Join(rows, "\n")
}

func (g *alignGen) countTable(rows int) string {
	columns := 2 + g.rng.IntN(2)
	header := []string{"A", "B", "C"}[:columns]
	lines := []string{"| " + strings.Join(header, " | ") + " |", "|" + strings.Repeat(" --- |", columns)}
	g.budget -= 2 * (columns + 1)
	for range 1 + g.rng.IntN(rows) {
		g.budget -= 2*columns + 1
		cells := make([]string, columns)
		for at := range cells {
			cells[at] = alignGenCounts[g.rng.IntN(len(alignGenCounts))]
		}
		lines = append(lines, "| "+strings.Join(cells, " | ")+" |")
	}
	return strings.Join(lines, "\n")
}

func (g *alignGen) countList(items int) string {
	var drawn []string
	for range 1 + g.rng.IntN(items) {
		g.budget -= 3
		drawn = append(drawn, fmt.Sprintf("- %s\n\n  Unique words %d stand here.", alignGenCounts[g.rng.IntN(len(alignGenCounts))], g.unique()))
	}
	return strings.Join(drawn, "\n")
}

func (g *alignGen) cappedDocument() string {
	blocks := []string{fmt.Sprintf("Unique words %d stand here.", g.unique())}
	for range 2 + g.rng.IntN(g.capped.places-1) {
		if g.rng.IntN(2) == 0 {
			blocks = append(blocks, g.countTable(g.capped.rows))
		} else {
			blocks = append(blocks, g.countList(g.capped.rows))
		}
	}
	blocks = append(blocks, fmt.Sprintf("Unique words %d stand here.", g.unique()))
	return strings.Join(blocks, "\n\n") + "\n"
}

func (g *alignGen) cappedEdit(tree *Node) []alignGenEdit {
	var made []alignGenEdit
	for range 2 + g.rng.IntN(4) {
		for range 20 {
			if what, done := g.editCount(tree); done {
				made = append(made, alignGenEdit{kind: "editCount", what: what})
				break
			}
		}
	}
	for range 1 + g.rng.IntN(2) {
		var counts []*Node
		for _, spot := range alignGenSpots(tree) {
			if block := spot.block(); block.Type == "paragraph" && slices.Contains(alignGenCounts, alignGenText(block)) {
				counts = append(counts, block)
			}
		}
		if len(counts) == 0 {
			break
		}
		block := g.copied(counts[g.rng.IntN(len(counts))])
		if at, ok := g.insertSomewhere(tree, block); ok {
			made = append(made, alignGenEdit{kind: "copyCountToTop", what: fmt.Sprintf("a copy of the count %q at %d", alignGenText(block), at)})
		}
	}
	return made
}

func (g *alignGen) callout(depth int) string {
	g.budget--
	open := ":::callout{}"
	if g.rng.IntN(2) == 0 {
		open = fmt.Sprintf(":::callout{#c%d}", g.unique())
	}
	var body []string
	for range 1 + g.rng.IntN(3) {
		switch roll := g.rng.IntN(6); {
		case roll < 2 && depth < 2:
			body = append(body, g.list(depth+1, false))
		case roll < 3:
			body = append(body, g.code())
		default:
			body = append(body, g.paragraph())
		}
	}
	return open + "\n" + strings.Join(body, "\n\n") + "\n:::"
}

func (g *alignGen) planTask() string {
	n := g.unique()
	lines := []string{"Status: open.", fmt.Sprintf("Do thing %d.", n)}
	if g.rng.IntN(2) == 0 {
		lines = append(lines, "Verify: run the tests.")
	}
	g.budget -= 1 + len(lines)
	return fmt.Sprintf(":::plan_task{#t%d}\n%s\n:::", n, strings.Join(lines, "\n\n"))
}

func (g *alignGen) ask() string {
	n := g.unique()
	g.budget -= 7
	return fmt.Sprintf(":::ask{#a%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich option %d?\n\n- Opt A: first\n- Opt B: second\n:::", n, n)
}

func (g *alignGen) decorate(tree *Node) {
	var texts []*Node
	alignRefWalk(tree, func(node *Node) {
		if node.Type == "paragraph" || node.Type == "heading" {
			texts = append(texts, node)
		}
		if node.Type == "ask" {
			node.Attrs.Block = maps.Clone(node.Attrs.Block)
			node.Attrs.Block["state"] = "answered"
			node.Attrs.Block["answer"] = "Opt A"
		}
	})
	authored := Mark{Type: "proofAuthored", Attrs: MarkAttrs{Core: RecordMarkAttrs{By: Some("human:alice")}}}
	for count := range 2 {
		mark := authored
		if count == 1 {
			mark = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(fmt.Sprintf("cm%d", g.unique())), By: Some("user:zoe")}}}
		}
		for range 4 {
			if len(texts) > 0 && alignGenMarkPart(texts[g.rng.IntN(len(texts))], mark, g.rng, count == 0) {
				break
			}
		}
	}
}

func (g *alignGen) objects(tree *Node) {
	if g.rng.IntN(4) != 0 {
		return
	}
	var blocks []*Node
	alignRefWalk(tree, func(node *Node) {
		switch node.Type {
		case "paragraph", "heading", "list_item", "code_block":
			blocks = append(blocks, node)
		}
	})
	for range 1 + g.rng.IntN(4) {
		if len(blocks) > 0 {
			blocks[g.rng.IntN(len(blocks))].Attrs.carried = carriedAttrs{alignGenObjectAttr: alignGenObjectValue(g.rng)}
		}
	}
	if g.rng.IntN(2) == 0 {
		value := alignGenObjectValue(g.rng)
		alignRefWalk(tree, func(node *Node) {
			for index, mark := range node.Marks {
				if mark.Type == "proofAuthored" {
					node.Marks[index].Attrs.carried = carriedAttrs{alignGenObjectAttr: value}
				}
			}
		})
	}
}

const alignGenObjectAttr = "zz"

func alignGenObjectValue(rng *rand.Rand) any {
	values := []any{
		map[string]any{"n": float64(1)},
		map[string]any{"n": float64(1), "o": nil},
		map[string]any{"n": int64(1)},
		map[string]any{"n": math.Copysign(0, -1)},
		map[string]any{"n": float64(0)},
		map[string]any{"n": []any{"a", map[string]any{"k": "v"}}},
		[]any{"a", float64(1)},
		[]any{"a", int64(1)},
		[]any{map[string]any{"k": "v"}, []any{}},
		float64(2),
		int64(2),
		math.NaN(),
		nil,
	}
	return values[rng.IntN(len(values))]
}

func alignGenUnwritten(block *Node) bool {
	unwritten := false
	alignRefWalk(block, func(node *Node) {
		unwritten = unwritten || node.Attrs.carried[alignGenObjectAttr] != nil || slices.ContainsFunc(node.Marks, func(mark Mark) bool {
			return mark.Attrs.carried[alignGenObjectAttr] != nil
		})
	})
	return unwritten
}

func alignGenMarkPart(block *Node, mark Mark, rng *rand.Rand, inWord bool) bool {
	for at, child := range block.Children {
		if child.Type != "text" || len(child.Text) < 6 {
			continue
		}
		from := 1 + rng.IntN(len(child.Text)-4)
		to := from + 1 + rng.IntN(len(child.Text)-from-2)
		if inWord {
			word := strings.IndexFunc(child.Text, func(r rune) bool { return r >= 'a' && r <= 'z' })
			if word < 0 {
				continue
			}
			end := word
			for end < len(child.Text) && child.Text[end] >= 'a' && child.Text[end] <= 'z' {
				end++
			}
			if end-word < 4 {
				continue
			}
			from, to = word+1, end-1
		}
		parts := make([]*Node, 3)
		for index, text := range []string{child.Text[:from], child.Text[from:to], child.Text[to:]} {
			parts[index] = &Node{Type: "text", Text: text, Attrs: child.Attrs, Marks: slices.Clone(child.Marks)}
		}
		parts[1].Marks = append(parts[1].Marks, mark)
		sortMarks(parts[1].Marks)
		block.Children = slices.Insert(slices.Delete(block.Children, at, at+1), at, parts...)
		return true
	}
	return false
}

type alignGenEdit struct{ kind, what string }

func (e alignGenEdit) String() string { return e.kind + ": " + e.what }

var alignGenUnnamed = regexp.MustCompile(`#unnamed-[0-9]+ ?`)

func (g *alignGen) edit(tree *Node) []alignGenEdit {
	edits := []struct {
		name string
		make func(*Node) (string, bool)
	}{
		{"moveWithin", g.moveWithin}, {"moveSection", g.moveSection}, {"moveAcross", g.moveAcross},
		{"moveAcrossCopies", g.moveAcrossCopies}, {"moveNextToEditedContainer", g.moveNextToEditedContainer},
		{"insertCopy", g.insertCopy}, {"deleteCopy", g.deleteCopy}, {"editTyped", g.editTyped},
		{"reorderTyped", g.reorderTyped}, {"renameTyped", g.renameTyped},
		{"changeAttribute", g.changeAttribute}, {"editParagraph", g.editParagraph},
		{"swapEditedContainers", g.swapEditedContainers}, {"deleteHolderOfCopy", g.deleteHolderOfCopy},
		{"insertCopyBeside", g.insertCopyBeside}, {"insertCopyElsewhere", g.insertCopyElsewhere},
		{"replaceWithCopy", g.replaceWithCopy}, {"addColumn", g.addColumn}, {"dropColumn", g.dropColumn},
		{"editCount", g.editCount},
	}
	var made []alignGenEdit
	for range 1 + g.rng.IntN(2) {
		for range 20 {
			edit := edits[g.rng.IntN(len(edits))]
			if what, done := edit.make(tree); done {
				made = append(made, alignGenEdit{kind: edit.name, what: what})
				break
			}
		}
	}
	return made
}

type alignGenSpot struct {
	parent *Node
	at     int
}

func (s alignGenSpot) block() *Node { return s.parent.Children[s.at] }

func alignGenSpots(root *Node) []alignGenSpot {
	var spots []alignGenSpot
	var read func(node *Node)
	read = func(node *Node) {
		for at, child := range node.Children {
			if isInlineNodeType(child.Type) {
				continue
			}
			spots = append(spots, alignGenSpot{parent: node, at: at})
			read(child)
		}
	}
	read(root)
	return spots
}

func alignGenFirstStays(parent *Node) bool {
	return parent.Type == "list_item" || parent.Type == "table"
}

func alignGenRemovable(parent *Node, at int) bool {
	switch parent.Type {
	case "doc":
		return true
	case "ask", "table_row", "table_header_row", "table_cell", "table_header":
		return false
	case "table":
		return at > 0 && len(parent.Children) > 2
	case "list_item":
		return at > 0 && len(parent.Children) > 1
	}
	return len(parent.Children) > 1
}

func alignGenHolds(parent, child *Node, at int) bool {
	typed := IsTypedBlock(child.Type)
	switch parent.Type {
	case "doc":
		return child.Type != "list_item" && !strings.HasPrefix(child.Type, "table_")
	case "callout", "blockquote":
		return !typed && child.Type != "list_item" && child.Type != "table" && !strings.HasPrefix(child.Type, "table_")
	case "plan_task":
		return child.Type == "paragraph"
	case "bullet_list", "ordered_list":
		return child.Type == "list_item"
	case "list_item":
		return at > 0 && (child.Type == "paragraph" || child.Type == "bullet_list")
	case "table":
		return at > 0 && child.Type == "table_row"
	}
	return false
}

func (g *alignGen) pick(spots []alignGenSpot) alignGenSpot { return spots[g.rng.IntN(len(spots))] }

func alignGenMove(from alignGenSpot, parent *Node, at int) *Node {
	block := from.block()
	from.parent.Children = slices.Delete(from.parent.Children, from.at, from.at+1)
	parent.Children = slices.Insert(parent.Children, at, block)
	return block
}

func (g *alignGen) moveWithin(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if parent := spot.parent; len(parent.Children) > 1 && parent.Type != "ask" && (!alignGenFirstStays(parent) || spot.at != 0) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	at := g.rng.IntN(len(spot.parent.Children) - 1)
	if at >= spot.at {
		at++
	}
	if alignGenFirstStays(spot.parent) && at == 0 {
		return "", false
	}
	block := alignGenMove(spot, spot.parent, at)
	return fmt.Sprintf("%s %q within its %s, from %d to %d", block.Type, alignGenText(block), spot.parent.Type, spot.at, at), true
}

func (g *alignGen) moveSection(tree *Node) (string, bool) {
	var headings []int
	for at, child := range tree.Children {
		if child.Type == "heading" {
			headings = append(headings, at)
		}
	}
	if len(headings) == 0 {
		return "", false
	}
	from := headings[g.rng.IntN(len(headings))]
	level := IntOr(tree.Children[from].Attrs.Core.(HeadingAttrs).Level, 2)
	to := from + 1
	for to < len(tree.Children) {
		if next := tree.Children[to]; next.Type == "heading" && IntOr(next.Attrs.Core.(HeadingAttrs).Level, 2) <= level {
			break
		}
		to++
	}
	section := slices.Clone(tree.Children[from:to])
	rest := slices.Concat(tree.Children[:from], tree.Children[to:])
	fits := !slices.ContainsFunc(section, func(block *Node) bool { return IsTypedBlock(block.Type) || block.Type == "table" })
	var callouts []*Node
	for _, block := range rest {
		if block.Type == "callout" {
			callouts = append(callouts, block)
		}
	}
	if fits && len(callouts) > 0 && g.rng.IntN(3) == 0 {
		callout := callouts[g.rng.IntN(len(callouts))]
		at := g.rng.IntN(len(callout.Children) + 1)
		callout.Children = slices.Insert(callout.Children, at, section...)
		tree.Children = rest
		return fmt.Sprintf("the section under %q into a callout", alignGenText(section[0])), true
	}
	if len(rest) == 0 {
		return "", false
	}
	at := g.rng.IntN(len(rest) + 1)
	if at == from {
		return "", false
	}
	tree.Children = slices.Insert(rest, at, section...)
	return fmt.Sprintf("the section under %q from block %d to block %d", alignGenText(section[0]), from, at), true
}

func (g *alignGen) moveAcross(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	parents := []*Node{tree}
	for _, spot := range spots {
		switch spot.block().Type {
		case "callout", "blockquote", "plan_task", "list_item":
			parents = append(parents, spot.block())
		}
	}
	var movable []alignGenSpot
	for _, spot := range spots {
		if alignGenRemovable(spot.parent, spot.at) {
			movable = append(movable, spot)
		}
	}
	if len(movable) == 0 {
		return "", false
	}
	spot := g.pick(movable)
	block := spot.block()
	var into []*Node
	for _, parent := range parents {
		if parent != spot.parent && !alignGenContains(block, parent) && alignGenHolds(parent, block, len(parent.Children)) {
			into = append(into, parent)
		}
	}
	if len(into) == 0 {
		return "", false
	}
	parent := into[g.rng.IntN(len(into))]
	at := g.rng.IntN(len(parent.Children) + 1)
	if alignGenFirstStays(parent) {
		at = 1 + g.rng.IntN(len(parent.Children))
	}
	alignGenMove(spot, parent, at)
	return fmt.Sprintf("%s %q from its %s into a %s at %d", block.Type, alignGenText(block), spot.parent.Type, parent.Type, at), true
}

func alignGenContains(root, node *Node) bool {
	found := false
	alignRefWalk(root, func(visited *Node) { found = found || visited == node })
	return found
}

func (g *alignGen) insertCopy(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.parent.Type != "ask" {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := g.copied(spot.block())
	at, ok := g.insertSomewhere(spot.parent, block)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("a copy of %s %q at %d of its %s", block.Type, alignGenText(block), at, spot.parent.Type), true
}

func (g *alignGen) insertSomewhere(parent, block *Node) (int, bool) {
	at := g.rng.IntN(len(parent.Children) + 1)
	if alignGenFirstStays(parent) {
		at = 1 + g.rng.IntN(len(parent.Children))
	}
	if !alignGenHolds(parent, block, at) {
		return 0, false
	}
	parent.Children = slices.Insert(parent.Children, at, block)
	return at, true
}

func (g *alignGen) deleteCopy(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	var copies []alignGenSpot
	for index, spot := range spots {
		if !alignGenRemovable(spot.parent, spot.at) {
			continue
		}
		for other, twin := range spots {
			if other != index && twin.block().Equal(spot.block()) {
				copies = append(copies, spot)
				break
			}
		}
	}
	if len(copies) == 0 {
		return "", false
	}
	spot := g.pick(copies)
	block := spot.block()
	spot.parent.Children = slices.Delete(spot.parent.Children, spot.at, spot.at+1)
	return fmt.Sprintf("one of the copies of %s %q", block.Type, alignGenText(block)), true
}

func (g *alignGen) editTyped(tree *Node) (string, bool) {
	var paragraphs []*Node
	for _, spot := range alignGenSpots(tree) {
		if IsTypedBlock(spot.parent.Type) && spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot.block())
		}
	}
	if len(paragraphs) == 0 {
		return "", false
	}
	paragraph := paragraphs[g.rng.IntN(len(paragraphs))]
	before := alignGenText(paragraph)
	alignGenAppend(paragraph, " Edited.")
	return fmt.Sprintf("the paragraph %q inside a typed block", before), true
}

func alignGenAppend(block *Node, text string) {
	if last := len(block.Children) - 1; last >= 0 && block.Children[last].Type == "text" {
		block.Children[last].Text += text
		return
	}
	block.Children = append(block.Children, &Node{Type: "text", Text: text})
}

func (g *alignGen) reorderTyped(tree *Node) (string, bool) {
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		var typed []int
		for at, child := range parent.Children {
			if IsTypedBlock(child.Type) {
				typed = append(typed, at)
			}
		}
		if len(typed) < 2 || g.rng.IntN(2) == 0 && parent != tree {
			continue
		}
		first := g.rng.IntN(len(typed))
		second := (first + 1 + g.rng.IntN(len(typed)-1)) % len(typed)
		a, b := typed[first], typed[second]
		parent.Children[a], parent.Children[b] = parent.Children[b], parent.Children[a]
		return fmt.Sprintf("the typed blocks %d and %d of the %s", a, b, parent.Type), true
	}
	return "", false
}

func alignGenParents(root *Node) []*Node {
	var parents []*Node
	for _, spot := range alignGenSpots(root) {
		if block := spot.block(); len(blockChildren(block)) > 0 {
			parents = append(parents, block)
		}
	}
	return parents
}

func alignGenReordered(parent *Node) bool {
	switch parent.Type {
	case "doc", "callout", "blockquote", "plan_task", "bullet_list", "ordered_list":
		return true
	}
	return false
}

func (g *alignGen) renameTyped(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if IsTypedBlock(spot.block().Type) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := spot.block()
	what := fmt.Sprintf("the %s %q", block.Type, block.ID())
	if g.rng.IntN(3) == 0 {
		block.SetID(fmt.Sprintf("unnamed-%d", g.unique()))
		what += " to no id"
	} else {
		block.SetID(fmt.Sprintf("renamed-%d", g.unique()))
		what += " to " + block.ID()
	}
	if g.rng.IntN(2) == 0 && len(spot.parent.Children) > 1 && alignGenRemovable(spot.parent, spot.at) {
		at := g.rng.IntN(len(spot.parent.Children))
		alignGenMove(spot, spot.parent, at)
		what += fmt.Sprintf(", moved from %d to %d", spot.at, at)
	}
	return what, true
}

func (g *alignGen) changeAttribute(tree *Node) (string, bool) {
	var blocks []*Node
	for _, spot := range alignGenSpots(tree) {
		if block := spot.block(); block.Type == "heading" || block.Type == "callout" || block.Type == "code_block" {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		return "", false
	}
	block := blocks[g.rng.IntN(len(blocks))]
	switch block.Type {
	case "heading":
		core := block.Attrs.Core.(HeadingAttrs)
		level := IntOr(core.Level, 2)
		core.Level = Some(float64(5 - level))
		block.Attrs.Core = core
		return fmt.Sprintf("the level of heading %q from %d to %d", alignGenText(block), level, 5-level), true
	case "code_block":
		core, _ := block.Attrs.Core.(CodeBlockAttrs)
		language := alignGenLanguages[g.rng.IntN(len(alignGenLanguages))]
		if language == core.Language.Value() {
			language = "rust"
		}
		was := core.Language.Value()
		core.Language = Some(language)
		block.Attrs.Core = core
		return fmt.Sprintf("the language of code block %q from %s to %s", alignGenText(block), was, language), true
	}
	block.Attrs.Block = maps.Clone(block.Attrs.Block)
	if g.rng.IntN(2) == 0 {
		block.Attrs.Block["kind"] = "warning"
		return fmt.Sprintf("the kind of callout %q", block.ID()), true
	}
	block.Attrs.Block["title"] = "Noted"
	return fmt.Sprintf("the title of callout %q", block.ID()), true
}

func (g *alignGen) moveNextToEditedContainer(tree *Node) (string, bool) {
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		for at, child := range parent.Children {
			if child.Type != "bullet_list" && child.Type != "ordered_list" {
				continue
			}
			for _, side := range []int{at - 1, at + 1} {
				if side < 0 || side >= len(parent.Children) || parent.Children[side].Type != "paragraph" || g.rng.IntN(2) == 0 {
					continue
				}
				item := child.Children[g.rng.IntN(len(child.Children))]
				alignGenAppend(item.Children[0], " Edited.")
				mover := parent.Children[side]
				parent.Children[side], parent.Children[at] = child, mover
				return fmt.Sprintf("paragraph %q moved past a list with an edited item", alignGenText(mover)), true
			}
		}
	}
	return "", false
}

func (g *alignGen) moveAcrossCopies(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	equals := func(block *Node) int {
		count := 0
		for _, spot := range spots {
			if spot.block().Equal(block) {
				count++
			}
		}
		return count
	}
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		var copies, uniques []int
		for at, child := range parent.Children {
			twins := 0
			for _, other := range parent.Children {
				if other.Equal(child) {
					twins++
				}
			}
			switch {
			case twins > 1:
				copies = append(copies, at)
			case equals(child) == 1:
				uniques = append(uniques, at)
			}
		}
		if len(copies) < 2 || len(uniques) == 0 {
			continue
		}
		from := uniques[g.rng.IntN(len(uniques))]
		past := copies[g.rng.IntN(len(copies))]
		block := parent.Children[from]
		parent.Children = slices.Insert(slices.Delete(parent.Children, from, from+1), past, block)
		return fmt.Sprintf("%s %q from %d to %d, across a copy", block.Type, alignGenText(block), from, past), true
	}
	return "", false
}

func (g *alignGen) editParagraph(tree *Node) (string, bool) {
	var paragraphs []*Node
	for _, spot := range alignGenSpots(tree) {
		if spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot.block())
		}
	}
	if len(paragraphs) == 0 {
		return "", false
	}
	paragraph := paragraphs[g.rng.IntN(len(paragraphs))]
	before := alignGenText(paragraph)
	alignGenAppend(paragraph, " Changed.")
	return fmt.Sprintf("the paragraph %q", before), true
}

func alignGenCountTables(tree *Node) []*Node {
	var tables []*Node
	for _, spot := range alignGenSpots(tree) {
		table := spot.block()
		if table.Type != "table" || len(table.Children) < 2 {
			continue
		}
		counts := true
		for _, row := range table.Children[1:] {
			for _, cell := range row.Children {
				counts = counts && slices.Contains(alignGenCounts, alignGenText(cell))
			}
		}
		if counts {
			tables = append(tables, table)
		}
	}
	return tables
}

func (g *alignGen) addColumn(tree *Node) (string, bool) {
	tables := alignGenCountTables(tree)
	if len(tables) == 0 {
		return "", false
	}
	table := tables[g.rng.IntN(len(tables))]
	if len(table.Children[0].Children) > 3 {
		return "", false
	}
	at := g.rng.IntN(len(table.Children[0].Children) + 1)
	for index, row := range table.Children {
		cell := cloneNode(row.Children[0])
		value := "D"
		if index > 0 {
			value = alignGenCounts[g.rng.IntN(len(alignGenCounts))]
		}
		cell.Children[0].Children = []*Node{textNode(value, nil)}
		row.Children = slices.Insert(row.Children, at, cell)
	}
	return fmt.Sprintf("a column at %d of a count table", at), true
}

func (g *alignGen) dropColumn(tree *Node) (string, bool) {
	var wide []*Node
	for _, table := range alignGenCountTables(tree) {
		if len(table.Children[0].Children) > 2 {
			wide = append(wide, table)
		}
	}
	if len(wide) == 0 {
		return "", false
	}
	table := wide[g.rng.IntN(len(wide))]
	at := g.rng.IntN(len(table.Children[0].Children))
	for _, row := range table.Children {
		row.Children = slices.Delete(row.Children, at, at+1)
	}
	return fmt.Sprintf("the column at %d of a count table", at), true
}

func (g *alignGen) editCount(tree *Node) (string, bool) {
	var counts []*Node
	for _, spot := range alignGenSpots(tree) {
		if block := spot.block(); block.Type == "paragraph" && slices.Contains(alignGenCounts, alignGenText(block)) {
			counts = append(counts, block)
		}
	}
	if len(counts) == 0 {
		return "", false
	}
	paragraph := counts[g.rng.IntN(len(counts))]
	before := alignGenText(paragraph)
	value := alignGenCounts[g.rng.IntN(len(alignGenCounts))]
	if value == before {
		return "", false
	}
	paragraph.Children = []*Node{textNode(value, nil)}
	return fmt.Sprintf("the count %q to %q", before, value), true
}

func (g *alignGen) swapEditedContainers(tree *Node) (string, bool) {
	type swap struct {
		parent *Node
		a, b   int
	}
	var swaps []swap
	for _, parent := range append([]*Node{tree}, alignGenParents(tree)...) {
		if !alignGenReordered(parent) {
			continue
		}
		for a := range parent.Children {
			for b := a + 1; b < len(parent.Children); b++ {
				if alignGenShared(parent.Children[a], parent.Children[b]) != nil {
					swaps = append(swaps, swap{parent, a, b})
				}
			}
		}
	}
	if len(swaps) == 0 {
		return "", false
	}
	picked := swaps[g.rng.IntN(len(swaps))]
	first, second := picked.parent.Children[picked.a], picked.parent.Children[picked.b]
	shared := alignGenShared(first, second)
	alignGenEditOther(first, shared)
	alignGenEditOther(second, shared)
	picked.parent.Children[picked.a], picked.parent.Children[picked.b] = second, first
	return fmt.Sprintf("the %s %d and the %s %d of the %s, which hold %q each, swapped and edited",
		first.Type, picked.a, second.Type, picked.b, picked.parent.Type, alignGenText(shared)), true
}

func alignGenShared(a, b *Node) *Node {
	for _, child := range blockChildren(a) {
		for _, other := range blockChildren(b) {
			if child.Equal(other) {
				return child
			}
		}
	}
	return nil
}

func alignGenEditOther(container, shared *Node) {
	kids := blockChildren(container)
	for index := len(kids) - 1; index >= 0; index-- {
		if kids[index].Type == "paragraph" && !kids[index].Equal(shared) {
			alignGenAppend(kids[index], " Changed.")
			return
		}
	}
}

func (g *alignGen) deleteHolderOfCopy(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	var holders []alignGenSpot
	for _, spot := range spots {
		holder := spot.block()
		if !alignGenRemovable(spot.parent, spot.at) {
			continue
		}
		if slices.ContainsFunc(blockChildren(holder), func(child *Node) bool {
			return slices.ContainsFunc(spots, func(other alignGenSpot) bool {
				return !alignGenContains(holder, other.block()) && other.block().Equal(child)
			})
		}) {
			holders = append(holders, spot)
		}
	}
	if len(holders) == 0 {
		return "", false
	}
	spot := g.pick(holders)
	holder := spot.block()
	spot.parent.Children = slices.Delete(spot.parent.Children, spot.at, spot.at+1)
	return fmt.Sprintf("the %s %q, which holds the content of a block outside it", holder.Type, alignGenText(holder)), true
}

func (g *alignGen) copied(block *Node) *Node {
	pasted := cloneNode(block)
	alignRefWalk(pasted, func(node *Node) {
		if IsTypedBlock(node.Type) {
			node.SetID(fmt.Sprintf("unnamed-%d", g.unique()))
		}
	})
	return pasted
}

func (g *alignGen) insertCopyBeside(tree *Node) (string, bool) {
	var spots []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.parent.Type != "ask" && alignGenHolds(spot.parent, spot.block(), spot.at+1) {
			spots = append(spots, spot)
		}
	}
	if len(spots) == 0 {
		return "", false
	}
	spot := g.pick(spots)
	block := g.copied(spot.block())
	spot.parent.Children = slices.Insert(spot.parent.Children, spot.at+1, block)
	return fmt.Sprintf("a copy of %s %q right after it in its %s", block.Type, alignGenText(block), spot.parent.Type), true
}

func (g *alignGen) insertCopyElsewhere(tree *Node) (string, bool) {
	spots := alignGenSpots(tree)
	parents := []*Node{tree}
	var sources []alignGenSpot
	for _, spot := range spots {
		switch spot.block().Type {
		case "callout", "blockquote", "plan_task", "list_item":
			parents = append(parents, spot.block())
		}
		if spot.parent.Type != "ask" {
			sources = append(sources, spot)
		}
	}
	if len(sources) == 0 {
		return "", false
	}
	spot := g.pick(sources)
	block := g.copied(spot.block())
	var into []*Node
	for _, parent := range parents {
		if parent != spot.parent && !alignGenContains(spot.block(), parent) && alignGenHolds(parent, block, len(parent.Children)) {
			into = append(into, parent)
		}
	}
	if len(into) == 0 {
		return "", false
	}
	parent := into[g.rng.IntN(len(into))]
	at, ok := g.insertSomewhere(parent, block)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("a copy of %s %q from its %s into a %s at %d", block.Type, alignGenText(block), spot.parent.Type, parent.Type, at), true
}

func (g *alignGen) replaceWithCopy(tree *Node) (string, bool) {
	var paragraphs []alignGenSpot
	for _, spot := range alignGenSpots(tree) {
		if spot.block().Type == "paragraph" {
			paragraphs = append(paragraphs, spot)
		}
	}
	if len(paragraphs) < 2 {
		return "", false
	}
	target := g.pick(paragraphs)
	var sources []*Node
	for _, spot := range paragraphs {
		if spot.parent != target.parent && !spot.block().Equal(target.block()) {
			sources = append(sources, spot.block())
		}
	}
	if len(sources) == 0 {
		return "", false
	}
	source := sources[g.rng.IntN(len(sources))]
	before := alignGenText(target.block())
	target.parent.Children[target.at] = cloneNode(source)
	return fmt.Sprintf("the paragraph %q replaced by a copy of %q from another parent", before, alignGenText(source)), true
}

func alignGenText(block *Node) string {
	text := TextContent(block)
	if len(text) > 32 {
		return text[:32] + "…"
	}
	return text
}

type alignGenCheck struct {
	t            *testing.T
	seed         uint64
	live         *Node
	liveMarkdown string
	tally        map[string]int
}

func (c alignGenCheck) upload(upload string, edits []alignGenEdit, tree *Node, origins map[*Node]*Node) {
	t := c.t
	t.Helper()
	compared := StripAnchorMarks(c.live)
	next, err := parseUnstamped(upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("seed %d: parse the upload: %v\n%s", c.seed, err, upload)
	}
	written := writtenBlockIDs(next)
	ref := newAlignRef(compared, next, written)
	full := alignProbedForTest(compared, next, written, alignBudget, alignOptions{owners: true})
	inOrder := ref.inOrder()
	sources, known := alignGenSources(ref, c.live, tree, origins)
	if !known {
		t.Errorf("seed %d: the upload parses to other blocks than the tree it was rendered from, so its stand-ins cannot be held to the edits (%v)", c.seed, edits)
	}
	logged := false
	for _, budget := range []struct {
		name   string
		amount int
	}{{"the code's budget", alignBudget}, {"budget zero", 0}, {"half the code's charge", full.charged / 2}} {
		reported := map[string]bool{}
		fail := func(check, format string, args ...any) {
			t.Helper()
			if reported[check] {
				return
			}
			if !logged {
				t.Logf("seed %d, edits %v\nlive markdown:\n%s\nuploaded markdown:\n%s", c.seed, edits, c.liveMarkdown, upload)
				logged = true
			}
			reported[check] = true
			t.Errorf("seed %d, at %s (%d): %s: %s", c.seed, budget.name, budget.amount, check, fmt.Sprintf(format, args...))
		}
		got := full
		if budget.amount == alignBudget {
			c.tally[alignGenUploads]++
			shortcut, read := theWholeSearchAgrees(compared, next, written, got)
			if read {
				c.tally[alignGenWholeUploads]++
			}
			if shortcut != "" {
				fail("shortcuts", "%s", shortcut)
			}
			failure, judged := certainPlacesAgree(compared, next, written)
			if judged {
				c.tally[alignGenCertainUploads]++
			}
			if failure != "" {
				fail("certain places", "%s", failure)
			}
			if failure := partOrderAgrees(compared, next, written, got); failure != "" {
				fail("part order", "%s", failure)
			}
			c.classes(ref, got, fail)
			if failure := pastWithinShare(got, compared, next, written); failure != "" {
				fail("budget", "%s", failure)
			}
		} else {
			got = alignProbedForTest(compared, next, written, budget.amount, alignOptions{owners: true})
		}
		if len(got.owners) > 0 {
			fail("write ownership", "%s", strings.Join(got.owners, "; "))
		}
		alignGenTallyCapped(c.tally, got, budget.name)
		if got.degraded > 0 {
			c.tally["uploads whose moves path left a part's free orders unread past its share at "+budget.name]++
			c.tally["parts whose free orders the moves path left unread past their share at "+budget.name] += got.degraded
		}
		if got.fellBack {
			c.tally["uploads whose readings fell back at "+budget.name]++
			if got.charged > 0 {
				c.tally["uploads whose readings fell back at "+budget.name+" after parts within it"]++
			}
		}
		c.atBudget(ref, got, inOrder, budget.amount, upload, edits, written, fail)
		if known {
			c.heldToTheEdits(ref, got, sources, fail)
		}
	}
}

func alignGenDescribe(ref *alignRef, block *Node) string {
	return fmt.Sprintf("%s %s %q", ref.path[block], block.Type, alignGenText(block))
}

func alignGenDescribePair(ref *alignRef, paired alignedPair, held bool) string {
	if !held {
		return "no pair"
	}
	carry := "nothing"
	if paired.carry != nil {
		carry = ref.path[paired.carry]
	}
	return fmt.Sprintf("uploaded %s, standsIn %t, carrying its id to %s", alignGenDescribe(ref, paired.next), paired.standsIn, carry)
}

func (c alignGenCheck) atBudget(ref *alignRef, got *alignedUpload, inOrder map[*Node]*Node, budget int, upload string, edits []alignGenEdit, written map[string]string, fail func(check, format string, args ...any)) {
	if budget == alignBudget {
		for _, paired := range got.pairs {
			c.tally[fmt.Sprintf("pairs that stand in %t and carry %t", paired.standsIn, paired.carry != nil)]++
		}
	}
	describe := func(block *Node) string { return alignGenDescribe(ref, block) }
	describePair := func(paired alignedPair, held bool) string { return alignGenDescribePair(ref, paired, held) }

	var result *Node
	var stands map[*Node]*Node
	if budget == alignBudget {
		parsed, aligned, _, err := ParseWritten(upload, c.live)
		if err != nil {
			fail("parse", "ParseWritten refused the upload: %v", err)
			return
		}
		result = asUploadedCopy(parsed)
		if stands, err = aligned.In(c.live, result); err != nil {
			fail("parse", "the parse's stand-ins in a copy of its tree: %v", err)
			return
		}
	} else {
		parsed, err := parseUnstamped(upload, NewWriteBudget())
		if err != nil {
			fail("parse", "parse the upload: %v", err)
			return
		}
		aligned, err := carryBlockIDsWithin(parsed, c.live, writtenBlockIDs(parsed), budget)
		if err == nil {
			EnsureBlockIDs(parsed)
			stands, err = aligned.In(c.live, parsed)
		}
		if err != nil {
			fail("parse", "the carry within the budget: %v", err)
			return
		}
		result = parsed
	}
	resultPaths := blockPaths(result)
	resultAt := make(map[string]*Node, len(resultPaths))
	for node, path := range resultPaths {
		resultAt[path] = node
	}
	if len(resultAt) != len(ref.nextBlocks) {
		fail("shape", "the parse holds %d blocks, parseUnstamped %d", len(resultAt), len(ref.nextBlocks))
		return
	}
	for _, uploaded := range ref.nextBlocks {
		if block := resultAt[ref.path[uploaded]]; block == nil || block.Type != uploaded.Type {
			fail("shape", "the parse and parseUnstamped disagree at %s", describe(uploaded))
			return
		}
	}
	idAt := func(uploaded *Node) string { return resultAt[ref.path[uploaded]].ID() }
	liveByID := map[string]*Node{}
	for _, held := range ref.liveBlocks {
		if previous, twice := liveByID[held.ID()]; held.ID() == "" || twice {
			fail("id twice", "live %s has empty or repeated id %q, also at %s", describe(held), held.ID(), ref.path[previous])
			return
		}
		liveByID[held.ID()] = held
	}
	resultIDs := map[string]*Node{}
	for _, uploaded := range ref.nextBlocks {
		id := idAt(uploaded)
		if previous, twice := resultIDs[id]; id == "" || twice {
			fail("id twice", "uploaded %s has empty or repeated id %q, also at %s", describe(uploaded), id, ref.path[previous])
			return
		}
		resultIDs[id] = uploaded
	}
	carryable := func(held, uploaded *Node) bool {
		id, storable := storedBlockID(held)
		_, names := written[ref.path[uploaded]]
		return storable && !names && !ref.namedIDs[id]
	}
	carries := func(held, uploaded *Node) bool {
		if !carryable(held, uploaded) {
			return false
		}
		if ref.sameClass(held, uploaded) {
			return true
		}
		own, other := &Node{Type: held.Type, Attrs: held.Attrs}, &Node{Type: uploaded.Type, Attrs: uploaded.Attrs}
		own.ClearListSpread()
		other.ClearListSpread()
		return isUntypedContainer(held.Type) && held.Type == uploaded.Type && attrsEqualButBlockID(own.Attrs, other.Attrs)
	}

	for _, uploaded := range ref.nextBlocks {
		if id, names := written[ref.path[uploaded]]; names && idAt(uploaded) != id {
			fail("written ids", "uploaded %s names %q and ends with %q", describe(uploaded), id, idAt(uploaded))
		}
	}

	var oracleWant map[string]string
	input, oracleFits := oracleIDInput(c.liveMarkdown, upload, got.live, got.next)
	if oracleFits {
		want, failure := oracleIDExpected(input, got.parts)
		if failure != "" {
			fail("ids of the readings", "%s", failure)
			oracleFits = false
		}
		oracleWant = want
	}
	expected := ref.expectedIDs(got.pairs)
	carriedGot := 0
	for _, uploaded := range ref.nextBlocks {
		path, id := ref.path[uploaded], idAt(uploaded)
		if _, names := written[path]; names {
			continue
		}
		if liveByID[id] != nil {
			carriedGot++
		}
		switch {
		case expected[path] != "" && id != expected[path]:
			fail("carried ids", "uploaded %s holds %q, the settled pairs carry live %s's %q to it", describe(uploaded), id, ref.path[liveByID[expected[path]]], expected[path])
		case expected[path] == "" && liveByID[id] != nil:
			fail("carried ids", "uploaded %s holds live %s's id %q, the settled pairs give it a fresh one", describe(uploaded), describe(liveByID[id]), id)
		}
	}
	if oracleFits && carriedGot != len(oracleWant) {
		fail("carried count", "the parse carries %d live ids, the independent readings %d", carriedGot, len(oracleWant))
	}

	carriedTo := map[string]string{}
	for _, uploaded := range ref.nextBlocks {
		id := idAt(uploaded)
		held := liveByID[id]
		if held == nil || written[ref.path[uploaded]] == id {
			continue
		}
		if other, twice := carriedTo[ref.path[held]]; twice {
			fail("id twice", "live %s gave its id %q to uploaded %s and %s", describe(held), id, other, ref.path[uploaded])
		}
		carriedTo[ref.path[held]] = ref.path[uploaded]
		if !carries(held, uploaded) {
			fail("id onto other content", "uploaded %s took live %s's id %q", describe(uploaded), describe(held), id)
		}
	}

	for _, uploaded := range ref.nextBlocks {
		x, keyed := ref.idKey[uploaded]
		if !keyed {
			continue
		}
		if idAt(uploaded) != x {
			fail("id keys", "uploaded %s, keyed by id %q, ends with %q", describe(uploaded), x, idAt(uploaded))
		}
		held := ref.partner[uploaded]
		liveKids, nextKids := blockChildren(held), blockChildren(uploaded)
		if len(liveKids) != len(nextKids) || slices.ContainsFunc(liveKids, func(kid *Node) bool {
			return !ref.sameKey(kid, nextKids[ref.index[kid]])
		}) {
			continue
		}
		for index, kid := range liveKids {
			if carryable(kid, nextKids[index]) && !got.undecided[kid] && idAt(nextKids[index]) != kid.ID() {
				fail("id keys", "unchanged child %s of id %q holds %q, want live %s's %q", describe(nextKids[index]), x, idAt(nextKids[index]), ref.path[kid], kid.ID())
			}
		}
	}

	for _, held := range ref.liveBlocks {
		if uploaded := ref.partner[held]; uploaded != nil && carryable(held, uploaded) && idAt(uploaded) != held.ID() {
			fail("unique keys", "live %s, unique, gave uploaded %s the id %q, want %q", describe(held), describe(uploaded), idAt(uploaded), held.ID())
		}
	}

	if !got.fellBack {
		floor, kept := map[int]int{}, map[int]int{}
		for held, uploaded := range inOrder {
			if ref.sameClass(held, uploaded) && carryable(held, uploaded) {
				floor[got.classes[held]]++
			}
		}
		for livePath, nextPath := range carriedTo {
			if held, uploaded := ref.liveAt[livePath], ref.nextAt[nextPath]; ref.sameClass(held, uploaded) {
				kept[got.classes[held]]++
			}
		}
		for _, class := range slices.Sorted(maps.Keys(floor)) {
			if kept[class] < floor[class] {
				fail("in-order floor", "%d uploaded blocks of class %d keep a live id of it, where an alignment in order keeps %d of its pairs unchanged", kept[class], class, floor[class])
			}
		}
	}

	whole := !alignGenUnwritten(c.live)
	if edits == nil && whole {
		for _, held := range ref.liveBlocks {
			if block := resultAt[ref.path[held]]; !got.undecided[held] && (block == nil || block.ID() != held.ID()) {
				fail("same document", "live %s does not keep its id %q", describe(held), held.ID())
			}
		}
	}
	if len(edits) == 1 && edits[0].kind == "insertCopy" && whole {
		if budget == alignBudget {
			c.tally["uploads held to the insert rule"]++
		}
		kept := map[string]bool{}
		for _, block := range resultAt {
			kept[block.ID()] = true
		}
		for _, held := range ref.liveBlocks {
			if !kept[held.ID()] && !got.undecided[held] {
				fail("insert", "live %s lost its id %q", describe(held), held.ID())
			}
		}
	}

	livePaths := blockPaths(c.live)
	liveAt := make(map[string]*Node, len(livePaths))
	gotStands, pairStands := map[string]string{}, map[string]string{}
	for held, path := range livePaths {
		liveAt[path] = held
	}
	for held, stand := range stands {
		gotStands[livePaths[held]] = resultPaths[stand]
	}
	for held, paired := range got.pairs {
		if paired.standsIn {
			pairStands[ref.path[held]] = ref.path[paired.next]
		}
	}
	if !maps.Equal(gotStands, pairStands) {
		fail("stand-ins", "the parse's stand-ins %s are not the settled pairs' %s", standInPaths(gotStands), standInPaths(pairStands))
	}
	asked := func(livePath, nextPath string) bool { return liveAt[livePath] != nil && resultAt[nextPath] != nil }
	exempt := func(livePath string) bool { return got.unread[ref.liveAt[livePath]] }
	if failure, fits := oracleStands(c.liveMarkdown, upload, gotStands, asked, exempt); fits {
		c.tally["uploads whose stand-ins the oracle read at "+fmt.Sprint(budget == alignBudget)]++
		if failure != "" {
			fail("readings", "%s", failure)
		}
	}
	if oracleFits {
		if failure := oracleIDMismatch(carriedTo, oracleWant); failure != "" {
			fail("ids of the readings", "%s", failure)
		}
	}
	for held, paired := range got.pairs {
		if paired.carry != nil && carryable(held, paired.carry) && idAt(paired.carry) != held.ID() {
			fail("pair ids", "live %s pairs as %s, which holds %q, want %q", describe(held), describePair(paired, true), idAt(paired.carry), held.ID())
		}
	}
}

func (c alignGenCheck) classes(ref *alignRef, got *alignedUpload, fail func(check, format string, args ...any)) {
	sameCode := func(a, b *Node) bool { return got.classes[a] != 0 && got.classes[a] == got.classes[b] }
	blocks := slices.Concat(ref.liveBlocks, ref.nextBlocks)
	for index, a := range blocks {
		for _, b := range blocks[index+1:] {
			if want := ref.sameClass(a, b); sameCode(a, b) != want {
				fail("classes", "blocks %s and %s: the code's classes say %t, the reference's %t", ref.path[a], ref.path[b], !want, want)
				return
			}
		}
	}
	var liveInline, nextInline []*Node
	for _, side := range []struct {
		blocks []*Node
		into   *[]*Node
	}{{ref.liveBlocks, &liveInline}, {ref.nextBlocks, &nextInline}} {
		for _, block := range side.blocks {
			for _, child := range block.Children {
				if isInlineNodeType(child.Type) {
					*side.into = append(*side.into, child)
				}
			}
		}
	}
	for _, held := range liveInline {
		for _, uploaded := range nextInline {
			if want := ref.sameClass(held, uploaded); sameCode(held, uploaded) != want {
				fail("classes", "inline %s %q and %s %q: the code's classes say %t, the reference's %t", held.Type, held.Text, uploaded.Type, uploaded.Text, !want, want)
				return
			}
		}
	}
	for _, held := range ref.liveBlocks {
		for _, uploaded := range ref.nextBlocks {
			same, unchanged := ref.sameClass(held, uploaded), unchangedNode(uploaded, held)
			if same == unchanged || unchanged && alignGenOnlyLiveIDTerms(ref, held, uploaded) {
				continue
			}
			fail("classes and unchangedNode", "live %s and uploaded %s: one class %t, unchangedNode %t", ref.path[held], ref.path[uploaded], same, unchanged)
			return
		}
	}
}

func alignGenOnlyLiveIDTerms(ref *alignRef, live, next *Node) bool {
	if !equalNode(next, live, func(a, b *Node) bool { return unchangedAttrs(a, b, false) }) {
		return false
	}
	differs := false
	var walk func(held, uploaded *Node) bool
	walk = func(held, uploaded *Node) bool {
		if ref.term[held] != ref.term[uploaded] {
			if ref.term[held] == "" || ref.term[uploaded] != "" {
				return false
			}
			differs = true
		}
		for index := range held.Children {
			if !walk(held.Children[index], uploaded.Children[index]) {
				return false
			}
		}
		return true
	}
	return walk(live, next) && differs
}
