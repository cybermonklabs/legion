//go:build natslive && unix

package slice

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestZZProbeRemoved(t *testing.T) {
	rig := newRig(t)
	rig.servedOnce(2)
	session := rig.name(0)
	served := rig.copies(session)[0]
	below := rig.storedCopy(session, served.seq, served.header.LogSeq, messageID)
	rig.storedCopy(session, below, served.header.LogSeq, messageID)
	rig.drop(native.MailboxStream, below)
	for range 4 {
		held, err := bus.HoldsSequence(rig.ctx, bus.JetStreamAPI{Requests: rig.conn}, native.MailboxStream, below)
		info, infoErr := rig.raw.StreamInfo(native.MailboxStream, &nats.StreamInfoRequest{DeletedDetails: true})
		_, getErr := rig.raw.GetMsg(native.MailboxStream, below)
		t.Logf("PROBE below %d held %t %v; state %+v %v; get %v", below, held, err, info.State, infoErr, getErr)
		time.Sleep(300 * time.Millisecond)
	}
	e, err := newEntries(rig.js, rig.slice)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.at(rig.ctx, below)
	t.Logf("PROBE at %v stands %v missing %v", err, e.stands, e.missing)
}
