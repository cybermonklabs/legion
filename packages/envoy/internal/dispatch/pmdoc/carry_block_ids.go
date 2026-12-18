package pmdoc

import (
	"slices"
	"strconv"
)

// StandInBlocks pairs each block of live with the one block of next, a whole document's markdown
// parsed and carried over live, that stands in its place: that block unchanged, or that block
// changed in place, where no other block of the live document or of the upload could stand in
// the same place. An upload writes an anchor's mark again only inside the block standing for the
// one that held it (docs' ReplaceText), so a block with no stand-in leaves its anchors with no
// mark.
//
// written is the id each block of next names in the markdown, by the block's path
// (writtenBlockIDs), which the parse records before it carries or mints any id: a carried id
// says only that the carry paired the two blocks, and a minted one says nothing at all. The
// answer is keyed by the block of live itself and not by its id, since a live document can hold
// one id on two blocks until a settlement repairs it, and two marks in two such blocks must find
// two blocks.
//
// The rules run at each parent the two trees share, from the document down:
//
//  1. A written id decides. An uploaded block whose markdown names an id stands for the live
//     block of that id where exactly one live block holds it and exactly one uploaded block
//     names it; where more hold or name it, it stands only for a live holder of that id at its
//     own parent, by the third rule, and never by the fourth. A live block whose place an
//     uploaded block naming another id takes has no stand-in, as the carry treats a typed block
//     whose written id differs as another block (carryKept).
//  2. A move decides next. An uploaded block that holds the content of one live block that no
//     other block of either text holds (uniqueMoves), and that keeps that block's id, stands for
//     it under whatever parent the upload put it.
//  3. Unchanged blocks of one content stand for each other in order, where the live parent and
//     the uploaded parent hold the same count of blocks of that content. Where the counts differ
//     - two equal paragraphs, one of them deleted - no block of that content stands in.
//  4. Between two neighbours that stand for each other, or a parent's start and end, the blocks
//     left form two runs. One live block against one uploaded block stands in whatever their
//     types: that block changed in place. In a longer run two blocks stand for each other only
//     where their type occurs once in each run, since a second block of that type could stand in
//     the same place. An uploaded block whose markdown names an id is left out of these runs.
//  5. The children of two blocks that stand for each other are paired again by the same rules.
//
// live is compared with its anchor marks stripped, which the markdown never holds, as
// carryBlockIDs compares it; the answer names the blocks of live itself.
func StandInBlocks(live, next *Node, written map[string]string) map[*Node]*Node {
	if live == nil || next == nil {
		return nil
	}
	compared := StripAnchorMarks(live)
	search := standIns{
		writtenID: map[*Node]string{},
		writers:   map[string]int{},
		holders:   map[string][]*Node{},
		pairs:     map[*Node]*Node{},
		stood:     map[*Node]struct{}{},
		nextHash:  contentHashes(next),
		liveHash:  contentHashes(compared),
	}
	search.readWritten(next, "", written)
	search.readHolders(compared)
	for _, block := range search.named {
		id := search.writtenID[block]
		if holders := search.holders[id]; search.writers[id] == 1 && len(holders) == 1 {
			search.stand(holders[0], block)
		}
	}
	for _, move := range uniqueMoves(next, compared, search.nextHash, search.liveHash) {
		if id, carried := storedBlockID(move.next); carried && id == move.live.ID() {
			search.stand(move.live, move.next)
		}
	}
	search.queue = append(search.queue, standInPair{live: compared, next: next})
	for len(search.queue) > 0 {
		pair := search.queue[0]
		search.queue = search.queue[1:]
		search.pairChildren(pair.live, pair.next)
	}
	if len(search.pairs) == 0 {
		return nil
	}
	stands := make(map[*Node]*Node, len(search.pairs))
	liveTwins(live, compared, search.pairs, stands)
	return stands
}

// standInPair is two blocks that stand for each other, whose children StandInBlocks has still to
// pair.
type standInPair struct{ live, next *Node }

// standIns is one run of StandInBlocks: what the upload's markdown named, what the live document
// holds, and the pairs found so far.
type standIns struct {
	// named is every block of the upload whose markdown names an id, in document order;
	// writtenID is the id each of them names and writers how many of them name each id.
	named     []*Node
	writtenID map[*Node]string
	writers   map[string]int
	// repaired holds, for each uploaded block the parse gave another id than its markdown named,
	// the block as that markdown wrote it (unchanged).
	repaired map[*Node]*Node
	// holders is the live blocks holding each id, in document order: a live document can hold one
	// id on two blocks until a settlement repairs it.
	holders map[string][]*Node
	pairs   map[*Node]*Node
	stood   map[*Node]struct{}
	queue   []standInPair
	// nextHash and liveHash are the content hash of each node of the upload and of live
	// (contentHashes), which bucket the blocks the third rule compares.
	nextHash, liveHash map[*Node]uint64
}

// readWritten records each block of node whose markdown named an id, path being the path of node
// itself (writtenBlockIDs).
func (s *standIns) readWritten(node *Node, path string, written map[string]string) {
	for index, child := range blockChildren(node) {
		key := blockPathKey(path, index)
		if id, names := written[key]; names {
			s.named = append(s.named, child)
			s.writtenID[child] = id
			s.writers[id]++
		}
		s.readWritten(child, key, written)
	}
}

// readHolders records the blocks of node holding each id, in document order.
func (s *standIns) readHolders(node *Node) {
	for _, child := range blockChildren(node) {
		if id, carried := storedBlockID(child); carried {
			s.holders[id] = append(s.holders[id], child)
		}
		s.readHolders(child)
	}
}

