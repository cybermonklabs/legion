//go:build natslive

// The lane rule's real-server cases: what a source stored under a writer's lane subject is decided
// on (store.DecideLaneSource), its raw header block as ENVOY_NOTIFICATIONS' leader stores it, and
// the duplicate window that keeps a writer's repeated key from being stored twice.

package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// laneBlockSession is the session whose lanes these tests write, and laneBlockContext its one
// context.
const laneBlockSession = "ses_lane"

var laneBlockContext = fmt.Sprintf("%064x", 1)

// laneBlockCopies is how many copies a decision of DecideLaneSource owes.
func laneBlockCopies(result protocol.Result) int {
	n := 0
	for _, w := range result.Writes {
		if w.Kind == protocol.WriteCopy {
			n++
		}
	}
	return n
}

// laneBlockWorld is a rig whose ENVOY_NOTIFICATIONS also carries the broker's wake lane and the
// notice lane, which the rig's subjects leave out, with laneBlockSession's context registered in a
// core of one partition, and fan-out's connection to member 0 through a proxy, whose client
// DecideLaneSource reads blocks on.
func laneBlockWorld(t *testing.T) (*world, *protocol.Partition, store.LaneBlocks, *testnats.Proxy) {
	t.Helper()
	w := startWorld(t)
	ctx := testnats.Context(t)
	js := w.ops.JetStream(bus.Stream)
	notifications, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := notifications.CachedInfo().Config
	config.Subjects = append(config.Subjects, native.BrokerWakePrefix+">", native.NoticePrefix+">")
	if _, err := js.UpdateStream(ctx, config); err != nil {
		t.Fatalf("add the two lanes to %s: %v", bus.Stream, err)
	}
	conn, proxy := w.rig.ConnectFanout(t, 0)
	core := coreOf(t)
	mailboxWrites(t, core, w.contextRecord(t, laneBlockSession, laneBlockContext, registrationOf()))
	return w, core, store.LaneBlocks{Client: &bus.Client{Conn: conn}}, proxy
}

