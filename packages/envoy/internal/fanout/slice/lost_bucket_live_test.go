//go:build natslive && unix

package slice

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAFirstRowAfterALostBucketKeepsTheUnreadCopiesInTheChain(t *testing.T) {
	rig := newRig(t)
	rig.begun()
	session := rig.name(0)
	var unread uint64
	for _, id := range []string{"ab", "cd"} {
		unread = rig.storedCopy(session, unread, rig.mail(session, "before its first list "+id), strings.Repeat(id, 32))
	}
	list := rig.list(session)
	first := rig.runner(rig.take("first"), nil)
	first.begin()
	rig.passed(list)
	first.stop()
	if err := rig.raw.PurgeStream("KV_"+native.FanoutBucket, nats.Context(rig.ctx)); err != nil {
		t.Fatal(err)
	}

	second := rig.runner(rig.take("second"), rig.copiesEndAtOnce)
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	second.holds.beforeMail = func(uint64) { <-release }
	second.begin()
	row := testwait.Until(t, "the first row after the loss", func() (native.FanoutRow, bool) {
		row, _ := rig.row(session)
		return row, row.List != nil
	})
	told := testwait.Until(t, "the gap for the place that the loss took", func() (storedCopy, bool) {
		copies := rig.copies(session)
		return copies[len(copies)-1], copies[len(copies)-1].header.Kind == native.SessionLiveGap
	})
	if told.header.MailboxBefore != unread || row.Copy != unread && row.Copy != told.seq {
		t.Errorf("the first row after the loss names copy %d, and the gap %d names copy %d before it, want the newest unread copy %d", row.Copy, told.seq, told.header.MailboxBefore, unread)
	}
	if gap := rig.gapAt(told.seq); gap.Reason != native.FanoutGapStoodStill || gap.Since > uint64(time.Now().Add(-look.Kept).UnixMilli()) {
		t.Errorf("after the loss of the bucket the session has the gap %+v, want a stood_still that reaches back over all that a store keeps", gap)
	}
	rig.endMailboxes()
	next := rig.mail(session, "after the unread copies ended")
	rig.passed(next)
	copies := rig.copies(session)
	if len(copies) != 1 || copies[0].header.LogSeq != next || copies[0].header.MailboxBefore != told.seq {
		t.Fatalf("the next copy is %+v, want one of message %d that names the ended gap %d as the one before it", copies, next, told.seq)
	}
}