// stand records that next stands for live, and leaves their children to be paired in turn (the
// fifth rule). A block already paired keeps the pair it has: the rules run in their order, and
// an earlier one decides.
func (s *standIns) stand(live, next *Node) {
	if _, paired := s.pairs[live]; paired {
		return
	}
	if _, taken := s.stood[next]; taken {
		return
	}
	s.pairs[live] = next
	s.stood[next] = struct{}{}
	s.queue = append(s.queue, standInPair{live: live, next: next})
}

// pairChildren pairs the block children of two blocks that stand for each other by the third
// and fourth rules; the first two have run over the whole document already.
func (s *standIns) pairChildren(liveParent, nextParent *Node) {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	if len(liveKids) == 0 || len(nextKids) == 0 {
		return
	}
	s.standUnchanged(liveKids, nextKids)
	s.standRuns(liveKids, nextKids)
}

// standUnchanged is the third rule: unchanged blocks of one content stand for each other in
// order, where both parents hold the same count of blocks of that content. The count is of the
// parent's blocks, not of the ones still free, so a block the first rule took counts where it
// stands.
//
// The blocks of one bucket (contentHashes) fall in classes of one content, and an uploaded block
// is read against one block of each class, so a parent of many equal blocks costs one comparison
// a block and not one a pair. An uploaded block whose markdown names an id holds that id to the
// live block's, which a class does not share, so it is read against each live block of its bucket.
func (s *standIns) standUnchanged(liveKids, nextKids []*Node) {
	liveBuckets, nextBuckets := blockBuckets(liveKids, s.liveHash), blockBuckets(nextKids, s.nextHash)
	for bucket, nextIn := range nextBuckets {
		liveIn, held := liveBuckets[bucket]
		if !held {
			continue
		}
		classOf, reps := contentClasses(liveKids, liveIn)
		// classNext is how many uploaded blocks naming no id hold each class's content, and
		// matches the live blocks of the bucket each uploaded block holds the content of: its
		// class's, or for one naming an id, those it holds the content of one by one.
		classNext := make([]int, len(reps))
		matches := make([][]int, len(nextIn))
		named := make([]int, len(liveIn))
		for next, nextAt := range nextIn {
			uploaded := nextKids[nextAt]
			if _, names := s.writtenID[uploaded]; names {
				for live, liveAt := range liveIn {
					if s.unchanged(uploaded, liveKids[liveAt]) {
						matches[next] = append(matches[next], live)
						named[live]++
					}
				}
				continue
			}
			for class, rep := range reps {
				if s.unchanged(uploaded, liveKids[rep]) {
					classNext[class]++
					for live := range liveIn {
						if classOf[live] == class {
							matches[next] = append(matches[next], live)
						}
					}
					break
				}
			}
		}
		// Each live block takes the first free uploaded block holding its content, in order,
		// where the two counts agree.
		standing := make([][]int, len(liveIn))
		for next, lives := range matches {
			for _, live := range lives {
				standing[live] = append(standing[live], next)
			}
		}
		for live, liveAt := range liveIn {
			block := liveKids[liveAt]
			if _, paired := s.pairs[block]; paired {
				continue
			}
			count := classNext[classOf[live]] + named[live]
			for _, next := range standing[live] {
				uploaded := nextKids[nextIn[next]]
				if _, taken := s.stood[uploaded]; taken || len(matches[next]) != count {
					continue
				}
				s.stand(block, uploaded)
				break
			}
		}
	}
}

// contentClasses partitions the live blocks of one bucket, by their indexes in kids, into classes
// of one content, ids and a typed block's server state left out (unchangedContentAttrs): classOf
// is each block's class, by its place in bucket, and reps the index in kids of the first block of
// each class.
func contentClasses(kids []*Node, bucket []int) (classOf []int, reps []int) {
	classOf = make([]int, len(bucket))
	for at, index := range bucket {
		classOf[at] = -1
		for class, rep := range reps {
			if equalNode(kids[index], kids[rep], unchangedContentAttrs) {
				classOf[at] = class
				break
			}
		}
		if classOf[at] < 0 {
			classOf[at] = len(reps)
			reps = append(reps, index)
		}
	}
	return classOf, reps
}

// unchanged reports whether an uploaded block leaves a live block as it stands, holding its id
// to the one its markdown named: a parse gives the second uploaded block naming one id a fresh
// one (EnsureBlockIDs), and what says whether the two blocks are one is the id the markdown
// wrote, not the one the repair left. The block is read through a copy of the node alone, which
// shares the children the comparison only reads.
func (s *standIns) unchanged(next, live *Node) bool {
	id, named := s.writtenID[next]
	if !named {
		return unchangedNode(next, live)
	}
	if carried, _ := storedBlockID(next); carried == id {
		return unchangedNode(next, live)
	}
	written, read := s.repaired[next]
	if !read {
		written = &Node{Type: next.Type, Text: next.Text, Attrs: next.Attrs.withID(id), Marks: next.Marks, Children: next.Children}
		if s.repaired == nil {
			s.repaired = map[*Node]*Node{}
		}
		s.repaired[next] = written
	}
	return unchangedNode(written, live)
}

