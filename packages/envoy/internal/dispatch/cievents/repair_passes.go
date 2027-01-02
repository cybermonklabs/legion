package cievents

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// CIRepairPassesPerHour is how many passes that sent GitHub a request may have begun in the last
// CIRepairPassWindow before the next one sends none. Each sends an installation CIRepairReadsPerPass
// requests at most, so the two bound what it gets in any hour. A CIRepairPassWindow touches at most 16
// periods of the delivery reconcile's lease, so a pass that a deploy cut short, whose period is run
// again, still sends.
const CIRepairPassesPerHour = 17

// NeedReadsPerPass is how many of an installation's CIRepairReadsPerPass may read the objects that the
// record proves incomplete, credentials and redirects included, while the pass can read a lost object.
const NeedReadsPerPass = 40

// NeedGraphQLReadsPerPass is how many of an installation's NeedReadsPerPass may be GraphQL queries,
// which only a commit status needs.
const NeedGraphQLReadsPerPass = 10

// SilentRunReadsPerPass is how many of an installation's requests in a pass may ask about runs of a quiet
// head that have not ended, and of which no message proves that they should have. They go only where no
// other object that the record proves incomplete can be read.
const SilentRunReadsPerPass = 10

// CIRepairAnswerBytesPerPass is how many bytes of answers of lost objects a pass may store for an
// installation before it reads no more of them, each answer as its message counts in the stream. The pass
// asks before a read, so the last one can go over it by a page of a list.
const CIRepairAnswerBytesPerPass = 6_000_000

// CIRepairNeedAnswerBytesPerPass is the same for the published answers of the objects that the record
// proves incomplete. The last read can go over it by the pages of a suite's runs.
const CIRepairNeedAnswerBytesPerPass = 4_000_000

// CIRepairPassWindow is an hour and the 5 minutes that a pass may go on sending after it began, so
// that every request of any 60 minutes belongs to a pass that began in one such window.
const CIRepairPassWindow = 65 * time.Minute

// passShareWindow is the CIRepairPassWindow in github_send_allowances, which counts whole minutes: the
// minute that a use falls in has only begun, so the window needs one more.
const passShareWindow = CIRepairPassWindow + time.Minute

var passShare = githubsend.Share{Key: "ci-repair-passes", Limit: CIRepairPassesPerHour, Window: passShareWindow}

func statusesAloneShare(installation int64) githubsend.Share {
	return githubsend.Share{Key: fmt.Sprintf("ci-repair-statuses-alone:%d", installation), Limit: passesWithStatusesAlone, Window: passShareWindow}
}

func takeShares(ctx context.Context, tx pgx.Tx, shares ...githubsend.Share) (taken bool, err error) {
	keys := make([]string, 0, len(shares))
	for _, share := range shares {
		keys = append(keys, share.Key)
	}
	if err := githubsend.Lock(ctx, tx, lockSendShares, keys...); err != nil {
		return false, err
	}
	minute, err := githubsend.Minute(ctx, tx)
	if err != nil {
		return false, err
	}
	refused, err := githubsend.Take(ctx, tx, lockSendShares, minute, shares...)
	return err == nil && len(refused) == 0, err
}

func lockSendShares(ctx context.Context, tx pgx.Tx, keys []string) error {
	_, err := advisorystore.LockGitHubSendAllowances(keys).Exec(ctx, tx)
	return err
}

var errPassNotRecorded = errors.New("ci_repair_passes holds no row of this pass")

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

type passPlaces struct{ requests, needs, queries, silent int }

func (p passPlaces) plus(o passPlaces) passPlaces {
	return passPlaces{p.requests + o.requests, p.needs + o.needs, p.queries + o.queries, p.silent + o.silent}
}

func (p passPlaces) less(o passPlaces) passPlaces {
	return passPlaces{p.requests - o.requests, p.needs - o.needs, p.queries - o.queries, p.silent - o.silent}
}

