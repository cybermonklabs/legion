//go:build testhooks

package pmdoc

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type oracleTree struct {
	nodes    []*Node
	parent   []int
	sibling  []int
	children [][]int
	roots    []int
	keys     []int
	ends     []int
	paths    []string
	index    map[*Node]int
	byPath   map[string]int
}

type oracleKeys struct {
	contents map[string]int
	types    map[string]int
	same     func(a, b *Node) bool
	held     []*Node
}

func (k *oracleKeys) content(node *Node) int {
	if k.same != nil {
		for number, held := range k.held {
			if k.same(held, node) {
				return number
			}
		}
		k.held = append(k.held, node)
		return len(k.held) - 1
	}
	key := oracleContent(node)
	number, known := k.contents[key]
	if !known {
		number = len(k.contents)
		k.contents[key] = number
	}
	return number
}

func (k *oracleKeys) typeOf(node *Node) int {
	name := node.Type
	if isTextblock(name) {
		name = "textblock"
	}
	number, known := k.types[name]
	if !known {
		number = len(k.types)
		k.types[name] = number
	}
	return number
}

func readOracleTree(root *Node, keys *oracleKeys, types *[]int) *oracleTree {
	tree := &oracleTree{index: map[*Node]int{}, byPath: map[string]int{}}
	var read func(node *Node, parent int, path string)
	read = func(node *Node, parent int, path string) {
		for at, child := range blockChildren(node) {
			block := len(tree.nodes)
			own := strconv.Itoa(at)
			if path != "" {
				own = path + "/" + own
			}
			tree.nodes = append(tree.nodes, child)
			tree.parent = append(tree.parent, parent)
			tree.sibling = append(tree.sibling, at)
			tree.children = append(tree.children, nil)
			tree.keys = append(tree.keys, keys.content(child))
			*types = append(*types, keys.typeOf(child))
			tree.ends = append(tree.ends, 0)
			tree.paths = append(tree.paths, own)
			tree.index[child] = block
			tree.byPath[own] = block
			if parent < 0 {
				tree.roots = append(tree.roots, block)
			} else {
				tree.children[parent] = append(tree.children[parent], block)
			}
			read(child, block, own)
			tree.ends[block] = len(tree.nodes)
		}
	}
	read(root, -1, "")
	return tree
}

func oracleContent(node *Node) string {
	var out strings.Builder
	var write func(node *Node)
	write = func(node *Node) {
		attrs := node.Attrs
		attrs.BlockID = Attr[string]{}
		out.WriteString(node.Type)
		out.WriteByte('(')
		oracleValue(&out, reflect.ValueOf(attrs))
		out.WriteString(strconv.Quote(node.Text))
		for _, mark := range node.Marks {
			out.WriteString(mark.Type)
			oracleValue(&out, reflect.ValueOf(mark.Attrs))
		}
		for _, child := range node.Children {
			if child != nil {
				write(child)
			}
		}
		out.WriteByte(')')
	}
	write(node)
	return out.String()
}

