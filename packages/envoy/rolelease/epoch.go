package rolelease

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// MaxGeneration is the largest holder generation that a key or a record names.
const MaxGeneration uint64 = native.MaxHolderGeneration

// CountsPerGeneration is how many counts one role has in one generation. In generation g the counts of
// its lease run from g*CountsPerGeneration to (g+1)*CountsPerGeneration-1, so a count names its
// generation and never repeats for a role, also after a loss or a restore.
const CountsPerGeneration uint64 = 1 << 24

// MinLegacyCount is the least count of an old claim. The old path counts with a clock reading in
// microseconds, which passed this value in 2005, and every count of a lease stays below it, so the two
// kinds of count never meet.
const MinLegacyCount uint64 = 1 << 50

// The refusals of a write that has no number left. Neither ends by itself: only a new generation gives a
// role counts again, and nothing raises a generation above MaxGeneration. The role service pages on both.
var (
	ErrCountExhausted      = errors.New("rolelease: the generation has no count left for the role")
	ErrGenerationExhausted = errors.New("rolelease: no holder generation is left to raise to")
)

// Pair is a role's holder epoch: the holder generation, then the count within it. Pairs order by
// generation first, then by count. Its wire names are those of the claims, frames and reads that carry
// it. The number alone does not say whether a lease or an old claim granted it: the record that was read
// does.
type Pair struct {
	Generation uint64 `json:"holder_generation"`
	Count      uint64 `json:"holder_epoch"`
}

// FirstPair is the pair of a role's lease as generation takes it in, held or vacant: a new lease, the one
// that a move commits, and each lease carried over from an earlier generation, also where its holder
// stays.
func FirstPair(generation uint64, held bool) Pair {
	first := Pair{Generation: generation, Count: generation * CountsPerGeneration}
	if held {
		first.Count++
	}
	return first
}

// CheckPair refuses a pair that no lease has: a generation outside 1 to MaxGeneration, or a count outside
// the range of the pair's own generation. A record can name a pair of an earlier generation than its own,
// so the generation that carries the record is no part of this check.
func CheckPair(pair Pair) error {
	switch {
	case pair.Generation == 0 || pair.Generation > MaxGeneration:
		return fmt.Errorf("holder generation %d is not from 1 to 2^26-1", pair.Generation)
	case pair.Count/CountsPerGeneration != pair.Generation:
		return fmt.Errorf("holder epoch %d is outside the counts of generation %d", pair.Count, pair.Generation)
	}
	return nil
}

// NextPair is the pair after one change of the holder of a lease at pair, a release included. It is
// ErrCountExhausted where the generation has no count left.
func NextPair(pair Pair) (Pair, error) {
	if err := CheckPair(pair); err != nil {
		return Pair{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	next := Pair{Generation: pair.Generation, Count: pair.Count + 1}
	if CheckPair(next) != nil {
		return Pair{}, fmt.Errorf("%w: %d is the last of generation %d", ErrCountExhausted, pair.Count, pair.Generation)
	}
	return next, nil
}

// LegacyPair is the pair of a claim that the old path writes with count while generation is the present
// one. The pair's generation is one lower, 0 in generation 1, so every lease of a generation is above
// every old claim written in it, and an old claim written after a recovery is above every lease from
// before that recovery. It refuses a count below MinLegacyCount.
func LegacyPair(generation, count uint64) (Pair, error) {
	switch {
	case generation == 0 || generation > MaxGeneration:
		return Pair{}, fmt.Errorf("%w: generation %d is not from 1 to 2^26-1", ErrInvalidRequest, generation)
	case count < MinLegacyCount || count > MaxCounter:
		return Pair{}, fmt.Errorf("%w: the count %d of an old claim is not from 2^50 to 2^53-1", ErrInvalidRequest, count)
	}
	return Pair{Generation: generation - 1, Count: count}, nil
}

// CheckOldClaimPair reports whether pair is that of a claim which the old path wrote while generation was
// the present one. A claim from an earlier generation is not current: it can name a holder that was
// replaced before a loss, so it counts as no holder. It refuses a pair that the old path cannot have
// written by then.
func CheckOldClaimPair(pair Pair, generation uint64) (current bool, err error) {
	written, err := LegacyPair(generation, pair.Count)
	switch {
	case err != nil:
		return false, err
	case pair.Generation > written.Generation:
		return false, fmt.Errorf("%w: an old claim has generation %d, and the old path writes %d in generation %d", ErrInvalidRequest, pair.Generation, written.Generation, generation)
	}
	return pair.Generation == written.Generation, nil
}

// Compare returns -1, 0 or +1 as p orders below, equal to or above other.
func (p Pair) Compare(other Pair) int {
	if c := cmp.Compare(p.Generation, other.Generation); c != 0 {
		return c
	}
	return cmp.Compare(p.Count, other.Count)
}

// Less reports whether p orders below other.
func (p Pair) Less(other Pair) bool { return p.Compare(other) < 0 }
