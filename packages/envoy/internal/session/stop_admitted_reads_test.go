package session

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An admitted stop reads the registration as the stream's leader lists it. A key the leader lists
// and cannot read, the answer of a leader that cannot open the block holding the message, is no
// absent registration: the stop answers bus.ErrUnreadableSubject, deletes nothing and leaves the
// registration in place. Control: a read that takes "no message found" for gone answers deleted.
func TestAnAdmittedStopTakesNoListedKeyItCannotReadForGone(t *testing.T) {
	t.Parallel()
	const key = "ses_stop_unreadable"
	url := testnats.URL(t)
	direct := setupSessionBus(t, url)
	unread := bustest.StartUnreadableKeys(t, url, bus.SessionBucket)
	r := openBindingRegistry(t, setupSessionBus(t, unread.URL()))
	if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.SessionBucket, key), -1)

	outcome, err := r.StopWithinAdmitted(testwait.Context(t), key, DeleteConditions{}, func(SessionEntry) bool { return true }, nil)
	if outcome == EntryDeleted || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("StopWithinAdmitted(%s) with its newest message listed and unreadable = %s, %v; want no delete and %v", key, outcome, err, bus.ErrUnreadableSubject)
	}
	kv, err := direct.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	if _, err := kv.Get(key); err != nil {
		t.Fatalf("%s after the stop: %v; want its registration standing", key, err)
	}
}

// A stopper's first read takes the registration as the stream's leader lists it, as the stop's later
// reads do: a key that the leader lists and cannot read answers bus.ErrUnreadableSubject, not a
// missing registration. A key that was never written answers none. Control: StoredByWriter, the read
// the first read used before, answers no registration and no error for the same unreadable key.
func TestAStoppersFirstReadTakesNoListedKeyItCannotReadForMissing(t *testing.T) {
	t.Parallel()
	const key, none = "ses_first_read_unreadable", "ses_first_read_none"
	url := testnats.URL(t)
	unread := bustest.StartUnreadableKeys(t, url, bus.SessionBucket)
	r := openBindingRegistry(t, setupSessionBus(t, unread.URL()))
	if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	if entry, found, err := r.StoredListedByWriter(testwait.Context(t), key); err != nil || !found || entry.MachineID != "edge-a" {
		t.Fatalf("precondition: StoredListedByWriter(%s) = %+v, %t, %v; want its registration on edge-a", key, entry, found, err)
	}
	unread.Fail(bustest.LastRead, testnats.KVSubject(bus.SessionBucket, key), -1)

	if _, found, err := r.StoredListedByWriter(testwait.Context(t), key); found || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("StoredListedByWriter(%s) with its newest message listed and unreadable = %t, %v; want no registration and %v", key, found, err, bus.ErrUnreadableSubject)
	}
	if _, found, err := r.StoredByWriter(testwait.Context(t), key); found || err != nil {
		t.Errorf("control: StoredByWriter(%s) with its newest message listed and unreadable = %t, %v; want no registration and no error, the answer the first read must not take", key, found, err)
	}
	if _, found, err := r.StoredListedByWriter(testwait.Context(t), none); found || err != nil {
		t.Errorf("StoredListedByWriter(%s), a key never written = %t, %v; want no registration and no error", none, found, err)
	}
}

// A delete that the bus answered before it ran deleted nothing. The stop answers ErrStopDeadline
// for it only where the request's deadline ended. Under a live deadline it answers the bus's own
// error, such as a connection lost before the delete started. Control: ErrStopDeadline for every
// unsent delete fails the live row.
func TestAnUnsentDeleteNamesTheDeadlineOnlyWhereItEnded(t *testing.T) {
	t.Parallel()
	lost := errors.New("the connection was lost before the delete was sent")
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := unsentDelete(context.Background(), "ses_unsent", 7, lost); !errors.Is(err, lost) || errors.Is(err, ErrStopDeadline) {
		t.Fatalf("unsentDelete under a live deadline = %v; want the bus's error %q and not %v", err, lost, ErrStopDeadline)
	}
	if err := unsentDelete(ended, "ses_unsent", 7, context.Canceled); !errors.Is(err, ErrStopDeadline) {
		t.Fatalf("unsentDelete after the deadline ended = %v; want %v", err, ErrStopDeadline)
	}
}
