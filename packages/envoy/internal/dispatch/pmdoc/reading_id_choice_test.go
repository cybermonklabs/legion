//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type readingIDChoiceInput struct {
	live, next         *Node
	liveTree, nextTree *oracleTree
	strict             []oracleReading
	liveNodes          []*Node
	nextNodes          []*Node
	livePrevious       []int
	nextPrevious       []int
	whole, carries     [][]bool
	sameWhole          func(a, b *Node) bool
}

type readingIDChoiceCase struct {
	name             string
	live, upload     *Node
	outside          []string
	decorate         func(live, next []*Node)
	want             map[string]string
	adjacencyControl bool
	leastControl     bool
}

func readingIDChoiceRead(t *testing.T, test readingIDChoiceCase) (*readingIDChoiceInput, string) {
	t.Helper()
	live, next := cloneNode(test.live), cloneNode(test.upload)
	EnsureBlockIDs(live)
	livePaths := blockPaths(live)
	for block := range livePaths {
		if IsTypedBlock(block.Type) {
			return nil, "typed blocks outside the oracle domain"
		}
	}
	nextPaths := blockPaths(next)
	for block := range nextPaths {
		if IsTypedBlock(block.Type) {
			return nil, "typed blocks outside the oracle domain"
		}
	}
	liveTree, nextTree, sets, fits := oracleReadTrees(test.live, test.upload)
	if !fits {
		return nil, "oracle enumeration exceeds its step limit"
	}
	input := &readingIDChoiceInput{live: live, next: next, liveTree: liveTree, nextTree: nextTree, strict: sets.strict}
	input.livePrevious, input.nextPrevious = readingIDPrevious(liveTree), readingIDPrevious(nextTree)
	at := func(paths map[*Node]string, order []string) []*Node {
		byPath := make(map[string]*Node, len(paths))
		for node, path := range paths {
			byPath[path] = node
		}
		nodes := make([]*Node, len(order))
		for i, path := range order {
			nodes[i] = byPath[path]
			if nodes[i] == nil {
				t.Fatalf("the tree has no oracle block at %s", path)
			}
		}
		if len(nodes) != len(paths) {
			t.Fatalf("the oracle has %d blocks, the tree %d", len(nodes), len(paths))
		}
		return nodes
	}
	input.liveNodes = at(livePaths, liveTree.paths)
	input.nextNodes = at(nextPaths, nextTree.paths)
	for i, node := range input.liveNodes {
		node.Attrs.BlockID = Some(fmt.Sprintf("reading-id-%d", i))
		if slices.Contains(test.outside, liveTree.paths[i]) {
			node.Attrs.carried = carriedAttrs{"outside": "a browser's value"}
		}
	}
	if test.decorate != nil {
		test.decorate(input.liveNodes, input.nextNodes)
	}
	input.whole, input.carries = make([][]bool, len(input.liveNodes)), make([][]bool, len(input.liveNodes))
	for i, held := range input.liveNodes {
		input.whole[i], input.carries[i] = make([]bool, len(input.nextNodes)), make([]bool, len(input.nextNodes))
		for j, uploaded := range input.nextNodes {
			input.whole[i][j] = readingIDSameWhole(held, uploaded)
			input.carries[i][j] = input.whole[i][j] || readingIDSameContainer(held, uploaded)
		}
	}
	return input, ""
}

func readingIDSameWhole(a, b *Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Type != b.Type || a.Text != b.Text || len(a.Marks) != len(b.Marks) || len(a.Children) != len(b.Children) {
		return false
	}
	if !readingIDEqualValue(readingIDAttrs(a, false), readingIDAttrs(b, false)) {
		return false
	}
	for i := range a.Marks {
		if !readingIDEqualValue(a.Marks[i], b.Marks[i]) {
			return false
		}
	}
	for i := range a.Children {
		if !readingIDSameWhole(a.Children[i], b.Children[i]) {
			return false
		}
	}
	return true
}

func readingIDSameContainer(a, b *Node) bool {
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return attrsEqualButBlockID(readingIDAttrs(a, true), readingIDAttrs(b, true))
	default:
		return false
	}
}