func oracleValue(out *strings.Builder, value reflect.Value) {
	switch value.Kind() {
	case reflect.Invalid:
		out.WriteString("nil")
	case reflect.Pointer, reflect.Interface:
		if value.IsNil() {
			out.WriteString("nil")
			return
		}
		out.WriteString(value.Elem().Type().String())
		oracleValue(out, value.Elem())
	case reflect.Struct:
		out.WriteByte('{')
		for field := range value.NumField() {
			oracleValue(out, value.Field(field))
			out.WriteByte(',')
		}
		out.WriteByte('}')
	case reflect.Map:
		entries := make([]string, 0, value.Len())
		for _, key := range value.MapKeys() {
			var entry strings.Builder
			oracleValue(&entry, key)
			entry.WriteByte(':')
			oracleValue(&entry, value.MapIndex(key))
			entries = append(entries, entry.String())
		}
		slices.Sort(entries)
		out.WriteString("map[" + strings.Join(entries, ",") + "]")
	case reflect.Slice, reflect.Array:
		out.WriteByte('[')
		for at := range value.Len() {
			oracleValue(out, value.Index(at))
			out.WriteByte(',')
		}
		out.WriteByte(']')
	case reflect.String:
		out.WriteString(strconv.Quote(value.String()))
	case reflect.Bool:
		out.WriteString(strconv.FormatBool(value.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		out.WriteString(strconv.FormatInt(value.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		out.WriteString(strconv.FormatUint(value.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		out.WriteString(strconv.FormatFloat(value.Float(), 'g', -1, 64))
	default:
		out.WriteString(value.Kind().String())
	}
}

type oracleReading struct {
	match            []int
	changed          []bool
	unchanged, edits int
	moves            int
}

const oracleUndecided = -2

type oracleSearch struct {
	live, next           *oracleTree
	liveTypes, nextTypes []int
	match                []int
	changed              []bool
	used                 []bool
	liveLeft, nextFree   []int
	bestU, bestM, bestC  int
	found                []oracleReading
	free                 *oracleFree
	visits, limit        int
	unpruned             bool
	counter              oracleMoveCounter
}

type oracleFree struct {
	liveRun, nextRun []int
	edits            bool
}

type oracleSets struct {
	strict, loose, edited []oracleReading
}

func (s oracleSets) judging(live, next *oracleTree, i, j int) []oracleReading {
	if live.keys[i] == next.keys[j] {
		return slices.Concat(s.strict, s.loose)
	}
	return slices.Concat(s.strict, s.edited)
}

func (s oracleSets) agreed(live, next *oracleTree, i int) (int, bool) {
	if j, ok := oracleAgreed(slices.Concat(s.strict, s.loose), i); ok && j >= 0 && live.keys[i] == next.keys[j] {
		return j, true
	}
	if j, ok := oracleAgreed(slices.Concat(s.strict, s.edited), i); ok && j >= 0 && live.keys[i] != next.keys[j] && s.changedStands(live, next, i) {
		return j, true
	}
	return -1, false
}

func oracleReadings(live, next *oracleTree, liveTypes, nextTypes []int, contents int) oracleSets {
	sets, _ := oracleReadingsWithin(live, next, liveTypes, nextTypes, contents, 0, false)
	return sets
}

func oracleReadingsWithin(live, next *oracleTree, liveTypes, nextTypes []int, contents int, limit int, unpruned bool) (oracleSets, bool) {
	strict, fits := oracleSearchReadings(live, next, liveTypes, nextTypes, contents, nil, limit, unpruned)
	if !fits {
		return oracleSets{}, false
	}
	liveCount, nextCount := make([]int, contents), make([]int, contents)
	for _, key := range live.keys {
		liveCount[key]++
	}
	for _, key := range next.keys {
		nextCount[key]++
	}
	anchor, nextAnchor := make([]bool, len(live.nodes)), make([]bool, len(next.nodes))
	for i, key := range live.keys {
		if liveCount[key] != 1 || nextCount[key] != 1 {
			continue
		}
		j := strict[0].match[i]
		kept := j >= 0
		for _, reading := range strict {
			kept = kept && reading.match[i] == j && !oracleMovable(live, next, reading, i)
		}
		if kept {
			anchor[i], nextAnchor[j] = true, true
		}
	}
	liveRun, nextRun := oracleRuns(live, anchor), oracleRuns(next, nextAnchor)
	sets := oracleSets{strict: strict}
	sets.edited, fits = oracleSearchReadings(live, next, liveTypes, nextTypes, contents, &oracleFree{liveRun: liveRun, nextRun: nextRun, edits: true}, limit, unpruned)
	if fits {
		sets.loose, fits = oracleSearchReadings(live, next, liveTypes, nextTypes, contents, &oracleFree{liveRun: liveRun, nextRun: nextRun}, limit, unpruned)
	}
	return sets, fits
}

func oracleRuns(tree *oracleTree, anchor []bool) []int {
	runs := make([]int, len(tree.nodes))
	for _, siblings := range append([][]int{tree.roots}, tree.children...) {
		before := 0
		for _, block := range siblings {
			runs[block] = before
			if anchor[block] {
				before++
			}
		}
	}
	return runs
}

func oracleSearchReadings(live, next *oracleTree, liveTypes, nextTypes []int, contents int, free *oracleFree, limit int, unpruned bool) ([]oracleReading, bool) {
	s := &oracleSearch{
		live: live, next: next, liveTypes: liveTypes, nextTypes: nextTypes,
		match: make([]int, len(live.nodes)), changed: make([]bool, len(live.nodes)),
		used:     make([]bool, len(next.nodes)),
		liveLeft: make([]int, contents), nextFree: make([]int, contents),
		bestU: -1, bestC: -1, free: free, limit: limit, unpruned: unpruned,
	}
	for at := range s.match {
		s.match[at] = oracleUndecided
		s.liveLeft[live.keys[at]]++
	}
	for at := range next.nodes {
		s.nextFree[next.keys[at]]++
	}
	forced, _, _ := oracleCertain(live, next)
	for _, pair := range forced {
		s.take(pair[0], pair[1], false)
	}
	s.visit(0, len(forced), 0, 0)
	if s.limit > 0 && s.visits > s.limit {
		return nil, false
	}
	return s.found, true
}

func (s *oracleSearch) take(i, j int, changed bool) {
	s.match[i], s.changed[i], s.used[j] = j, changed, true
	s.liveLeft[s.live.keys[i]]--
	s.nextFree[s.next.keys[j]]--
}

func (s *oracleSearch) drop(i, j int) {
	s.match[i], s.changed[i], s.used[j] = oracleUndecided, false, false
	s.liveLeft[s.live.keys[i]]++
	s.nextFree[s.next.keys[j]]++
}

func (s *oracleSearch) visit(i, unchanged, edits, away int) {
	if s.visits++; s.limit > 0 && s.visits > s.limit {
		return
	}
	for i < len(s.match) && s.match[i] != oracleUndecided {
		i++
	}
	if i == len(s.match) {
		s.leaf(unchanged, edits)
		return
	}
	boundU := unchanged
	for key, left := range s.liveLeft {
		boundU += min(left, s.nextFree[key])
	}
	if !s.unpruned && (boundU < s.bestU || boundU == s.bestU && away > s.bestM) {
		return
	}
	live, next := s.live, s.next
	size := live.ends[i] - i
	for j := range next.nodes {
		if next.keys[j] != live.keys[i] || next.ends[j]-j != size {
			continue
		}
		free := true
		for at := j; at < next.ends[j]; at++ {
			free = free && !s.used[at]
		}
		if !free {
			continue
		}
		moved := 0
		if parent := live.parent[i]; parent < 0 && next.parent[j] >= 0 || parent >= 0 && next.parent[j] != s.match[parent] {
			moved = 1
		}
		for offset := range size {
			s.take(i+offset, j+offset, false)
		}
		s.visit(i+size, unchanged+size, edits, away+moved)
		for offset := range size {
			s.drop(i+offset, j+offset)
		}
	}
	var siblings []int
	switch parent := live.parent[i]; {
	case parent < 0:
		siblings = next.roots
	case s.match[parent] >= 0:
		siblings = next.children[s.match[parent]]
	}
	for _, j := range siblings {
		if s.used[j] || s.nextTypes[j] != s.liveTypes[i] || next.keys[j] == live.keys[i] || !oracleOneTypeOrText(live.nodes[i], next.nodes[j]) {
			continue
		}
		s.take(i, j, true)
		s.visit(i+1, unchanged, edits+1, away)
		s.drop(i, j)
	}
	s.match[i] = -1
	s.liveLeft[live.keys[i]]--
	s.visit(i+1, unchanged, edits, away)
	s.liveLeft[live.keys[i]]++
	s.match[i] = oracleUndecided
}

func (s *oracleSearch) ranksEdits() bool {
	return s.free == nil || s.free.edits
}

func (s *oracleSearch) leaf(unchanged, edits int) {
	if unchanged < s.bestU {
		return
	}
	moves, valid := s.counter.moves(s.live, s.next, s.match, s.changed, s.free)
	if !valid {
		return
	}
	if unchanged == s.bestU && (moves > s.bestM || moves == s.bestM && s.ranksEdits() && edits < s.bestC) {
		return
	}
	if unchanged > s.bestU || moves < s.bestM || s.ranksEdits() && edits > s.bestC {
		s.bestU, s.bestM, s.bestC, s.found = unchanged, moves, edits, s.found[:0]
	}
	s.found = append(s.found, oracleReading{
		match: slices.Clone(s.match), changed: slices.Clone(s.changed),
		unchanged: unchanged, edits: edits, moves: moves,
	})
}

type oracleKept struct {
	live, next int
	pinned     bool
}

type oracleMoveCounter struct {
	groups       [][]oracleKept
	order        []int
	pinned, fits []bool
	longest      []int
}

func oracleMoves(live, next *oracleTree, match []int, changed []bool, free *oracleFree) (moves int, valid bool) {
	return new(oracleMoveCounter).moves(live, next, match, changed, free)
}

func (c *oracleMoveCounter) moves(live, next *oracleTree, match []int, changed []bool, free *oracleFree) (moves int, valid bool) {
	c.groups = slices.Grow(c.groups[:0], len(match)+1)[:len(match)+1]
	for at := range c.groups {
		c.groups[at] = c.groups[at][:0]
	}
	for i, j := range match {
		if j < 0 {
			continue
		}
		parent, want := live.parent[i], -1
		if parent >= 0 {
			want = match[parent]
			if want < 0 {
				want = -3
			}
		}
		if next.parent[j] == want {
			c.groups[parent+1] = append(c.groups[parent+1], oracleKept{live: i, next: j, pinned: changed[i] && (free == nil || free.edits)})
			continue
		}
		if changed[i] {
			return 0, false
		}
		moves++
	}
	for _, group := range c.groups {
		c.order, c.pinned = c.order[:0], c.pinned[:0]
		for _, pair := range group {
			if free != nil && changed[pair.live] && free.liveRun[pair.live] == free.nextRun[pair.next] {
				continue
			}
			c.order, c.pinned = append(c.order, next.sibling[pair.next]), append(c.pinned, pair.pinned)
		}
		fixed, ok := c.longestKeeping(c.order, c.pinned)
		if !ok {
			return 0, false
		}
		moves += len(c.order) - fixed
	}
	return moves, true
}

func oracleLongestKeeping(order []int, pinned []bool) (int, bool) {
	return new(oracleMoveCounter).longestKeeping(order, pinned)
}

func (c *oracleMoveCounter) longestKeeping(order []int, pinned []bool) (int, bool) {
	c.fits = slices.Grow(c.fits[:0], len(order))[:len(order)]
	c.longest = slices.Grow(c.longest[:0], len(order))[:len(order)]
	clear(c.longest)
	fits, longest := c.fits, c.longest
	for at := range order {
		fits[at] = true
		for other := range order {
			if pinned[other] && other != at && (other < at) != (order[other] < order[at]) {
				fits[at] = false
				break
			}
		}
		if pinned[at] && !fits[at] {
			return 0, false
		}
	}
	best := 0
	for at := range order {
		if !fits[at] {
			continue
		}
		longest[at] = 1
		for before := range at {
			if fits[before] && order[before] < order[at] {
				longest[at] = max(longest[at], longest[before]+1)
			}
		}
		best = max(best, longest[at])
	}
	return best, true
}

type oracleFinding struct {
	check, class string
	live, upload string
	at, detail   string
	blocks       int
}

func oracleJudge(liveText, uploadText string, budget int, plant func(*alignedUpload)) ([]oracleFinding, oracleSets, *oracleTree, *oracleTree, error) {
	live, err := Parse(liveText)
	if err != nil {
		return nil, oracleSets{}, nil, nil, fmt.Errorf("parse the live text: %w", err)
	}
	EnsureBlockIDs(live)
	var next *Node
	var aligned *StandIns
	if budget == alignBudget {
		next, aligned, _, err = parseForWriteHolding(uploadText, live, live, true, "", dropLeadingMark, NewWriteBudget())
	} else if next, err = parseUnstamped(uploadText, NewWriteBudget()); err == nil {
		if aligned, err = carryBlockIDsWithin(next, live, writtenBlockIDs(next), budget); err == nil {
			EnsureBlockIDs(next)
		}
	}
	if err != nil {
		return nil, oracleSets{}, nil, nil, fmt.Errorf("parse the upload: %w", err)
	}
	stands, err := aligned.In(live, next)
	if err != nil {
		return nil, oracleSets{}, nil, nil, fmt.Errorf("the parse's stand-ins: %w", err)
	}
	keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}}
	var liveTypes, nextTypes []int
	liveTree, nextTree := readOracleTree(live, keys, &liveTypes), readOracleTree(next, keys, &nextTypes)
	sets := oracleReadings(liveTree, nextTree, liveTypes, nextTypes, len(keys.contents))
	if len(sets.strict) == 0 || len(sets.loose) == 0 || len(sets.edited) == 0 {
		return nil, oracleSets{}, nil, nil, fmt.Errorf("no reading")
	}
	blocks := len(liveTree.nodes) + len(nextTree.nodes)
	var findings []oracleFinding
	forced := map[int]bool{}
	for _, pair := range oracleForced(liveTree, nextTree) {
		forced[pair[0]] = true
	}
	if budget == alignBudget {
		budgetFindings, err := oracleBudgetFindings(liveText, uploadText, live, liveTree, blocks, plant)
		if err != nil {
			return nil, oracleSets{}, nil, nil, err
		}
		findings = append(findings, budgetFindings...)
	}
	for held, stand := range stands {
		i, j := liveTree.index[held], nextTree.index[stand]
		judging := sets.judging(liveTree, nextTree, i, j)
		reason := ""
		for _, reading := range judging {
			switch {
			case reading.match[i] < 0:
				reason = "a best reading keeps no block for it"
			case reading.match[i] != j && reason == "":
				reason = "a best reading keeps it at another block"
			}
		}
		if reason == "" && liveTree.keys[i] != nextTree.keys[j] && !sets.changedStands(liveTree, nextTree, i) {
			reason = "a strict longest run leaves its edit out, or a loose reading keeps it unchanged elsewhere"
		}
		if reason == "" {
			continue
		}
		content := "changed"
		if liveTree.keys[i] == nextTree.keys[j] {
			content = "unchanged"
		}
		findings = append(findings, oracleFinding{
			check: "R3", class: fmt.Sprintf("R3 %s stand-in: %s (%s)", oracleKind(held), reason, content),
			live: liveText, upload: uploadText, at: liveTree.paths[i] + "=" + nextTree.paths[j], blocks: blocks,
			detail: oracleDescribe(judging, liveTree, nextTree, i),
		})
	}
	for i := range liveTree.nodes {
		j, agreed := sets.agreed(liveTree, nextTree, i)
		if !agreed || stands[liveTree.nodes[i]] == nextTree.nodes[j] || aligned.Unread(liveTree.nodes[i]) && !forced[i] {
			continue
		}
		judging := sets.judging(liveTree, nextTree, i, j)
		if nextTree.keys[j] != liveTree.keys[i] {
			if sets.changedStands(liveTree, nextTree, i) {
				findings = append(findings, oracleFinding{
					check: "R5 fail", class: fmt.Sprintf("R5 fail %s changed, every reading edits it in place at one place in order, no stand-in", oracleKind(liveTree.nodes[i])),
					live: liveText, upload: uploadText, at: liveTree.paths[i] + "=" + nextTree.paths[j], blocks: blocks,
					detail: oracleDescribe(judging, liveTree, nextTree, i),
				})
			}
			continue
		}
		check, kept := "R5 fail", "keeps its id"
		if id := liveTree.nodes[i].ID(); id == "" || nextTree.nodes[j].ID() != id {
			kept = "takes another id, and no best reading moves it by blocks"
			for _, reading := range sets.loose {
				if oracleMovable(liveTree, nextTree, reading, i) {
					kept = "takes another id, and a best reading moves it by blocks"
					break
				}
			}
		}
		findings = append(findings, oracleFinding{
			check: check, class: fmt.Sprintf("%s %s unchanged, every reading keeps it at one place, no stand-in, %s", check, oracleKind(liveTree.nodes[i]), kept),
			live: liveText, upload: uploadText, at: liveTree.paths[i] + "=" + nextTree.paths[j], blocks: blocks,
			detail: oracleDescribe(judging, liveTree, nextTree, i),
		})
	}
	return findings, sets, liveTree, nextTree, nil
}

func oracleBudgetFindings(liveText, uploadText string, live *Node, liveTree *oracleTree, blocks int, plant func(*alignedUpload)) ([]oracleFinding, error) {
	compared := asReadBack(live)
	parsed, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		return nil, fmt.Errorf("parse the upload: %w", err)
	}
	next := asReadBack(parsed)
	written := writtenBlockIDs(next)
	got := alignForTest(compared, next, written, alignBudget)
	if plant != nil {
		plant(got)
	}
	comparedAt := map[string]*Node{}
	for held, path := range blockPaths(compared) {
		comparedAt[path] = held
	}
	var findings []oracleFinding
	for i, path := range liveTree.paths {
		if got.unread[comparedAt[path]] {
			findings = append(findings, oracleFinding{
				check: "budget", class: fmt.Sprintf("budget %s left undecided at the alignment's budget", oracleKind(liveTree.nodes[i])),
				live: liveText, upload: uploadText, at: path, blocks: blocks,
			})
		}
	}
	if failure := pastWithinShare(got, compared, next, written); failure != "" {
		findings = append(findings, oracleFinding{
			check: "budget", class: "budget part result that its phases' shares do not account for",
			live: liveText, upload: uploadText, detail: failure, blocks: blocks,
		})
	}
	return findings, nil
}

func (s oracleSets) changedStands(live, next *oracleTree, i int) bool {
	for _, reading := range s.strict {
		j := reading.match[i]
		if j < 0 || !reading.changed[i] {
			return false
		}
		parent, want := live.parent[i], -1
		if parent >= 0 {
			want = reading.match[parent]
		}
		if want < -1 || next.parent[j] != want {
			return false
		}
		var order, without []int
		for block, uploaded := range reading.match {
			if uploaded < 0 || live.parent[block] != parent || next.parent[uploaded] != want {
				continue
			}
			order = append(order, next.sibling[uploaded])
			if block != i {
				without = append(without, next.sibling[uploaded])
			}
		}
		with, _ := oracleLongestKeeping(order, make([]bool, len(order)))
		missing, _ := oracleLongestKeeping(without, make([]bool, len(without)))
		if with == missing {
			return false
		}
	}
	for _, reading := range s.loose {
		if j := reading.match[i]; j >= 0 && live.keys[i] == next.keys[j] {
			return false
		}
	}
	return true
}

func oracleMovable(live, next *oracleTree, reading oracleReading, i int) bool {
	j := reading.match[i]
	parent, want := live.parent[i], -1
	if parent >= 0 {
		if want = reading.match[parent]; want < 0 {
			return true
		}
	}
	if next.parent[j] != want {
		return true
	}
	var order []int
	var pinned []bool
	at := -1
	for block, uploaded := range reading.match {
		if uploaded < 0 || live.parent[block] != parent || next.parent[uploaded] != want {
			continue
		}
		if block == i {
			at = len(order)
		}
		order, pinned = append(order, next.sibling[uploaded]), append(pinned, reading.changed[block])
	}
	if pinned[at] {
		return false
	}
	with, _ := oracleLongestKeeping(order, pinned)
	without, _ := oracleLongestKeeping(slices.Delete(slices.Clone(order), at, at+1), slices.Delete(slices.Clone(pinned), at, at+1))
	return without == with
}

func oracleKind(node *Node) string { return node.Type }

func oracleOneTypeOrText(live, next *Node) bool {
	return live.Type == next.Type || isTextblock(live.Type) && isTextblock(next.Type) && TextContent(live) == TextContent(next)
}

func oracleAgreed(readings []oracleReading, i int) (int, bool) {
	j := readings[0].match[i]
	for _, reading := range readings[1:] {
		if reading.match[i] != j {
			return 0, false
		}
	}
	return j, true
}

const oracleStandsLimit = 200_000

type uploadOracle struct {
	live, next *oracleTree
	sets       oracleSets
}

func readUploadOracle(liveText, uploadText string) *uploadOracle {
	live, next, sets, fits := oracleReadTexts(liveText, uploadText)
	if !fits {
		return nil
	}
	return &uploadOracle{live: live, next: next, sets: sets}
}

func oracleStands(liveText, uploadText string, stands map[string]string, asked func(livePath, nextPath string) bool, exempt func(livePath string) bool) (failure string, fits bool) {
	return readUploadOracle(liveText, uploadText).stands(stands, asked, exempt)
}

func (o *uploadOracle) stands(stands map[string]string, asked func(livePath, nextPath string) bool, exempt func(livePath string) bool) (failure string, fits bool) {
	if o == nil {
		return "", false
	}
	liveTree, nextTree, sets := o.live, o.next, o.sets
	forced := map[int]bool{}
	if exempt != nil {
		for _, pair := range oracleForced(liveTree, nextTree) {
			forced[pair[0]] = true
		}
	}
	held := slices.Sorted(maps.Keys(stands))
	for _, livePath := range held {
		i, iKnown := liveTree.byPath[livePath]
		j, jKnown := nextTree.byPath[stands[livePath]]
		if !iKnown || !jKnown {
			return fmt.Sprintf("the stand-in %s=%s names a block the texts do not hold", livePath, stands[livePath]), true
		}
		if exempt != nil && exempt(livePath) && !forced[i] {
			return fmt.Sprintf("the stand-in %s=%s is on a block the alignment left to its fallback, which grants no stand-in", livePath, stands[livePath]), true
		}
		judging := sets.judging(liveTree, nextTree, i, j)
		for _, reading := range judging {
			if reading.match[i] != j {
				return fmt.Sprintf("the stand-in %s=%s, which a best reading refuses: %s", livePath, stands[livePath], oracleDescribe(judging, liveTree, nextTree, i)), true
			}
		}
		if liveTree.keys[i] != nextTree.keys[j] && !sets.changedStands(liveTree, nextTree, i) {
			return fmt.Sprintf("the stand-in %s=%s, an edit omitted by a strict longest run or kept unchanged elsewhere by a loose reading: %s", livePath, stands[livePath], oracleDescribe(sets.strict, liveTree, nextTree, i)), true
		}
	}
	for i := range liveTree.nodes {
		j, agreed := sets.agreed(liveTree, nextTree, i)
		if !agreed {
			continue
		}
		livePath, nextPath := liveTree.paths[i], nextTree.paths[j]
		if exempt != nil && exempt(livePath) && !forced[i] {
			continue
		}
		judging := sets.judging(liveTree, nextTree, i, j)
		if nextTree.keys[j] != liveTree.keys[i] {
			if sets.changedStands(liveTree, nextTree, i) && stands[livePath] != nextPath {
				return fmt.Sprintf("live %s, changed, is edited in place at %s in order by every reading, and does not stand in: %s", livePath, nextPath, oracleDescribe(judging, liveTree, nextTree, i)), true
			}
			continue
		}
		if asked(livePath, nextPath) && stands[livePath] != nextPath {
			return fmt.Sprintf("live %s keeps its id at %s, or loses it only to a value the upload drops, where every reading keeps it, and does not stand in: %s", livePath, nextPath, oracleDescribe(judging, liveTree, nextTree, i)), true
		}
	}
	return "", true
}

func oracleForced(live, next *oracleTree) [][2]int {
	liveTo, nextTo := make([]int, len(live.nodes)), make([]int, len(next.nodes))
	for i := range liveTo {
		liveTo[i] = -1
	}
	for j := range nextTo {
		nextTo[j] = -1
	}
	pairs, _, _ := oracleCertain(live, next)
	for _, pair := range pairs {
		liveTo[pair[0]], nextTo[pair[1]] = pair[1], pair[0]
	}
	for forced := true; forced; {
		forced = false
		liveFree, nextFree := map[int][]int{}, map[int][]int{}
		for i, key := range live.keys {
			if liveTo[i] < 0 {
				liveFree[key] = append(liveFree[key], i)
			}
		}
		for j, key := range next.keys {
			if nextTo[j] < 0 {
				nextFree[key] = append(nextFree[key], j)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(liveFree)) {
			if len(liveFree[key]) != 1 || len(nextFree[key]) != 1 {
				continue
			}
			i, j := liveFree[key][0], nextFree[key][0]
			if liveTo[i] >= 0 || nextTo[j] >= 0 {
				continue
			}
			size := live.ends[i] - i
			fits := next.ends[j]-j == size
			for offset := 0; fits && offset < size; offset++ {
				at, to := liveTo[i+offset], nextTo[j+offset]
				fits = at < 0 && to < 0 || at == j+offset
			}
			if !fits {
				continue
			}
			for offset := range size {
				if liveTo[i+offset] < 0 {
					liveTo[i+offset], nextTo[j+offset] = j+offset, i+offset
					pairs = append(pairs, [2]int{i + offset, j + offset})
				}
			}
			forced = true
		}
	}
	return pairs
}

func oracleCertain(live, next *oracleTree) (pairs [][2]int, certain []bool, containersCertain bool) {
	shorter := min(len(live.roots), len(next.roots))
	start, end := 0, 0
	for start < shorter && live.keys[live.roots[start]] == next.keys[next.roots[start]] {
		start++
	}
	for end < shorter-start && live.keys[live.roots[len(live.roots)-1-end]] == next.keys[next.roots[len(next.roots)-1-end]] {
		end++
	}
	var shared [][2]int
	for at := range start {
		shared = append(shared, [2]int{live.roots[at], next.roots[at]})
	}
	for at := 1; at <= end; at++ {
		shared = append(shared, [2]int{live.roots[len(live.roots)-at], next.roots[len(next.roots)-at]})
	}
	copies, inside := map[int]int{}, map[int]int{}
	for _, key := range slices.Concat(live.keys, next.keys) {
		copies[key]++
	}
	for _, pair := range shared {
		for _, key := range slices.Concat(live.keys[pair[0]:live.ends[pair[0]]], next.keys[pair[1]:next.ends[pair[1]]]) {
			inside[key]++
		}
	}
	containersCertain = true
	for _, pair := range shared {
		size := live.ends[pair[0]] - pair[0]
		if inside[live.keys[pair[0]]] != copies[live.keys[pair[0]]] {
			containersCertain = containersCertain && size == 1
			continue
		}
		for offset := range size {
			i := pair[0] + offset
			pairs = append(pairs, [2]int{i, pair[1] + offset})
			certain = append(certain, inside[live.keys[i]] == copies[live.keys[i]])
		}
	}
	return pairs, certain, containersCertain
}

func oracleReadTexts(liveText, uploadText string) (liveTree, nextTree *oracleTree, sets oracleSets, fits bool) {
	live, err := Parse(liveText)
	if err != nil {
		return nil, nil, oracleSets{}, false
	}
	next, err := Parse(uploadText)
	if err != nil {
		return nil, nil, oracleSets{}, false
	}
	keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}}
	var liveTypes, nextTypes []int
	liveTree, nextTree = readOracleTree(live, keys, &liveTypes), readOracleTree(next, keys, &nextTypes)
	for _, tree := range []*oracleTree{liveTree, nextTree} {
		for _, node := range tree.nodes {
			if IsTypedBlock(node.Type) {
				return nil, nil, oracleSets{}, false
			}
		}
	}
	sets, fits = oracleReadingsWithin(liveTree, nextTree, liveTypes, nextTypes, len(keys.contents), oracleStandsLimit, false)
	return liveTree, nextTree, sets, fits && len(sets.strict) > 0 && len(sets.loose) > 0 && len(sets.edited) > 0
}

func oracleIDs(liveText, uploadText string, carried map[string]string, alignment *alignedUpload) (failure string, fits bool) {
	input, fits := oracleIDInput(liveText, uploadText, alignment.live, alignment.next)
	if !fits {
		return "", false
	}
	want, failure := oracleIDExpected(input, alignment.parts)
	if failure != "" {
		return failure, true
	}
	return oracleIDMismatch(carried, want), true
}

func oracleDescribe(readings []oracleReading, live, next *oracleTree, i int) string {
	var parts []string
	for _, reading := range readings {
		at := "none"
		if j := reading.match[i]; j >= 0 {
			at = next.paths[j]
		}
		parts = append(parts, fmt.Sprintf("%s (kept %d, edited %d, moves %d)", at, reading.unchanged, reading.edits, reading.moves))
	}
	slices.Sort(parts)
	parts = slices.Compact(parts)
	return live.paths[i] + " -> " + strings.Join(parts, "; ")
}

func TestTheReadingOracleRefusesEveryKnownBreakAndKeepsEachDecidedStandIn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, live, upload, at string
		keep                   bool
	}{
		{"unique blocks swapped across a repeated one", "TBD.\n\nUsage notes.\n\nTBD.\n\nBuild notes.\n", "TBD.\n\nBuild notes.\n\nTBD.\n\nUsage notes.\n", "0=0", false},
		{"two runs exchanged around a repeated block", "S\n\nA\n\nS\n\nB\n\nS\n", "S\n\nB\n\nS\n\nA\n\nS\n", "0=0", false},
		{"table rows dragged across a repeated row", "| k | v |\n|---|---|\n| x | TBD |\n| u | Usage |\n| x | TBD |\n| b | Build |\n", "| k | v |\n|---|---|\n| x | TBD |\n| b | Build |\n| x | TBD |\n| u | Usage |\n", "0/1=0/1", false},
		{"a unique block moved to the front past two copies", "S\n\nS\n\nU\n\nS\n\nS\n", "U\n\nS\n\nS\n\nS\n\nS\n", "0=1", true},
		{"a unique block moved before its copy", "S\n\nU\n\nS\n", "U\n\nS\n\nS\n", "0=1", false},
		{"a copy moved past two unique blocks", "U\n\nS\n\nV\n", "S\n\nV\n\nU\n\nS\n", "1=0", false},
		{"a paragraph and a list item of one text", "## Status\n\nTBD.\n\n- TBD.\n- Owner: Ann\n", "## Status\n\nTBD.\n\n- TBD.\n- Owner: Bob\n", "1=2/0/0", false},
		{"two sections swapped", "## A\n\nTBD.\n\n## B\n\nTBD.\n", "## B\n\nTBD.\n\n## A\n\nTBD.\n", "1=3", false},
		{"three sections, the first moved to the end: A's body", "## A\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n", "## B\n\nTBD.\n\n## C\n\nTBD.\n\n## A\n\nTBD.\n", "1=5", false},
		{"three sections, the first moved to the end: B's body", "## A\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n", "## B\n\nTBD.\n\n## C\n\nTBD.\n\n## A\n\nTBD.\n", "3=1", true},
		{"one block moved to the front past a copy", "S\n\nU\n\nT\n\nS\n", "T\n\nS\n\nU\n\nS\n", "0=1", true},
		{"a copy in a quote two quotes down, both quotes changed in place", "> > Q\n> >\n> > x\n>\n> y\n\n> Q\n", "> > Q\n> >\n> > x!\n>\n> y!\n\n> Q\n", "0/0/0=0/0/0", true},
		{"two unique blocks swapped, a copy of the first deleted", "Q\n\nS\n\nQ\n\nT\n", "Q\n\nT\n\nS\n", "0=0", false},
		{"two items of one first paragraph, both edited", "- TBD\n\n  alpha\n- TBD\n\n  beta\n", "- TBD\n\n  beta!\n- TBD\n\n  alpha!\n", "0/0/0=0/0/0", false},
		{"two quotes of one first paragraph, swapped and edited across two unique paragraphs", "> TBD.\n>\n> See note 1\n\nAlpha.\n\nBeta.\n\n> TBD.\n>\n> See note 5\n", "> TBD.\n>\n> See note 5!\n\nAlpha.\n\nBeta.\n\n> TBD.\n>\n> See note 1!\n", "0/0=0/0", true},
		{"the last copy after a forced block, the first three blocks reversed", "T\n\nS\n\nc\n\nf\n\nT\n", "c\n\nS\n\nT\n\nf\n\nT\n", "4=4", true},
		{"the first of two edited containers outside another longest run", "> C1\n>\n> x\n\n- C2\n\n  y\n\nU1\n\nU2\n", "U1\n\nU2\n\n> C1!\n>\n> x\n\n- C2!\n\n  y\n", "0=2", false},
		{"the second of two edited containers outside another longest run", "> C1\n>\n> x\n\n- C2\n\n  y\n\nU1\n\nU2\n", "U1\n\nU2\n\n> C1!\n>\n> x\n\n- C2!\n\n  y\n", "1=3", false},
		{"an edited repeated paragraph kept unchanged by a loose reading", "TBD.\n\n## Section\n\nWords five.\n\nTBD.\n\nFinal words.\n", "## Section\n\nWords five.\n\nTBD. Changed.\n\nFinal words.\n\nTBD.\n", "3=2", false},
		{"plan v237: inside t1, an edited paragraph before a unique unchanged separator, a new paragraph after it", ":::plan_task{#t1}\n" + oracleV237P + "\n\n" + oracleV237S + "\n:::\n", ":::plan_task{#t1}\n" + oracleV237Edited + "\n\n" + oracleV237S + "\n\n" + oracleV237N + "\n:::\n", "0/0=0/0", true},
		{"plan v237: inside t1, an edited paragraph directly before a new one", ":::plan_task{#t1}\n" + oracleV237P + "\n:::\n", ":::plan_task{#t1}\n" + oracleV237Edited + "\n\n" + oracleV237N + "\n:::\n", "0/0=0/0", false},
		{"plan v237: inside t1, an edited paragraph directly before a new one, read at the new one", ":::plan_task{#t1}\n" + oracleV237P + "\n:::\n", ":::plan_task{#t1}\n" + oracleV237Edited + "\n\n" + oracleV237N + "\n:::\n", "0/0=0/1", false},
	} {
		oracleCalibrate(t, row.name, row.live, row.upload, row.at, row.keep)
	}
	for _, row := range alignStandRows() {
		oracleCalibrateRow(t, row.name, row.live, row.upload, row.stands)
	}
	for _, row := range standInRows {
		if row.noBlocks || len(row.outside) > 0 || strings.Contains(row.live+row.upload, ":::") {
			continue
		}
		oracleCalibrateRow(t, row.name, row.live, row.upload, row.stands)
	}
}

