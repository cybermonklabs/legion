package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// writeSets writes the replicas, opts.SetsAtOnce of them at a time. Each takes the same steps in the same
// order, and begins one only once the replica before it has ended that step. So each table gets its
// replicas one after another. Whatever a row names, a row of an earlier replica in its own table too, is
// then there before it, as when a replica begins only after the whole of the one before. A row whose key
// every replica shares is the first one's, and a table that holds its last replica holds them all.
func (mp *copyMultiplier) writeSets(ctx context.Context, logger *log.Logger, opts copyOptions, tables []string, indexAllowance time.Duration) error {
	atOnce := max(1, opts.SetsAtOnce)
	var steps []func(ctx context.Context, r int) error
	if mp.rec.carriesKeys() {
		sessions := func(ctx context.Context, r int) error {
			if err := mp.replicateSessions(ctx, r); err != nil {
				return fmt.Errorf("replicate agent_sessions replica %d: %w", r, err)
			}
			return nil
		}
		if atOnce == 1 {
			steps = append(steps, sessions)
		} else {
			// The pause of the table's triggers locks it against the triggers of other tables that write to it.
			for r := 1; r < mp.rec.Multiple; r++ {
				if err := sessions(ctx, r); err != nil {
					return err
				}
			}
		}
	}
	for _, table := range tables {
		steps = append(steps, func(ctx context.Context, r int) error {
			if err := mp.replicate(ctx, logger, table, r); err != nil {
				return fmt.Errorf("replicate %s replica %d: %w", table, r, err)
			}
			return nil
		})
	}
	for _, table := range tables {
		steps = append(steps, func(ctx context.Context, r int) error {
			if err := mp.writeDeferred(ctx, table, r); err != nil {
				return fmt.Errorf("deferred columns of %s replica %d: %w", table, r, err)
			}
			return nil
		})
	}
	steps = append(steps, func(ctx context.Context, r int) error {
		if err := mp.writeBulk(ctx, logger, r); err != nil {
			return fmt.Errorf("replica %d: %w", r, err)
		}
		return nil
	}, func(ctx context.Context, r int) error {
		if err := mp.rooms(ctx, logger, r); err != nil {
			return fmt.Errorf("seed rooms of replica %d: %w", r, err)
		}
		return nil
	})

	if atOnce > 1 {
		mp.writers = make(chan struct{}, mp.writeWorkers)
		defer func() { mp.writers = nil }()
	}
	var sets []int
	ended := make([][]chan struct{}, mp.rec.Multiple)
	for r := range ended {
		for range steps {
			ended[r] = append(ended[r], make(chan struct{}))
		}
		if r > 0 {
			sets = append(sets, r)
		}
	}
	for _, source := range ended[0] {
		close(source)
	}
	pace := newSetPace(time.Now(), len(sets), len(steps))
	return inParallel(ctx, atOnce, sets, func(ctx context.Context, r int) error {
		began := time.Now()
		for k, write := range steps {
			select {
			case <-ended[r-1][k]:
			case <-ctx.Done():
				return context.Cause(ctx)
			}
			stepBegan := time.Now()
			if err := againAfterDeadlock(func() error { return write(ctx, r) }); err != nil {
				return err
			}
			pace.ended(k, time.Since(stepBegan))
			close(ended[r][k])
		}
		now, left := time.Now(), mp.rec.Multiple-1-r
		if atOnce == 1 {
			return copyReplicaEndCheck(logger, r, now.Sub(began), left, indexAllowance, now, opts.EndBy)
		}
		return copyEndCheck(logger, r, now.Sub(began), left, pace.rest(now), indexAllowance, now, opts.EndBy)
	})
}

// setPace forecasts the replicas left where several are written at once, so that none of them alone says
// how long the others take. It weighs each step by its longest run so far: a step that an earlier start
// of the copy wrote ends here at once.
type setPace struct {
	mu      sync.Mutex
	began   time.Time
	worked  time.Duration
	longest []time.Duration
	left    []int
}

func newSetPace(began time.Time, sets, steps int) *setPace {
	return &setPace{began: began, longest: make([]time.Duration, steps), left: slices.Repeat([]int{sets}, steps)}
}

func (p *setPace) ended(step int, took time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.worked += took
	p.longest[step] = max(p.longest[step], took)
	p.left[step]--
}

// rest counts a step under way as one not begun.
func (p *setPace) rest(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ahead time.Duration
	for step, left := range p.left {
		ahead += time.Duration(left) * p.longest[step]
	}
	return time.Duration(float64(now.Sub(p.began)) * ahead.Seconds() / p.worked.Seconds())
}

// runRecordedStep runs one step in a transaction of its own. While replicas overlap, no more shards of them
// all together are written at once than mp.writeWorkers, as of one replica's table. A step that is no shard
// does not wait for that: most tables are written in moments, and each would stand behind the shards that
// wait for the large tables of two other replicas. Each replica runs at most one such step at a time.
func (mp *copyMultiplier) runRecordedStep(ctx context.Context, step, table string, replica int, fn func(tx pgx.Tx) ([]byte, error)) (bool, error) {
	if mp.writers != nil && strings.HasSuffix(step, " shard") {
		select {
		case mp.writers <- struct{}{}:
			defer func() { <-mp.writers }()
		case <-ctx.Done():
			return false, context.Cause(ctx)
		}
	}
	return mp.writeRecordedStep(ctx, step, table, replica, fn)
}