func readingIDAttrs(node *Node, own bool) Attrs {
	attrs := node.Attrs
	attrs.BlockID = Attr[string]{}
	ignoreSpread := own && (node.Type == "bullet_list" || node.Type == "ordered_list" || node.Type == "list_item")
	if ignoreSpread {
		switch core := attrs.Core.(type) {
		case BulletListAttrs:
			core.Spread = Attr[bool]{}
			attrs.Core = core
		case OrderedListAttrs:
			core.Spread = Attr[bool]{}
			attrs.Core = core
		case ListItemAttrs:
			core.Spread = Attr[bool]{}
			attrs.Core = core
		}
	}
	attrs.carried = nil
	for name, value := range node.Attrs.carried {
		if value != nil && (!ignoreSpread || name != "spread") {
			if attrs.carried == nil {
				attrs.carried = carriedAttrs{}
			}
			attrs.carried[name] = value
		}
	}
	return attrs
}

func readingIDEqualValue(a, b any) bool {
	var left, right strings.Builder
	oracleValue(&left, reflect.ValueOf(a))
	oracleValue(&right, reflect.ValueOf(b))
	return left.String() == right.String()
}

type readingIDChoiceRank struct {
	carried, adjacent int
}

func readingIDPrevious(tree *oracleTree) []int {
	previous := make([]int, len(tree.nodes))
	last := map[int]int{}
	for i, parent := range tree.parent {
		previous[i] = -1
		if before, seen := last[parent]; seen {
			previous[i] = before
		}
		last[parent] = i
	}
	return previous
}

func (input *readingIDChoiceInput) rank(reading oracleReading) readingIDChoiceRank {
	return input.rankWithin(reading, nil)
}

func (input *readingIDChoiceInput) rankWithin(reading oracleReading, judged []bool) readingIDChoiceRank {
	var rank readingIDChoiceRank
	for i, j := range reading.match {
		if j < 0 {
			continue
		}
		if (judged == nil || judged[i]) && input.carries[i][j] {
			rank.carried++
		}
		before, prior := input.livePrevious[i], input.nextPrevious[j]
		if before >= 0 && prior >= 0 && reading.match[before] == prior &&
			(judged == nil || judged[i] || judged[before]) {
			rank.adjacent++
		}
	}
	return rank
}

func (input *readingIDChoiceInput) choose(omitAdjacency, reverseLeast bool) oracleReading {
	return input.chooseWithin(nil, omitAdjacency, reverseLeast)
}

func (input *readingIDChoiceInput) chooseWithin(judged []bool, omitAdjacency, reverseLeast bool) oracleReading {
	best := input.strict[0]
	bestRank := input.rankWithin(best, judged)
	partner := func(j int) int {
		if j < 0 {
			return len(input.nextNodes)
		}
		return j
	}
	for _, reading := range input.strict[1:] {
		rank := input.rankWithin(reading, judged)
		order := rank.carried - bestRank.carried
		if order == 0 && !omitAdjacency {
			order = rank.adjacent - bestRank.adjacent
		}
		if order == 0 {
			for i, j := range reading.match {
				if judged != nil && !judged[i] {
					continue
				}
				if a, b := partner(j), partner(best.match[i]); a != b {
					order = b - a
					if reverseLeast {
						order = -order
					}
					break
				}
			}
		}
		if order > 0 {
			best, bestRank = reading, rank
		}
	}
	return best
}

