package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

type installationTurns struct {
	mu      sync.Mutex
	load    sync.Once
	err     error
	changed bool
	limitTurns
}

func (s *RepairStep) turnsOf(ctx context.Context, p *repairPass, installation int64) (*installationTurns, error) {
	p.quotaMu.Lock()
	t := p.turns[installation]
	if t == nil {
		t = &installationTurns{}
		p.turns[installation] = t
	}
	p.quotaMu.Unlock()
	t.load.Do(func() {
		rest, graphQL := &t.on[onREST], &t.on[onGraphQL]
		err := s.Pool.QueryRow(ctx, `select rest_lost_lead, rest_open_lead, graphql_lost_lead, graphql_open_lead, rest_went_last
			from ci_repair_turns where installation_id = $1`, installation).
			Scan(&rest.lost, &rest.openHeads, &graphQL.lost, &graphQL.openHeads, &t.restWentLast)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.err = fmt.Errorf("read the turns of installation %d: %w", installation, err)
		}
	})
	return t, t.err
}

func (t *installationTurns) now() limitTurns {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.limitTurns
}

func (t *installationTurns) took(read chosenRead, requests int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for range requests {
		t.went(read)
		t.changed = true
	}
}

func (s *RepairStep) storePass(ctx context.Context, p *repairPass, work lossWork, scans []*accountScan) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReportTimeout)
	defer cancel()
	return duty.WriteFenced(write, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for installation, t := range p.turns {
			if !t.changed {
				continue
			}
			rest, graphQL := t.on[onREST], t.on[onGraphQL]
			if _, err := tx.Exec(write, `insert into ci_repair_turns (installation_id, rest_lost_lead, rest_open_lead, graphql_lost_lead,
					graphql_open_lead, rest_went_last) values ($1, $2, $3, $4, $5, $6)
				on conflict (installation_id) do update set rest_lost_lead = excluded.rest_lost_lead, rest_open_lead = excluded.rest_open_lead,
					graphql_lost_lead = excluded.graphql_lost_lead, graphql_open_lead = excluded.graphql_open_lead, rest_went_last = excluded.rest_went_last`,
				installation, rest.lost, rest.openHeads, graphQL.lost, graphQL.openHeads, t.restWentLast); err != nil {
				return fmt.Errorf("store the turns of installation %d: %w", installation, err)
			}
		}
		return s.storePlaces(write, tx, work, scans)
	})
}

type accountScan struct {
	reads        *installationReads
	ready        []lossCursor
	owing        []lossCursor
	heads        []lossHead
	walks        [2][2]*lossWalk
	reached      map[int64]bool
	scanned      map[int64]int
	known        map[headKey]*knownHead
	runs         map[runsWindow][]owedRun
	openInterior func()
	interior     *interiorScan
	due          []owed
	questions    questionQueue
	statusesWait bool
	moved        bool
	failed       []lanerepair.Object
	err          error
}

func (sc *accountScan) rangeOf(raw int64) (id int64) {
	for _, c := range sc.ready {
		if c.first <= raw && raw <= c.last {
			return c.id
		}
	}
	return 0
}

func (sc *accountScan) mayReach(id int64) bool {
	return len(sc.reached) < lossRangesPerPass || sc.reached[id]
}

func (sc *accountScan) take(j *readJob) {
	sc.reads.seen[receiptObjectKey(j.debt.object)] = true
	switch {
	case j.interior:
		sc.interior.mark(j, insideGoes)
		sc.interior.given++
	case j.from != nil:
		j.from.rows = j.from.rows[1:]
	}
}

func (sc *accountScan) putBack(jobs []*readJob) {
	for _, j := range slices.Backward(jobs) {
		delete(sc.reads.seen, receiptObjectKey(j.debt.object))
		switch {
		case j.interior:
			sc.interior.mark(j, insideWaits)
			sc.interior.given--
		case j.from != nil:
			j.from.rows = slices.Insert(j.from.rows, 0, j.row)
		}
	}
}

func (sc *accountScan) ended(j *readJob) {
	if j.retry {
		delete(sc.reads.seen, receiptObjectKey(j.debt.object))
	}
	switch {
	case j.interior:
		sc.interior.ended(j)
	case j.sent:
		if sc.moved = true; j.from != nil {
			sc.reached[sc.rangeOf(j.debt.rawSeq)] = true
		}
	case j.err != nil && !j.retry:
		sc.failed, sc.moved = append(sc.failed, j.debt.object), true
	}
}

type readOffers struct {
	readMoment
	lost  [2][2]*readJob
	due   [2]int
	asked *askedCommit
}

func (s *RepairStep) offersOf(ctx context.Context, sc *accountScan) readOffers {
	r := sc.reads
	o := readOffers{readMoment: readMoment{needs: r.taken(), openOfSix: openTurnsOfSix}}
	for limit := range o.room {
		o.room[limit] = r.roomOn(repairLimit(limit))
	}
	if r.mayReadLost() {
		if err := s.offerLost(ctx, sc, &o); err != nil {
			sc.err = errors.Join(sc.err, err)
			r.lostStopped.Store(true)
			o.takes = [3][2]int{}
		}
	}
	if !r.needsStopped.Load() {
		o.offerNeeds(sc)
	}
	return o
}

