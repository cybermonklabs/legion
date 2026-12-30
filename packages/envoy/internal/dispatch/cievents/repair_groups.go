package cievents

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

type givenOut int

const (
	onItsWay givenOut = iota
	noPlaceLeft
	noQueryLeft
)

func (s *RepairStep) giveOut(ctx context.Context, sc *accountScan, j *readJob) givenOut {
	object := j.debt.object
	key := receiptObjectKey(object)
	if object.Kind != contracts.GithubStatusKind {
		return s.giveAlone(ctx, sc, j)
	}
	if len(sc.gathered) == 0 {
		if !sc.reads.counts.takeStatusQuery() {
			return s.giveAlone(ctx, sc, j)
		}
		place, ok := sc.reserveInTurn(ctx, 1)
		if !ok {
			sc.reads.counts.statusQueries.Add(-1)
			return noPlaceLeft
		}
		sc.gatheredPlace = place
	}
	sc.reads.seen[key] = true
	sc.gathered = append(sc.gathered, j)
	if len(sc.gathered) == statusesPerQuery {
		s.sendGathered(ctx, sc)
	}
	return onItsWay
}

func (s *RepairStep) giveAlone(ctx context.Context, sc *accountScan, j *readJob) givenOut {
	if j.debt.object.Kind == contracts.GithubStatusKind && !s.mayReadStatusesAlone(sc.reads) {
		sc.reads.graphQLFull.Store(true)
		return noQueryLeft
	}
	reserved, ok := sc.reserveInTurn(ctx, readRequests)
	if !ok {
		return noPlaceLeft
	}
	sc.reads.seen[receiptObjectKey(j.debt.object)] = true
	j.ctx = reserved
	sc.give(j)
	return onItsWay
}

func (s *RepairStep) sendGathered(ctx context.Context, sc *accountScan) {
	jobs, place := sc.gathered, sc.gatheredPlace
	if len(jobs) == 0 {
		return
	}
	sc.gathered, sc.gatheredPlace = nil, nil
	counts := sc.reads.counts
	if !sc.readsEnded(ctx) || !sc.mayRead(ctx, jobs[0]) {
		githubreads.Release(place)
		sc.ended(jobs...)
		return
	}
	answered := !counts.queryFailed.Load() && s.readTogether(place, sc, jobs, readStatusContexts)
	githubreads.Release(place)
	if answered {
		sc.ended(jobs...)
		return
	}
	counts.queryFailed.Store(true)
	for i, j := range jobs {
		*j = readJob{debt: j.debt, interior: j.interior, at: j.at}
		if s.giveAlone(ctx, sc, j) != onItsWay {
			sc.ended(jobs[i:]...)
			return
		}
	}
}

func (s *RepairStep) readTogether(ctx context.Context, sc *accountScan, jobs []*readJob, read lanerepair.GroupReader) (answered bool) {
	epoch, interior, through := jobs[0].debt.epoch, jobs[0].interior, int64(0)
	objects, debts := make([]lanerepair.Object, len(jobs)), make([]receiptDebt, len(jobs))
	for i, j := range jobs {
		j.started = true
		objects[i], debts[i] = j.debt.object, j.debt
	}
	var claimed []*readJob
	reads, sent, err := s.Publisher.ReadGroupInEpoch(ctx, objects, read, RepairCaller, epoch, func(boundary uint64) ([]lanerepair.Object, error) {
		if boundary > math.MaxInt64 {
			return nil, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		through = int64(boundary)
		taken, busy, err := s.claimPage(ctx, debts, through, interior)
		if err != nil {
			return nil, err
		}
		for _, i := range busy {
			jobs[i].retry = true
			delete(sc.reads.seen, receiptObjectKey(debts[i].object))
		}
		asked := make([]lanerepair.Object, len(taken))
		for n, i := range taken {
			claimed, asked[n] = append(claimed, jobs[i]), objects[i]
		}
		return asked, nil
	})
	if sent {
		sc.reads.sent.Add(1)
	}
	if err != nil {
		over := endsThePass(err) || errors.Is(err, errAtCeiling) || errors.Is(err, githubreads.ErrBudgetSpent) || ctx.Err() != nil
		if len(claimed) != 0 {
			asked := make([]lanerepair.Object, len(claimed))
			for i, j := range claimed {
				asked[i] = j.debt.object
			}
			err = errors.Join(err, s.giveClaimsBack(ctx, epoch, through, asked))
		}
		if sent && !over {
			s.log().Warn("dispatch ci loss recovery: a request for several objects failed, so each of them goes alone", "account", sc.reads.account,
				"objects", len(claimed), "error", err)
			return false
		}
		for _, j := range jobs {
			if !j.retry {
				s.noteRead(ctx, sc, j, false, err)
			}
		}
		return true
	}
	var answers []storedAnswer
	var unanswered []lanerepair.Object
	failed := make([]error, len(claimed))
	for i, answer := range reads {
		o := answer.Object
		ready, err := []storedAnswer(nil), error(nil)
		if len(answer.Answers) == 1 && receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, answer.Answers[0].Body) {
			ready, err = s.prepared(answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
		} else {
			err = errNotInTheAnswer
		}
		if err != nil {
			failed[i], unanswered = err, append(unanswered, o)
			continue
		}
		answers = append(answers, ready...)
	}
	if len(claimed) != 0 {
		err = s.storeAndPublish(ctx, &sc.reads.pass.lostStop, epoch, through, answers, unanswered)
	}
	for i, j := range claimed {
		s.noteRead(ctx, sc, j, true, errors.Join(failed[i], err))
	}
	return true
}
