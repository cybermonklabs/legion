// Package roomowner decides which server process may replace a document's stored history. The
// document's doc_room_state row names that process and a fence, which rises at each take, so the
// store refuses a write of a process that has lost the document.
package roomowner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrOwnedElsewhere says that the row names another process that is not known to be gone.
var ErrOwnedElsewhere = errors.New("roomowner: another process owns the document")

// ErrFenced says that the row no longer stands as the caller read or left it.
var ErrFenced = errors.New("roomowner: the document's ownership changed")

// Standing is the ownership of a document as one read of its row saw it. Owner is empty and Fence
// is 0 where the document has no row.
type Standing struct {
	Room  string
	Owner string
	Fence int64
}

// Claim is a Standing judged open to this process: it names no owner, this process or a gone one.
type Claim struct {
	standing Standing
}

// Owner is the process named by the ownership row that Judge read, or empty for an unowned document.
func (c Claim) Owner() string { return c.standing.Owner }

// Held is the ownership of a document that a Take gained or found. A Check decides whether it is
// current.
type Held struct {
	room    string
	process string
	fence   int64
	take    uint64
}

type ownership struct {
	Held
	takes    []uint64
	revision uint64
}

// Owners is the documents that one process owns.
type Owners struct {
	process string
	probe   func(context.Context, string) error
	mu      sync.Mutex
	held    map[string]ownership
	active  map[string]int
	takes   uint64
	closed  bool
}

// New returns the Owners of process, a UUID that no other run of a process has. probe asks whether
// another process still answers, and only roombus.ErrOwnerGone says that it does not.
func New(process string, probe func(context.Context, string) error) *Owners {
	return &Owners{process: process, probe: probe, held: make(map[string]ownership), active: make(map[string]int)}
}

// Read reads who owns room, and asks no process.
func Read(ctx context.Context, q store.Queryer, room string) (Standing, error) {
	standing := Standing{Room: room}
	err := q.QueryRow(ctx, `
		select coalesce(owner::text, ''), owner_fence from doc_room_state where artifact_id = $1
	`, room).Scan(&standing.Owner, &standing.Fence)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Standing{}, fmt.Errorf("read the document's owner: %w", err)
	}
	return standing, nil
}

// Owns reports whether this process took room and has not lost it since, as far as it knows. The
// row can name another process already, so only a Check decides a write.
func (o *Owners) Owns(room string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, owns := o.held[room]
	return owns
}

// Judge reads the row of room and judges whether this process may take it.
func (o *Owners) Judge(ctx context.Context, q store.Queryer, room string) (Claim, error) {
	standing, err := Read(ctx, q, room)
	if err != nil {
		return Claim{}, err
	}
	return o.judge(ctx, standing, o.probe)
}

// JudgeStanding judges a row that Read returned, as Judge does, so the caller can end the read's
// transaction before the judgement asks the owner.
func (o *Owners) JudgeStanding(ctx context.Context, standing Standing) (Claim, error) {
	return o.judge(ctx, standing, o.probe)
}

func (o *Owners) judge(ctx context.Context, standing Standing, probe func(context.Context, string) error) (Claim, error) {
	if standing.Owner != o.process {
		o.forget(standing.Room, standing.Fence)
	}
	if standing.Owner == "" || standing.Owner == o.process {
		return Claim{standing}, nil
	}
	err := probe(ctx, standing.Owner)
	switch {
	case errors.Is(err, roombus.ErrOwnerGone):
		return Claim{standing}, nil
	case err != nil:
		return Claim{}, fmt.Errorf("%w: %w", ErrOwnedElsewhere, err)
	default:
		return Claim{}, ErrOwnedElsewhere
	}
}

const takeStatement = `
	with taken as (
		update doc_room_state set owner = $4::uuid, owner_fence = owner_fence + 1
		where artifact_id = (
			select artifact_id from doc_room_state
			where artifact_id = $1 and coalesce(owner::text, '') = $2::text and owner_fence = $3::bigint
			for no key update skip locked
		)
		returning owner_fence
	), opened as (
		insert into doc_room_state (artifact_id, owner, owner_fence)
		select id, $4::uuid, 1 from artifacts
		where id = $1 and $2::text = '' and $3::bigint = 0
			and not exists (select 1 from doc_room_state where artifact_id = $1)
		on conflict do nothing
		returning owner_fence
	)
	select owner_fence from taken union all select owner_fence from opened
`

