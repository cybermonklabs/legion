package cievents

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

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

func (s *RepairStep) giveOut(ctx context.Context, sc *accountScan, j *readJob) (givenOut, error) {
	if s.goesAloneNow(sc.reads, j.debt.object) {
		return s.giveAlone(ctx, sc, j), nil
	}
	if j.debt.object.Kind == contracts.GithubStatusKind {
		return s.gather(ctx, sc, j), nil
	}
	if given, err := s.readRunsFirst(ctx, sc, j.debt, j.interior); err != nil || given != onItsWay {
		return given, err
	}
	if list, err := s.listFor(ctx, sc, j.debt); err != nil {
		return noPlaceLeft, err
	} else if list.request != readAlone {
		return s.giveList(ctx, sc, list, j)
	}
	return s.giveAlone(ctx, sc, j), nil
}

func (s *RepairStep) goesAloneNow(r *installationReads, o lanerepair.Object) bool {
	s.mu.Lock()
	now := s.aloneNext[receiptObjectKey(o)]
	s.mu.Unlock()
	return now && (o.Kind != contracts.GithubStatusKind || s.mayReadStatusesAlone(r))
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

func (s *RepairStep) gather(ctx context.Context, sc *accountScan, j *readJob) givenOut {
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
	key := receiptObjectKey(j.debt.object)
	sc.reads.seen[key], sc.reads.grouped[key] = true, true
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
	s.setAloneNext(j.debt.object, false)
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
	defer githubreads.Release(place)
	sc.gathered, sc.gatheredPlace = nil, nil
	if !sc.readsEnded(ctx) || !sc.mayRead(ctx, jobs[0]) {
		sc.leave(jobs...)
		return
	}
	counts, alone, failed := sc.reads.counts, jobs, true
	asked := !counts.queryFailed.Load()
	if asked {
		alone, failed = s.readTogether(place, sc, jobs, readStatusContexts, false)
	}
	githubreads.Release(place)
	if failed {
		counts.queryFailed.Store(true)
		sc.unsee(alone)
		for i, j := range alone {
			if given := s.giveAlone(ctx, sc, sc.again(j)); given != onItsWay {
				if asked && i == 0 && given == noPlaceLeft {
					s.setAloneNext(j.debt.object, true)
				}
				sc.leave(alone[i:]...)
				return
			}
		}
	}
}

func (s *RepairStep) goAlone(ctx context.Context, sc *accountScan, jobs []*readJob, byRun bool, askedFor lanerepair.Object) error {
	sc.unsee(jobs)
	went := false
	for i, j := range jobs {
		o := j.debt.object
		if sc.reads.seen[receiptObjectKey(o)] {
			went = true
			continue
		}
		given, err := onItsWay, error(nil)
		if byRun && o.Kind == contracts.GithubWorkflowJob && !sc.reads.jobNamesItsAttempt(o.ID) {
			given, err = s.giveOut(ctx, sc, sc.again(j))
		} else {
			given = s.giveAlone(ctx, sc, sc.again(j))
		}
		if err != nil || given != onItsWay {
			if err == nil && !went && slices.ContainsFunc(jobs, func(j *readJob) bool { return j.debt.object == askedFor }) {
				s.setAloneNext(askedFor, true)
			}
			sc.leave(slices.DeleteFunc(slices.Clone(jobs[i:]), func(j *readJob) bool {
				return sc.reads.seen[receiptObjectKey(j.debt.object)]
			})...)
			return err
		}
		went = true
	}
	return nil
}

func (sc *accountScan) again(j *readJob) *readJob {
	return &readJob{debt: j.debt, interior: j.interior, at: j.at}
}

func (sc *accountScan) unsee(jobs []*readJob) {
	for _, j := range jobs {
		delete(sc.reads.seen, receiptObjectKey(j.debt.object))
	}
}

func (sc *accountScan) leave(jobs ...*readJob) {
	sc.unsee(jobs)
	for _, j := range jobs {
		sc.ended(sc.again(j))
	}
}

func (s *RepairStep) readTogether(ctx context.Context, sc *accountScan, jobs []*readJob, read lanerepair.GroupReader,
	leftOutGoesAlone bool) (alone []*readJob, failed bool) {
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
		for _, i := range taken {
			claimed = append(claimed, jobs[i])
		}
		return objectsOf(claimed), nil
	})
	if sent {
		sc.reads.sent.Add(1)
	}
	if err != nil {
		over := endsThePass(err) || stopsItsLimit(err) || errors.Is(err, githubreads.ErrBudgetSpent) || ctx.Err() != nil
		if len(claimed) != 0 {
			err = errors.Join(err, s.giveClaimsBack(ctx, epoch, through, objectsOf(claimed)))
		}
		if sent && !over {
			s.log().Warn("dispatch ci loss recovery: a request for several objects failed, so each of them goes alone", "account", sc.reads.account,
				"objects", len(claimed), "error", err)
			sc.ended(slices.DeleteFunc(slices.Clone(jobs), func(j *readJob) bool { return slices.Contains(claimed, j) })...)
			return claimed, true
		}
		for _, j := range jobs {
			if !j.retry {
				s.noteRead(ctx, sc, j, false, err)
			}
		}
		sc.ended(jobs...)
		return nil, false
	}
	var answers []storedAnswer
	var unanswered []lanerepair.Object
	failures := map[*readJob]error{}
	for i, answer := range reads {
		o := answer.Object
		ready, err := []storedAnswer(nil), errNotInTheAnswer
		if len(answer.Answers) == 1 && receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, answer.Answers[0].Body) {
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
		err = s.storeAndPublish(ctx, &sc.reads.pass.lostStop, epoch, through, answers, unanswered)
	}
	for _, j := range jobs {
		if slices.Contains(alone, j) {
			continue
		}
		if slices.Contains(claimed, j) {
			s.noteRead(ctx, sc, j, true, errors.Join(failures[j], err))
		}
		sc.ended(j)
	}
	return alone, false
}

func objectsOf(jobs []*readJob) []lanerepair.Object {
	objects := make([]lanerepair.Object, len(jobs))
	for i, j := range jobs {
		objects[i] = j.debt.object
	}
	return objects
}
