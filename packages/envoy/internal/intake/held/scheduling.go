package held

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
)

// WaitingRecord is a scheduler diagnostic, not a partial durable Record. The
// key is recoverable without retaining arbitrary sender IDs or record bodies.
type WaitingRecord struct {
	Key     string
	NextTry time.Time
}

func (s *Store) beginOwner() (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != 0 {
		return 0, errors.New("intake held: the store already has a scheduling owner")
	}
	s.serial++
	s.owner = s.serial
	return s.owner, nil
}
func sameClaim(a, b claim) bool { return a.owner == b.owner && a.serial == b.serial && a.id == b.id }
func (s *Store) releaseClaim(c claim) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.claims[c.id.route-1] {
		current := &s.claims[c.id.route-1][i]
		if !sameClaim(*current, c) {
			continue
		}
		*current = claim{}
		if h, live := s.index.find(c.id); live {
			e := s.index.entry(h)
			e.state = queued
			if e.position == 0 {
				s.index.push(h)
			}
		}
		break
	}
}
func (s *Store) endOwner(owner uint64) {
	// Workers have joined before this runs. No new owner can overlap these
	// releases, and no old result can release a later owner's claim.
	for lane := range s.claims {
		for slot := range s.claims[lane] {
			s.mu.Lock()
			c := s.claims[lane][slot]
			s.mu.Unlock()
			if c.owner == owner {
				s.releaseClaim(c)
			}
		}
	}
	s.mu.Lock()
	if s.owner == owner {
		s.owner = 0
	}
	s.mu.Unlock()
}

func (s *Store) claimNext(owner uint64, route uint8, now time.Time) (claim, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.index.heaps[route-1]
	if s.owner != owner || len(q) == 0 || exact(now).before(s.index.entry(q[0]).due) {
		return claim{}, false
	}
	for i := range s.claims[route-1] {
		if s.claims[route-1][i].owner != 0 {
			continue
		}
		e := s.index.entry(q[0])
		s.serial++
		c := claim{id: e.id, due: e.due, owner: owner, serial: s.serial, state: claimed}
		s.index.removeHeap(route-1, 0)
		e.state = claimed
		s.claims[route-1][i] = c
		return c, true
	}
	return claim{}, false
}

// prepare rereads from the KV leader for every attempt. The route's single
// dispatcher validates and logs actual starts in due order, independently of
// admission readiness and of the parallel publication workers.
func (s *Store) prepare(ctx context.Context, c claim, clk clock.Clock) (storedRecord, bool, error) {
	s.mu.Lock()
	epoch := s.epoch[c.id.shard()]
	var revision uint64
	if h, live := s.index.find(c.id); live {
		revision = s.index.entry(h).revision
	}
	s.mu.Unlock()
	r, err := s.read(ctx, c.id.key())
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return storedRecord{}, false, err
	}
	if ctx.Err() != nil {
		return storedRecord{}, false, ctx.Err()
	}
	// Check the clock after the read, but outside mu. A newly postponed
	// record may already have become due during the read and needs no
	// redundant reread. Clock implementations may hold their own locks.
	now := clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != c.owner {
		return storedRecord{}, false, nil
	}
	if epoch != s.epoch[c.id.shard()] || epoch%2 != 0 {
		return storedRecord{}, false, nil
	}
	if errors.Is(err, nats.ErrKeyNotFound) {
		// A refresh may have indexed a successor while this read waited,
		// without advancing the local mutation epoch.
		if h, live := s.index.find(c.id); live && s.index.entry(h).revision > revision {
			return storedRecord{}, false, nil
		}
		s.index.erase(c.id)
		// Advance the even shard epoch on every accepted absence so a paused
		// read that began before this tombstone cannot reinsert a deleted record.
		s.epoch[c.id.shard()] += 2
		return storedRecord{}, false, nil
	}
	if h, live := s.index.find(c.id); live && s.index.entry(h).revision > r.revision {
		return storedRecord{}, false, nil
	}
	s.index.put(s.entry(r))
	if r.NextTry.After(now) {
		return storedRecord{}, false, nil
	}
	// A local write or incremental refresh may have discovered an older due
	// key while the read was in flight. It must start first.
	q := s.index.heaps[c.id.route-1]
	h, _ := s.index.find(c.id)
	if len(q) != 0 && s.index.less(q[0], h) {
		return storedRecord{}, false, nil
	}
	// Claimed records are absent from the due heap. An older worker can
	// still be awaiting admission or its leader reply; it is not started.
	// Requeue a younger read just as for an older queued key above, releasing
	// its admission slot rather than waiting while starving that older claim.
	due := exact(r.NextTry)
	for i := range s.claims[c.id.route-1] {
		current := &s.claims[c.id.route-1][i]
		if current.owner == c.owner && current.state == claimed && !sameClaim(*current, c) &&
			(current.due.before(due) || current.due == due && current.id.less(c.id)) {
			return storedRecord{}, false, nil
		}
	}
	for i := range s.claims[c.id.route-1] {
		current := &s.claims[c.id.route-1][i]
		if sameClaim(*current, c) {
			current.state = started
			current.due = exact(r.NextTry)
			s.index.entry(h).state = started
			return r, true, nil
		}
	}
	return storedRecord{}, false, nil
}