func (input *readingIDChoiceInput) expected(reading oracleReading) map[string]string {
	sameWhole := input.sameWhole
	if sameWhole == nil {
		sameWhole = readingIDSameWhole
	}
	unique, reserved := map[int]int{}, map[int]bool{}
	for i, held := range input.liveNodes {
		liveCount, nextCount, copyAt := 0, 0, -1
		for _, other := range input.liveNodes {
			if sameWhole(held, other) {
				liveCount++
			}
		}
		for j := range input.nextNodes {
			if input.whole[i][j] {
				nextCount++
				copyAt = j
			}
		}
		if liveCount == 1 && nextCount == 1 {
			unique[i], reserved[copyAt] = copyAt, true
		}
	}
	pairs := map[string]string{}
	for i, j := range reading.match {
		if _, overrides := unique[i]; overrides || j < 0 || reserved[j] || !input.carries[i][j] {
			continue
		}
		pairs[input.liveTree.paths[i]] = input.nextTree.paths[j]
	}
	for i, j := range unique {
		pairs[input.liveTree.paths[i]] = input.nextTree.paths[j]
	}
	return pairs
}

func (input *readingIDChoiceInput) actual(t *testing.T, pairs map[*Node]alignedPair) map[string]string {
	t.Helper()
	livePaths, nextPaths := map[*Node]string{}, map[*Node]string{}
	for i, node := range input.liveNodes {
		livePaths[node] = input.liveTree.paths[i]
	}
	for j, node := range input.nextNodes {
		nextPaths[node] = input.nextTree.paths[j]
	}
	ids, targets := map[string]string{}, map[*Node]string{}
	for held, pair := range pairs {
		if pair.carry == nil {
			continue
		}
		path, known := livePaths[held]
		if !known {
			t.Fatal("an alignment carry names a live node outside the fixture")
		}
		if _, known := nextPaths[pair.carry]; !known {
			t.Fatalf("live %s carries to a node outside the uploaded fixture", path)
		}
		if previous, twice := ids[held.ID()]; twice {
			t.Fatalf("live id %q carries twice, from %s and %s", held.ID(), previous, path)
		}
		if previous, twice := targets[pair.carry]; twice {
			t.Fatalf("live %s and %s both carry to uploaded %s", previous, path, nextPaths[pair.carry])
		}
		ids[held.ID()], targets[pair.carry] = path, path
	}
	actual := map[string]string{}
	for _, held := range input.liveNodes {
		if carry := pairs[held].carry; carry != nil {
			actual[livePaths[held]] = nextPaths[carry]
		}
	}
	return actual
}

func readingIDChoiceCompare(t *testing.T, test readingIDChoiceCase, input *readingIDChoiceInput, path string, pairs map[*Node]alignedPair) {
	t.Helper()
	chosen := input.choose(false, false)
	want, got := input.expected(chosen), input.actual(t, pairs)
	if !maps.Equal(got, want) {
		rank := input.rank(chosen)
		t.Errorf("%s: complete chosen carries %s, want %s; oracle strict readings=%d, primary=(unchanged %d, moves %d, edits %d), tie=(carries %d, adjacency %d), partners=%v\nlive:\n%s\nupload:\n%s",
			path, standInPaths(got), standInPaths(want), len(input.strict), chosen.unchanged, chosen.moves, chosen.edits, rank.carried, rank.adjacent, chosen.match, described(test.live), described(test.upload))
	}
}

func readingIDWholeExact(input *readingIDChoiceInput) (map[*Node]alignedPair, bool) {
	a := newAligner(input.live, input.next, nil, alignBudget)
	r := a.newReadings(input.live, input.next)
	r.exhaustive = true
	r.force()
	r.scope, r.nextScope = make([]int, len(r.live.blocks)), make([]int, len(r.next.blocks))
	part := &readingPart{id: 0}
	for i, j := range r.forced {
		r.chosen[i] = j
		if j < 0 {
			part.live = append(part.live, i)
		}
	}
	for j, i := range r.forcedBy {
		if i < 0 {
			part.next = append(part.next, j)
		}
	}
	if !r.prepareScopes() {
		return nil, false
	}
	if len(part.live) > 0 {
		left := alignBudget
		strict, complete := r.searchWith(part, nil, r.scopeFor(part).candidates, &left)
		if !complete || !strict.found {
			return nil, false
		}
		for at, i := range part.live {
			r.chosen[i] = strict.chosen[at]
		}
	}
	r.apply()
	return a.pairs, true
}

