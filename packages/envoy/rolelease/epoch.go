package rolelease

import "cmp"

// Pair is a role lease's holder epoch: the holder generation, then the count of holder changes
// within it. Pairs order by generation first, then by count. A legacy claim epoch compares as
// generation 0, so the first Active pair of any generation is above every legacy epoch. Its wire
// names are those of the claims, frames and reads that carry it.
type Pair struct {
	Generation uint64 `json:"holder_generation"`
	Count      uint64 `json:"holder_epoch"`
}

// LegacyPair is the pair of a legacy claim epoch, which carries no generation.
func LegacyPair(epoch uint64) Pair { return Pair{Generation: 0, Count: epoch} }

// Compare returns -1, 0 or +1 as p orders below, equal to or above other.
func (p Pair) Compare(other Pair) int {
	if c := cmp.Compare(p.Generation, other.Generation); c != 0 {
		return c
	}
	return cmp.Compare(p.Count, other.Count)
}

// Less reports whether p orders below other.
func (p Pair) Less(other Pair) bool { return p.Compare(other) < 0 }