func oracleCalibrateRow(t *testing.T, name, liveText, uploadText string, stands map[string]string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		live, err := Parse(liveText)
		if err != nil {
			t.Fatal(err)
		}
		next, err := Parse(uploadText)
		if err != nil {
			t.Fatal(err)
		}
		keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}}
		var liveTypes, nextTypes []int
		liveTree, nextTree := readOracleTree(live, keys, &liveTypes), readOracleTree(next, keys, &nextTypes)
		sets := oracleReadings(liveTree, nextTree, liveTypes, nextTypes, len(keys.contents))
		for i, path := range liveTree.paths {
			got := ""
			if j, kept := sets.agreed(liveTree, nextTree, i); kept {
				got = nextTree.paths[j]
			}
			if got != stands[path] {
				t.Errorf("live %s stands at %q in the readings, want %q", path, got, stands[path])
			}
		}
	})
}

func TestTheOraclesPrunedSearchReadsTheSameReadingsAsTheUnprunedOne(t *testing.T) {
	t.Parallel()
	read := func(liveText, uploadText string, unpruned bool) (oracleSets, bool) {
		live, err := Parse(liveText)
		if err != nil {
			return oracleSets{}, false
		}
		next, err := Parse(uploadText)
		if err != nil {
			return oracleSets{}, false
		}
		keys := &oracleKeys{contents: map[string]int{}, types: map[string]int{}}
		var liveTypes, nextTypes []int
		liveTree, nextTree := readOracleTree(live, keys, &liveTypes), readOracleTree(next, keys, &nextTypes)
		return oracleReadingsWithin(liveTree, nextTree, liveTypes, nextTypes, len(keys.contents), oracleStandsLimit, unpruned)
	}
	signature := func(readings []oracleReading) []string {
		var out []string
		for _, reading := range readings {
			out = append(out, fmt.Sprint(reading.match, reading.changed))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	compared := 0
	check := func(name, liveText, uploadText string) {
		unpruned, fits := read(liveText, uploadText, true)
		if !fits {
			return
		}
		pruned, _ := read(liveText, uploadText, false)
		compared++
		for _, set := range []struct {
			name      string
			got, want []oracleReading
		}{{"strict", pruned.strict, unpruned.strict}, {"loose", pruned.loose, unpruned.loose}, {"edited", pruned.edited, unpruned.edited}} {
			if got, want := signature(set.got), signature(set.want); !slices.Equal(got, want) {
				t.Errorf("%s: the pruned search's %s readings are %v, the unpruned one's %v", name, set.name, got, want)
			}
		}
	}
	for _, row := range standInRows {
		check(row.name, row.live, row.upload)
	}
	for seed := range uint64(alignGenSeeds) {
		if seed%4 == 3 {
			continue
		}
		g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7439)), budget: 4 + int(seed%15)}
		tree, err := Parse(g.document())
		if err != nil {
			continue
		}
		EnsureBlockIDs(tree)
		liveText, err := Render(tree)
		if err != nil {
			continue
		}
		edited := cloneNode(tree)
		g.edit(edited)
		uploadText, err := Render(edited)
		if err != nil {
			continue
		}
		check(fmt.Sprintf("seed %d", seed), liveText, uploadText)
	}
	if compared < alignGenSeeds/2 {
		t.Errorf("the unpruned search finished on %d uploads, too few to judge the pruning", compared)
	}
}

