package cievents

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// CIRepairPassesPerHour is how many passes that sent GitHub a request may have begun in the last
// CIRepairPassWindow before the next one sends none. Each sends an installation CIRepairReadsPerPass
// requests at most, so the two bound what it gets in any hour. A CIRepairPassWindow touches at most 16
// periods of the delivery reconcile's lease, so a pass that a deploy cut short, whose period is run
// again, still sends.
const CIRepairPassesPerHour = 17

// NeedReadsPerPass is how many of an installation's CIRepairReadsPerPass may read the objects that the
// record proves incomplete, credentials and redirects included. They go first, and what they leave
// goes to the lost copies.
const NeedReadsPerPass = 40

// NeedGraphQLReadsPerPass is how many of an installation's NeedReadsPerPass may be GraphQL queries,
// which only a commit status needs.
const NeedGraphQLReadsPerPass = 10

// CIRepairPassWindow is an hour and the 5 minutes that a pass may go on sending after it began, so
// that every request of any 60 minutes belongs to a pass that began in one such window.
const CIRepairPassWindow = 65 * time.Minute

func passRoom(sent, passesBegun int) int {
	if passesBegun >= CIRepairPassesPerHour {
		return 0
	}
	return max(CIRepairReadsPerPass-sent, 0)
}

func (p *repairPass) begunBefore() int {
	if p == nil {
		return 0
	}
	return p.passesBegun
}

type passCounts struct {
	requests, needs, queries atomic.Int64
}

func (p *repairPass) countsOf(installation int64) *passCounts {
	p.quotaMu.Lock()
	defer p.quotaMu.Unlock()
	if p.counts[installation] == nil {
		p.counts[installation] = &passCounts{}
	}
	return p.counts[installation]
}

func (s *RepairStep) beginPass(p *repairPass, r *installationReads) bool {
	p.beginOnce.Do(func() {
		begun, err := s.recordPass(r.ctx)
		p.passesBegun, p.sends = begun, err == nil && passRoom(0, begun) > 0
		switch {
		case err != nil && r.ctx.Err() == nil:
			s.log().Error("dispatch ci loss recovery: record the pass before its first request; it sends none", "error", err)
		case err == nil && !p.sends:
			s.log().Warn("dispatch ci loss recovery: the pass sends nothing, as the most that may send have begun",
				"passes", begun, "minutes", int(CIRepairPassWindow.Minutes()))
		}
	})
	if !p.sends {
		r.stopped.Store(true)
	}
	return p.sends
}

func (s *RepairStep) recordPass(ctx context.Context) (begun int, err error) {
	err = duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from ci_repair_passes
			where started_at <= clock_timestamp() - $1::bigint * interval '1 microsecond'`, CIRepairPassWindow.Microseconds()); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(*) from ci_repair_passes`).Scan(&begun); err != nil || passRoom(0, begun) == 0 {
			return err
		}
		_, err := tx.Exec(ctx, `insert into ci_repair_passes (started_at) values (clock_timestamp())`)
		return err
	})
	return begun, err
}
