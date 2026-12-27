package rolelease_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
)

const (
	histW = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	histX = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	histY = "cccccccccccccccccccccccccccccccc"
	histZ = "dddddddddddddddddddddddddddddddd"
)

type historyRules struct {
	after func(h rolelease.StreamHistory, fence rolelease.StreamPosition, sequence uint64) (bool, error)
	keeps func(h rolelease.StreamHistory, at rolelease.StreamPosition) (bool, error)
}

func recovered(from, to string, through uint64) rolelease.StreamRecovery {
	return rolelease.StreamRecovery{PreviousStreamID: from, StreamID: to, RestoredThrough: through}
}

func (r historyRules) order(h rolelease.StreamHistory, fence rolelease.StreamPosition, last uint64) error {
	for sequence, want := range map[uint64]bool{last: false, last + 1: true} {
		if got, err := r.after(h, fence, sequence); err != nil || got != want {
			return fmt.Errorf("%d after the fence %d of %.4s: %t, %v; want %t", sequence, fence.Sequence, fence.StreamID, got, err, want)
		}
	}
	return nil
}

func (r historyRules) kept(h rolelease.StreamHistory, stream string, last uint64) error {
	for sequence, want := range map[uint64]bool{last: true, last + 1: false} {
		if got, err := r.keeps(h, rolelease.StreamPosition{StreamID: stream, Sequence: sequence}); err != nil || got != want {
			return fmt.Errorf("the message %d of %.4s stands: %t, %v; want %t", sequence, stream, got, err, want)
		}
	}
	return nil
}

func (r historyRules) undecided(h rolelease.StreamHistory, at rolelease.StreamPosition) error {
	if got, err := r.after(h, at, 1000); got || !errors.Is(err, rolelease.ErrIncompleteEvidence) {
		return fmt.Errorf("after %+v: %t, %v; want no answer over incomplete evidence", at, got, err)
	}
	if got, err := r.keeps(h, at); got || !errors.Is(err, rolelease.ErrIncompleteEvidence) {
		return fmt.Errorf("keeps %+v: %t, %v; want no answer over incomplete evidence", at, got, err)
	}
	return nil
}