func TestWholeStrictReadingIDChoiceTieFixtures(t *testing.T) {
	t.Parallel()
	for _, test := range []readingIDChoiceCase{
		{
			name: "sorted gap prefers adjacent copies to separated earlier partners",
			live: recordedWithoutIDs(t, "x\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\ny\n\nx\n\nx\n"),
			want: map[string]string{"0": "2", "1": "3"}, adjacencyControl: true,
		},
		{
			name: "sorted gap takes the least of equally adjacent runs",
			live: recordedWithoutIDs(t, "x\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\nx\n\nx\n"),
			want: map[string]string{"0": "0", "1": "1"}, leastControl: true,
		},
		{
			name: "unpaired live blocks sort after every uploaded partner",
			live: recordedWithoutIDs(t, "x\n\nx\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\nx\n"),
			want: map[string]string{"0": "0", "1": "1"}, leastControl: true,
		},
		{
			name: "sorted gap includes adjacency into its forced right boundary",
			live: recordedWithoutIDs(t, "x\n\nx\n\nEnd.\n"), upload: recordedWithoutIDs(t, "x\n\nx\n\n---\n\nx\n\nx\n\nEnd.\n"),
			want: map[string]string{"0": "3", "1": "4", "2": "5"}, adjacencyControl: true,
		},
		{
			name: "partition boundary joins adjacent repeated kinds",
			live: recordedWithoutIDs(t, "***\n\n***\n\nx\n\nx\n"), upload: recordedWithoutIDs(t, "***\n\n***\n\n***\n\nx\n\nx\n"),
			want: map[string]string{"0": "1", "1": "2", "2": "3", "3": "4"}, adjacencyControl: true,
		},
		{
			name: "unchanged item descendants participate in the complete tie",
			live: recordedWithoutIDs(t, "- x\n\n  y\n- x\n\n  y\n"), upload: recordedWithoutIDs(t, "- x\n\n  y\n- z\n\n  y\n- x\n\n  y\n- x\n\n  y\n"),
			want: map[string]string{"0": "0", "0/0": "0/2", "0/0/0": "0/2/0", "0/0/1": "0/2/1", "0/1": "0/3", "0/1/0": "0/3/0", "0/1/1": "0/3/1"}, adjacencyControl: true,
		},
		{
			name: "moves choose adjacency in the complete matching not just its chain",
			live: recordedWithoutIDs(t, "x\n\nU\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\nx\n\nU\n"),
			want: map[string]string{"0": "1", "1": "2", "2": "0"}, adjacencyControl: true,
		},
		{
			name: "moves include adjacency to the forced successor",
			live: recordedWithoutIDs(t, "x\n\nU\n\nx\n"), upload: recordedWithoutIDs(t, "U\n\nx\n\nx\n"),
			want: map[string]string{"0": "2", "1": "0", "2": "1"}, adjacencyControl: true,
		},
		{
			name: "whole content carries outrank an earlier written equal copy",
			live: recordedWithoutIDs(t, "x\n\nx\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\nx\n"), outside: []string{"0"},
			want: map[string]string{"1": "0", "2": "1"},
		},
		{
			name: "unique whole content overrides the strict reading without duplicate carries",
			live: recordedWithoutIDs(t, "x\n\nx\n"), upload: recordedWithoutIDs(t, "x\n\nx\n"),
			decorate: func(live, next []*Node) {
				live[0].Attrs.carried = carriedAttrs{"outside": "first"}
				next[1].Attrs.carried = carriedAttrs{"outside": "first"}
			},
			want: map[string]string{"0": "1", "1": "0"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, reason := readingIDChoiceRead(t, test)
			if reason != "" {
				t.Fatalf("literal tie fixture is not enumerated: %s", reason)
			}
			chosen := input.choose(false, false)
			if want := input.expected(chosen); !maps.Equal(want, test.want) {
				t.Fatalf("oracle choice %s, hand-checked carries %s; partners=%v, tie=%+v\nlive:\n%s\nupload:\n%s", standInPaths(want), standInPaths(test.want), chosen.match, input.rank(chosen), described(test.live), described(test.upload))
			}
			for _, control := range []struct {
				name          string
				enabled       bool
				omit, reverse bool
			}{
				{"adjacency dropped", test.adjacencyControl, true, false},
				{"least reversed", test.leastControl, false, true},
			} {
				if control.enabled && maps.Equal(input.expected(input.choose(control.omit, control.reverse)), test.want) {
					t.Errorf("the fixture does not distinguish the %s mutation", control.name)
				}
			}
			got := alignForTest(input.live, input.next, nil, alignBudget)
			if got.fellBack {
				t.Fatalf("literal fixture has an incomplete strict alignment; charged %d", got.charged)
			}
			readingIDChoiceCompare(t, test, input, "automatic paths", got.pairs)
			exact, complete := readingIDWholeExact(input)
			if !complete {
				t.Fatal("the whole strict exact search did not complete on the literal fixture")
			}
			readingIDChoiceCompare(t, test, input, "whole strict exact search", exact)
		})
	}
}

