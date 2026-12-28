package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type inflightCredit struct {
	seq       uint64
	authors   map[string]model.Actor
	lastActor *model.Actor
	consumed  bool
}

type UpdateCredit struct {
	service    *Service
	room       string
	state      *roomState
	record     *inflightCredit
	hold       *roomHold
	askAuthors map[string]model.Actor
	done       bool
}

func (credit *UpdateCredit) takeAskAuthors() map[string]model.Actor {
	if credit == nil {
		return nil
	}
	return credit.askAuthors
}

func (credit *UpdateCredit) take() (authors map[string]model.Actor, lastActor *model.Actor, include bool) {
	if credit == nil {
		return nil, nil, false
	}
	credit.state.mu.Lock()
	defer credit.state.mu.Unlock()
	if credit.record.consumed {
		return nil, nil, false
	}
	return credit.record.authors, credit.record.lastActor, true
}

func (credit *UpdateCredit) landed() {
	if credit == nil {
		return
	}
	state := credit.state
	state.mu.Lock()
	credit.landedLocked()
	credit.service.unlockState(credit.room, state)
}

func (credit *UpdateCredit) landedLocked() {
	if credit == nil || credit.done {
		return
	}
	credit.done = true
	delete(credit.state.inflight, credit.record.seq)
}

func (credit *UpdateCredit) held(version persistence.Version) {
	if credit != nil {
		credit.hold.add(int64(version))
	}
}

type roomHold struct {
	mu     sync.Mutex
	loaded int64
	since  []int64
}

