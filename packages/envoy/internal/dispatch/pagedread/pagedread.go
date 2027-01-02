// Package pagedread reads much of a database without taking much from its other users: in short
// transactions, with a rest after each. It stops where the database gets slower, and reads a page again
// that a replica cancels.
package pagedread

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
)

// Attempts is how often Page reads a page that is cancelled each time.
const Attempts = 10

const (
	firstPages    = 20
	slowerThan    = 3
	shortestPaced = 50 * time.Millisecond
)

// ErrSlower says that the database takes more than three times as long for a page as at the start.
var ErrSlower = errors.New("the database takes more than three times as long for a page as at the start: go on from the last position later")

// Reads is the load on the database: how many transactions read how many rows and bytes of text, how long
// they took together and the longest one alone, and how many were cancelled by a replica and read again.
// The caller adds the rows and bytes.
type Reads struct {
	Transactions        int   `json:"transactions"`
	Rows                int   `json:"rows"`
	Bytes               int   `json:"bytes"`
	Milliseconds        int64 `json:"milliseconds"`
	LongestMilliseconds int64 `json:"longestMilliseconds"`
	ReadAgain           int   `json:"readAgain"`
}

// Reader reads one page after the other. Begin opens the transaction of a page, which bounds its
// statements. After each one Reader reads nothing for Rest times as long as it took. The middle time of
// the first FirstPages pages of a kind, or of twenty, is what the later ones are held against.
type Reader struct {
	Begin      func(context.Context) (pgx.Tx, error)
	Clock      clock.Clock
	Rest       int
	FirstPages int
	Reads      Reads

	paces map[string]*pace
}

// Page runs read in a transaction of its own and rests. A page that a replica cancels is read again from
// its start, so read begins by emptying what it fills. Kind names the pages that should take equally
// long. The error is one of the database or of ctx, or ErrSlower, which comes after a page that was read.
func (r *Reader) Page(ctx context.Context, kind string, read func(ctx context.Context, tx pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		began := r.Clock.Now()
		err := r.transaction(ctx, read)
		took := r.Clock.Now().Sub(began)
		r.Reads.Transactions++
		r.Reads.Milliseconds += took.Milliseconds()
		r.Reads.LongestMilliseconds = max(r.Reads.LongestMilliseconds, took.Milliseconds())
		rest := time.Duration(r.Rest) * took
		if err == nil {
			if r.paceOf(kind).slower(took) {
				return ErrSlower
			}
			return r.Clock.Sleep(ctx, rest)
		}
		if cancelled := new(pgconn.PgError); !errors.As(err, &cancelled) || cancelled.Code != pgerrcode.SerializationFailure || attempt == Attempts {
			return err
		}
		r.Reads.ReadAgain++
		if err := r.Clock.Sleep(ctx, max(rest, time.Duration(attempt)*time.Second)); err != nil {
			return err
		}
	}
}

func (r *Reader) transaction(ctx context.Context, read func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := r.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return read(ctx, tx)
}

func (r *Reader) paceOf(kind string) *pace {
	if r.paces == nil {
		r.paces = map[string]*pace{}
	}
	if r.paces[kind] == nil {
		r.paces[kind] = &pace{pages: r.FirstPages}
		if r.FirstPages == 0 {
			r.paces[kind].pages = firstPages
		}
	}
	return r.paces[kind]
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
