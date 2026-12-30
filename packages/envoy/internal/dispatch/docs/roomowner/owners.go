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

// Held is the ownership of a document that a Take confirmed. A Check decides whether it is current.
type Held struct {
	room    string
	process string
	fence   int64
}

// Owners is the documents that one process owns.
type Owners struct {
	process string
	probe   func(context.Context, string) error
	mu      sync.Mutex
	held    map[string]int64
	closed  bool
}

// New returns the Owners of process, a UUID that no other run of a process has. probe asks whether
// another process still answers, and only roombus.ErrOwnerGone says that it does not.
func New(process string, probe func(context.Context, string) error) *Owners {
	return &Owners{process: process, probe: probe, held: make(map[string]int64)}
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

const overtakenGiveUpLimit = 2 * time.Second

// Take makes this process the owner of the document that claim names, and raises the fence unless
// it owns the document already. It takes back a document that this process gave up after the claim
// was judged, if nobody took it since. ErrFenced says that the row has changed otherwise, that
// another transaction has it locked, or that ReleaseAll has begun. A take that ReleaseAll
// overtakes is given up here, on q, since ReleaseAll cannot see it. After any other error the
// document can be this process's, so it counts as held until a give-up settles it.
func (o *Owners) Take(ctx context.Context, q store.Queryer, claim Claim) (Held, error) {
	o.mu.Lock()
	closed := o.closed
	o.mu.Unlock()
	if closed {
		return Held{}, ErrFenced
	}
	standing := claim.standing
	if standing.Owner == o.process {
		held := Held{room: standing.Room, process: o.process, fence: standing.Fence}
		if !o.record(held.room, held.fence) {
			return Held{}, ErrFenced
		}
		err := o.confirm(ctx, q, held)
		if err == nil {
			return held, nil
		}
		if !errors.Is(err, ErrFenced) {
			return Held{}, err
		}
		standing.Owner = ""
	}
	held := Held{room: standing.Room, process: o.process, fence: standing.Fence + 1}
	err := q.QueryRow(ctx, takeStatement, standing.Room, standing.Owner, standing.Fence, o.process).Scan(&held.fence)
	if errors.Is(err, pgx.ErrNoRows) {
		return Held{}, ErrFenced
	}
	recorded := o.record(held.room, held.fence)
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
	if err != nil {
		return Held{}, err
	}
	return held, nil
}

func giveUpOvertaken(ctx context.Context, q store.Queryer, held Held) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), overtakenGiveUpLimit)
	defer cancel()
	for {
		var settled bool
		err := q.QueryRow(ctx, releaseStatement, held.room, held.process, held.fence).Scan(&settled)
		if err == nil && settled {
			return nil
		}
		if err == nil {
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-timer.C:
				continue
			case <-ctx.Done():
				timer.Stop()
				err = ctx.Err()
			}
		}
		return fmt.Errorf("give up document %s, taken while this process gave up every document: %w", held.room, err)
	}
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
			o.record(standing.Room, standing.Fence)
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
	select exists (select 1 from standing) or not exists (select 1 from artifacts where id = $1)
`

// Release gives up room, if this process owns it, and spares an ownership that this process took
// after Release began. It passes over a row that another transaction has locked, answers nil then
// too, and leaves the document to the next Keep.
func (o *Owners) Release(ctx context.Context, q store.Queryer, room string) error {
	o.mu.Lock()
	fence, owns := o.held[room]
	o.mu.Unlock()
	if !owns {
		return nil
	}
	return o.ReleaseIf(ctx, q, room, fence)
}

// ReleaseIf gives up only the ownership named by fence, if this process still holds it.
func (o *Owners) ReleaseIf(ctx context.Context, q store.Queryer, room string, fence int64) error {
	o.mu.Lock()
	held, owns := o.held[room]
	o.mu.Unlock()
	if !owns || fence <= 0 || held != fence {
		return nil
	}
	var settled bool
	if err := q.QueryRow(ctx, releaseStatement, room, o.process, fence).Scan(&settled); err != nil {
		return fmt.Errorf("give up document %s: %w", room, err)
	}
	if settled {
		o.forget(room, fence)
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
	for {
		err := o.release(ctx, q, func(string) bool { return true })
		o.mu.Lock()
		remaining := slices.Sorted(maps.Keys(o.held))
		o.mu.Unlock()
		if len(remaining) == 0 {
			return err
		}
		if err == nil {
			timer := time.NewTimer(25 * time.Millisecond)
			select {
			case <-timer.C:
				continue
			case <-ctx.Done():
				timer.Stop()
				err = ctx.Err()
			}
		}
		return fmt.Errorf("document ownership release unconfirmed for %s: %w", strings.Join(remaining, ", "), err)
	}
}

func (o *Owners) release(ctx context.Context, q store.Queryer, unused func(room string) bool) error {
	o.mu.Lock()
	rooms := slices.Collect(maps.Keys(o.held))
	o.mu.Unlock()
	var failures []error
	for _, room := range rooms {
		if !unused(room) {
			continue
		}
		if ctx.Err() != nil {
			return errors.Join(append(failures, ctx.Err())...)
		}
		if err := o.Release(ctx, q, room); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (o *Owners) record(room string, fence int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return false
	}
	o.held[room] = max(o.held[room], fence)
	return true
}

func (o *Owners) forget(room string, fence int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if held, owns := o.held[room]; owns && held <= fence {
		delete(o.held, room)
	}
}