func TestWholeStrictReadingIDChoiceOnDecidedRowsAndDrawnTrees(t *testing.T) {
	t.Parallel()
	counts := map[string]int{
		"typed blocks outside the oracle domain":                 0,
		"oracle enumeration exceeds its step limit":              0,
		"incomplete strict alignment; not compared":              0,
		"complete strict alignment compared":                     0,
		"complete strict with degraded stand-in search compared": 0,
		"drawn trees compared":                                   0,
	}
	check := func(test readingIDChoiceCase) {
		t.Helper()
		counts["attempted"]++
		input, reason := readingIDChoiceRead(t, test)
		if reason != "" {
			counts[reason]++
			return
		}
		counts["oracle enumerated"]++
		got := alignForTest(input.live, input.next, nil, alignBudget)
		if got.fellBack {
			counts["incomplete strict alignment; not compared"]++
			t.Logf("%s: incomplete strict alignment, not a tie comparison; charged=%d, undecided=%d\nlive:\n%s\nupload:\n%s", test.name, got.charged, len(got.undecided), described(test.live), described(test.upload))
			return
		}
		counts["complete strict alignment compared"]++
		if got.degraded > 0 {
			counts["complete strict with degraded stand-in search compared"]++
		}
		t.Run(test.name, func(t *testing.T) {
			readingIDChoiceCompare(t, test, input, "automatic paths", got.pairs)
		})
	}
	for _, group := range alignRowGroups() {
		for _, row := range group.rows {
			check(readingIDChoiceCase{name: "ids/" + group.name + "/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload)})
		}
	}
	for _, row := range alignStandRows() {
		check(readingIDChoiceCase{name: "alignment stand-ins/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload)})
	}
	for _, row := range standInRows {
		if row.noBlocks {
			counts["empty non-markdown tree outside oracleReadTrees"]++
			continue
		}
		check(readingIDChoiceCase{name: "decided stand-ins/" + row.name, live: recordedWithoutIDs(t, row.live), upload: recordedWithoutIDs(t, row.upload), outside: row.outside})
	}
	const draws = 192
	for seed := range uint64(draws) {
		random := rand.New(rand.NewPCG(seed, 7439))
		live, upload, writable := oracleDrawnPair(random)
		if !writable {
			counts["draw that no Markdown writes or that its edits leave as it was"]++
			continue
		}
		before := counts["complete strict alignment compared"]
		test := readingIDChoiceCase{name: fmt.Sprintf("draw %d", seed), live: live, upload: upload}
		if seed%4 == 0 {
			test.decorate = func(live, _ []*Node) {
				if len(live) > 0 {
					live[int(seed%uint64(len(live)))].Attrs.carried = carriedAttrs{"outside": "not written by markdown"}
				}
			}
		}
		check(test)
		if counts["complete strict alignment compared"] > before {
			counts["drawn trees compared"]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		t.Logf("%s: %d", name, counts[name])
	}
	if counts["drawn trees compared"] < draws/8 {
		t.Errorf("only %d of %d bounded drawn trees had an enumerated, complete strict alignment", counts["drawn trees compared"], draws)
	}
}