func (hold *roomHold) add(version int64) {
	if hold == nil {
		return
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	if version <= hold.loaded {
		return
	}
	at, found := slices.BinarySearch(hold.since, version)
	if found {
		return
	}
	hold.since = slices.Insert(hold.since, at, version)
	hold.foldLocked()
}

func (hold *roomHold) foldLocked() {
	folded := 0
	for folded < len(hold.since) && hold.since[folded] == hold.loaded+1 {
		hold.loaded++
		folded++
	}
	hold.since = slices.Delete(hold.since, 0, folded)
}

func (hold *roomHold) consumed(held heldUpdates) {
	if hold == nil {
		return
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	hold.since = slices.DeleteFunc(hold.since, func(version int64) bool {
		return slices.Contains(held.since, version)
	})
}

type heldUpdates struct {
	through int64
	since   []int64
}

func (hold *roomHold) snapshot() heldUpdates {
	if hold == nil {
		return heldUpdates{}
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	return heldUpdates{through: hold.loaded, since: slices.Clone(hold.since)}
}

type authorCapture struct {
	state    *roomState
	authors  map[string]model.Actor
	rAuthors []model.Actor
	inflight []*inflightCredit
	upload   *uploadHold
	latest   *model.Actor
	durable  *model.Actor
}

type uploadHold struct {
	held heldUpdates
	hold *roomHold
}

type creditBound struct {
	through    uint64
	stored     []*UpdateCredit
	storedHere map[*inflightCredit]struct{}
}

func (s *Service) readCreditBound(ctx context.Context, room string, through uint64, point roomPoint) creditBound {
	bound := creditBound{through: through}
	if point.cursor == nil {
		return bound
	}
	after := ledgerFrom(ctx).flushOf(room, point.cursor).storedThrough(point.seq, bound.add)
	_, classes, stored := s.measureUnstored(room, point.cursor, after, point.seq, s.beforeCaptureMeasure)
	for index, class := range classes {
		bound.add(class, stored[index].credit)
	}
	return bound
}

func (bound *creditBound) add(class *queuedClass, credit *UpdateCredit) {
	if credit != nil {
		bound.stored = append(bound.stored, credit)
	}
	if class.credit == nil {
		return
	}
	if bound.storedHere == nil {
		bound.storedHere = make(map[*inflightCredit]struct{})
	}
	bound.storedHere[class.credit.record] = struct{}{}
}

func (s *Service) capturePendingAuthors(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor, bound creditBound) (authorCapture, error) {
	owed, err := transactionPendingAuthors(ctx, tx, room)
	if err != nil {
		return authorCapture{}, err
	}
	durableLatest, err := transactionLastPerson(ctx, tx, room)
	if err != nil {
		return authorCapture{}, err
	}
	state := s.lockState(room)
	defer s.unlockState(room, state)
	return captureAuthors(state, owed, durableLatest, write, actor, bound), nil
}

var everyCredit = creditBound{through: math.MaxUint64}

func captureAuthors(state *roomState, owed map[string]model.Actor, durableLatest *model.Actor, write *liveWrite, actor *model.Actor, bound creditBound) authorCapture {
	capture := authorCapture{
		state:    state,
		authors:  make(map[string]model.Actor, len(owed)+1),
		rAuthors: make([]model.Actor, 0, len(owed)),
	}
	for _, author := range owed {
		mergeAuthor(capture.authors, author)
		capture.rAuthors = append(capture.rAuthors, author)
	}
	capture.inflight = state.takenCreditsLocked(bound)
	for _, record := range capture.inflight {
		mergeAuthors(capture.authors, record.authors)
	}
	if write != nil {
		mergeAuthors(capture.authors, write.credits)
	}
	if actor != nil {
		mergeAuthor(capture.authors, *actor)
	}
	capture.latest = latestEditSource(capture.inflight, write, durableLatest)
	capture.durable = durableLatest
	return capture
}

func latestEditSource(taken []*inflightCredit, write *liveWrite, durable *model.Actor) *model.Actor {
	sources := make([]editSource, 0, len(taken)+1)
	if write != nil && write.edited {
		sources = append(sources, editSource{sender: write.actor, creditsPerson: anyPerson(write.credits)})
	}
	for index := len(taken) - 1; index >= 0; index-- {
		sources = append(sources, editSource{sender: taken[index].lastActor, creditsPerson: anyPerson(taken[index].authors)})
	}
	for _, source := range sources {
		switch {
		case source.sender == nil && source.creditsPerson:
			return nil
		case source.sender == nil:
			continue
		case source.sender.Kind == "user":
			return cloneActor(source.sender)
		}
	}
	if durable != nil && durable.Kind == "user" {
		return cloneActor(durable)
	}
	return nil
}

type editSource struct {
	sender        *model.Actor
	creditsPerson bool
}

func anyPerson(authors map[string]model.Actor) bool {
	for _, author := range authors {
		if author.Kind == "user" {
			return true
		}
	}
	return false
}

func cloneActor(actor *model.Actor) *model.Actor {
	if actor == nil {
		return nil
	}
	return new(*actor)
}

func (capture authorCapture) withoutInflight(actor *model.Actor) authorCapture {
	authors := make(map[string]model.Actor, len(capture.rAuthors)+1)
	for _, author := range capture.rAuthors {
		mergeAuthor(authors, author)
	}
	if actor != nil {
		mergeAuthor(authors, *actor)
	}
	capture.authors, capture.inflight = authors, nil
	capture.latest = latestEditSource(nil, nil, capture.durable)
	return capture
}

func (capture authorCapture) roomAuthors() []model.Actor {
	authors := make(map[string]model.Actor, len(capture.rAuthors))
	for _, author := range capture.rAuthors {
		mergeAuthor(authors, author)
	}
	if len(capture.inflight) > 0 {
		capture.state.mu.Lock()
		for _, record := range capture.inflight {
			mergeAuthors(authors, record.authors)
		}
		capture.state.mu.Unlock()
	}
	return actorSlice(authors)
}

func (s *Service) pendingRoomAuthors(ctx context.Context, tx pgx.Tx, room string, write *liveWrite) ([]model.Actor, error) {
	authors, err := transactionPendingAuthors(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	if write != nil && !write.cold && write.state != nil {
		bound := s.readCreditBound(ctx, room, write.forkSeq, write.point)
		write.state.mu.Lock()
		for _, record := range write.state.takenCreditsLocked(bound) {
			mergeAuthors(authors, record.authors)
		}
		write.state.mu.Unlock()
	}
	return actorSlice(authors), nil
}

func uploadCapture(write *liveWrite) authorCapture {
	state := write.state
	state.mu.Lock()
	inflight := state.unconsumedInflightLocked(write.forkSeq)
	state.mu.Unlock()
	held := write.forkHold.snapshot()
	for _, version := range write.flushed.appended(nil) {
		held.since = append(held.since, int64(version))
	}
	return authorCapture{state: state, inflight: inflight, upload: &uploadHold{held: held, hold: write.forkHold}}
}

func (state *roomState) unconsumedInflightLocked(through uint64) []*inflightCredit {
	var records []*inflightCredit
	for seq, record := range state.inflight {
		if seq <= through && !record.consumed {
			records = append(records, record)
		}
	}
	return records
}

func (state *roomState) takenCreditsLocked(bound creditBound) []*inflightCredit {
	var taken []*inflightCredit
	for _, record := range state.unconsumedInflightLocked(bound.through) {
		if _, storedHere := bound.storedHere[record]; !storedHere {
			taken = append(taken, record)
		}
	}
	slices.SortFunc(taken, func(a, b *inflightCredit) int { return cmp.Compare(a.seq, b.seq) })
	for _, credit := range bound.stored {
		if !credit.record.consumed {
			taken = append(taken, credit.record)
		}
	}
	return taken
}

func (capture authorCapture) consumeLocked() {
	for _, record := range capture.inflight {
		record.consumed = true
	}
	if capture.upload != nil {
		capture.upload.hold.consumed(capture.upload.held)
	}
}

func deleteCapturedPendingAuthors(ctx context.Context, tx pgx.Tx, room string, capture authorCapture) error {
	if capture.upload != nil {
		return deleteHeldPendingAuthors(ctx, tx, room, capture.upload.held)
	}
	return deletePendingAuthors(ctx, tx, room, capture.rAuthors)
}

func recordLatestEditSource(ctx context.Context, tx pgx.Tx, room string, lastActor *model.Actor) error {
	person, setPerson := latestPersonOf(lastActor, false)
	return markSettlementPending(ctx, tx, []string{room}, lastActor, true, false, person, setPerson)
}

type owedUpdates struct {
	credited  bool
	lastActor *model.Actor
	person    *model.Actor
	setPerson bool
}

func (o *owedUpdates) fold(lastActor *model.Actor, authors map[string]model.Actor) {
	if len(authors) > 0 || lastActor != nil {
		o.credit(lastActor, anyPerson(authors))
	}
}

func (o *owedUpdates) credit(lastActor *model.Actor, creditsPerson bool) {
	o.credited, o.lastActor = true, lastActor
	if person, set := latestPersonOf(lastActor, creditsPerson); set {
		o.person, o.setPerson = person, true
	}
}

func updateOwedStatement(room string, owed owedUpdates) (writeStatement, error) {
	return settlementPendingStatement([]string{room}, owed.lastActor, owed.credited, true, owed.person, owed.setPerson)
}

func queueOwedUpdates(ctx context.Context, tx pgx.Tx, plan *appendPlan, room string, owed owedUpdates) error {
	return queueSettlementPending(ctx, tx, plan, []string{room}, owed.lastActor, owed.credited, true, owed.person, owed.setPerson)
}

func markSettlementPending(ctx context.Context, tx pgx.Tx, rooms []string, lastActor *model.Actor, setLastActor, updateMarkedAt bool, person *model.Actor, setPerson bool) error {
	var plan appendPlan
	if err := queueSettlementPending(ctx, tx, &plan, rooms, lastActor, setLastActor, updateMarkedAt, person, setPerson); err != nil {
		return err
	}
	return plan.send(ctx, tx)
}

func queueSettlementPending(ctx context.Context, tx pgx.Tx, plan *appendPlan, rooms []string, lastActor *model.Actor, setLastActor, updateMarkedAt bool, person *model.Actor, setPerson bool) error {
	statement, err := settlementPendingStatement(rooms, lastActor, setLastActor, updateMarkedAt, person, setPerson)
	if err != nil {
		return err
	}
	plan.add(statement)
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queuedOwedRows(rooms, lastActor, setLastActor, person, setPerson)
	}
	return nil
}

func latestPersonOf(sender *model.Actor, creditsPerson bool) (person *model.Actor, set bool) {
	switch {
	case sender != nil && sender.Kind == "user":
		return sender, true
	case sender == nil && creditsPerson:
		return nil, true
	default:
		return nil, false
	}
}

func settlementPendingStatement(rooms []string, lastActor *model.Actor, setLastActor, updateMarkedAt bool, person *model.Actor, setPerson bool) (writeStatement, error) {
	encoded, err := encodeActor(lastActor)
	if err != nil {
		return writeStatement{}, fmt.Errorf("encode the document's latest edit source: %w", err)
	}
	encodedPerson, err := encodeActor(person)
	if err != nil {
		return writeStatement{}, fmt.Errorf("encode the document's latest person sender: %w", err)
	}
	return writeStatement{
		sql: `
		insert into doc_settlements_pending (artifact_id, last_actor, last_person)
		select owed.id,
			case when $3 then $2::jsonb
				else (select kept.last_actor from doc_closed_edit_sources kept where kept.artifact_id = owed.id) end,
			$5::jsonb
		from unnest($1::uuid[]) as owed(id)
		on conflict (artifact_id) do update set
			last_actor = case when $3 then excluded.last_actor else doc_settlements_pending.last_actor end,
			marked_at = case when $4 then now() else doc_settlements_pending.marked_at end,
			last_person = case when $6 then excluded.last_person else doc_settlements_pending.last_person end
	`,
		args:      []any{rooms, encoded, setLastActor, updateMarkedAt, encodedPerson, setPerson},
		what:      "record the document's pending settlement",
		ownerRule: store.OwnerMaintainsDocumentWork,
	}, nil
}

type queuedOwedRow struct {
	sourceSet, personSet bool
	source, person       *model.Actor
}

func queuedOwedRowOf(ctx context.Context, tx pgx.Tx, room string) queuedOwedRow {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.owedRows[room]
	}
	return queuedOwedRow{}
}

func encodeActor(actor *model.Actor) (any, error) {
	if actor == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		return nil, err
	}
	return string(encoded), nil
}

func readLastPerson(ctx context.Context, q store.Queryer, room string) (*model.Actor, error) {
	var encoded []byte
	err := readWorkMarkers(ctx, q, func(markers store.Queryer) error {
		return markers.QueryRow(ctx, `
			select last_person from doc_settlements_pending where artifact_id = $1
		`, room).Scan(&encoded)
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && encoded == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the document's latest person sender: %w", err)
	}
	var actor model.Actor
	if err := json.Unmarshal(encoded, &actor); err != nil {
		return nil, fmt.Errorf("decode the document's latest person sender: %w", err)
	}
	return &actor, nil
}

func transactionLastPerson(ctx context.Context, tx pgx.Tx, room string) (*model.Actor, error) {
	if queued := queuedOwedRowOf(ctx, tx, room); queued.personSet {
		return queued.person, nil
	}
	return readLastPerson(ctx, tx, room)
}

func readOwedSettlement(ctx context.Context, q store.Queryer, room string) (owed bool, lastActor *model.Actor, err error) {
	var encoded []byte
	err = readWorkMarkers(ctx, q, func(markers store.Queryer) error {
		return markers.QueryRow(ctx, `
			select last_actor from doc_settlements_pending where artifact_id = $1
		`, room).Scan(&encoded)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("read the document's pending settlement: %w", err)
	}
	if encoded == nil {
		return true, nil, nil
	}
	var actor model.Actor
	if err := json.Unmarshal(encoded, &actor); err != nil {
		return false, nil, fmt.Errorf("decode the document's latest edit source: %w", err)
	}
	return true, &actor, nil
}

func readSettlementEditSource(ctx context.Context, tx pgx.Tx, room string) (recorded *model.Actor, kept bool, err error) {
	queued := queuedOwedRowOf(ctx, tx, room)
	source, err := encodeActor(queued.source)
	if err != nil {
		return nil, false, fmt.Errorf("encode the document's queued edit source: %w", err)
	}
	var encoded []byte
	err = readWorkMarkers(ctx, tx, func(markers store.Queryer) error {
		return markers.QueryRow(ctx, settlementEditSourceQuery, room, source, queued.sourceSet).Scan(&encoded, &kept)
	})
	if err != nil {
		return nil, false, fmt.Errorf("read the document's latest edit source: %w", err)
	}
	if encoded == nil {
		return nil, false, nil
	}
	var actor model.Actor
	if err := json.Unmarshal(encoded, &actor); err != nil {
		return nil, false, fmt.Errorf("decode the document's latest edit source: %w", err)
	}
	return &actor, kept, nil
}

const settlementEditSourceQuery = `
	select source.last_actor, coalesce(source.last_actor = kept.last_actor, false)
	from (select $1::uuid as id) document
		left join doc_settlements_pending p on p.artifact_id = document.id
		left join doc_closed_edit_sources kept on kept.artifact_id = document.id
		cross join lateral (select case
			when $3::boolean then $2::jsonb
			when p.artifact_id is not null then p.last_actor
			else kept.last_actor
		end as last_actor) source`

type settlementRowFacts struct {
	present   bool
	markedAt  time.Time
	lastActor string
}

func (facts settlementRowFacts) unchangedSince(snapshot settlementRowFacts) bool {
	return facts.present == snapshot.present && facts.markedAt.Equal(snapshot.markedAt) &&
		facts.lastActor == snapshot.lastActor
}

func readSettlementRowFacts(ctx context.Context, q store.Queryer, room string) (settlementRowFacts, error) {
	var (
		markedAt  time.Time
		lastActor []byte
	)
	err := readWorkMarkers(ctx, q, func(markers store.Queryer) error {
		return markers.QueryRow(ctx, `
			select marked_at, last_actor from doc_settlements_pending where artifact_id = $1
		`, room).Scan(&markedAt, &lastActor)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return settlementRowFacts{}, nil
	}
	if err != nil {
		return settlementRowFacts{}, fmt.Errorf("read the document's pending settlement: %w", err)
	}
	return settlementRowFacts{present: true, markedAt: markedAt, lastActor: string(lastActor)}, nil
}

func (s *Service) persistLastActor(ctx context.Context, room string, snapshot closeSnapshot) (bool, error) {
	if !snapshot.row.present {
		return false, nil
	}
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin the latest-edit-source transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return false, err
	}
	if !s.recordClosedAt(room, snapshot.creditSeq) {
		return false, nil
	}
	row, err := readSettlementRowFacts(ctx, tx, room)
	if err != nil {
		return false, err
	}
	if !row.unchangedSince(snapshot.row) {
		return false, nil
	}
	if err := markSettlementPending(ctx, tx, []string{room}, snapshot.lastActor, true, false, nil, false); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the document's latest edit source: %w", err)
	}
	return true, nil
}

func (s *Service) recordClosedAt(room string, creditSeq uint64) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	closedAt := state.closed && state.creditSeq.Load() == creditSeq
	s.unlockState(room, state)
	return closedAt
}
