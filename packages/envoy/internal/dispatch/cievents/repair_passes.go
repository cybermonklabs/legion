package cievents

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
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

// NeedGraphQLReadsPerPass is how many of an installation's NeedReadsPerPass may be GraphQL queries: the
// read of a commit status, and the question about the suites of silent commits.
const NeedGraphQLReadsPerPass = 10

// QuestionsPerPass is how many of these queries may ask about the suites of commits whose CI messages
// stopped, commitsPerQuestion to a query. They go where no commit status that the record proves incomplete
// can be read.
const QuestionsPerPass = 8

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

func takeShare(ctx context.Context, tx pgx.Tx, share githubsend.Share) (taken bool, err error) {
	if err := githubsend.Lock(ctx, tx, share.Key); err != nil {
		return false, err
	}
	minute, err := githubsend.Minute(ctx, tx)
	if err != nil {
		return false, err
	}
	refused, err := githubsend.Take(ctx, tx, minute, share)
	return err == nil && len(refused) == 0, err
}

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

type passPlaces struct{ requests, needs, queries, questions int }

func (p passPlaces) plus(o passPlaces) passPlaces {
	return passPlaces{p.requests + o.requests, p.needs + o.needs, p.queries + o.queries, p.questions + o.questions}
}

func (p passPlaces) less(o passPlaces) passPlaces {
	return passPlaces{p.requests - o.requests, p.needs - o.needs, p.queries - o.queries, p.questions - o.questions}
}

func (p passPlaces) most(o passPlaces) passPlaces {
	return passPlaces{max(p.requests, o.requests), max(p.needs, o.needs), max(p.queries, o.queries), max(p.questions, o.questions)}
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
		begun, err := s.recordPass(r.ctx)
		p.passesBegun, p.sends = begun, err == nil && passRoom(0, begun) > 0
		switch {
		case err != nil && r.ctx.Err() == nil:
			s.log().Error("dispatch ci loss recovery: record the pass before its first request; it sends none", "error", err)
		case err == nil && !p.sends:
			s.log().Warn("dispatch ci loss recovery: the pass sends nothing, as the most that may send have begun",
				"passes", begun, "minutes", int(passShareWindow.Minutes()))
		}
	})
	if !p.sends {
		r.stopped.Store(true)
	}
	return p.sends
}

func (s *RepairStep) recordPass(ctx context.Context) (begun int, err error) {
	err = duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		counted, err := countBegun(ctx, tx)
		if begun = counted.asPasses(); err != nil || passRoom(0, begun) == 0 {
			return err
		}
		return githubsend.Count(ctx, tx, counted.minute, passShare)
	})
	return begun, err
}

func (s *RepairStep) mayReadStatusesAlone(r *installationReads) bool {
	r.counts.aloneOnce.Do(func() {
		passes, err := s.recordStatusesAlone(r.ctx, r.installation)
		r.counts.alone = err == nil && mayAskAlone(passes)
		switch {
		case err != nil && r.ctx.Err() == nil:
			s.log().Error("dispatch ci loss recovery: record that the pass reads statuses one by one; it reads none so",
				"installation", r.installation, "error", err)
		case err == nil && !r.counts.alone:
			s.log().Warn("dispatch ci loss recovery: the pass reads no status alone, as the most passes that may have done so; the rest waits",
				"installation", r.installation, "passes", passes, "minutes", int(passShareWindow.Minutes()))
		}
	})
	return r.counts.alone
}

func (s *RepairStep) recordStatusesAlone(ctx context.Context, installation int64) (passes int, err error) {
	err = duty.WriteFenced(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		taken, err := takeShare(ctx, tx, statusesAloneShare(installation))
		if err == nil && !taken {
			passes = passesWithStatusesAlone
		}
		return err
	})
	return passes, err
}