// Include claimed leader reads that have not reached publication, even if a
// failed scan discarded their slots. Only running publications disappear from
// waiting/lag. Zero is a valid oldest time, not a sentinel.
func (s *Store) oldestLocked(owner uint64, route uint8, now time.Time) (exactTime, bool) {
	if owner == 0 || s.owner != owner {
		return exactTime{}, false
	}
	var oldest exactTime
	found := false
	q := s.index.heaps[route-1]
	if len(q) != 0 {
		oldest, found = s.index.entry(q[0]).due, true
	}
	for _, c := range s.claims[route-1] {
		if c.owner == owner && c.state == claimed && (!found || c.due.before(oldest)) {
			oldest, found = c.due, true
		}
	}
	return oldest, found && !exact(now).before(oldest)
}
func (s *Store) oldest(owner uint64, route uint8, now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	due, found := s.oldestLocked(owner, route, now)
	if !found {
		return time.Time{}, false
	}
	return due.time(), true
}
func (s *Store) waiting(owner uint64, route uint8, now time.Time) []WaitingRecord {
	s.mu.Lock()
	if owner == 0 || s.owner != owner {
		s.mu.Unlock()
		return nil
	}
	var waiting []WaitingRecord
	cutoff := exact(now)
	for _, h := range s.index.heaps[route-1] {
		e := s.index.entry(h)
		if !cutoff.before(e.due) {
			waiting = append(waiting, WaitingRecord{Key: e.id.key(), NextTry: e.due.time()})
		}
	}
	for _, c := range s.claims[route-1] {
		if c.owner == owner && c.state == claimed && !cutoff.before(c.due) {
			waiting = append(waiting, WaitingRecord{Key: c.id.key(), NextTry: c.due.time()})
		}
	}
	s.mu.Unlock()
	sort.Slice(waiting, func(i, j int) bool {
		if !waiting[i].NextTry.Equal(waiting[j].NextTry) {
			return waiting[i].NextTry.Before(waiting[j].NextTry)
		}
		return waiting[i].Key < waiting[j].Key
	})
	return waiting
}
func (s *Store) waitingCount(owner uint64, route uint8, now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner == 0 || s.owner != owner {
		return 0
	}
	n := 0
	cutoff := exact(now)
	for _, h := range s.index.heaps[route-1] {
		if !cutoff.before(s.index.entry(h).due) {
			n++
		}
	}
	for _, c := range s.claims[route-1] {
		if c.owner == owner && c.state == claimed && !cutoff.before(c.due) {
			n++
		}
	}
	return n
}
