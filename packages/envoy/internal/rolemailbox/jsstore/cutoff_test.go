package jsstore_test

import (
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func writeCutoff(t *testing.T, js nats.JetStreamContext, n topology.RoleMailStream, group contracts.CutoffGroup, message uint64, value []byte) {
	t.Helper()
	all := contracts.RoleMailboxCutoffFilter(uint64(n), group, uint64(n))
	var last uint64
	stands, err := js.GetLastMsg(n.Name(), all)
	switch {
	case err == nil:
		last = stands.Sequence
	case !errors.Is(err, nats.ErrMsgNotFound):
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: contracts.RoleMailboxCutoffSubject(uint64(n), group, uint64(n), message), Data: value, Header: nats.Header{
		nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(last, 10)}, jetstream.ExpectedLastSubjSeqSubjHeader: {all},
	}}
	if _, err := js.PublishMsg(msg); err != nil {
		t.Fatalf("write cutoff %d of %s into %s: %v", message, group, n.Name(), err)
	}
}

// A value that no mover wrote counts as no cutoff, and a put rests on it all the same. An answer of the server that
// somebody has stored over a cutoff carries no condition, whatever its text says. Once it lies there, or the cutoffs are
// lost, a put that rests on the cutoff from before is refused, and the next one rests on what is there now.
func TestACutoffThatNobodyWroteAndOneThatIsLost(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := connect(t, url)
	js := jetStream(t, conn)
	testnats.CreateStreamOn(t, conn, streamConfig(ofAB, 1))
	store := jsstore.New(conn)
	put := func(id string, read rolemailbox.Cutoff) error {
		return store.Put(testwait.Context(t), mailboxAB+"."+id, nil, []byte(id), read)
	}
	read := func() rolemailbox.Cutoff {
		t.Helper()
		got, err := store.Cutoff(testwait.Context(t), mailboxAB, contracts.CutoffRest)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for message, value := range map[uint64]string{1: "spoiled", 2: `{"v":1}`} {
		writeCutoff(t, js, ofAB, contracts.CutoffRest, message, []byte(value))
		if got := read(); got.Number != 0 || got.Sequence == 0 {
			t.Errorf("the cutoff %s is read as %+v, want the number 0 and its sequence", value, got)
		}
		if err := put(fmt.Sprint("on-", message), read()); err != nil {
			t.Errorf("a put on the cutoff %s: %v", value, err)
		}
	}
	writeCutoff(t, js, ofAB, contracts.CutoffRest, 3, contracts.CutoffValue(7))
	stood := read()
	if stood.Number != 7 {
		t.Fatalf("the cutoff of a mover is read as %+v, want the number 7", stood)
	}
	if _, err := js.Publish(contracts.RoleMailboxCutoffSubject(uint64(ofAB), contracts.CutoffRest, uint64(ofAB), 4), contracts.CutoffValue(9)); err != nil {
		t.Fatal(err)
	}
	if err := put("late", stood); !errors.Is(err, rolemailbox.ErrCutOff) {
		t.Errorf("a put on the cutoff that a foreign value covers: %v, want %v", err, rolemailbox.ErrCutOff)
	}
	lost := read()
	if lost.Number != 0 || lost.Sequence <= stood.Sequence {
		t.Errorf("the foreign value over the cutoff %+v is read as %+v, want the number 0 and its own sequence", stood, lost)
	}
	if err := put("late", lost); err != nil {
		t.Errorf("the next put: %v", err)
	}
	if err := js.PurgeStream(ofAB.Name(), &nats.StreamPurgeRequest{Subject: contracts.RoleMailboxCutoffFilter(uint64(ofAB), contracts.CutoffRest, uint64(ofAB))}); err != nil {
		t.Fatal(err)
	}
	if err := put("a", lost); !errors.Is(err, rolemailbox.ErrCutOff) {
		t.Errorf("a put on a lost cutoff: %v, want %v", err, rolemailbox.ErrCutOff)
	}
	if got, want := read(), (rolemailbox.Cutoff{Group: contracts.CutoffRest}); got != want {
		t.Errorf("after the loss the cutoff is %+v, want %+v", got, want)
	}
	if err := put("a", read()); err != nil {
		t.Errorf("a put after the loss: %v", err)
	}
}