// On the rig's three-server cluster, a direct get's answer aimed at each lane of laneBlockSession, the
// broker's wake lane and the project-less notice lane, for a message a raw HPUB planted in a stream
// of the test's own beside ENVOY_NOTIFICATIONS, LANE_HELD: its stored header block holds the lane's
// own writer's Nats-Msg-Id form, an empty line and a header past it, so nats.go's decoded Header of
// the answer ENVOY_NOTIFICATIONS stores shows that id alone. ReadLaneBlock answers the stored block
// byte for byte, the four headers of the direct get's answer past its empty line, and
// DecideLaneSource decides the answer no copy. A writer's clean wake, while ENVOY_NOTIFICATIONS'
// message get is refused at fan-out's proxy, is answered the refusal and no decision, and once the
// read is answered it is decided its copy.
func TestAPlantedLaneAnswerIsRefusedOnItsRawHeaderBlock(t *testing.T) {
	w, core, blocks, proxy := laneBlockWorld(t)
	ctx := testnats.Context(t)
	const held = "LANE_HELD"
	if _, err := w.ops.JetStream(bus.Stream).CreateStream(ctx, jetstream.StreamConfig{Name: held, Subjects: []string{"lane.held.>"}, AllowDirect: true, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("make %s: %v", held, err)
	}
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	notice, err := native.NoticeSubject("_", laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	for i, lane := range []struct{ subject, form string }{{brokerWake, "brokerwake"}, {notice, "notice.kept"}} {
		heldSubject := fmt.Sprintf("lane.held.%d", i)
		planted := fmt.Sprintf("NATS/1.0\r\n%s: %s.%032x\r\n\r\nX-Planted: 1\r\n\r\n", native.HeaderNatsMsgID, lane.form, 100+i)
		payload := "planted for " + lane.subject
		testnats.PublishHeaderBlock(t, w.rig.Servers[0].URL(), w.rig.OperatorSeed(bus.Stream), heldSubject, []byte(planted), []byte(payload))
		if err := w.ops.Conn(bus.Stream).PublishRequest("$JS.API.DIRECT.GET."+held+"."+heldSubject, lane.subject, nil); err != nil {
			t.Fatalf("aim a direct get of %s at %s: %v", heldSubject, lane.subject, err)
		}
		answer := testwait.Until(t, "ENVOY_NOTIFICATIONS to store the answer aimed at "+lane.subject, func() (bus.SubjectMessage, bool) {
			msg, err := w.ops.Leader(bus.Stream).LastBySubject(ctx, bus.Stream, lane.subject)
			return msg, err == nil && string(msg.Data) == payload
		})
		src := w.storedSource(t, answer.Sequence)
		if _, shown := src.Header[native.HeaderNatsStream]; shown || len(src.Header[native.HeaderNatsMsgID]) != 1 {
			t.Fatalf("nats.go decodes the planted answer on %s as %v, want its Nats-Msg-Id alone", lane.subject, src.Header)
		}
		block, err := blocks.ReadLaneBlock(ctx, src.Seq)
		empty := bytes.Index(block, []byte("\r\n\r\n"))
		if err != nil || empty < 0 || !bytes.Contains(block[empty:], []byte(native.HeaderNatsStream+": "+held)) || !bytes.Contains(block[empty:], []byte("X-Planted: 1")) {
			t.Errorf("ReadLaneBlock of the planted answer on %s answers %q, %v; want the stored block, the four headers past its empty line", lane.subject, block, err)
		}
		result, err := store.DecideLaneSource(ctx, blocks, core, src)
		if err != nil || laneBlockCopies(result) != 0 {
			t.Errorf("the planted answer on %s is decided %d copies, %v; want none", lane.subject, laneBlockCopies(result), err)
		}
	}

	wake := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: brokerWake, Header: natsgo.Header{native.HeaderNatsMsgID: {fmt.Sprintf("brokerwake.%032x", 200)}}, Data: []byte("wake")}))
	refused := proxy.RefuseRequests("$JS.API.STREAM.MSG.GET."+bus.Stream, "")
	if result, err := store.DecideLaneSource(ctx, blocks, core, wake); err == nil || len(result.Writes) != 0 {
		t.Errorf("while its block's read is refused, the writer's wake is decided %+v, %v; want the refusal and no decision", result.Writes, err)
	}
	refused.Release()
	if result, err := store.DecideLaneSource(ctx, blocks, core, wake); err != nil || laneBlockCopies(result) != 1 {
		t.Errorf("once its block's read is answered, the writer's wake is decided %d copies, %v; want its one copy", laneBlockCopies(result), err)
	}
}

// On the rig's ENVOY_NOTIFICATIONS, whose duplicate window equals its retention, a writer's wake of
// laneBlockSession whose key is published again repeatGap later, well within that retention and past a
// window of a second, is stored once, so DecideLaneSource meets one source and decides its copy
// once, with no state of fan-out's own.
func TestALaneKeyRepeatedWithinRetentionIsDecidedOnce(t *testing.T) {
	const repeatGap = 2 * time.Second
	w, core, blocks, _ := laneBlockWorld(t)
	ctx := testnats.Context(t)
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	wake := func() *natsgo.Msg {
		return &natsgo.Msg{Subject: brokerWake, Header: natsgo.Header{native.HeaderNatsMsgID: {fmt.Sprintf("brokerwake.%032x", 300)}}, Data: []byte("wake")}
	}
	first := w.publishMsg(t, wake())
	time.Sleep(repeatGap)
	w.publishMsg(t, wake())
	var seqs []uint64
	for next := first; ; {
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(ctx, bus.Stream, brokerWake, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			t.Fatalf("read the wakes stored from %d: %v", next, err)
		}
		seqs, next = append(seqs, msg.Sequence), msg.Sequence+1
	}
	copies := 0
	for _, seq := range seqs {
		result, err := store.DecideLaneSource(ctx, blocks, core, w.storedSource(t, seq))
		if err != nil {
			t.Fatalf("DecideLaneSource(%d): %v", seq, err)
		}
		copies += laneBlockCopies(result)
	}
	if len(seqs) != 1 || copies != 1 {
		t.Errorf("the wake whose key is published again %s later is stored %d times and decided %d copies, want once each", repeatGap, len(seqs), copies)
	}
}