const giveUpLimit = 2 * time.Second

// Take makes this process the owner of the document that claim names, and raises the fence unless
// it owns the document already. ErrFenced says that the row has changed since the claim was judged,
// that another transaction has it locked, that a release is pending, or that ReleaseAll has begun.
// A take that ReleaseAll overtakes is given up here, on q, since ReleaseAll cannot see it. After any
// other error the document can be this process's, so it counts as held until a give-up settles it
// or ForgetTake gets the Held that came with the error. A give-up that finds no row forgets the
// take: a row that the take commits later names this process until a question gives it up
// (ReleaseIf) or another process finds this one gone.
func (o *Owners) Take(ctx context.Context, q store.Queryer, claim Claim) (Held, error) {
	standing := claim.standing
	o.mu.Lock()
	if o.closed || o.active[standing.Room] < 0 {
		o.mu.Unlock()
		return Held{}, ErrFenced
	}
	o.takes++
	take := o.takes
	o.active[standing.Room]++
	o.mu.Unlock()
	defer o.endRoomOperation(standing.Room)
	if standing.Owner == o.process {
		held := Held{room: standing.Room, process: o.process, fence: standing.Fence}
		if !o.record(held) {
			return Held{}, ErrFenced
		}
		if err := o.confirm(ctx, q, held); err != nil {
			return Held{}, err
		}
		return held, nil
	}
	held := Held{room: standing.Room, process: o.process, fence: standing.Fence + 1, take: take}
	err := q.QueryRow(ctx, takeStatement, standing.Room, standing.Owner, standing.Fence, o.process).Scan(&held.fence)
	if errors.Is(err, pgx.ErrNoRows) {
		return Held{}, ErrFenced
	}
	recorded := o.record(held)
	if err != nil {
		err = fmt.Errorf("take the document: %w", err)
	}
	if !recorded {
		if givenUp := giveUpOvertaken(ctx, q, held); givenUp != nil {
			return Held{}, errors.Join(err, givenUp)
		}
		if err == nil {
			err = ErrFenced
		}
	}
	return held, err
}

// TakeAgain takes the document of a claim that Take refused with ErrFenced, once this process is no
// longer giving the document up. The row must stand as judged, or show only a move of this process:
// it took the free document, or it gave the document up. After any other change, and where the
// give-up is still under way after giveUpLimit, TakeAgain answers ErrFenced. The caller first makes
// sure that this process still hears the others, and asks again afterwards whether one of them has
// the document open. One can have it open even so, since a process opens a document before it takes
// it. Once the history is replaced, the store takes an edit of that page only where the edit fits the
// new history, and the page is closed.
func (o *Owners) TakeAgain(ctx context.Context, q store.Queryer, claim Claim) (Held, error) {
	judged := claim.standing
	began := clock.Real().Now()
	if err := untilSettled(ctx, func() (bool, error) {
		if !o.releasing(judged.Room) {
			return true, nil
		}
		if clock.Real().Now().Sub(began) >= giveUpLimit {
			return false, ErrFenced
		}
		return false, nil
	}); err != nil {
		return Held{}, err
	}
	standing, err := Read(ctx, q, judged.Room)
	if err != nil {
		return Held{}, err
	}
	took := judged.Owner != o.process && standing.Owner == o.process && standing.Fence == judged.Fence+1
	gaveUp := judged.Owner == o.process && standing.Owner == "" && standing.Fence == judged.Fence
	if standing != judged && !took && !gaveUp {
		return Held{}, ErrFenced
	}
	return o.Take(ctx, q, Claim{standing})
}

func (o *Owners) releasing(room string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.active[room] < 0
}