func (s *RepairStep) offerLost(ctx context.Context, sc *accountScan, o *readOffers) error {
	inside := s.nextInside(ctx, sc)
	for limit, room := range o.room {
		if room == 0 || repairLimit(limit) == onGraphQL && sc.statusesWait {
			continue
		}
		for turn := range sc.walks {
			job, err := s.nextJob(ctx, sc, sc.walks[turn][limit])
			if err != nil {
				return err
			}
			if job == nil && repairTurn(turn) == forOldest && inside != nil && limitOf(inside.debt.object.Kind) == repairLimit(limit).resource() {
				job = inside
			}
			if job != nil {
				o.lost[turn][limit], o.takes[turn][limit] = job, 1
			}
		}
	}
	return nil
}

func (o *readOffers) offerNeeds(sc *accountScan) {
	for limit := range o.room {
		of := repairLimit(limit)
		room := o.needRoom(of, false)
		for i, n := range sc.due {
			if limitOf(n.object.Kind) != of.resource() || sc.reads.repos[n.object.Repo] == repoUnreadable {
				continue
			}
			if o.takes[forNeed][limit] == 0 && n.requests <= room {
				o.due[limit], o.takes[forNeed][limit] = i, n.requests
			}
		}
	}
	if lead, ok := sc.questions.lead(sc.reads); ok {
		o.asked, o.question, o.questionFirst = lead, 1, lead.class == approvedHead
	}
}

func (s *RepairStep) readInTurns(ctx context.Context, p *repairPass, sc *accountScan) {
	r, owing, read := sc.reads, len(sc.due), 0
	if sc.openInterior != nil {
		sc.openInterior()
	}
	var turns *installationTurns
	for ctx.Err() == nil && !r.halted() && time.Now().Before(r.deadline) {
		if turns == nil && r.installation != 0 {
			var err error
			if turns, err = s.turnsOf(ctx, p, r.installation); err != nil {
				sc.err = errors.Join(sc.err, err)
				return
			}
		}
		offers := s.offersOf(ctx, sc)
		if turns != nil {
			offers.turns = turns.now()
		}
		next, ok := nextRead(offers.readMoment)
		if !ok {
			break
		}
		r.needs, r.question, r.lostOwed = next.turn == forNeed, next.question, offers.lostOwed()
		var job *readJob
		var object lanerepair.Object
		switch need := offers.due[next.limit]; {
		case r.question:
			object = offers.asked.object()
		case r.needs:
			object = sc.due[need].object
		default:
			job = offers.lost[next.turn][next.limit]
			object = job.debt.object
		}
		if !r.ready(object) {
			_, _ = s.readable(ctx, p, r, object)
			continue
		}
		before := r.drawnOn(next.limit)
		switch {
		case r.question:
			s.askGroup(ctx, p, sc)
		case r.needs:
			if s.readDue(sc, offers.due[next.limit]) {
				read++
			}
		case next.limit == onGraphQL:
			s.readStatuses(ctx, p, sc, job)
		default:
			if err := s.readREST(ctx, sc, job); err != nil {
				sc.err = errors.Join(sc.err, err)
				r.lostStopped.Store(true)
				if job.interior {
					sc.interior.databaseFailed = true
				}
			}
		}
		turns.took(next, r.drawnOn(next.limit)-before)
	}
	s.endInterior(ctx, p, sc)
	var unasked []HeadRef
	for ref := range p.silent.compared {
		if slices.Contains(r.uninstalled, ref.Repo) {
			unasked = append(unasked, ref)
		}
	}
	if err := s.endComparisons(ctx, unasked); err != nil {
		sc.err = errors.Join(sc.err, err)
	}
	if owing != 0 {
		s.log().Info("dispatch ci repair: owed objects", "account", r.account, "installation", r.installation, "due", owing,
			"read", read, "requests", r.own.needs, "left", owing-read)
	}
}

func (s *RepairStep) endInterior(ctx context.Context, p *repairPass, sc *accountScan) {
	r := sc.reads
	r.needs, r.question = false, false
	for j := s.nextInside(ctx, sc); j != nil; j = s.nextInside(ctx, sc) {
		if !r.ready(j.debt.object) {
			if _, deferred := s.readable(ctx, p, r, j.debt.object); !deferred {
				continue
			}
			if ctx.Err() != nil || r.halted() || r.lostStopped.Load() {
				return
			}
		}
		s.readLost(ctx, sc, j)
	}
}

func (s *RepairStep) readLost(ctx context.Context, sc *accountScan, j *readJob) {
	r := sc.reads
	sc.take(j)
	sent, err := s.readExpiredReceipt(r.ctx, r, j.debt, j.interior)
	if sent {
		s.setAloneNext(j.debt.object, false)
		r.sent.Add(1)
	}
	s.noteRead(ctx, sc, j, sent, err)
}