func TestEachShrunkSeedStandsWhereEveryDecidingReadingKeepsItsBlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, live, upload string }{
		{"seed 307", "Unique words 5 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 2 |\n| 1 | 0 | 2 |\n\n- 2\n\n  Unique words 6 stand here.\n\n- 0\n\n  Unique words 7 stand here.\n\nUnique words 8 stand here.\n", "Unique words 5 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 2 |\n| 1 | 0 | 2 |\n\n- 0\n\n  Unique words 6 stand here.\n\n- 1\n\n  Unique words 7 stand here.\n\n1\n\nUnique words 8 stand here.\n"},
		{"seed 1431", "Unique words 7 stand here.\n\n- 0\n\n  Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 0 | 1 |\n\n- 1\n\n  Unique words 9 stand here.\n- 0\n\n  Unique words 10 stand here.\n\nUnique words 11 stand here.\n", "0\n\nUnique words 7 stand here.\n\n- 0\n\n  Unique words 8 stand here.\n\n0\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 2 |\n\n- 2\n\n  Unique words 9 stand here.\n- 0\n\n  Unique words 10 stand here.\n\nUnique words 11 stand here.\n"},
		{"seed 1367", "Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 1 | 0 |\n| 0 | 1 | 2 |\n\n- 2\n\n  Unique words 9 stand here.\n\n- 0\n\n  Unique words 10 stand here.\n\nUnique words 11 stand here.\n", "Unique words 8 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 0 |\n| 0 | 1 | 1 |\n\n1\n\n- 2\n\n  Unique words 9 stand here.\n\n- 0\n\n  Unique words 10 stand here.\n\n1\n\nUnique words 11 stand here.\n"},
		{"seed 747", "Unique words 3 stand here.\n\n| A | B |\n| --- | --- |\n| 0 | 2 |\n| 2 | 1 |\n\n- 0\n\n  Unique words 4 stand here.\n\nUnique words 5 stand here.\n", "1\n\nUnique words 3 stand here.\n\n1\n\n| A | B |\n| --- | --- |\n| 0 | 1 |\n| 1 | 2 |\n\n- 0\n\n  Unique words 4 stand here.\n\nUnique words 5 stand here.\n"},
		{"seed 59", "Unique words 10 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 0 | 2 | 0 |\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 2 | 2 |\n\nUnique words 11 stand here.\n", "Unique words 10 stand here.\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 2 | 0 |\n\n0\n\n2\n\n| A | B | C |\n| --- | --- | --- |\n| 1 | 0 | 2 |\n\nUnique words 11 stand here.\n"},
		{"seed 303", "Unique words 2 stand here.\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 0 | 2 |\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 1 |\n\n- 0\n\n  Unique words 3 stand here.\n\nUnique words 4 stand here.\n", "Unique words 2 stand here.\n\n0\n\n| A | B |\n| --- | --- |\n| 2 | 0 |\n| 2 | 1 |\n\n| A | B | C |\n| --- | --- | --- |\n| 2 | 0 | 1 |\n\n- 1\n\n  Unique words 3 stand here.\n\n2\n\nUnique words 4 stand here.\n"},
		{"a first column added to three equal rows", "| Ay | Bee | Cee |\n| --- | --- | --- |\n| Zero | Zero | Zero |\n| Zero | Zero | Zero |\n| Zero | Zero | Zero |\n", "| Dee | Ay | Bee | Cee |\n| --- | --- | --- | --- |\n| Two | Zero | Zero | Zero |\n| One | Zero | Zero | Zero |\n| Zero | Zero | Zero | Zero |\n"},
		{"a second column added to rows of repeated cells", "Twin.\n\nSame.\n\n| Ay | Bee | Cee |\n| --- | --- | --- |\n| Zero | Two | Zero |\n| Zero | Zero | One |\n| Zero | Zero | Zero |\n", "Twin.\n\nSame.\n\n| Ay | Dee | Bee | Cee |\n| --- | --- | --- | --- |\n| Zero | Two | Two | Zero |\n| Zero | Zero | Zero | One |\n| Zero | Zero | Zero | Zero |\n"},
		{"a row deleted, the next edited, three equal rows kept and a fourth added", "| k | v |\n|---|---|\n| s | Same |\n| a | Alpha |\n| t | Twin |\n| t | Twin |\n| t | Twin |\n", "| k | v |\n|---|---|\n| a | Added |\n| t | Twin |\n| t | Twin |\n| t | Twin |\n| t | Twin |\n"},
		{"a third column added to rows of repeated cells after a list", "- Same.\n\n| Ay | Bee | Cee |\n| --- | --- | --- |\n| Zero | Zero | Zero |\n| Zero | One | Zero |\n| Zero | Zero | Zero |\n", "- Same.\n\n| Ay | Bee | Dee | Cee |\n| --- | --- | --- | --- |\n| Zero | Zero | One | Zero |\n| Zero | One | Zero | Zero |\n| Zero | Zero | Zero | Zero |\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live := alignCostTree(t, row.live, nil)
			next, err := parseUnstamped(row.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			alignment := alignForTest(live, next, writtenBlockIDs(next), alignBudget)
			if alignment.fellBack || alignment.degraded > 0 {
				t.Fatalf("the upload fell back (%t) or left %d parts degraded", alignment.fellBack, alignment.degraded)
			}
			livePaths, nextPaths := blockPaths(live), blockPaths(next)
			stands := map[string]string{}
			for held, pair := range alignment.pairs {
				if pair.standsIn {
					stands[livePaths[held]] = nextPaths[pair.next]
				}
			}
			asked := func(string, string) bool { return true }
			failure, fits := oracleStands(row.live, row.upload, stands, asked, nil)
			if !fits {
				t.Fatal("the oracle does not read the two texts")
			}
			if failure != "" {
				t.Error(failure)
			}
		})
	}
}