// ForgetTake drops the ownership that the Take of held gained, once the transaction of that Take
// can no longer commit. Its rollback frees the fence, which another Take can then gain, so
// ForgetTake keeps the document as held until every recorded Take at that fence is forgotten, in
// any order. It also spares an ownership that the row gave this process before the Take.
func (o *Owners) ForgetTake(held Held) {
	o.mu.Lock()
	defer o.mu.Unlock()
	last := o.held[held.room]
	at := slices.Index(last.takes, held.take)
	if at < 0 {
		return
	}
	last.takes = slices.Delete(last.takes, at, at+1)
	if len(last.takes) == 0 {
		delete(o.held, held.room)
	} else {
		o.held[held.room] = last
	}
}

func giveUpOvertaken(ctx context.Context, q store.Queryer, held Held) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), giveUpLimit)
	defer cancel()
	if err := untilSettled(ctx, func() (bool, error) { return giveUp(ctx, q, held) }); err != nil {
		return fmt.Errorf("give up document %s, taken while this process gave up every document: %w", held.room, err)
	}
	return nil
}

// Check refuses with ErrFenced a transaction whose held is no longer current. The row stays locked
// until tx ends, so no process takes the document before then. Its caller holds the document's
// advisory lock and has written nothing: an append takes that lock before the row.
func (o *Owners) Check(ctx context.Context, tx pgx.Tx, held Held) error {
	return o.confirm(ctx, tx, held)
}

func (o *Owners) confirm(ctx context.Context, q store.Queryer, held Held) error {
	var stands bool
	err := q.QueryRow(ctx, `
		select owner is not distinct from $2::uuid and owner_fence = $3
		from doc_room_state where artifact_id = $1
		for no key update
	`, held.room, held.process, held.fence).Scan(&stands)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check the document's owner: %w", err)
	}
	if !stands {
		o.forget(held.room, held.fence)
		return ErrFenced
	}
	return nil
}

// Keep takes each document of resident that is free, and gives up each document of this process
// that is neither in resident nor busy. It probes an owner once, whatever number of documents it
// owns, and goes on past a document that fails. A document whose row is locked waits for the next
// Keep.
func (o *Owners) Keep(ctx context.Context, q store.Queryer, resident []Standing, busy func(room string) bool) (taken []string, err error) {
	answers := make(map[string]error)
	probe := func(ctx context.Context, process string) error {
		answer, asked := answers[process]
		if !asked {
			answer = o.probe(ctx, process)
			answers[process] = answer
		}
		return answer
	}
	open := make(map[string]bool, len(resident))
	var failures []error
	for _, standing := range resident {
		open[standing.Room] = true
		if ctx.Err() != nil {
			return taken, errors.Join(append(failures, ctx.Err())...)
		}
		claim, err := o.judge(ctx, standing, probe)
		if err != nil {
			continue
		}
		if standing.Owner == o.process {
			o.record(Held{room: standing.Room, process: o.process, fence: standing.Fence})
			continue
		}
		if _, err := o.Take(ctx, q, claim); err == nil {
			taken = append(taken, standing.Room)
		} else if !errors.Is(err, ErrFenced) {
			failures = append(failures, fmt.Errorf("document %s: %w", standing.Room, err))
		}
	}
	err = o.release(ctx, q, func(room string) bool { return !open[room] && !busy(room) })
	return taken, errors.Join(append(failures, err)...)
}

const releaseStatement = `
	with standing as (
		select artifact_id, owner is not distinct from $2::uuid and owner_fence = $3 as ours
		from doc_room_state where artifact_id = $1
		for no key update skip locked
	), given as (
		update doc_room_state state set owner = null
		from standing where state.artifact_id = standing.artifact_id and standing.ours
	)
	select exists (select 1 from standing) or not exists (select 1 from doc_room_state where artifact_id = $1)
`

const lockedRowRetryDelay = 25 * time.Millisecond

func giveUp(ctx context.Context, q store.Queryer, held Held) (settled bool, err error) {
	err = q.QueryRow(ctx, releaseStatement, held.room, held.process, held.fence).Scan(&settled)
	return settled, err
}

