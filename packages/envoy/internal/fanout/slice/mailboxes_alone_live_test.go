//go:build natslive && unix

package slice

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestNewMailboxesAloneCompareEachNumberByItself(t *testing.T) {
	type named struct {
		rig              *rig
		kept, lost, took uint64
		at               time.Time
	}
	copied := func(n named) { n.rig.namedAs(n.rig.name(0), n.lost, n.at) }
	for _, c := range []struct {
		name  string
		names func(named)
	}{
		{"a_place_below_a_copy_of_the_message_that_took_its_number", func(n named) {
			n.rig.namedAs(n.rig.foreign(), n.took, n.rig.storedAt(bus.Stream, n.took))
		}},
		{"a_place_below_a_copy_of_a_later_message", func(n named) {
			later := n.rig.mail(n.rig.foreign(), "one more")
			n.rig.namedAs(n.rig.foreign(), later, n.rig.storedAt(bus.Stream, later))
		}},
		{"a_copy_below_a_gap", func(n named) {
			copied(n)
			n.rig.storedGap(n.rig.foreign(), 0, native.FanoutGap{Reason: native.FanoutGapStoodStill, LastLostLogSeq: n.kept, Since: 1})
		}},
		{"a_copy_below_a_word", func(n named) {
			copied(n)
			n.rig.storedKind(native.SessionMailCopyKindProjectRemoved, n.rig.foreign(), 0, n.kept, fmt.Sprintf("%064x", 7))
		}},
		{"a_copy_below_one_of_an_earlier_message", func(n named) {
			copied(n)
			n.rig.namedAs(n.rig.foreign(), n.kept, n.rig.storedAt(bus.Stream, n.kept))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			rig.servedOnce(1)
			n := named{rig: rig, kept: rig.mail(rig.foreign(), "kept")}
			place := rig.placeAt(n.kept)
			snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			n.lost = rig.mail(rig.foreign(), "the lost one")
			n.at = rig.storedAt(bus.Stream, n.lost)
			if strings.HasPrefix(c.name, "a_place") {
				place = rig.placeAt(n.lost)
			}
			rig.putPlace(place)
			rig.loseSince(bus.Stream, snap)
			testwait.Until(t, "another message to take the lost one's number in a later millisecond", func() (uint64, bool) {
				return 0, time.Since(n.at) > 2*time.Millisecond
			})
			n.took = rig.mail(rig.foreign(), "takes the lost number")
			c.names(n)
			rig.recovered(native.MailboxStream, rig.lastOf(native.MailboxStream))
			taken := rig.taking("new")
			if note, _ := rig.notedBefore(func() bool { return len(taken) > 0 }); note.Store != rig.logID || note.Seq != n.lost || note.StoredAt != millis(n.at.UnixNano()) {
				t.Fatalf("message %d took the number of the lost message %d of %v, and the new owner leaves the note %+v", n.took, n.lost, n.at, note)
			}
		})
	}
}
