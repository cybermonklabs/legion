package look

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"
)

const compareReads = 16

// Lead is the lead of the log under which numbers are compared. Young says that no look under it is a good
// one yet.
type Lead struct {
	Leadership
	Young bool
}

// Compared is what a comparison of known numbers found under one lead. With Sign, Known is the number that
// shows it, and the oldest of those where several do.
type Compared struct {
	Verdict Verdict
	Known   Known
	Lead    Lead
	Store   Bounds
}

// Compare looks at each number that known names for the lead of the log, and returns a Sign only confirmed.
// Where the lead changes meanwhile, it asks known again and starts anew: what one leader has shown says
// nothing of the next one.
func (l *Log) Compare(ctx context.Context, known func(Lead) []Known) (Compared, error) {
	for {
		lead, err := l.lead(ctx)
		if err != nil {
			return Compared{}, err
		}
		found, err := l.compare(ctx, known(lead))
		if err != nil {
			return Compared{}, err
		}
		leads, err := l.leader.Leader(ctx)
		if err != nil {
			return Compared{}, err
		}
		if leads == lead.Leadership {
			found.Lead = lead
			return found, nil
		}
	}
}

func (l *Log) lead(ctx context.Context) (Lead, error) {
	led, err := l.leader.Leader(ctx)
	if err != nil {
		return Lead{}, err
	}
	log, err := l.bounds(ctx)
	return Lead{Leadership: led, Young: led.Since != 0 && log.At.Sub(time.Unix(0, led.Since)) < l.cfg.LeadSettles}, err
}

func (l *Log) compare(ctx context.Context, known []Known) (Compared, error) {
	standing := make([]*Known, len(known))
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(compareReads)
	for i, k := range known {
		if k.Seq == 0 || k.StoredAt == 0 {
			continue
		}
		gets.Go(func() error {
			m, err := l.store.Get(at, k.Seq)
			if errors.Is(err, nats.ErrMsgNotFound) {
				return nil
			}
			standing[i] = knownOf(&m, Bounds{})
			return err
		})
	}
	if err := gets.Wait(); err != nil {
		return Compared{}, err
	}
	log, err := l.bounds(ctx)
	if err != nil {
		return Compared{}, err
	}
	var signs []Known
	for i, k := range known {
		switch l.cfg.Judge.Number(k, standing[i], log) {
		case Uncounted:
			return Compared{Verdict: Uncounted, Known: k, Store: log}, nil
		case Sign:
			signs = append(signs, k)
		}
	}
	slices.SortFunc(signs, olderFirst)
	for _, k := range signs {
		verdict, err := l.Number(ctx, k)
		if err != nil || verdict == Sign || verdict == Uncounted {
			return Compared{Verdict: verdict, Known: k, Store: log}, err
		}
	}
	return Compared{Verdict: NoLoss, Store: log}, nil
}

// olderFirst puts a known time before none. Of two that name one message, the one with a write id comes first, since the
// note of a sign takes it along, and by it alone the note of a list entry can be judged.
func olderFirst(a, b Known) int {
	if timed := cmp.Compare(min(b.StoredAt, 1), min(a.StoredAt, 1)); timed != 0 {
		return timed
	}
	return cmp.Or(cmp.Compare(a.StoredAt, b.StoredAt), cmp.Compare(a.Seq, b.Seq), cmp.Compare(b.Write, a.Write))
}

// Limit looks at the last number that the log's loss value has proved, and returns a Sign only confirmed.
// at is when the log stored the message there, in whole milliseconds, or the nearest lower one where none
// stood there. With NoLoss it returns the message that still stands.
func (l *Log) Limit(ctx context.Context, through uint64, at time.Time) (Known, Verdict, error) {
	var stands Known
	look, err := l.confirm(ctx, func(ctx context.Context) (Look, error) {
		for seq := through; ; seq-- {
			standing, log, err := l.at(ctx, seq)
			if err != nil {
				return Look{}, err
			}
			if standing == nil && seq > log.First && through <= log.Last {
				continue
			}
			known := knownOf(standing, log)
			if known != nil {
				stands = *known
			}
			return Look{Verdict: l.cfg.Judge.Limit(through, at, known, log), Store: log}, nil
		}
	}, func(v Verdict) bool { return v == Sign })
	return stands, look.Verdict, err
}
