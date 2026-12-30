package docs

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	onePersonSeeds = 40
	onePersonSteps = 4
)

func TestOnePersonsEditsLeaveTheCommentOnItsOwnWords(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for seed := range uint64(onePersonSeeds) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			chosen := rand.New(rand.NewPCG(seed, 1))
			d := newOnePlaceDocument(t, service, onePlaceText, "blue sky", onePlaceOpenComment)
			comment := d.anchors[0]
			var steps []string
			for range onePersonSteps {
				d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
					steps = append(steps, onePersonStep(chosen, tree, comment))
				})
			}
			before := liveTree(t, service, d.artifactID)
			d.settle(t)
			after, row := persistedProofTree(t, service.store, d.artifactID), d.row(t, comment)
			if fault := onePersonFault(comment, before, after, row); fault != "" {
				t.Errorf("seed %d: %s\nthe steps:\n\t%s\nbefore the settlement:\n\t%s\nafter it:\n\t%s\nthe row:\n\t%s", seed, fault,
					strings.Join(steps, "\n\t"), drawPlaces(before, comment.mark, comment.id), drawPlaces(after, comment.mark, comment.id), row.raw)
			}
		})
	}
}

func onePersonStep(chosen *rand.Rand, tree *pmdoc.Node, comment onePlaceAnchor) string {
	type marked struct {
		block *pmdoc.Node
		run   int
	}
	var own []marked
	var splittable []int
	for index, block := range tree.Children {
		if len(pmdoc.TextContent(block)) > 1 {
			splittable = append(splittable, index)
		}
		for run, node := range block.Children {
			if carriesOnePlaceMark(node, comment.mark, comment.id) {
				own = append(own, marked{block, run})
			}
		}
	}
	take := func() []*pmdoc.Node {
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		from := chosen.IntN(len(run.Text))
		to := from + 1 + chosen.IntN(len(run.Text)-from)
		before, rest := splitRuns([]*pmdoc.Node{run}, from)
		taken, after := splitRuns(rest, to-from)
		at.block.Children = slices.Concat(at.block.Children[:at.run], before, after, at.block.Children[at.run+1:])
		return taken
	}
	paste := func(block *pmdoc.Node, runs []*pmdoc.Node) int {
		at := chosen.IntN(len(pmdoc.TextContent(block)) + 1)
		left, right := splitRuns(block.Children, at)
		block.Children = slices.Concat(left, runs, right)
		return at
	}
	switch chosen.IntN(6) {
	case 0:
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		letter := chosen.IntN(len(run.Text))
		run.Text = run.Text[:letter] + "x" + run.Text[letter+1:]
		return fmt.Sprintf("changed the letter %d of the own words, now %q", letter, run.Text)
	case 1:
		at := own[chosen.IntN(len(own))]
		run := at.block.Children[at.run]
		run.Text += "!"
		return fmt.Sprintf("typed at the end of the own words, now %q", run.Text)
	case 2:
		index := splittable[chosen.IntN(len(splittable))]
		block := tree.Children[index]
		at := 1 + chosen.IntN(len(pmdoc.TextContent(block))-1)
		first, later := splitRuns(block.Children, at)
		added := &pmdoc.Node{Type: block.Type, Attrs: block.Attrs, Children: later}
		added.SetID(pmdoc.MintBlockID())
		block.Children = first
		tree.Children = slices.Insert(tree.Children, index+1, added)
		return fmt.Sprintf("pressed Enter at %d in block %d", at, index)
	case 3:
		taken := take()
		index := chosen.IntN(len(tree.Children))
		at := paste(tree.Children[index], taken)
		return fmt.Sprintf("cut %q and pasted it at %d in block %d", taken[0].Text, at, index)
	case 4:
		taken := take()
		added := &pmdoc.Node{Type: "paragraph", Children: taken}
		added.SetID(pmdoc.MintBlockID())
		index := chosen.IntN(len(tree.Children) + 1)
		tree.Children = slices.Insert(tree.Children, index, added)
		return fmt.Sprintf("cut %q and pasted it as block %d", taken[0].Text, index)
	default:
		index := chosen.IntN(len(tree.Children))
		at := paste(tree.Children[index], []*pmdoc.Node{{Type: "text", Text: " and "}})
		return fmt.Sprintf("pasted unmarked words at %d in block %d", at, index)
	}
}