func oracleCalibrate(t *testing.T, name, liveText, uploadText, at string, keep bool) {
	t.Helper()
	_, sets, live, next, err := oracleJudge(liveText, uploadText, alignBudget, nil)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	held, stand, _ := strings.Cut(at, "=")
	i, heldOK := live.byPath[held]
	j, standOK := next.byPath[stand]
	if !heldOK || !standOK {
		t.Errorf("%s: the trees hold no block at %s", name, at)
		return
	}
	readings := sets.judging(live, next, i, j)
	destination, keeps := sets.agreed(live, next, i)
	keeps = keeps && destination == j
	if keeps != keep {
		t.Errorf("%s: the readings %s the stand-in %s, want it %s: %s", name, map[bool]string{true: "keep", false: "refuse"}[keeps],
			at, map[bool]string{true: "kept", false: "refused"}[keep], oracleDescribe(readings, live, next, i))
	}
}

func TestTheIndependentReadingsHoldTheTailOfAMoveAcrossRules(t *testing.T) {
	t.Parallel()
	findings, _, _, _, err := oracleJudge(alignRowsAcrossRulesLive, alignRowsAcrossRulesUpload, alignBudget, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Errorf("%s at %s: %s", finding.class, finding.at, finding.detail)
	}
	live := alignCostTree(t, alignRowsAcrossRulesLive, nil)
	next, err := parseUnstamped(alignRowsAcrossRulesUpload, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	written := writtenBlockIDs(next)
	got := alignForTest(live, next, written, alignBudget)
	if failure, _ := theWholeSearchAgrees(live, next, written, got); failure != "" {
		t.Fatalf("the alignment departs from the readings of the whole normalized trees: %s", failure)
	}
	planted := *got
	planted.pairs = maps.Clone(got.pairs)
	for _, held := range live.Children[6:] {
		delete(planted.pairs, held)
	}
	if failure, _ := theWholeSearchAgrees(live, next, written, &planted); failure == "" {
		t.Error("the readings of the whole normalized trees accept the unchanged tail left unpaired, as a cut across parts left it")
	}
}

func TestTheNetsFailAPartReportedDegradedWithinItsShare(t *testing.T) {
	t.Parallel()
	liveText, uploadText := oracleText([]byte("SaSb"), false), oracleText([]byte("SbSa"), false)
	budgetFindings := func(plant func(*alignedUpload)) []oracleFinding {
		t.Helper()
		findings, _, _, _, err := oracleJudge(liveText, uploadText, alignBudget, plant)
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(findings, func(finding oracleFinding) bool { return finding.check != "budget" })
	}
	if honest := budgetFindings(nil); len(honest) > 0 {
		t.Fatalf("the judge finds %+v in an upload aligned within its shares", honest)
	}
	planted := 0
	findings := budgetFindings(func(got *alignedUpload) {
		for at := range got.parts {
			if got.parts[at].strictComplete && !got.parts[at].degraded {
				got.parts[at].degraded = true
				got.degraded++
				planted++
				return
			}
		}
	})
	if planted == 0 {
		t.Fatal("the judge reported no part degraded: it ran no budget net, or the upload has no part completed within its share")
	}
	if !slices.ContainsFunc(findings, func(finding oracleFinding) bool { return finding.detail != "" }) {
		t.Errorf("the judge passes a part reported degraded within its share: %+v", findings)
	}
}

type oracleStep struct {
	tokens  []byte
	origins []int
	edited  []bool
	kinds   string
}

func oracleSteps(seq oracleStep, fresh byte) []oracleStep {
	var out []oracleStep
	n := len(seq.tokens)
	with := func(kind string, tokens []byte, origins []int, edited []bool) {
		kinds := kind
		if seq.kinds != "" {
			kinds = seq.kinds + "+" + kind
		}
		out = append(out, oracleStep{tokens: tokens, origins: origins, edited: edited, kinds: kinds})
	}
	for at := range n {
		with("delete", slices.Delete(slices.Clone(seq.tokens), at, at+1), slices.Delete(slices.Clone(seq.origins), at, at+1), slices.Delete(slices.Clone(seq.edited), at, at+1))
	}
	for at := range n + 1 {
		for _, token := range []byte{'S', 'T', fresh} {
			with("insert", slices.Insert(slices.Clone(seq.tokens), at, token), slices.Insert(slices.Clone(seq.origins), at, -1), slices.Insert(slices.Clone(seq.edited), at, false))
		}
	}
	for at := range n {
		for _, token := range []byte{'S', 'T', fresh} {
			if token == seq.tokens[at] {
				continue
			}
			tokens, edited := slices.Clone(seq.tokens), slices.Clone(seq.edited)
			tokens[at], edited[at] = token, true
			with("edit", tokens, slices.Clone(seq.origins), edited)
		}
	}
	for from := range n {
		for to := from; to < n; to++ {
			for at := range n - (to - from) {
				if at == from {
					continue
				}
				move := func(values []int) []int {
					run := slices.Clone(values[from : to+1])
					rest := slices.Concat(values[:from], values[to+1:])
					return slices.Concat(rest[:at], run, rest[at:])
				}
				indexes := make([]int, n)
				for index := range indexes {
					indexes[index] = index
				}
				order := move(indexes)
				tokens, origins, edited := make([]byte, n), make([]int, n), make([]bool, n)
				for index, source := range order {
					tokens[index], origins[index], edited[index] = seq.tokens[source], seq.origins[source], seq.edited[source]
				}
				with("move", tokens, origins, edited)
			}
		}
	}
	return out
}

var oracleWords = map[byte]string{
	'S': "Same", 'T': "Twin", 'a': "Alpha", 'b': "Beta", 'c': "Gamma", 'd': "Delta", 'e': "Epsilon", 'x': "Inserted", 'y': "Added",
	'0': "Zero", '1': "One", '2': "Two", 'A': "Ay", 'B': "Bee", 'C': "Cee", 'D': "Dee",
}

var oracleCounts = []byte("012")

func oracleText(tokens []byte, table bool) string {
	var out strings.Builder
	if table {
		out.WriteString("| k | v |\n|---|---|\n")
	}
	for _, token := range tokens {
		word := oracleWords[token]
		if table {
			fmt.Fprintf(&out, "| %s | %s |\n", strings.ToLower(word[:1]), word)
		} else {
			out.WriteString(word + ".\n\n")
		}
	}
	if out.Len() == 0 {
		return "\n"
	}
	return out.String()
}

func oracleLives(n int) [][]byte {
	var out [][]byte
	var grow func(seq []byte, uniques byte)
	grow = func(seq []byte, uniques byte) {
		if len(seq) > 0 {
			out = append(out, slices.Clone(seq))
		}
		if len(seq) == n {
			return
		}
		grow(append(seq, 'S'), uniques)
		grow(append(seq, 'T'), uniques)
		grow(append(seq, 'a'+uniques), uniques+1)
	}
	grow(nil, 0)
	return out
}

func TestEveryStandInIsWhereEveryBestReadingKeepsItsBlock(t *testing.T) {
	t.Parallel()
	listed := os.Getenv("PMDOC_ORACLE")
	if listed == "" {
		t.Skip("PMDOC_ORACLE names no net")
	}
	nets := map[string]bool{}
	for _, net := range strings.Split(listed, ",") {
		switch net = strings.TrimSpace(net); net {
		case "paragraphs", "rows", "containers", "trees":
			nets[net] = true
		default:
			t.Fatalf("PMDOC_ORACLE names %q, which is no net: name paragraphs, rows, containers or trees, separated by commas", net)
		}
	}
	budget := alignBudget
	if value := os.Getenv("PMDOC_ORACLE_BUDGET"); value != "" {
		var err error
		if budget, err = strconv.Atoi(value); err != nil {
			t.Fatalf("PMDOC_ORACLE_BUDGET: %v", err)
		}
	}
	type job struct {
		live, upload string
		history      oracleStep
		table        bool
	}
	run := func(net string, produce func(jobs chan<- job)) {
		started := time.Now()
		jobs := make(chan job, 256)
		var mu sync.Mutex
		classes := map[string][]oracleFinding{}
		counts := map[string]int{}
		judged, histories := 0, 0
		var workers sync.WaitGroup
		for range 2 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for job := range jobs {
					findings, sets, live, next, err := oracleJudge(job.live, job.upload, budget, nil)
					if err != nil {
						t.Errorf("live %q, upload %q: %v", job.live, job.upload, err)
						continue
					}
					historyErr := ""
					if job.history.tokens != nil {
						historyErr = oracleHistoryRanks(job.history, job.table, sets.edited, live, next)
					}
					if failure, err := certainPlacesAgreeOnTexts(job.live, job.upload); err != nil {
						t.Errorf("live %q, upload %q: %v", job.live, job.upload, err)
					} else if failure != "" {
						findings = append(findings, oracleFinding{check: "judge", class: "judge certain places", live: job.live, upload: job.upload, detail: failure})
					}
					mu.Lock()
					judged++
					if judged%20000 == 0 {
						fmt.Fprintf(os.Stderr, "%s: %d judged in %s\n", net, judged, time.Since(started).Round(time.Second))
					}
					if job.history.tokens != nil {
						histories++
					}
					if historyErr != "" {
						t.Errorf("live %q, upload %q: %s", job.live, job.upload, historyErr)
					}
					edits := "no edit in the best readings"
					if slices.ContainsFunc(sets.edited, func(reading oracleReading) bool { return reading.edits > 0 }) {
						edits = "an edit in a best reading"
					}
					for _, finding := range findings {
						class := finding.class + " [" + edits
						if job.history.kinds != "" {
							class += "; steps " + job.history.kinds
						}
						class += "]"
						counts[class]++
						list := append(classes[class], finding)
						slices.SortStableFunc(list, func(a, b oracleFinding) int { return a.blocks - b.blocks })
						if len(list) > 3 {
							list = list[:3]
						}
						classes[class] = list
					}
					mu.Unlock()
				}
			}()
		}
		produce(jobs)
		close(jobs)
		workers.Wait()
		t.Logf("NET %s: judged %d uploads, %d of them against their history's reading, in %s", net, judged, histories, time.Since(started).Round(time.Second))
		names := make([]string, 0, len(classes))
		for name := range classes {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			t.Logf("CLASS %s / %s: %d findings", net, name, counts[name])
			for _, finding := range classes[name] {
				t.Logf("  live %q, upload %q, stand-in %s: %s", finding.live, finding.upload, finding.at, finding.detail)
			}
		}
		failing := 0
		for name, count := range counts {
			if strings.HasPrefix(name, "R3 ") || strings.HasPrefix(name, "R5 fail ") || strings.HasPrefix(name, "budget ") || strings.HasPrefix(name, "judge ") {
				failing += count
			}
		}
		if failing > 0 {
			t.Errorf("NET %s: %d stand-ins that a best reading refuses, blocks that keep their ids where every reading keeps them and do not stand in, blocks left undecided at the alignment's budget, or certain places that the whole search puts elsewhere or refuses", net, failing)
		}
	}
	siblings := func(table bool) func(jobs chan<- job) {
		return func(jobs chan<- job) {
			for _, tokens := range oracleLives(5) {
				origins := make([]int, len(tokens))
				for at := range origins {
					origins[at] = at
				}
				start := oracleStep{tokens: tokens, origins: origins, edited: make([]bool, len(tokens))}
				seen := map[string]bool{string(tokens): true}
				for _, one := range oracleSteps(start, 'x') {
					for _, upload := range append([]oracleStep{one}, oracleSteps(one, 'y')...) {
						if seen[string(upload.tokens)] {
							continue
						}
						seen[string(upload.tokens)] = true
						jobs <- job{live: oracleText(tokens, table), upload: oracleText(upload.tokens, table), history: upload, table: table}
					}
				}
			}
		}
	}
	if nets["paragraphs"] {
		run("paragraphs", siblings(false))
	}
	if nets["rows"] {
		run("rows", siblings(true))
	}
	if nets["containers"] {
		run("containers", func(jobs chan<- job) {
			for _, live := range oracleNetLives() {
				liveText, ok := oracleNetText(live)
				if !ok {
					continue
				}
				seen := map[string]bool{liveText: true}
				for _, one := range oracleNetSteps(oracleNetUpload{root: live}, 'x') {
					for _, upload := range append([]oracleNetUpload{one}, oracleNetSteps(one, 'y')...) {
						text, ok := oracleNetText(upload.root)
						if !ok || seen[text] {
							continue
						}
						seen[text] = true
						jobs <- job{live: liveText, upload: text, history: oracleStep{kinds: upload.kinds}}
					}
				}
			}
		})
	}
	if nets["trees"] {
		run("trees", func(jobs chan<- job) {
			random := rand.New(rand.NewPCG(7439, 1))
			for range 20000 {
				live, upload, ok := oracleDrawnPair(random)
				if ok {
					jobs <- job{live: live, upload: upload}
				}
			}
		})
	}
}

