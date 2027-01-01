package slice

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/signkey"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrReadOtherwise ends Run where the slice was given other messages above the start of its look than the log
// now holds there, and the log holds those that the stored place names.
var ErrReadOtherwise = errors.New("slice: the log gave other messages than it holds")

const stretchReads = 16

func lookStart(p native.FanoutPlace) look.Known {
	if p.LookSum == "" {
		return look.Known{LogID: p.LogID, Seq: p.LogSeq, StoredAt: p.LogAt}
	}
	return look.Known{LogID: p.LogID, Seq: p.LookSeq, StoredAt: p.LookAt}
}

func sumOf(above []look.Known, through uint64) string {
	var sum signkey.Sum
	for _, m := range above {
		if m.Seq <= through {
			sum = sum.With(m.Seq, m.StoredAt)
		}
	}
	return sum.String()
}

// stretch is what the slice was given of the log above the start of its look. found is the place that stood when
// the slice was taken: until the reading has reached it and given the same messages, each new place keeps it.
type stretch struct {
	start          look.Known
	above          []look.Known
	found          native.FanoutPlace
	reached, wrong bool
	endedThrough   uint64
	nextAt         int64
}

func newStretch(found native.FanoutPlace, unread look.Range, next int64) *stretch {
	s := &stretch{start: lookStart(found), found: found, endedThrough: unread.Last, nextAt: next}
	s.passed(s.start.Seq)
	return s
}

func (s *stretch) take(m look.Known) {
	s.above = append(s.above, m)
	s.passed(m.Seq)
}

func (s *stretch) passed(seq uint64) {
	if s.reached || s.wrong || seq < s.found.LogSeq {
		return
	}
	s.reached = s.endedThrough != 0 || s.found.LookSum == "" || sumOf(s.above, s.found.LogSeq) == s.found.LookSum
	s.wrong = !s.reached
}

// next is when the log stored the message right above the start, 0 where none is known.
func (s *stretch) next() int64 {
	if len(s.above) > 0 {
		return s.above[0].StoredAt
	}
	return s.nextAt
}

func (s *stretch) raise(to look.Known) {
	if !s.reached || to.Seq <= s.start.Seq {
		return
	}
	s.start, s.nextAt = to, 0
	for len(s.above) > 0 && s.above[0].Seq <= to.Seq {
		s.above = s.above[1:]
	}
}

func (s *stretch) place(p native.FanoutPlace) native.FanoutPlace {
	if !s.reached || p.LogSeq <= s.found.LogSeq {
		p.LogSeq, p.LogAt = s.found.LogSeq, s.found.LogAt
	}
	if !s.reached {
		p.LookSum, p.LookSeq, p.LookAt = s.found.LookSum, s.found.LookSeq, s.found.LookAt
		return p
	}
	p.LookSum, p.LookSeq, p.LookAt = sumOf(s.above, p.LogSeq), s.start.Seq, s.start.StoredAt
	return p
}

// secondRead is what the log's leader gives of a stretch when it is asked for each number.
type secondRead struct {
	sum   string
	ended bool
}

func readStretch(ctx context.Context, log *look.StreamLeader, from, through uint64) (secondRead, []look.Known, error) {
	stands := make([]look.Known, through-from)
	var mu sync.Mutex
	var missing []uint64
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(stretchReads)
	for seq := from + 1; seq <= through && at.Err() == nil; seq++ {
		gets.Go(func() error {
			m, err := log.Get(at, seq)
			if errors.Is(err, nats.ErrMsgNotFound) {
				mu.Lock()
				defer mu.Unlock()
				missing = append(missing, seq)
				return nil
			}
			stands[seq-from-1] = look.Known{Seq: seq, StoredAt: m.StoredAt}
			return err
		})
	}
	if err := gets.Wait(); err != nil {
		return secondRead{}, nil, err
	}
	read := secondRead{}
	if len(missing) > 0 {
		info, err := log.Info(ctx)
		if err != nil {
			return secondRead{}, nil, err
		}
		for _, seq := range missing {
			if seq >= info.First {
				return secondRead{}, nil, errors.New("slice: the log gives no message at a number that it holds")
			}
		}
		read.ended = true
	}
	var above []look.Known
	for _, m := range stands {
		if m.Seq != 0 {
			above = append(above, m)
		}
	}
	read.sum = sumOf(above, through)
	return read, above, nil
}

func (c *core) readAgain(ctx context.Context, found native.FanoutPlace) (secondRead, error) {
	read, _, err := readStretch(ctx, look.NewStreamLeader(c.d.Log, bus.Stream), found.LookSeq, found.LogSeq)
	return read, err
}

func (c *core) stretchRead(read secondRead) {
	s := c.stretch
	switch {
	case read.ended:
		s.wrong, s.reached = false, true
	case read.sum == s.found.LookSum:
		slog.ErrorContext(c.ctx, "fanout: the log gave the slice other messages than it holds, so the slice is taken again", "slice", c.cfg.Slice, "above", s.start.Seq, "through", s.found.LogSeq)
		c.stop(ErrReadOtherwise)
	default:
		c.noteLoss(*signOfPlace(s.found, look.Bounds{}, nil))
	}
}

// ownStart is the highest number that the next look can start from after a good one: the slice has settled every
// message up to its own place, and the look has found right every number up to the newest.
func ownStart(own native.FanoutPlace, m *route.Message, compared *reads) look.Known {
	at := look.Known{LogID: own.LogID, Seq: own.LogSeq, StoredAt: own.LogAt}
	if m == nil {
		at.StoredAt = 0
	}
	newest := look.Known{}
	for known := range compared.of {
		if known.Seq > newest.Seq && known.LogID == own.LogID {
			newest = known
		}
	}
	if newest.Seq < at.Seq {
		return newest
	}
	return at
}
