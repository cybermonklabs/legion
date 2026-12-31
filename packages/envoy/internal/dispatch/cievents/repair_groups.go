package cievents

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

func (s *RepairStep) readStatuses(ctx context.Context, p *repairPass, sc *accountScan, lead *readJob) {
	counts := sc.reads.counts
	if sc.reads.alone[receiptObjectKey(lead.debt.object)] && s.mayReadStatusesAlone(sc.reads) {
		s.readLost(ctx, sc, lead)
		return
	}
	if !counts.takeStatusQuery() {
		if sc.statusesWait = !s.mayReadStatusesAlone(sc.reads); !sc.statusesWait {
			s.readLost(ctx, sc, lead)
		}
		return
	}
	place, _ := githubreads.Reserve(sc.reads.ctx, 1, 1)
	defer githubreads.Release(place)
	jobs := s.gather(ctx, p, sc, lead)
	if ctx.Err() != nil || sc.reads.halted() || sc.reads.lostStopped.Load() || sc.reads.graphQLFull.Load() {
		sc.putBack(jobs)
		return
	}
	alone, failed := jobs, true
	if !counts.queryFailed.Load() {
		if alone, failed = s.readTogether(place, sc, jobs, readStatusContexts, false); failed {
			s.setAloneNext(lead.debt.object, true)
		}
	}
	if failed {
		counts.queryFailed.Store(true)
		sc.putBack(alone)
	}
}

func (s *RepairStep) setAloneNext(o lanerepair.Object, next bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !next {
		delete(s.aloneNext, receiptObjectKey(o))
		return
	}
	if s.aloneNext == nil {
		s.aloneNext = map[lanerepair.Object]bool{}
	}
	s.aloneNext[receiptObjectKey(o)] = true
}

func (s *RepairStep) goAloneNow() map[lanerepair.Object]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	alone := map[lanerepair.Object]bool{}
	maps.Copy(alone, s.aloneNext)
	return alone
}

func (s *RepairStep) gather(ctx context.Context, p *repairPass, sc *accountScan, lead *readJob) []*readJob {
	r, head, within := sc.reads, lossHead{lead.debt.object.Repo, lead.debt.object.HeadSHA}, sc.rangeOf(lead.debt.rawSeq)
	heads, ranges := sc.walks[forOpenHead][onGraphQL], sc.walks[forOldest][onGraphQL]
	from := func(w *lossWalk, beside func(o *readJob) bool) func() (*readJob, error) {
		return func() (*readJob, error) {
			j, err := s.nextJob(ctx, sc, w)
			if err != nil || j == nil || !beside(j) {
				return nil, err
			}
			return j, nil
		}
	}
	var sources []func() (*readJob, error)
	switch lead.from {
	case nil:
		sources = append(sources, func() (*readJob, error) { return sc.statusInside(), nil })
	case heads:
		sources = append(sources, from(heads, func(j *readJob) bool { return lossHead{j.debt.object.Repo, j.debt.object.HeadSHA} == head }),
			from(ranges, func(*readJob) bool { return true }))
	default:
		sources = append(sources, from(ranges, func(j *readJob) bool { return sc.rangeOf(j.debt.rawSeq) == within }))
	}
	sc.take(lead)
	jobs := []*readJob{lead}
	for _, next := range sources {
		for len(jobs) < statusesPerQuery {
			j, err := next()
			if err != nil {
				sc.err = errors.Join(sc.err, err)
				r.lostStopped.Store(true)
				return jobs
			}
			if j == nil {
				break
			}
			if r.ready(j.debt.object) {
				sc.take(j)
				jobs = append(jobs, j)
				continue
			}
			if _, deferred := s.readable(ctx, p, r, j.debt.object); deferred || r.graphQLFull.Load() {
				return jobs
			}
		}
	}
	return jobs
}