// standRuns is the fourth rule: between two neighbours that stand for each other, or a parent's
// start and end, the blocks neither earlier rule paired form two runs, which stand in for each
// other only where nothing else could.
func (s *standIns) standRuns(liveKids, nextKids []*Node) {
	at := make(map[*Node]int, len(nextKids))
	for index, kid := range nextKids {
		at[kid] = index
	}
	type place struct{ live, next int }
	neighbours := make([]place, 0, len(liveKids))
	for index, kid := range liveKids {
		stand, paired := s.pairs[kid]
		if !paired {
			continue
		}
		// A block paired with one under another parent is no neighbour here: it stands for
		// nothing at this place, and the run around it is the run of the blocks left.
		if nextAt, here := at[stand]; here {
			neighbours = append(neighbours, place{live: index, next: nextAt})
		}
	}
	left := place{live: -1, next: -1}
	for index := 0; index <= len(neighbours); index++ {
		right := place{live: len(liveKids), next: len(nextKids)}
		if index < len(neighbours) {
			right = neighbours[index]
		}
		s.standRun(blocksBetween(liveKids, left.live, right.live), blocksBetween(nextKids, left.next, right.next))
		left = right
	}
}

// standRun pairs one run of live blocks with one run of uploaded blocks.
func (s *standIns) standRun(liveRun, nextRun []*Node) {
	live, next := s.freeBlocks(liveRun), s.freeUploaded(nextRun)
	if len(live) == 0 || len(next) == 0 {
		return
	}
	if len(live) == 1 && len(next) == 1 {
		s.stand(live[0], next[0])
		return
	}
	liveTypes, nextTypes := blockTypeCounts(live), blockTypeCounts(next)
	for _, block := range live {
		if liveTypes[block.Type] != 1 || nextTypes[block.Type] != 1 {
			continue
		}
		for _, uploaded := range next {
			if uploaded.Type == block.Type {
				s.stand(block, uploaded)
				break
			}
		}
	}
}

// freeBlocks is the blocks of a live run no rule has paired yet.
func (s *standIns) freeBlocks(run []*Node) []*Node {
	free := make([]*Node, 0, len(run))
	for _, block := range run {
		if _, paired := s.pairs[block]; !paired {
			free = append(free, block)
		}
	}
	return free
}

// freeUploaded is the blocks of an uploaded run the fourth rule weighs: those no rule has paired,
// without the blocks whose markdown names an id, which that id alone places.
func (s *standIns) freeUploaded(run []*Node) []*Node {
	free := make([]*Node, 0, len(run))
	for _, block := range run {
		if _, taken := s.stood[block]; taken {
			continue
		}
		if _, named := s.writtenID[block]; named {
			continue
		}
		free = append(free, block)
	}
	return free
}

// blocksBetween is the blocks standing between two neighbours, each named by its index, with the
// parent's start at -1 and its end at len(blocks). Two neighbours that crossed - the live blocks
// in one order and their stand-ins in another - leave nothing between them.
func blocksBetween(blocks []*Node, after, before int) []*Node {
	if after+1 >= before || before > len(blocks) {
		return nil
	}
	return blocks[after+1 : before]
}

// blockTypeCounts is how many blocks of each type run holds.
func blockTypeCounts(run []*Node) map[string]int {
	counts := make(map[string]int, len(run))
	for _, block := range run {
		counts[block.Type]++
	}
	return counts
}

// blockBuckets groups the blocks that could be of one content by their content hash
// (contentHashes), so the comparison that decides it runs inside a group alone.
func blockBuckets(blocks []*Node, hashes map[*Node]uint64) map[uint64][]int {
	buckets := make(map[uint64][]int, len(blocks))
	for index, block := range blocks {
		key := hashes[block]
		buckets[key] = append(buckets[key], index)
	}
	return buckets
}

// contentHashes is a hash of the content of each node of root, root included: its type, its text,
// the types of its marks and its children's hashes, in order. The attributes are left out, so two
// nodes unchangedNode holds equal share a hash whichever ids and server state each holds, and two
// that share one may still differ in an attribute: a pairing compares two subtrees only where
// their hashes agree.
func contentHashes(root *Node) map[*Node]uint64 {
	hashes := map[*Node]uint64{}
	var read func(node *Node) uint64
	read = func(node *Node) uint64 {
		hash := hashString(fnvOffset, node.Type)
		hash = hashString(hashByte(hash, 0), node.Text)
		for _, mark := range node.Marks {
			hash = hashString(hashByte(hash, 1), mark.Type)
		}
		for _, child := range node.Children {
			hash = hashUint64(hashByte(hash, 2), read(child))
		}
		hashes[node] = hash
		return hash
	}
	if root != nil {
		read(root)
	}
	return hashes
}

// FNV-1a, 64 bits (https://datatracker.ietf.org/doc/html/draft-eastlake-fnv), written out so a
// hash of a whole document allocates nothing per node.
const (
	fnvOffset uint64 = 14695981039346656037
	fnvPrime  uint64 = 1099511628211
)

func hashByte(hash uint64, b byte) uint64 { return (hash ^ uint64(b)) * fnvPrime }

func hashString(hash uint64, text string) uint64 {
	for index := 0; index < len(text); index++ {
		hash = hashByte(hash, text[index])
	}
	return hashByte(hash, 0xff)
}

func hashUint64(hash, value uint64) uint64 {
	for shift := 0; shift < 64; shift += 8 {
		hash = hashByte(hash, byte(value>>shift))
	}
	return hash
}

// liveTwins translates pairs, keyed by the blocks of the comparison copy, to the blocks of live
// standing at the same places: StripAnchorMarks changes marks and the text runs under them
// alone, so the two trees hold the same blocks in the same order.
func liveTwins(live, compared *Node, pairs map[*Node]*Node, stands map[*Node]*Node) {
	blocks, copies := blockChildren(live), blockChildren(compared)
	if len(blocks) != len(copies) {
		return
	}
	for index, copied := range copies {
		if stand, paired := pairs[copied]; paired {
			stands[blocks[index]] = stand
		}
		liveTwins(blocks[index], copied, pairs, stands)
	}
}