func TestTheOrderAfterARestoreRestsOnTheLowestEndSince(t *testing.T) {
	real := historyRules{after: rolelease.StreamHistory.After, keeps: rolelease.StreamHistory.Keeps}
	byEnd := func(pick func(ends []uint64) uint64) historyRules {
		end := func(h rolelease.StreamHistory) uint64 {
			var ends []uint64
			for _, r := range h.Recoveries {
				ends = append(ends, r.RestoredThrough)
			}
			return pick(ends)
		}
		return historyRules{
			after: func(h rolelease.StreamHistory, fence rolelease.StreamPosition, sequence uint64) (bool, error) {
				if len(h.Recoveries) == 0 {
					return sequence > fence.Sequence, nil
				}
				return sequence > min(fence.Sequence, end(h)), nil
			},
			keeps: func(h rolelease.StreamHistory, at rolelease.StreamPosition) (bool, error) {
				return h.StreamID == at.StreamID || at.Sequence <= end(h), nil
			},
		}
	}
	first := func(ends []uint64) uint64 { return ends[0] }
	last := func(ends []uint64) uint64 { return ends[len(ends)-1] }
	fence := rolelease.StreamPosition{StreamID: histX, Sequence: 100}

	rows := []recRow[historyRules]{
		{"one-history", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histX}
			if err := r.order(h, fence, 100); err != nil {
				return err
			}
			if stands, err := r.keeps(h, rolelease.StreamPosition{StreamID: histX, Sequence: 5000}); err != nil || !stands {
				return fmt.Errorf("a message of the present history stands: %t, %v", stands, err)
			}
			return nil
		}},
		{"a-recovery-below-the-fence", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histY, Recoveries: []rolelease.StreamRecovery{recovered(histX, histY, 80)}}
			return errors.Join(r.order(h, fence, 80), r.kept(h, histX, 80))
		}},
		{"a-recovery-above-the-fence", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histY, Recoveries: []rolelease.StreamRecovery{recovered(histX, histY, 120)}}
			return errors.Join(r.order(h, fence, 100), r.kept(h, histX, 120))
		}},
		{"a-stream-made-empty", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histY, Recoveries: []rolelease.StreamRecovery{recovered(histX, histY, 0)}}
			return errors.Join(r.order(h, fence, 0), r.kept(h, histX, 0))
		}},
		{"the-first-of-two-ends-is-the-lowest", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histZ, Recoveries: []rolelease.StreamRecovery{recovered(histX, histY, 60), recovered(histY, histZ, 80)}}
			return errors.Join(r.order(h, fence, 60), r.kept(h, histX, 60))
		}},
		{"the-last-of-two-ends-is-the-lowest", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histZ, Recoveries: []rolelease.StreamRecovery{recovered(histX, histY, 80), recovered(histY, histZ, 60)}}
			return errors.Join(r.order(h, fence, 60), r.kept(h, histX, 60))
		}},
		{"an-end-from-before-the-fence-does-not-count", func(r historyRules) error {
			h := rolelease.StreamHistory{StreamID: histY, Recoveries: []rolelease.StreamRecovery{recovered(histW, histX, 20), recovered(histX, histY, 80)}}
			return errors.Join(r.order(h, fence, 80), r.kept(h, histX, 80))
		}},
		{"a-chain-that-does-not-reach-the-identity", func(r historyRules) error {
			gap := rolelease.StreamHistory{StreamID: histZ, Recoveries: []rolelease.StreamRecovery{recovered(histY, histZ, 80)}}
			loop := rolelease.StreamHistory{StreamID: histZ, Recoveries: []rolelease.StreamRecovery{recovered(histY, histZ, 80), recovered(histZ, histY, 60)}}
			return errors.Join(r.undecided(gap, fence), r.undecided(loop, fence), r.undecided(rolelease.StreamHistory{StreamID: histY}, fence))
		}},
		{"an-unread-history-or-fence", func(r historyRules) error {
			return errors.Join(r.undecided(rolelease.StreamHistory{}, fence), r.undecided(rolelease.StreamHistory{}, rolelease.StreamPosition{}),
				r.undecided(rolelease.StreamHistory{StreamID: histX}, rolelease.StreamPosition{}))
		}},
	}
	recRunRows(t, real, rows, []recFault[historyRules]{
		{"compare-the-sequences-alone", "a-recovery-below-the-fence", historyRules{
			after: func(_ rolelease.StreamHistory, fence rolelease.StreamPosition, sequence uint64) (bool, error) {
				return sequence > fence.Sequence, nil
			},
			keeps: real.keeps,
		}},
		{"take-the-end-in-place-of-the-fence", "a-recovery-above-the-fence", historyRules{
			after: func(h rolelease.StreamHistory, _ rolelease.StreamPosition, sequence uint64) (bool, error) {
				return sequence > h.Recoveries[0].RestoredThrough, nil
			},
			keeps: real.keeps,
		}},
		{"take-only-the-last-recoverys-end", "the-first-of-two-ends-is-the-lowest", byEnd(last)},
		{"take-only-the-first-recoverys-end", "the-last-of-two-ends-is-the-lowest", byEnd(first)},
		{"count-every-recovery-on-record", "an-end-from-before-the-fence-does-not-count", byEnd(slices.Min[[]uint64])},
		{"decide-over-a-broken-chain", "a-chain-that-does-not-reach-the-identity", byEnd(func(ends []uint64) uint64 { return slices.Min(append(ends, 1<<53)) })},
		{"keep-every-message-of-an-older-history", "a-recovery-below-the-fence", historyRules{
			after: real.after,
			keeps: func(rolelease.StreamHistory, rolelease.StreamPosition) (bool, error) { return true, nil },
		}},
		{"take-an-unread-history-for-one-without-a-recovery", "an-unread-history-or-fence", historyRules{
			after: func(h rolelease.StreamHistory, fence rolelease.StreamPosition, sequence uint64) (bool, error) {
				if h.StreamID == fence.StreamID || h.StreamID == "" {
					return sequence > fence.Sequence, nil
				}
				return h.After(fence, sequence)
			},
			keeps: real.keeps,
		}},
	})
}