func oracleNetLives() []*oracleDrawn {
	var counts [][]byte
	var grow func(seq []byte, fresh byte)
	grow = func(seq []byte, fresh byte) {
		if len(seq) == 4 {
			counts = append(counts, slices.Clone(seq))
			return
		}
		for _, count := range oracleCounts {
			if count > fresh {
				break
			}
			next := fresh
			if count == fresh {
				next++
			}
			grow(append(seq, count), next)
		}
	}
	grow(nil, oracleCounts[0])
	container := func(kind, first, second byte) *oracleDrawn {
		if kind == 'l' {
			return &oracleDrawn{kind: 'l', children: []*oracleDrawn{oracleNetItem(first), oracleNetItem(second)}}
		}
		return &oracleDrawn{kind: 't', children: []*oracleDrawn{oracleNetRow('h', 'A', 'B'), oracleNetRow('r', first, second)}}
	}
	var lives []*oracleDrawn
	for _, kinds := range []string{"tt", "tl", "lt", "ll"} {
		for _, seq := range counts {
			one, two := container(kinds[0], seq[0], seq[1]), container(kinds[1], seq[2], seq[3])
			lives = append(lives,
				&oracleDrawn{kind: 'q', children: []*oracleDrawn{{kind: 'p', token: 'a'}, one, two, {kind: 'p', token: 'b'}}},
				&oracleDrawn{kind: 'q', children: []*oracleDrawn{oracleCopy(one), {kind: 'p', token: 'a'}, oracleCopy(two)}})
		}
	}
	return lives
}

