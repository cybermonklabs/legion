package store

import "time"

// NextTimedBatch is how many rows the next batch of a pass reads, for a pass that sizes its
// batches by the time each held rather than by a count: after a batch that read up to size rows
// and held for held, in a pass whose batches read at most most, it answers one row where the
// batch moved to a kind of row the pass has not read yet (newKind); size scaled down by target
// over held, and never fewer than one, where held passed target; twice size, and never more than
// most, where held was under half of target; and size again in between. A pass starts at one row
// and keeps the size as its own. Nothing stores it, except where several processes take the batches
// of one pass in turn, as in the fill of text_links, which keeps the size in its place. The search items
// worker's drain is no pass and keeps its size on the Store (TryDrainSearchItemsQueue).
//
// Why a pass starts at one row and a long batch is corrected at once. A batch's time is set by
// the size of the rows it reads, which the pass does not know before it reads them, and whatever
// waits behind the batch waits for the whole of it. A large first batch can hold the lock for
// seconds; reducing its size by a fixed fraction can leave several long batches before the target.
//
// Under this rule the first batch costs one row's time; a size doubles only after a batch under
// half the target, so the doubled batch stays under the target unless its rows are larger than
// the ones before; and a batch past the target sets the next to the size that would have held
// for the target at that batch's time per row, so a batch of 200 that held 8 s is followed by one
// of 6, not by a run of long batches. The band between half the target and the target keeps a
// size whose batches run near it from swinging at every batch.
//
// Why each kind starts at one row again. A batch's time per row is that of the kind it read - an
// issue's text is its title and its spec, a document's its whole markdown, a comment's its body -
// so the size one kind's batches reached says nothing of the next kind's rows. And the batch that
// ends a kind reads its short end, which is fast and would double the size, so the next kind's
// first batch would read up to most rows of a cost the pass has not seen.
//
// Among the passes that size their batches by it are the BM25 counts fill (FillBM25CountsWhen) and the
// release pass that gives the messages' search items to their comments (FileMovedPosts) against
// BM25CountsFillBatchTarget, the search word counts walk (FillSearchWordCounts) against
// SearchWordCountsFillBatchTarget, and the one source seed (docs.Service.seedOneSource) against its
// own target.
func NextTimedBatch(size, most int, held, target time.Duration, newKind bool) int {
	switch {
	case newKind:
		return 1
	case held > target:
		return max(int(time.Duration(size)*target/held), 1)
	case held < target/2:
		return min(size*2, most)
	}
	return size
}