func (s *RepairStep) readTogether(ctx context.Context, sc *accountScan, jobs []*readJob, read lanerepair.GroupReader,
	leftOutGoesAlone bool) (alone []*readJob, failed bool) {
	epoch, interior, through := jobs[0].debt.epoch, jobs[0].interior, int64(0)
	objects, debts := make([]lanerepair.Object, len(jobs)), make([]receiptDebt, len(jobs))
	for i, j := range jobs {
		objects[i], debts[i] = j.debt.object, j.debt
	}
	var claimed []*readJob
	reads, sent, err := s.Publisher.ReadGroupInEpoch(ctx, objects, read, RepairCaller, epoch, func(boundary uint64, readAt time.Time) ([]lanerepair.Object, error) {
		if boundary > math.MaxInt64 {
			return nil, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		through = int64(boundary)
		retained, err := s.copiesRetained(ctx, debts, boundary)
		if err != nil {
			return nil, err
		}
		var gone []receiptDebt
		var places []int
		for i, d := range debts {
			if !retained[i] {
				gone, places = append(gone, d), append(places, i)
			}
		}
		if len(gone) == 0 {
			return nil, nil
		}
		taken, busy, err := s.claimPage(ctx, gone, through, readAt, interior)
		if err != nil {
			return nil, err
		}
		for _, i := range busy {
			jobs[places[i]].retry = true
			sc.reads.busy[receiptObjectKey(gone[i].object)] = true
		}
		for _, i := range taken {
			claimed = append(claimed, jobs[places[i]])
		}
		return objectsOf(claimed), nil
	})
	if sent {
		sc.reads.sent.Add(1)
	}
	failures := map[*readJob]error{}
	if err != nil {
		over := endsThePass(err) || stopsItsLimit(err) || errors.Is(err, githubreads.ErrBudgetSpent) || ctx.Err() != nil
		if len(claimed) != 0 {
			err = errors.Join(err, s.giveClaimsBack(ctx, epoch, through, objectsOf(claimed)))
		}
		if failed = sent && !over; failed {
			s.log().Warn("dispatch ci loss recovery: a request for several objects failed, so each of them goes alone", "account", sc.reads.account,
				"objects", len(claimed), "error", err)
			alone = claimed
		} else {
			sent, claimed = false, jobs
		}
	} else {
		alone, err = s.answerTogether(ctx, sc, claimed, reads, epoch, through, leftOutGoesAlone, failures)
	}
	for _, j := range jobs {
		switch {
		case slices.Contains(alone, j):
		case !j.retry && slices.Contains(claimed, j):
			s.noteRead(ctx, sc, j, sent, errors.Join(failures[j], err))
		default:
			sc.ended(j)
		}
	}
	return alone, failed
}

func (s *RepairStep) answerTogether(ctx context.Context, sc *accountScan, claimed []*readJob, reads []lanerepair.Read, epoch, through int64,
	leftOutGoesAlone bool, failures map[*readJob]error) (alone []*readJob, err error) {
	var answers []storedAnswer
	var unanswered []lanerepair.Object
	for i, answer := range reads {
		o := answer.Object
		ready, err := []storedAnswer(nil), errNotInTheAnswer
		if len(answer.Answers) == 1 && answersReceipt(o, answer.Answers[0].Body) {
			ready, err = s.prepared(answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
		} else if leftOutGoesAlone {
			alone = append(alone, claimed[i])
			continue
		}
		if err != nil {
			failures[claimed[i]], unanswered = err, append(unanswered, o)
			continue
		}
		answers = append(answers, ready...)
	}
	if len(alone) != 0 {
		if err := s.giveClaimsBack(ctx, epoch, through, objectsOf(alone)); err != nil {
			for _, j := range alone {
				failures[j] = err
			}
			alone = nil
		}
	}
	if len(answers)+len(unanswered) != 0 {
		err = s.storeAndPublish(ctx, sc.reads, epoch, through, answers, unanswered)
	}
	return alone, err
}

func objectsOf(jobs []*readJob) []lanerepair.Object {
	objects := make([]lanerepair.Object, len(jobs))
	for i, j := range jobs {
		objects[i] = j.debt.object
	}
	return objects
}
