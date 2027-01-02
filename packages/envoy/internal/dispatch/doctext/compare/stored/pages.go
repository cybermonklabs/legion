package stored

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	pageAttempts  = 10
	slowerThan    = 3
	shortestPaced = 50 * time.Millisecond
)

// ErrSlower says that the database takes more than three times as long for a page as at the start.
var ErrSlower = errors.New("the database takes more than three times as long for a page as at the start: go on from the last position later")

func (r *reading) page(ctx context.Context, kind string, read func(ctx context.Context, tx pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		began := r.Clock.Now()
		err := r.transaction(ctx, read)
		took := r.Clock.Now().Sub(began)
		r.reads.Transactions++
		r.reads.Milliseconds += took.Milliseconds()
		r.reads.LongestMilliseconds = max(r.reads.LongestMilliseconds, took.Milliseconds())
		rest := time.Duration(r.Options.Rest) * took
		if err == nil {
			if r.paces[kind] == nil {
				r.paces[kind] = &pace{pages: r.size.pace}
			}
			if r.paces[kind].slower(took) {
				return ErrSlower
			}
			return r.Clock.Sleep(ctx, rest)
		}
		if cancelled := new(pgconn.PgError); !errors.As(err, &cancelled) || cancelled.Code != pgerrcode.SerializationFailure || attempt == pageAttempts {
			return err
		}
		r.reads.ReadAgain++
		if err := r.Clock.Sleep(ctx, max(rest, time.Duration(attempt)*time.Second)); err != nil {
			return err
		}
	}
}

func (r *reading) transaction(ctx context.Context, read func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := r.begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a read-only transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return read(ctx, tx)
}

type pace struct {
	pages       int
	first, last []time.Duration
}

func (p *pace) slower(took time.Duration) bool {
	if len(p.first) < p.pages {
		p.first = append(p.first, took)
		return false
	}
	p.last = append(p.last, took)
	if len(p.last) < p.pages {
		return false
	}
	p.last = p.last[len(p.last)-p.pages:]
	now := median(p.last)
	return now >= shortestPaced && now > slowerThan*median(p.first)
}

func median(times []time.Duration) time.Duration {
	return slices.Sorted(slices.Values(times))[len(times)/2]
}