func oracleNetItem(count byte) *oracleDrawn {
	return &oracleDrawn{kind: 'i', children: []*oracleDrawn{{kind: 'p', token: count}}}
}

func oracleNetRow(kind byte, tokens ...byte) *oracleDrawn {
	row := &oracleDrawn{kind: kind}
	for _, token := range tokens {
		row.children = append(row.children, &oracleDrawn{kind: 'c', children: []*oracleDrawn{{kind: 'p', token: token}}})
	}
	return row
}

type oracleNetUpload struct {
	root  *oracleDrawn
	kinds string
}

func oracleNetSteps(from oracleNetUpload, fresh byte) []oracleNetUpload {
	var out []oracleNetUpload
	step := func(kind string, change func(root *oracleDrawn)) {
		root := oracleCopy(from.root)
		change(root)
		kinds := kind
		if from.kinds != "" {
			kinds = from.kinds + "+" + kind
		}
		out = append(out, oracleNetUpload{root: root, kinds: kinds})
	}
	top := from.root.children
	n := len(top)
	for at := range n {
		step("delete", func(root *oracleDrawn) { root.children = slices.Delete(root.children, at, at+1) })
		for to := range n {
			if to != at {
				step("move", func(root *oracleDrawn) {
					block := root.children[at]
					root.children = slices.Insert(slices.Delete(root.children, at, at+1), to, block)
				})
			}
		}
		if kind := top[at].kind; kind == 't' || kind == 'l' {
			for to := range n + 1 {
				step("copy", func(root *oracleDrawn) {
					root.children = slices.Insert(root.children, to, oracleCopy(root.children[at]))
				})
			}
		}
	}
	for to := range n + 1 {
		for _, token := range append(slices.Clone(oracleCounts), fresh) {
			step("insert", func(root *oracleDrawn) {
				root.children = slices.Insert(root.children, to, &oracleDrawn{kind: 'p', token: token})
			})
		}
	}
	var counts [][]int
	for at, block := range top {
		switch block.kind {
		case 'p':
			if slices.Contains(oracleCounts, block.token) {
				counts = append(counts, []int{at})
			}
		case 'l':
			for item := range block.children {
				counts = append(counts, []int{at, item, 0})
			}
		case 't':
			for row := 1; row < len(block.children); row++ {
				for cell := range block.children[row].children {
					counts = append(counts, []int{at, row, cell, 0})
				}
			}
		}
	}
	for _, path := range counts {
		for _, token := range oracleCounts {
			if token == oracleNetAt(from.root, path).token {
				continue
			}
			step("edit", func(root *oracleDrawn) { oracleNetAt(root, path).token = token })
		}
	}
	for at, block := range top {
		switch block.kind {
		case 'l':
			for to := range len(block.children) + 1 {
				for _, token := range oracleCounts {
					step("insert item", func(root *oracleDrawn) {
						list := root.children[at]
						list.children = slices.Insert(list.children, to, oracleNetItem(token))
					})
				}
			}
			for item := range block.children {
				if len(block.children) > 1 {
					step("delete item", func(root *oracleDrawn) {
						list := root.children[at]
						list.children = slices.Delete(list.children, item, item+1)
					})
				}
				for into, other := range top {
					if other.kind != 'l' {
						continue
					}
					places := len(other.children) + 1
					if into == at {
						places = len(other.children)
					}
					for to := range places {
						if into == at && to == item {
							continue
						}
						step("move item", func(root *oracleDrawn) {
							list := root.children[at]
							moved := list.children[item]
							list.children = slices.Delete(list.children, item, item+1)
							target := root.children[into]
							target.children = slices.Insert(target.children, to, moved)
						})
					}
				}
			}
		case 't':
			for row := 1; row < len(block.children); row++ {
				for to := 1; to <= len(block.children); to++ {
					step("copy row", func(root *oracleDrawn) {
						table := root.children[at]
						table.children = slices.Insert(table.children, to, oracleCopy(table.children[row]))
					})
				}
				if len(block.children) > 2 {
					step("delete row", func(root *oracleDrawn) {
						table := root.children[at]
						table.children = slices.Delete(table.children, row, row+1)
					})
				}
			}
		}
	}
	return out
}

func oracleNetAt(root *oracleDrawn, path []int) *oracleDrawn {
	block := root
	for _, at := range path {
		block = block.children[at]
	}
	return block
}

func oracleNetText(root *oracleDrawn) (string, bool) {
	var text strings.Builder
	oracleRender(root.children, "", &text)
	if text.Len() == 0 {
		return "\n", len(root.children) == 0
	}
	parsed, err := Parse(text.String())
	return text.String(), err == nil && oracleSameShape(root.children, blockChildren(parsed))
}

func oracleHistoryRanks(history oracleStep, table bool, readings []oracleReading, live, next *oracleTree) string {
	match := make([]int, len(live.nodes))
	changed := make([]bool, len(live.nodes))
	for at := range match {
		match[at] = -1
	}
	pair := func(i, j int, edit bool) {
		for offset := range live.ends[i] - i {
			match[i+offset] = j + offset
			changed[i+offset] = edit && live.keys[i+offset] != next.keys[j+offset]
		}
	}
	rows := live.roots
	nextRows := next.roots
	if table {
		match[0], changed[0] = 0, live.keys[0] != next.keys[0]
		rows, nextRows = live.children[0], next.children[0]
		pair(rows[0], nextRows[0], false)
		rows, nextRows = rows[1:], nextRows[1:]
	}
	for at, origin := range history.origins {
		if origin >= 0 {
			pair(rows[origin], nextRows[at], history.edited[at])
		}
	}
	unchanged, edits := 0, 0
	for i, j := range match {
		switch {
		case j < 0:
		case changed[i]:
			edits++
		default:
			unchanged++
		}
	}
	moves, valid := oracleMoves(live, next, match, changed, nil)
	if !valid {
		for i := range match {
			if changed[i] {
				match[i], changed[i] = -1, false
				edits--
			}
		}
		moves, valid = oracleMoves(live, next, match, changed, nil)
		if !valid {
			return "the history's reading is no reading"
		}
	}
	best := readings[0]
	switch {
	case unchanged > best.unchanged:
		return fmt.Sprintf("the history's reading keeps %d unchanged, above the best found's %d", unchanged, best.unchanged)
	case unchanged == best.unchanged && moves < best.moves:
		return fmt.Sprintf("the history's reading moves %d, below the best found's %d", moves, best.moves)
	case unchanged == best.unchanged && moves == best.moves && edits > best.edits:
		return fmt.Sprintf("the history's reading edits %d in place, above the best found's %d", edits, best.edits)
	}
	return ""
}

type oracleDrawn struct {
	kind     byte
	token    byte
	children []*oracleDrawn
}

func oracleDrawTable(random *rand.Rand, budget *int) *oracleDrawn {
	columns := 2 + random.IntN(2)
	row := func(kind byte, token func(int) byte) *oracleDrawn {
		drawn := &oracleDrawn{kind: kind}
		for at := range columns {
			drawn.children = append(drawn.children, &oracleDrawn{kind: 'c', children: []*oracleDrawn{{kind: 'p', token: token(at)}}})
		}
		return drawn
	}
	table := &oracleDrawn{kind: 't', children: []*oracleDrawn{row('h', func(at int) byte { return "ABC"[at] })}}
	for range 1 + random.IntN(3) {
		table.children = append(table.children, row('r', func(int) byte { return oracleCounts[random.IntN(len(oracleCounts))] }))
	}
	*budget -= 2 * columns * len(table.children)
	return table
}