func (p passPlaces) most(o passPlaces) passPlaces {
	return passPlaces{max(p.requests, o.requests), max(p.needs, o.needs), max(p.queries, o.queries), max(p.silent, o.silent)}
}

type passCounts struct {
	places passPlaces
	last   time.Time

	lostBytes, needBytes atomic.Int64

	statusQueries atomic.Int64
	queryFailed   atomic.Bool
	aloneOnce     sync.Once
	alone         bool
}

func (c *passCounts) takeStatusQuery() bool {
	if mayAskTogether(int(c.statusQueries.Add(1))-1, c.queryFailed.Load()) {
		return true
	}
	c.statusQueries.Add(-1)
	return false
}

func (p *repairPass) countsOf(installation int64) *passCounts {
	if p.counts[installation] == nil {
		p.counts[installation] = &passCounts{}
	}
	return p.counts[installation]
}

func (s *RepairStep) beginPass(p *repairPass, r *installationReads) bool {
	p.beginOnce.Do(func() {
		begun, at, err := takePass(r.ctx, s.Pool, passShare)
		p.passesBegun, p.recordedAt, p.sends = begun, at, err == nil && passRoom(0, begun) > 0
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

// takePass counts a pass in ci_repair_passes and, as a use of each of shares, in github_send_allowances,
// and the stricter count decides: a Dispatch process of the release before this one counts its passes
// only in ci_repair_passes.
func takePass(ctx context.Context, pool *store.Pool, shares ...githubsend.Share) (begun int, at time.Time, err error) {
	err = duty.WriteFenced(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from ci_repair_passes
			where started_at <= clock_timestamp() - $1::bigint * interval '1 microsecond'`, CIRepairPassWindow.Microseconds()); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(*) from ci_repair_passes`).Scan(&begun); err != nil || passRoom(0, begun) == 0 {
			return err
		}
		if taken, err := takeShares(ctx, tx, shares...); err != nil || !taken {
			begun = CIRepairPassesPerHour
			return err
		}
		return tx.QueryRow(ctx, `insert into ci_repair_passes (started_at) values (clock_timestamp()) returning started_at`).Scan(&at)
	})
	return begun, at, err
}

func (s *RepairStep) mayReadStatusesAlone(r *installationReads) bool {
	r.counts.aloneOnce.Do(func() {
		passes, err := s.recordStatusesAlone(r.ctx, r.pass.recordedAt, r.installation)
		r.counts.alone = err == nil && mayAskAlone(passes)
		switch {
		case err != nil && r.ctx.Err() == nil:
			s.log().Error("dispatch ci loss recovery: record that the pass reads statuses one by one; it reads none so",
				"installation", r.installation, "error", err)
		case err == nil && !r.counts.alone:
			s.log().Warn("dispatch ci loss recovery: the pass reads no status alone, as the most passes that may have done so; the rest waits",
				"installation", r.installation, "passes", passes, "minutes", int(CIRepairPassWindow.Minutes()))
		}
	})
	return r.counts.alone
}

func (s *RepairStep) recordStatusesAlone(ctx context.Context, pass time.Time, installation int64) (passes int, err error) {
	err = duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select count(*) from ci_repair_passes where $1 = any(statuses_alone)
			and started_at > clock_timestamp() - $2::bigint * interval '1 microsecond'`,
			installation, CIRepairPassWindow.Microseconds()).Scan(&passes); err != nil || !mayAskAlone(passes) {
			return err
		}
		if taken, err := takeShares(ctx, tx, statusesAloneShare(installation)); err != nil || !taken {
			passes = passesWithStatusesAlone
			return err
		}
		tag, err := tx.Exec(ctx, `update ci_repair_passes set statuses_alone = array_append(statuses_alone, $1) where started_at = $2`,
			installation, pass)
		if err == nil && tag.RowsAffected() != 1 {
			err = errPassNotRecorded
		}
		return err
	})
	return passes, err
}