type onePersonRun struct {
	blocks []int
	text   string
}

func onePersonRuns(tree *pmdoc.Node, comment onePlaceAnchor) []onePersonRun {
	var runs []onePersonRun
	open := false
	for index, block := range onePlaceTextblocks(tree) {
		for _, node := range block.Children {
			if !carriesOnePlaceMark(node, comment.mark, comment.id) {
				open = false
				continue
			}
			if !open {
				runs, open = append(runs, onePersonRun{}), true
			}
			run := &runs[len(runs)-1]
			if !slices.Contains(run.blocks, index) {
				run.blocks = append(run.blocks, index)
				run.text += " "
			}
			run.text += node.Text
		}
	}
	return runs
}

func onePersonFault(comment onePlaceAnchor, before, after *pmdoc.Node, row onePlaceStoredRow) string {
	own, left := onePersonRuns(before, comment), onePersonRuns(after, comment)
	ownMarks, leftMarks := onePersonMarks(before, comment), onePersonMarks(after, comment)
	if drawPlaces(before, "", "") != drawPlaces(after, "", "") {
		return "the settlement changed the text"
	}
	for at := range leftMarks {
		if leftMarks[at] && !ownMarks[at] {
			return "the settlement marked words that are not the comment's own"
		}
	}
	holdsQuote := slices.ContainsFunc(own, func(run onePersonRun) bool {
		return strings.Contains(withoutSpace(run.text), withoutSpace(comment.quote))
	})
	named := namedBlock(before, comment.block)
	ownInNamed := slices.ContainsFunc(own, func(run onePersonRun) bool {
		return slices.ContainsFunc(run.blocks, func(block int) bool { return named == fmt.Sprintf("block %d", block) })
	})
	if len(left) == 0 {
		switch {
		case !row.orphaned:
			return "the comment has no mark and is no orphan"
		case row.quote != comment.quote:
			return fmt.Sprintf("the orphan's quote is %q, want %q", row.quote, comment.quote)
		case len(own) == 1 && (len(own[0].blocks) == 1 || !holdsQuote):
			return "the comment is an orphan, though its words stood in one place"
		case !holdsQuote && ownInNamed:
			return "the comment is an orphan, though no place held its quote and its named block held its words"
		}
		return ""
	}
	if row.orphaned {
		return "the comment is an orphan and still has a mark"
	}
	var blocks []int
	for _, run := range left {
		blocks = append(blocks, run.blocks...)
	}
	blocks = slices.Compact(blocks)
	if len(blocks) > 1 {
		if len(left) > 1 {
			return "the comment stands on several places"
		}
		if withoutSpace(row.quote) != withoutSpace(left[0].text) {
			return fmt.Sprintf("the quote is %q, want the marked words %q", row.quote, left[0].text)
		}
		return ""
	}
	if block, want := namedBlock(after, row.block), fmt.Sprintf("block %d", blocks[0]); block != want {
		return fmt.Sprintf("the row names %s, and the comment stands in %s", block, want)
	}
	drawn := strings.Split(drawPlaces(after, comment.mark, comment.id), " | ")[blocks[0]]
	quote := drawn[strings.Index(drawn, "[")+1 : strings.LastIndex(drawn, "]")]
	quote = strings.NewReplacer("[", "", "]", "").Replace(quote)
	if row.quote != quote {
		return fmt.Sprintf("the quote is %q, want %q", row.quote, quote)
	}
	return ""
}

func onePersonMarks(tree *pmdoc.Node, comment onePlaceAnchor) []bool {
	var marks []bool
	for _, block := range onePlaceTextblocks(tree) {
		for _, run := range block.Children {
			marks = append(marks, slices.Repeat([]bool{carriesOnePlaceMark(run, comment.mark, comment.id)}, len(run.Text))...)
		}
	}
	return marks
}
