//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func oracleIDInput(liveText, uploadText string, live, next *Node) (*readingIDChoiceInput, bool) {
	return readUploadOracle(liveText, uploadText).idInput(live, next)
}

func (o *uploadOracle) idInput(live, next *Node) (*readingIDChoiceInput, bool) {
	if o == nil {
		return nil, false
	}
	liveTree, nextTree := o.live, o.next
	input := &readingIDChoiceInput{live: live, next: next, liveTree: liveTree, nextTree: nextTree, strict: o.sets.strict}
	original := func(root *Node, tree *oracleTree) ([]*Node, bool) {
		paths := blockPaths(root)
		byPath := map[string]*Node{}
		for node, path := range paths {
			byPath[path] = node
		}
		if len(paths) != len(tree.nodes) {
			return nil, false
		}
		nodes := make([]*Node, len(tree.nodes))
		for i, path := range tree.paths {
			nodes[i] = byPath[path]
			if nodes[i] == nil || nodes[i].Type != tree.nodes[i].Type {
				return nil, false
			}
		}
		return nodes, true
	}
	var liveFits, nextFits bool
	input.liveNodes, liveFits = original(live, liveTree)
	input.nextNodes, nextFits = original(next, nextTree)
	if !liveFits || !nextFits {
		return nil, false
	}
	input.livePrevious, input.nextPrevious = readingIDPrevious(liveTree), readingIDPrevious(nextTree)
	ref := newAlignRef(live, next, writtenBlockIDs(next))
	input.sameWhole = ref.sameClass
	input.whole, input.carries = make([][]bool, len(input.liveNodes)), make([][]bool, len(input.liveNodes))
	for i, held := range input.liveNodes {
		input.whole[i], input.carries[i] = make([]bool, len(input.nextNodes)), make([]bool, len(input.nextNodes))
		for j, uploaded := range input.nextNodes {
			input.whole[i][j] = ref.sameClass(held, uploaded)
			input.carries[i][j] = input.whole[i][j] || readingIDSameContainer(held, uploaded)
		}
	}
	return input, true
}

func oracleIDExpected(input *readingIDChoiceInput, parts []alignedPart) (map[string]string, string) {
	liveIndex, nextIndex := map[*Node]int{}, map[*Node]int{}
	for i, node := range input.liveNodes {
		liveIndex[node] = i
	}
	for j, node := range input.nextNodes {
		nextIndex[node] = j
	}
	match := make([]int, len(input.liveNodes))
	for i := range match {
		match[i] = -1
	}
	forced := map[int]bool{}
	fixed := make([]bool, len(match))
	for i := range fixed {
		_, fixed[i] = oracleAgreed(input.strict, i)
	}
	var forcedNodes [][2]*Node
	for _, pair := range oracleForced(input.liveTree, input.nextTree) {
		match[pair[0]], forced[pair[0]] = pair[1], true
		forcedNodes = append(forcedNodes, [2]*Node{input.liveNodes[pair[0]], input.nextNodes[pair[1]]})
	}
	allowed := map[*Node]bool{}
	owned := map[*Node]bool{}
	for _, part := range parts {
		residual := map[*Node]bool{}
		for _, node := range part.residualLive {
			residual[node] = true
		}
		judged := make([]bool, len(match))
		targets := map[int]bool{}
		for _, node := range part.next {
			j, known := nextIndex[node]
			if !known {
				return nil, fmt.Sprintf("part %d owns an uploaded node outside the original tree", part.id)
			}
			targets[j] = true
		}
		for _, node := range part.live {
			i, known := liveIndex[node]
			if !known || owned[node] {
				return nil, fmt.Sprintf("part %d has unknown or duplicate original live ownership", part.id)
			}
			owned[node] = true
			if !part.strictComplete && residual[node] {
				allowed[node] = true
				continue
			}
			judged[i] = true
			if !part.strictComplete {
				j, agreed := oracleAgreed(input.strict, i)
				if !agreed || j < 0 {
					return nil, fmt.Sprintf("part %d calls live %s a completed certified suffix but strict readings do not agree", part.id, input.liveTree.paths[i])
				}
			}
		}
		for _, reading := range input.strict {
			for i, yes := range judged {
				if !yes {
					continue
				}
				j := reading.match[i]
				if j >= 0 && !targets[j] {
					return nil, fmt.Sprintf("part %d is not independent: strict live %s reaches uploaded %s outside its original free ownership", part.id, input.liveTree.paths[i], input.nextTree.paths[j])
				}
			}
			for i, j := range reading.match {
				before := input.livePrevious[i]
				if j < 0 || before < 0 || judged[i] == judged[before] {
					continue
				}
				prior := input.nextPrevious[j]
				if !fixed[i] && !fixed[before] && prior >= 0 && reading.match[before] == prior {
					return nil, fmt.Sprintf("part %d has unresolved adjacency across live %s/%s", part.id, input.liveTree.paths[before], input.liveTree.paths[i])
				}
			}
		}
		chosen := input.chooseWithin(judged, false, false)
		for i, yes := range judged {
			if yes {
				match[i] = chosen.match[i]
			}
		}
	}
	for i, node := range input.liveNodes {
		if !forced[i] && !owned[node] {
			return nil, fmt.Sprintf("live %s has neither original free ownership nor an independently forced pair", input.liveTree.paths[i])
		}
	}
	chosen := oracleReading{match: match}
	want := input.expected(chosen)
	reservedLive, reservedNext := map[*Node]bool{}, map[*Node]bool{}
	contextNext := map[*Node]*Node{}
	for i, j := range match {
		if j >= 0 {
			reservedLive[input.liveNodes[i]], reservedNext[input.nextNodes[j]] = true, true
			contextNext[input.liveNodes[i]] = input.nextNodes[j]
		}
	}
	for path, target := range want {
		i, j := input.liveTree.byPath[path], input.nextTree.byPath[target]
		reservedLive[input.liveNodes[i]], reservedNext[input.nextNodes[j]] = true, true
		if contextNext[input.liveNodes[i]] == nil {
			contextNext[input.liveNodes[i]] = input.nextNodes[j]
		}
	}
	var contexts [][2]*Node
	for _, node := range input.liveNodes {
		if next := contextNext[node]; next != nil && len(blockChildren(node)) > 0 {
			contexts = append(contexts, [2]*Node{node, next})
		}
	}
	for held, uploaded := range oracleFallbackCarryFrom(input.live, input.next, allowed, reservedLive, reservedNext, contexts, forcedNodes) {
		want[input.liveTree.paths[liveIndex[held]]] = input.nextTree.paths[nextIndex[uploaded]]
	}
	return want, ""
}