func oracleDraw(random *rand.Rand, depth int, budget *int) *oracleDrawn {
	tokens := []byte("SSTTabcd")
	*budget--
	if depth == 0 && *budget >= 4 && random.IntN(5) == 0 {
		return oracleDrawTable(random, budget)
	}
	if depth >= 2 || *budget <= 1 || random.IntN(3) > 0 {
		return &oracleDrawn{kind: 'p', token: tokens[random.IntN(len(tokens))]}
	}
	if random.IntN(2) == 0 {
		quote := &oracleDrawn{kind: 'q'}
		for range 1 + random.IntN(2) {
			if *budget <= 0 {
				break
			}
			quote.children = append(quote.children, oracleDraw(random, depth+1, budget))
		}
		if len(quote.children) == 0 {
			return &oracleDrawn{kind: 'p', token: 'S'}
		}
		return quote
	}
	list := &oracleDrawn{kind: 'l'}
	for range 1 + random.IntN(2) {
		if *budget <= 1 {
			break
		}
		*budget--
		item := &oracleDrawn{kind: 'i', children: []*oracleDrawn{{kind: 'p', token: tokens[random.IntN(len(tokens))]}}}
		*budget--
		if *budget > 0 && random.IntN(2) == 0 {
			item.children = append(item.children, oracleDraw(random, depth+1, budget))
		}
		list.children = append(list.children, item)
	}
	if len(list.children) == 0 {
		return &oracleDrawn{kind: 'p', token: 'T'}
	}
	return list
}

func oracleCopy(block *oracleDrawn) *oracleDrawn {
	out := &oracleDrawn{kind: block.kind, token: block.token}
	for _, child := range block.children {
		out.children = append(out.children, oracleCopy(child))
	}
	return out
}

func oracleRender(blocks []*oracleDrawn, prefix string, out *strings.Builder) {
	for at, block := range blocks {
		if at > 0 {
			out.WriteString(strings.TrimRight(prefix, " ") + "\n")
		}
		switch block.kind {
		case 'p':
			out.WriteString(prefix + oracleWords[block.token] + ".\n")
		case 'q':
			oracleRender(block.children, prefix+"> ", out)
		case 't':
			for index, row := range block.children {
				out.WriteString(prefix + "|")
				for _, cell := range row.children {
					out.WriteString(" " + oracleWords[cell.children[0].token] + " |")
				}
				out.WriteString("\n")
				if index == 0 {
					out.WriteString(prefix + "|" + strings.Repeat(" --- |", len(row.children)) + "\n")
				}
			}
		case 'l':
			for index, item := range block.children {
				if index > 0 {
					out.WriteString(strings.TrimRight(prefix, " ") + "\n")
				}
				var inner strings.Builder
				oracleRender(item.children, "", &inner)
				for line, text := range strings.Split(strings.TrimSuffix(inner.String(), "\n"), "\n") {
					switch {
					case line == 0:
						out.WriteString(prefix + "- " + text + "\n")
					case text == "":
						out.WriteString(strings.TrimRight(prefix, " ") + "\n")
					default:
						out.WriteString(prefix + "  " + text + "\n")
					}
				}
			}
		}
	}
}

func oracleContainers(root *oracleDrawn) []*oracleDrawn {
	var out []*oracleDrawn
	var walk func(block *oracleDrawn)
	walk = func(block *oracleDrawn) {
		if !strings.ContainsRune("lthrc", rune(block.kind)) {
			out = append(out, block)
		}
		for _, child := range block.children {
			walk(child)
		}
	}
	walk(root)
	return out
}

func oracleHolds(block, inner *oracleDrawn) bool {
	if block == inner {
		return true
	}
	for _, child := range block.children {
		if oracleHolds(child, inner) {
			return true
		}
	}
	return false
}

func oracleDrawnStep(random *rand.Rand, root *oracleDrawn) {
	containers := oracleContainers(root)
	var lists, tables []*oracleDrawn
	var walk func(block *oracleDrawn)
	walk = func(block *oracleDrawn) {
		switch block.kind {
		case 'l':
			lists = append(lists, block)
		case 't':
			tables = append(tables, block)
		}
		for _, child := range block.children {
			walk(child)
		}
	}
	walk(root)
	if len(tables) > 0 && random.IntN(2) == 0 {
		oracleTableStep(random, tables)
		return
	}
	tokens := []byte("STxy")
	switch random.IntN(4) {
	case 0:
		holders := append(slices.Clone(containers), lists...)
		from := holders[random.IntN(len(holders))]
		if len(from.children) == 0 {
			return
		}
		start := random.IntN(len(from.children))
		end := start + random.IntN(len(from.children)-start)
		run := slices.Clone(from.children[start : end+1])
		var targets []*oracleDrawn
		for _, holder := range holders {
			if (holder.kind == 'l') != (from.kind == 'l') {
				continue
			}
			inside := false
			for _, block := range run {
				inside = inside || oracleHolds(block, holder)
			}
			if !inside {
				targets = append(targets, holder)
			}
		}
		to := targets[random.IntN(len(targets))]
		from.children = slices.Delete(from.children, start, end+1)
		at := random.IntN(len(to.children) + 1)
		to.children = slices.Insert(to.children, at, run...)
	case 1:
		to := containers[random.IntN(len(containers))]
		to.children = slices.Insert(to.children, random.IntN(len(to.children)+1), &oracleDrawn{kind: 'p', token: tokens[random.IntN(len(tokens))]})
	case 2:
		holders := append(slices.Clone(containers), lists...)
		from := holders[random.IntN(len(holders))]
		if len(from.children) > 0 {
			at := random.IntN(len(from.children))
			from.children = slices.Delete(from.children, at, at+1)
		}
	default:
		var paragraphs []*oracleDrawn
		var find func(block *oracleDrawn)
		find = func(block *oracleDrawn) {
			if block.kind == 'p' {
				paragraphs = append(paragraphs, block)
			}
			if block.kind != 't' {
				for _, child := range block.children {
					find(child)
				}
			}
		}
		find(root)
		if len(paragraphs) > 0 {
			paragraphs[random.IntN(len(paragraphs))].token = tokens[random.IntN(len(tokens))]
		}
	}
}

func oracleTableStep(random *rand.Rand, tables []*oracleDrawn) {
	table := tables[random.IntN(len(tables))]
	rows := table.children[1:]
	columns := len(table.children[0].children)
	switch random.IntN(5) {
	case 0:
		row := rows[random.IntN(len(rows))]
		row.children[random.IntN(columns)].children[0].token = oracleCounts[random.IntN(len(oracleCounts))]
	case 1:
		if columns > 3 {
			return
		}
		at := random.IntN(columns + 1)
		for index, row := range table.children {
			token := byte('D')
			if index > 0 {
				token = oracleCounts[random.IntN(len(oracleCounts))]
			}
			row.children = slices.Insert(row.children, at, &oracleDrawn{kind: 'c', children: []*oracleDrawn{{kind: 'p', token: token}}})
		}
	case 2:
		if columns < 3 {
			return
		}
		at := random.IntN(columns)
		for _, row := range table.children {
			row.children = slices.Delete(row.children, at, at+1)
		}
	case 3:
		if at := 1 + random.IntN(len(rows)); len(rows) > 1 {
			table.children = slices.Delete(table.children, at, at+1)
		} else {
			copied := oracleCopy(rows[random.IntN(len(rows))])
			table.children = slices.Insert(table.children, 1+random.IntN(len(rows)+1), copied)
		}
	default:
		start := random.IntN(len(rows))
		end := start + random.IntN(len(rows)-start)
		run := slices.Clone(rows[start : end+1])
		var targets []*oracleDrawn
		for _, other := range tables {
			if len(other.children[0].children) == columns {
				targets = append(targets, other)
			}
		}
		table.children = slices.Delete(table.children, 1+start, 2+end)
		to := targets[random.IntN(len(targets))]
		to.children = slices.Insert(to.children, 1+random.IntN(len(to.children)), run...)
	}
}

func oracleDrawnPair(random *rand.Rand) (string, string, bool) {
	budget := 8
	root := &oracleDrawn{kind: 'q'}
	for budget > 0 && len(root.children) < 4 {
		root.children = append(root.children, oracleDraw(random, 0, &budget))
	}
	upload := oracleCopy(root)
	for range 2 {
		oracleDrawnStep(random, upload)
	}
	var liveText, uploadText strings.Builder
	oracleRender(root.children, "", &liveText)
	oracleRender(upload.children, "", &uploadText)
	for _, drawn := range []struct {
		root *oracleDrawn
		text string
	}{{root, liveText.String()}, {upload, uploadText.String()}} {
		parsed, err := Parse(drawn.text)
		if err != nil || !oracleSameShape(drawn.root.children, blockChildren(parsed)) {
			return "", "", false
		}
	}
	if liveText.String() == uploadText.String() {
		return "", "", false
	}
	return liveText.String(), uploadText.String(), true
}

func oracleSameShape(drawn []*oracleDrawn, parsed []*Node) bool {
	if len(drawn) != len(parsed) {
		return false
	}
	for at, block := range drawn {
		want := map[byte]string{'p': "paragraph", 'q': "blockquote", 'l': "bullet_list", 'i': "list_item", 't': "table", 'h': "table_header_row", 'r': "table_row", 'c': "table_cell"}[block.kind]
		if block.kind == 'c' && parsed[at].Type == "table_header" {
			want = "table_header"
		}
		if parsed[at].Type != want || (block.kind != 'p' && len(block.children) == 0) {
			return false
		}
		if block.kind == 'i' && block.children[0].kind != 'p' {
			return false
		}
		if !oracleSameShape(block.children, blockChildren(parsed[at])) {
			return false
		}
	}
	return true
}
