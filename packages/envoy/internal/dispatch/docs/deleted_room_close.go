package docs

import (
	"slices"
	"sync"
	"time"
)

const roomCloseRetry = time.Minute

// roomCloses are the rooms of removed documents whose close failed, each with the time of its next
// try.
type roomCloses struct {
	mu   sync.Mutex
	owed map[string]time.Time
}

func (c *roomCloses) tried(room string, err error, next time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		delete(c.owed, room)
		return
	}
	if c.owed == nil {
		c.owed = map[string]time.Time{}
	}
	c.owed[room] = next
}

func (c *roomCloses) due(now time.Time) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var rooms []string
	for room, next := range c.owed {
		if !next.After(now) {
			rooms = append(rooms, room)
		}
	}
	slices.Sort(rooms)
	return rooms
}

// wakeIn answers zero where no room is owed.
func (c *roomCloses) wakeIn(now time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var wait time.Duration
	for _, next := range c.owed {
		if in := max(next.Sub(now), time.Nanosecond); wait == 0 || in < wait {
			wait = in
		}
	}
	return wait
}

func (s *Service) closeDeletedRoomSockets(room string) {
	instance := s.liveInstance(room)
	if instance == nil {
		return
	}
	instance.closeSocketsForDelete(s.safeDeleteHooks.EarlierPageClosedWith4410())
	s.awaitClosedSockets(room, instance)
}

func (instance *roomInstance) closeSocketsForDelete(earlier4410 bool) {
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
	for admission := range instance.delivery.sockets {
		instance.closeSocketLocked(admission)
	}
}

func (instance *roomInstance) failDeliveryForDelete(cause error, earlier4410 bool) {
	if instance == nil {
		return
	}
	instance.unstoredMu.Lock()
	defer instance.unstoredMu.Unlock()
	instance.failDeliveryLocked(cause)
	instance.delivery.deleted, instance.delivery.deletedEarlier4410 = true, earlier4410
}

func deletedRoomClose(admission *schemaAdmission, earlier4410 bool) deleteClose {
	return earlierPageClose(admission.earlierPage, earlier4410, "the document was deleted")
}