func oracleIDMismatch(got, want map[string]string) string {
	var failures []string
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if target, present := got[path]; !present {
			failures = append(failures, fmt.Sprintf("missing live %s -> %s", path, want[path]))
		} else if target != want[path] {
			failures = append(failures, fmt.Sprintf("wrong-copy live %s -> %s, want %s", path, target, want[path]))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(got)) {
		if _, expected := want[path]; !expected {
			failures = append(failures, fmt.Sprintf("extra live %s -> %s", path, got[path]))
		}
	}
	return strings.Join(failures, "; ")
}

func TestPhaseIDOracleFallbackDiffersFromStrictBest(t *testing.T) {
	t.Parallel()
	test := readingIDChoiceCase{name: "original paragraph ends", live: "A\n\nS\n\nS\n", upload: "S\n\nS\n\nA\n"}
	input, reason := readingIDChoiceRead(t, test)
	if reason != "" {
		t.Fatal(reason)
	}
	got := alignForTest(input.live, input.next, nil, 0)
	want, failure := oracleIDExpected(input, got.parts)
	literal := map[string]string{"0": "2", "1": "1"}
	if failure != "" || !maps.Equal(want, literal) {
		t.Fatalf("independent fallback %v (%s), want %v", want, failure, literal)
	}
	if failure := oracleIDMismatch(input.actual(t, got.pairs), want); failure != "" {
		t.Fatal(failure)
	}
	strict := input.expected(input.choose(false, false))
	if failure := oracleIDMismatch(strict, want); failure == "" {
		t.Fatal("strict-best substitution escaped the fallback exact-map check")
	}
	for _, plant := range []map[string]string{
		{"0": "2"},
		{"0": "2", "1": "0"},
		{"0": "2", "1": "1", "2": "0"},
	} {
		if oracleIDMismatch(plant, want) == "" {
			t.Fatalf("fallback plant escaped: %v", plant)
		}
	}
}

func TestPhaseIDOracleKeepsCompletedTiesBesideFallbackAndDegradation(t *testing.T) {
	t.Parallel()
	test := readingIDChoiceCase{live: "x\n\nx\n\nEnd.\n\n***\n\n***\n", upload: "x\n\ny\n\nx\n\nx\n\nEnd.\n\n***\n"}
	input, reason := readingIDChoiceRead(t, test)
	if reason != "" {
		t.Fatal(reason)
	}
	completed := alignedPart{id: 1, strictComplete: true, live: input.liveNodes[:2], next: input.nextNodes[:4]}
	fallback := alignedPart{id: 2, live: input.liveNodes[3:], next: input.nextNodes[5:], residualLive: input.liveNodes[3:], residualNext: input.nextNodes[5:]}
	for _, degraded := range []bool{false, true} {
		completed.degraded = degraded
		want, failure := oracleIDExpected(input, []alignedPart{completed, fallback})
		if failure != "" {
			t.Fatal(failure)
		}
		if want["0"] != "2" || want["1"] != "3" {
			t.Fatalf("completed strict tie changed beside fallback/degradation=%t: %v", degraded, want)
		}
		plant := maps.Clone(want)
		plant["0"], plant["1"] = "0", "2"
		if oracleIDMismatch(plant, want) == "" {
			t.Fatalf("wrong completed adjacency escaped with degradation=%t", degraded)
		}
	}
}

func TestPhaseIDOracleRetainsOriginalDrawnFallbackTrees(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{23, 52, 59, 71, 75} {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439)), budget: 4 + int(seed%37), capped: alignGenCapped{places: 3, rows: 2}}
			drawn := g.document()
			if seed%4 == 3 {
				drawn = g.cappedDocument()
			}
			tree, err := Parse(drawn)
			if err != nil {
				t.Fatal(err)
			}
			g.decorate(tree)
			g.objects(tree)
			_, _, live := writeLiveDocument(t, tree)
			rendered, err := Render(live)
			if err != nil {
				t.Fatal(err)
			}
			check := alignGenCheck{t: t, seed: seed, live: live, liveMarkdown: rendered, tally: map[string]int{}}
			check.upload(rendered, nil, live, alignGenOrigins(live, live))
			edited := cloneNode(live)
			origins := alignGenOrigins(live, edited)
			var edits []alignGenEdit
			if seed%4 == 3 {
				edits = g.cappedEdit(edited)
			} else {
				edits = g.edit(edited)
			}
			rendered, err = Render(edited)
			if err != nil {
				t.Fatal(err)
			}
			check.upload(alignGenUnnamed.ReplaceAllString(rendered, ""), edits, edited, origins)
		})
	}
}