// UnchangedUploadedBlock reports whether next, a block of an upload, holds the content of live -
// the block of the live document it stands for - as it stands: a mark covering live's text at
// one offset covers the same text at that offset in next. The anchor marks a markdown never
// holds are left out, as are the block ids, which say what a block is and not what it holds:
// where a block of the upload stands for a live block, a markdown that named an id named that
// block's own (StandInBlocks), and an id the parse minted or repaired names nothing of the
// content.
func UnchangedUploadedBlock(next, live *Node) bool {
	return equalNode(next, StripAnchorMarks(live), unchangedContentAttrs)
}

// blockChildren is the blocks among node's children, in document order: every child but the
// inline nodes a textblock holds. The stand-in rules and the paths a parse records its written
// ids by count these alone, so a merge of two text runs cannot move a block's place.
func blockChildren(node *Node) []*Node {
	if node == nil {
		return nil
	}
	count := 0
	for _, child := range node.Children {
		if child != nil && !isInlineNodeType(child.Type) {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	blocks := make([]*Node, 0, count)
	for _, child := range node.Children {
		if child != nil && !isInlineNodeType(child.Type) {
			blocks = append(blocks, child)
		}
	}
	return blocks
}

// blockPathKey is the path of one block: its index among the block children of its parent, after
// the path of that parent, which is empty for the document.
func blockPathKey(parent string, index int) string {
	if parent == "" {
		return strconv.Itoa(index)
	}
	return parent + "/" + strconv.Itoa(index)
}

// writtenBlockIDs is the id each block of doc names, keyed by the block's path (blockPathKey). A
// parse records it before it carries or mints any id, so an upload can tell the ids its markdown
// wrote from the ids the carry and the stamp gave (StandInBlocks). Only a typed block's markdown
// names an id, so markdown naming none records nothing.
func writtenBlockIDs(doc *Node) map[string]string {
	var written map[string]string
	var read func(node *Node, path string)
	read = func(node *Node, path string) {
		for index, child := range blockChildren(node) {
			key := blockPathKey(path, index)
			if id, carried := storedBlockID(child); carried {
				if written == nil {
					written = map[string]string{}
				}
				written[key] = id
			}
			read(child, key)
		}
	}
	read(doc, "")
	return written
}

// carryBlockIDs gives each block of next, a whole document's markdown parsed over live, the id of
// the live block it leaves unchanged, where next names no id of its own for it. The markdown names
// no untyped block's id (GET /text renders none), so without this every such block took a fresh
// id, and Update wrote a blockId tombstone for each block of the document on every upload. A typed
// block's markdown names its id when it was rendered from the document, and that id is then part
// of what the block is; a body an agent composed names none, and an ask that took a fresh id there
// orphaned the ask row holding a person's answer and opened a second row on the same question. An
// untouched block keeping its id is what keeps an upload from writing those, and keeps an anchor
// or a reference keyed on the block on it.
//
// next's children are paired with live's by what they hold (carryChildren), so a block keeps its
// id wherever the upload put it among blocks it inserted, deleted or moved, and a block the upload
// moved without change keeps its own wherever it went, under another parent too, a typed block
// that names another id included, where no other block of either text holds its content
// (uniqueMoves). live is compared with its anchor marks
// stripped, which the markdown never holds, with every untyped block's id masked, and with a
// typed block's id masked too where next names none for it, along with the whole of that block's
// server state, which an upload resets (unchangedAttrs). An id goes to unchanged content, and to
// an untyped container the pairing keeps at its place though its contents changed, whose identity
// is that place rather than what it holds (carryKept). It goes onto nothing else: every other
// changed untyped block, a leaf included - an edited or retyped paragraph, heading, code block or
// frontmatter - a changed typed block whose markdown names no id, an unchanged block of a content
// another block of either text holds too that the subsequence leaves out, and every block the
// pairing pairs with nothing still take a fresh id from EnsureBlockIDs. An id next names anywhere
// is not carried, nor is one no ask row or anchor could store (storedBlockID). A repeat live
// carries may be carried to both holders, and EnsureBlockIDs keeps it for the first, as it would
// have.
func carryBlockIDs(next, live *Node) {
	if next == nil || live == nil {
		return
	}
	compared := StripAnchorMarks(live)
	carrier := blockIDCarrier{
		named:    blockIDCounts(next),
		moves:    map[*Node]*Node{},
		moved:    map[*Node]bool{},
		carried:  map[string]bool{},
		nextHash: contentHashes(next),
		liveHash: contentHashes(compared),
	}
	for _, move := range uniqueMoves(next, compared, carrier.nextHash, carrier.liveHash) {
		carrier.moves[move.next] = move.live
		carrier.moved[move.live] = true
	}
	carrier.carryChildren(next.Children, compared.Children)
	carrier.carryMoves(next)
}

// blockIDCarrier carries live's ids onto next (carryBlockIDs). named counts every id next names
// before any is carried, which no carried id may take. moves is each block of next that holds the
// content of one live block that no other block of either text holds (uniqueMoves), and moved is
// each of those live blocks: the pairing of children leaves both out, and carryMoves gives the
// one the other's ids wherever each stands. carried is each id carried so far, and nextHash and
// liveHash the content hash of each node of next and of live (contentHashes).
type blockIDCarrier struct {
	named              map[string]int
	moves              map[*Node]*Node
	moved              map[*Node]bool
	carried            map[string]bool
	nextHash, liveHash map[*Node]uint64
}

// carryChildren pairs next with live, a block's children in each tree, and carries live's ids
// over each pair. It pairs them in two passes:
//
//  1. One longest common subsequence of the two runs under unchangedChild (commonSubsequence):
//     each child in it is unchanged and stands among the others in the order it stood, so it
//     carries every id of its subtree, however many blocks an upload inserted, deleted or moved
//     around it.
//  2. The children the subsequence left stand in runs, one between each two neighbouring pairs of
//     it, and each run is paired as updateChildren pairs a fragment's children (carryRun), so a
//     list that gained an item keeps its id and its unchanged items theirs.
//
// A child that is one side of a move (uniqueMoves) stays out of both passes: carryMoves pairs it
// once every parent is paired, wherever the upload put it, and the run it stood in is not split
// around it, so a typed block an upload edited and moved a block past is still paired with its
// live block (carryNamed). What is left unpaired takes fresh ids. An id lands only on a child a
// pass has already taken, so nothing carried is compared again.
func (c blockIDCarrier) carryChildren(next, live []*Node) {
	nextChildren := normalizePNodeContent(next)
	liveChildren := normalizePNodeContent(live)
	nextTaken := make([]bool, len(nextChildren))
	liveTaken := make([]bool, len(liveChildren))
	nextAt := make([]int, 0, len(nextChildren))
	for index, child := range nextChildren {
		if !child.isText() && c.moves[child.element] != nil {
			nextTaken[index] = true
			continue
		}
		nextAt = append(nextAt, index)
	}
	liveAt := make([]int, 0, len(liveChildren))
	for index, child := range liveChildren {
		if !child.isText() && c.moved[child.element] {
			liveTaken[index] = true
			continue
		}
		liveAt = append(liveAt, index)
	}
	nextKeys := childHashes(nextChildren, nextAt, c.nextHash)
	liveKeys := childHashes(liveChildren, liveAt, c.liveHash)
	common := commonSubsequence(len(nextAt), len(liveAt), func(next, live int) bool {
		return nextKeys[next] == liveKeys[live] && unchangedChild(nextChildren[nextAt[next]], liveChildren[liveAt[live]])
	})
	for index, pair := range common {
		pair = childPair{next: nextAt[pair.next], live: liveAt[pair.live]}
		common[index] = pair
		c.carryUnchangedChild(nextChildren[pair.next], liveChildren[pair.live])
		nextTaken[pair.next], liveTaken[pair.live] = true, true
	}
	nextFrom, liveFrom := 0, 0
	for _, pair := range append(common, childPair{next: len(nextChildren), live: len(liveChildren)}) {
		c.carryRun(
			untakenChildren(nextChildren[nextFrom:pair.next], nextTaken[nextFrom:pair.next]),
			untakenChildren(liveChildren[liveFrom:pair.live], liveTaken[liveFrom:pair.live]),
		)
		nextFrom, liveFrom = pair.next+1, pair.live+1
	}
}

// childHashes is the content hash of each child of children at the indexes at, in their order: an
// element's own (contentHashes), or for a run of text nodes, the hashes of its nodes in order.
func childHashes(children []normalizedChild, at []int, hashes map[*Node]uint64) []uint64 {
	keys := make([]uint64, len(at))
	for index, child := range at {
		if !children[child].isText() {
			keys[index] = hashes[children[child].element]
			continue
		}
		key := hashByte(fnvOffset, 3)
		for _, run := range children[child].text {
			key = hashUint64(key, hashes[run])
		}
		keys[index] = key
	}
	return keys
}

// carryMoves gives each block of next that a move names (uniqueMoves) its live block's id, where
// neither next names that id nor a pairing carried it already, and its live block's subtree's
// ids. It reads node's blocks from the top down, so a moved container carries its whole subtree and
// its blocks are not weighed again. A typed block whose markdown names its live block's id holds
// it already and carries its subtree's; one whose markdown names another id is another block
// (carryKept), and an unchanged block inside it keeps its own all the same.
func (c blockIDCarrier) carryMoves(node *Node) {
	for _, block := range blockChildren(node) {
		if live := c.moves[block]; live != nil {
			named, holds := storedBlockID(block)
			id, storable := storedBlockID(live)
			if holds && named == id || !holds && storable && !c.carried[id] && c.named[id] == 0 {
				c.carryUnchanged(block, live)
				continue
			}
		}
		c.carryMoves(block)
	}
}

// movePair is a block of an upload and the one live block whose content it holds (uniqueMoves).
type movePair struct{ next, live *Node }

// uniqueMoves is each block of next, at any depth, in document order, that holds the content of
// exactly one block of live, anywhere in it, where no other block of next holds that content
// either: a block no other block of either text could be, wherever the upload put it.
//
// Blocks meet only within a bucket of one content hash (contentHashes), and inside a bucket the
// uploaded blocks fall in classes of one content (unchangedNode against the first block of each
// class), so each block is compared once with each class of its bucket, not with each block: a
// document of many equal blocks costs a pass, where a comparison of every pair would cost the
// square of their count.
func uniqueMoves(next, live *Node, nextHash, liveHash map[*Node]uint64) []movePair {
	var nextBlocks []*Node
	liveIn := map[uint64][]*Node{}
	var read func(node *Node, into func(*Node))
	read = func(node *Node, into func(*Node)) {
		for _, block := range blockChildren(node) {
			into(block)
			read(block, into)
		}
	}
	read(next, func(block *Node) { nextBlocks = append(nextBlocks, block) })
	read(live, func(block *Node) { liveIn[liveHash[block]] = append(liveIn[liveHash[block]], block) })
	// The classes of each bucket: the first uploaded block of each, how many uploaded blocks
	// hold its content, and the live blocks that do.
	type class struct {
		rep   *Node
		count int
		live  []*Node
	}
	classes := map[uint64][]*class{}
	classOf := make(map[*Node]*class, len(nextBlocks))
	for _, block := range nextBlocks {
		key := nextHash[block]
		if len(liveIn[key]) == 0 {
			continue
		}
		var found *class
		for _, candidate := range classes[key] {
			if unchangedNode(block, candidate.rep) {
				found = candidate
				break
			}
		}
		if found == nil {
			found = &class{rep: block}
			classes[key] = append(classes[key], found)
		}
		found.count++
		classOf[block] = found
	}
	// A live block of a bucket belongs to each class whose content it holds; one that belongs to
	// two holds the content of two classes and pairs with neither.
	ambiguous := map[*Node]bool{}
	for key, bucket := range classes {
		for _, held := range liveIn[key] {
			belongs := 0
			for _, candidate := range bucket {
				if unchangedNode(candidate.rep, held) {
					candidate.live = append(candidate.live, held)
					belongs++
				}
			}
			if belongs > 1 {
				ambiguous[held] = true
			}
		}
	}
	var moves []movePair
	for _, block := range nextBlocks {
		found := classOf[block]
		if found == nil || found.count != 1 || len(found.live) != 1 || ambiguous[found.live[0]] {
			continue
		}
		moves = append(moves, movePair{next: block, live: found.live[0]})
	}
	return moves
}

// untakenChildren is the children of run no pass of carryChildren has taken, taken[i] saying
// whether run[i] is.
func untakenChildren(run []normalizedChild, taken []bool) []normalizedChild {
	left := make([]normalizedChild, 0, len(run))
	for index, child := range run {
		if !taken[index] {
			left = append(left, child)
		}
	}
	return left
}

// childPair is an uploaded child and a live child, each by its index in its run.
type childPair struct{ next, live int }

// commonSubsequence is one longest common subsequence of two runs of n uploaded and m live
// children under same, as the pairs of indexes it holds, in order. It is Myers' difference
// algorithm in its linear-space form (http://www.xmailserver.org/diff2.pdf, section 4b), which
// reads same O((n+m)·d) times for a change of d children and holds O(n+m) numbers, so an upload
// that changes a few children of a long run costs about a pass over it. The common prefix and
// suffix of each part are paired before it is divided.
func commonSubsequence(n, m int, same func(next, live int) bool) []childPair {
	pairs := make([]childPair, 0, min(n, m))
	limit := (n+m+1)/2 + 1
	forward, backward := make([]int, 2*limit+2), make([]int, 2*limit+2)
	var solve func(n0, n1, m0, m1 int)
	solve = func(n0, n1, m0, m1 int) {
		for n0 < n1 && m0 < m1 && same(n0, m0) {
			pairs = append(pairs, childPair{next: n0, live: m0})
			n0, m0 = n0+1, m0+1
		}
		suffix := 0
		for n1-suffix > n0 && m1-suffix > m0 && same(n1-suffix-1, m1-suffix-1) {
			suffix++
		}
		n1, m1 = n1-suffix, m1-suffix
		if n0 < n1 && m0 < m1 {
			x, y, u, v, d := middleSnake(n0, n1, m0, m1, same, forward, backward, limit)
			if d > 1 {
				solve(n0, n0+x, m0, m0+y)
			}
			for step := range u - x {
				pairs = append(pairs, childPair{next: n0 + x + step, live: m0 + y + step})
			}
			if d > 1 {
				solve(n0+u, n1, m0+v, m1)
			}
		}
		for step := range suffix {
			pairs = append(pairs, childPair{next: n1 + step, live: m1 + step})
		}
	}
	solve(0, n, 0, m)
	return pairs
}

// middleSnake is the middle snake of an edit script of the uploaded children [n0, n1) against
// the live children [m0, m1), whose first and last children differ: the run of unchanged
// children from (x, y) to (u, v), counted from n0 and m0, that the shortest script holds halfway,
// and d, the length of that script. forward and backward hold the furthest reach of each diagonal
// from each end, offset by offset, and are written before they are read. Where d is 1 the
// snake holds every unchanged child, since the one edit stands at the start.
func middleSnake(n0, n1, m0, m1 int, same func(next, live int) bool, forward, backward []int, offset int) (x, y, u, v, d int) {
	n, m := n1-n0, m1-m0
	delta := n - m
	odd := delta%2 != 0
	forward[offset+1], backward[offset+1] = 0, 0
	for depth := 0; depth <= (n+m+1)/2; depth++ {
		for k := -depth; k <= depth; k += 2 {
			at := offset + k
			reach := forward[at-1] + 1
			if k == -depth || (k != depth && forward[at-1] < forward[at+1]) {
				reach = forward[at+1]
			}
			startX, startY := reach, reach-k
			endX, endY := startX, startY
			for endX < n && endY < m && same(n0+endX, m0+endY) {
				endX, endY = endX+1, endY+1
			}
			forward[at] = endX
			if odd && k >= delta-(depth-1) && k <= delta+(depth-1) && endX+backward[offset+delta-k] >= n {
				return startX, startY, endX, endY, 2*depth - 1
			}
		}
		for k := -depth; k <= depth; k += 2 {
			at := offset + k
			reach := backward[at-1] + 1
			if k == -depth || (k != depth && backward[at-1] < backward[at+1]) {
				reach = backward[at+1]
			}
			startX, startY := reach, reach-k
			endX, endY := startX, startY
			for endX < n && endY < m && same(n1-1-endX, m1-1-endY) {
				endX, endY = endX+1, endY+1
			}
			backward[at] = endX
			if !odd && delta-k >= -depth && delta-k <= depth && endX+forward[offset+delta-k] >= n {
				return n - endX, m - endY, n - startX, m - startY, 2 * depth
			}
		}
	}
	return 0, 0, 0, 0, 0
}

// carryRun pairs a run of uploaded children with the run of live children standing between the
// same two neighbours of carryChildren's subsequence. A typed block whose markdown names the id
// of the one live block of its type in the run that holds it is that block, so the two are kept
// first (carryNamed). The rest are paired as updateChildren pairs a tree's children with a Yjs
// fragment's: their common prefix and suffix of unchanged children (unchangedEnds), whose ids are
// carried, and then the middle, where a text run advances past a text run, a same-kind element at
// the left or right end is kept (by the larger child equality factor when both are), and a run of
// children neither end keeps is replaced. A kept pair that is unchanged carries its ids; one that
// changed carries its own where carryKept's rule carries it, and its children are paired in turn.
func (c blockIDCarrier) carryRun(next, live []normalizedChild) {
	nextChildren, liveChildren := c.carryNamed(next, live)
	left, right := unchangedEnds(nextChildren, liveChildren)
	for index := range left {
		c.carryUnchangedChild(nextChildren[index], liveChildren[index])
	}
	for index := 1; index <= right; index++ {
		c.carryUnchangedChild(nextChildren[len(nextChildren)-index], liveChildren[len(liveChildren)-index])
	}

	// A factor is kept for the end it was computed at, since the end that is not kept is weighed
	// again, unchanged, on the next pass.
	leftAt, rightAt := -1, -1
	var leftFactor, rightFactor int
	for len(liveChildren)-left-right > 0 && len(nextChildren)-left-right > 0 {
		leftLive, leftNext := liveChildren[left], nextChildren[left]
		rightLive, rightNext := liveChildren[len(liveChildren)-right-1], nextChildren[len(nextChildren)-right-1]
		if leftLive.isText() && leftNext.isText() {
			left++
			continue
		}

		leftMatches := !leftLive.isText() && sameChildKind(leftNext, leftLive)
		rightMatches := !rightLive.isText() && sameChildKind(rightNext, rightLive)
		if leftMatches && rightMatches {
			if leftAt != left {
				leftFactor, leftAt = childEqualityFactor(leftNext.element, leftLive.element), left
			}
			if rightAt != right {
				rightFactor, rightAt = childEqualityFactor(rightNext.element, rightLive.element), right
			}
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}

		switch {
		case leftMatches:
			c.carryKept(leftNext.element, leftLive.element)
			left++
		case rightMatches:
			c.carryKept(rightNext.element, rightLive.element)
			right++
		default:
			run := 1
			for left+run < len(liveChildren)-right && left+run < len(nextChildren)-right && !sameChildKind(nextChildren[left+run], liveChildren[left+run]) {
				run++
			}
			left += run
		}
	}
}

// carryNamed keeps each pair of carryRun's first rule - an uploaded typed block naming the id the
// one live block of its type in the run holds - and answers the children of each run it left.
func (c blockIDCarrier) carryNamed(next, live []normalizedChild) ([]normalizedChild, []normalizedChild) {
	holders := map[string]int{}
	for index, child := range live {
		if child.isText() || !IsTypedBlock(child.element.Type) {
			continue
		}
		if id, held := storedBlockID(child.element); held {
			if _, twice := holders[id]; twice {
				holders[id] = -1
			} else {
				holders[id] = index
			}
		}
	}
	if len(holders) == 0 {
		return next, live
	}
	taken := make([]bool, len(live))
	left := make([]normalizedChild, 0, len(next))
	for _, child := range next {
		if !child.isText() && IsTypedBlock(child.element.Type) {
			id, named := storedBlockID(child.element)
			at, held := holders[id]
			if named && held && at >= 0 && !taken[at] && live[at].element.Type == child.element.Type {
				c.carryKept(child.element, live[at].element)
				taken[at] = true
				continue
			}
		}
		left = append(left, child)
	}
	return left, untakenChildren(live, taken)
}

// carryKept carries ids for a pair of blocks updateChildren keeps, one for the other: all of them
// when the pair is unchanged, and otherwise the block's own id and those of its unchanged
// descendants.
//
// An untyped container (isUntypedContainer) keeps its id though its contents changed, because its
// identity is its place in the tree and not what it holds: a list that gains, loses or alters an
// item is still that list, so carrying its id states what is true, where a fresh one would
// assert that a new list exists where none does and reparent every untouched sibling onto it.
// That place is what the call site has established, so it is not weighed again here:
// carryRun comes here only for the pair it keeps at one place of one parent, whose kinds match
// (sameChildKind, or the id a typed block's markdown names), and a container it pairs with nothing - another kind in that place, a
// changed one under another parent, one live never held - reaches EnsureBlockIDs instead and is
// minted a fresh id there.
//
// Every other changed untyped block takes a fresh id, a leaf included, as the spec has it: "A
// changed leaf still takes a fresh id". A paragraph, a heading, a code block or a frontmatter
// block is its text, so one whose text changed is other content, and carrying the id onto it
// would move an anchor or a reference keyed on what live said onto content that says something
// else. A kind isUntypedContainer does not name takes a fresh id as well, a kind the schema adds
// later included: at worst a fresh id leaves an anchor keyed on live's block naming a block the
// document no longer holds, where a carried one can move it onto content it never named. A typed
// block whose id next does not name as live's is another block, however alike, so nothing in it
// is carried; the schema owns its identity, and the attributes it carries say what it is. An
// unchanged typed block takes live's id whether it names one or not, as every unchanged block
// does.
func (c blockIDCarrier) carryKept(next, live *Node) {
	if unchangedNode(next, live) {
		c.carryUnchanged(next, live)
		return
	}
	if IsTypedBlock(next.Type) {
		nextID, named := storedBlockID(next)
		if liveID, _ := storedBlockID(live); !named || nextID != liveID {
			return
		}
	} else if isUntypedContainer(next.Type) {
		c.carryID(next, live)
	}
	c.carryChildren(next.Children, live.Children)
}

// isUntypedContainer reports whether nodeType is an untyped block whose identity is its place in
// the tree and not what it holds, the one kind of changed untyped block carryKept gives live's
// id. Each holds blocks and no text of its own, so an edit inside it changes what it holds and
// not which block it is: a bullet or an ordered list is the run of items at its place, and a list
// item, a task item among them (a list item whose checked attribute is set), is one place in that
// run; a blockquote quotes the blocks it holds; a footnote definition holds the blocks of the
// note at its place; a table is the grid at its place, and a header row, a row, a header cell and
// a cell are one row or one cell of that grid, a cell holding the one paragraph written there.
// Nothing else is on the list: a textblock and a frontmatter block are their text, an hr has
// neither content nor attributes to change, and html, an image, a hard break and a footnote
// reference are inline atoms, which hold no block id (carryID).
func isUntypedContainer(nodeType string) bool {
	switch nodeType {
	case "bullet_list", "ordered_list", "list_item", "blockquote", "footnote_definition",
		"table", "table_header_row", "table_row", "table_header", "table_cell":
		return true
	}
	return false
}

func (c blockIDCarrier) carryUnchangedChild(next, live normalizedChild) {
	if !next.isText() {
		c.carryUnchanged(next.element, live.element)
	}
}

func (c blockIDCarrier) carryUnchanged(next, live *Node) {
	if next.Type == "text" {
		return
	}
	c.carryID(next, live)
	for index, child := range next.Children {
		c.carryUnchanged(child, live.Children[index])
	}
}

// carryID gives next, a node of an unchanged pair, live's id when next names no id of its own,
// unless next names live's id elsewhere or no ask row or anchor could store it. A block whose
// markdown names an id, which a typed block's does when it was rendered from the document, keeps
// the one it names. A doc node and an inline node hold no block id at all.
func (c blockIDCarrier) carryID(next, live *Node) {
	if next.Type == "doc" || isInlineNodeType(next.Type) {
		return
	}
	if _, has := storedBlockID(next); has {
		return
	}
	id, storable := storedBlockID(live)
	if !storable || c.named[id] > 0 {
		return
	}
	next.Attrs = next.Attrs.withID(id)
	c.carried[id] = true
}

// childEqualityFactor is computeChildEqualityFactor over two trees: how many of next's and live's
// children, normalized as updateChildren reads them, are unchanged in their common prefix and
// suffix.
func childEqualityFactor(next, live *Node) int {
	left, right := unchangedEnds(normalizePNodeContent(next.Children), normalizePNodeContent(live.Children))
	return left + right
}

// unchangedEnds is the common prefix and suffix updateChildren keeps of next's and live's
// children, normalized as it reads them: left unchanged children at the start, then right at the
// end of the rest.
func unchangedEnds(next, live []normalizedChild) (left, right int) {
	limit := min(len(live), len(next))
	for left < limit && unchangedChild(next[left], live[left]) {
		left++
	}
	for left+right < limit && unchangedChild(next[len(next)-right-1], live[len(live)-right-1]) {
		right++
	}
	return left, right
}

// sameChildKind is sameKind over two trees: a text run for a text run, or an element of the same
// type.
func sameChildKind(next, live normalizedChild) bool {
	if next.isText() || live.isText() {
		return next.isText() && live.isText()
	}
	return next.element.Type == live.element.Type
}

// unchangedChild is equalYChildPChild over two trees, holding attributes to unchangedAttrs.
func unchangedChild(next, live normalizedChild) bool {
	if next.isText() != live.isText() {
		return false
	}
	if !next.isText() {
		return unchangedNode(next.element, live.element)
	}
	return slices.EqualFunc(next.text, live.text, unchangedNode)
}

// unchangedNode reports whether next leaves live as it is, but for the ids a block may be given
// and a typed block's server attributes (unchangedAttrs). A text run equal node for node is equal
// as a normalized run, so the children need no normalizing to be compared.
func unchangedNode(next, live *Node) bool {
	return equalNode(next, live, unchangedAttrs)
}

// unchangedAttrs compares a block's attributes in next and live: an untyped block's but for its
// id, which is what is carried; a typed block's whose markdown names an id, the one that markdown
// wrote and so part of what the block is, but for the server attributes an upload resets, the
// answer itself apart (attrsEqualOutsideServerState); and a typed block's that names no id but for
// its id, which is then carried like an untyped block's, and the whole of its server state, the
// answer included. The answer is held apart there because an upload resets a typed block's server
// state and the settlement writes back, from the ask's node, what the stored bytes keep of it
// (docs.rollWindowAskAttributes while another build serves, docs.keptAskState once one does), and an
// agent composing a document body cannot know the answer a person gave: an answered ask whose
// question text is unchanged must still read as unchanged, or it takes a fresh id, orphans the row
// holding that answer and opens a second row on the same question.
func unchangedAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}

// unchangedContentAttrs compares a block's attributes with its id left out: an untyped block's
// as unchangedAttrs compares them, and a typed block's as it compares the attributes of one
// whose markdown names no id, the server state an upload resets left out with the id.
func unchangedContentAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, true)
}