func untilSettled(ctx context.Context, attempt func() (settled bool, err error)) error {
	for {
		if settled, err := attempt(); err != nil || settled {
			return err
		}
		if err := clock.Real().Sleep(ctx, lockedRowRetryDelay); err != nil {
			return err
		}
	}
}

// Release gives up room, if this process owns it, and spares an ownership that this process took
// after Release began. It passes over a row that another transaction has locked or a Take whose
// answer is pending, answers nil then too, and leaves the document to the next Keep.
func (o *Owners) Release(ctx context.Context, q store.Queryer, room string) error {
	o.mu.Lock()
	held, owns := o.held[room]
	o.mu.Unlock()
	if !owns {
		return nil
	}
	return o.releaseHeld(ctx, q, held.Held, held.revision)
}

// ReleaseIf gives up only the ownership of this process that fence names in the row, also one it has
// no record of: a take that runs after its give-up stands until the next question. A take after a
// rollback can reuse the fence, so ReleaseIf still counts the document as held where another take at
// that fence was recorded meanwhile.
func (o *Owners) ReleaseIf(ctx context.Context, q store.Queryer, room string, fence int64) error {
	if fence <= 0 {
		return nil
	}
	o.mu.Lock()
	revision := o.held[room].revision
	o.mu.Unlock()
	return o.releaseHeld(ctx, q, Held{room: room, process: o.process, fence: fence}, revision)
}

func (o *Owners) releaseHeld(ctx context.Context, q store.Queryer, held Held, revision uint64) error {
	o.mu.Lock()
	if o.active[held.room] != 0 || o.held[held.room].revision != revision {
		o.mu.Unlock()
		return nil
	}
	o.active[held.room] = -1
	o.mu.Unlock()
	defer o.endRoomOperation(held.room)
	settled, err := giveUp(ctx, q, held)
	if err != nil {
		return fmt.Errorf("give up document %s: %w", held.room, err)
	}
	if settled {
		o.forgetHeld(held)
	}
	return nil
}

// ReleaseAll gives up every document of this process, retrying locked rows until ctx ends. From its
// first call on, this Owners takes no document. An error names the documents whose release is
// unconfirmed. With none it sends nothing.
func (o *Owners) ReleaseAll(ctx context.Context, q store.Queryer) error {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	var remaining []string
	err := untilSettled(ctx, func() (bool, error) {
		err := o.release(ctx, q, func(string) bool { return true })
		o.mu.Lock()
		remaining = slices.Sorted(maps.Keys(o.held))
		o.mu.Unlock()
		return len(remaining) == 0, err
	})
	if err != nil && len(remaining) > 0 {
		return fmt.Errorf("document ownership release unconfirmed for %s: %w", strings.Join(remaining, ", "), err)
	}
	return err
}

func (o *Owners) release(ctx context.Context, q store.Queryer, unused func(room string) bool) error {
	o.mu.Lock()
	rooms := maps.Clone(o.held)
	o.mu.Unlock()
	var failures []error
	for room, held := range rooms {
		if !unused(room) {
			continue
		}
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if err := o.releaseHeld(ctx, q, held.Held, held.revision); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (o *Owners) record(held Held) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.active[held.room] < 0 {
		return false
	}
	last, owns := o.held[held.room]
	o.takes++
	switch {
	case !owns || held.fence > last.fence:
		last = ownership{Held: held}
		if held.take != 0 {
			last.takes = []uint64{held.take}
		}
	case held.fence == last.fence && held.take != 0:
		last.takes = append(last.takes, held.take)
	}
	last.revision = o.takes
	o.held[held.room] = last
	return true
}

func (o *Owners) forget(room string, fence int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if held, owns := o.held[room]; owns && held.fence <= fence {
		delete(o.held, room)
	}
}

func (o *Owners) forgetHeld(held Held) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.held[held.room].fence == held.fence {
		delete(o.held, held.room)
	}
}

func (o *Owners) endRoomOperation(room string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.active[room] > 1 {
		o.active[room]--
	} else {
		delete(o.active, room)
	}
}
