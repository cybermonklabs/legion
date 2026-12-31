//go:build natslive

package state

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/seededcases"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTwoOwnersKeepEachReportedWrite lets two processes take one slice in turns and write its place, a row
// and a behind mark. After a write without an answer a process writes its owner key again, which must end
// every write from before, and then repeats the write. A case's number decides everything that happens in
// it: which writes and answers are lost, which writes land late, when the other process writes between two
// requests, and when a process stops.
func TestTwoOwnersKeepEachReportedWrite(t *testing.T) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	publishes, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	seededcases.Run(t, func(number uint64) seededcases.Played {
		c := &ownersCase{ctx: t.Context(), r: rand.New(rand.NewPCG(number, 0)), conn: conn, js: js, publishes: publishes, bucket: fmt.Sprintf("case_%d", number), stored: map[uint64]*landed{}, newest: map[string]uint64{}}
		c.play()
		return seededcases.Played{Steps: c.steps, Fault: c.fault}
	})
}

// landed is one stored write. until counts the case's landings up to the one that replaced it.
type landed struct {
	key, value string
	until      int
}

type lateWrite struct {
	msg    *nats.Msg
	issued int
	who    string
}

type sliceProcess struct {
	name        string
	s           *State
	claim       Owner
	row         uint64
	rowRevision uint64
	place, mark uint64
	ended       bool
}

type ownersCase struct {
	ctx       context.Context
	r         *rand.Rand
	conn      *nats.Conn
	js        nats.JetStreamContext
	publishes jetstream.JetStream
	bucket    string
	stored    map[uint64]*landed
	newest    map[string]uint64
	landings  int
	late      []lateWrite
	claimed   int
	began     uint64
	processes [2]*sliceProcess
	started   int
	nested    bool
	calm      bool
	requests  int
	value     uint64
	steps     []string
	fault     string
	suspect   string
}

const (
	ownerKey = "owner.0"
	placeKey = "place.0"
	rowKey   = "newest.0.session"
	markKey  = "behind.0.session"
)

func (c *ownersCase) say(format string, args ...any) {
	indent := ""
	if c.nested {
		indent = "    "
	}
	c.steps = append(c.steps, "  "+indent+fmt.Sprintf(format, args...))
}

func (c *ownersCase) fail(format string, args ...any) {
	if c.fault == "" {
		c.fault = fmt.Sprintf(format, args...)
		c.say("FAULT: %s", c.fault)
	}
}

func (c *ownersCase) oneIn(n int) bool { return c.r.IntN(n) == 0 }

func (c *ownersCase) play() {
	stream := "KV_" + c.bucket
	if _, err := c.js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"$KV." + c.bucket + ".>"}, Storage: nats.MemoryStorage, MaxMsgsPerSubject: 1, AllowDirect: true, AllowMsgTTL: true, DenyDelete: true}); err != nil {
		c.fail("the case itself: %v", err)
		return
	}
	defer func() { _ = c.js.DeleteStream(stream) }()
	for range 1 + c.r.IntN(4) {
		if c.fault == "" {
			c.turn(c.r.IntN(2))
		}
	}
	if c.fault == "" {
		c.calm = true
		c.say("no more faults")
		c.turn(0)
		for len(c.late) > 0 {
			c.landLate()
		}
		c.turn(0)
	}
	if c.fault == "" && c.suspect != "" {
		c.fault = c.suspect
	}
}

func (c *ownersCase) turn(n int) {
	p := c.processes[n]
	if p == nil || p.ended || c.oneIn(4) {
		if p = c.start(n); p == nil {
			return
		}
	}
	for range 1 + c.r.IntN(4) {
		if p.ended || c.fault != "" {
			return
		}
		c.write(p)
	}
}

// start begins a process that takes the slice from whoever has it.
func (c *ownersCase) start(n int) *sliceProcess {
	kv, err := bus.OpenKeyValueWaiting(c.ctx, c.conn, c.js, c.bucket, time.Minute)
	if err != nil {
		c.fail("the case itself: %v", err)
		return nil
	}
	c.started++
	p := &sliceProcess{name: fmt.Sprintf("%c%d", 'A'+n, c.started), s: New(kv)}
	p.s.js = published{p.s.js, func(ctx context.Context, msg *nats.Msg) (*jetstream.PubAck, error) { return c.publish(ctx, p, msg) }}
	c.processes[n] = p
	for !p.ended {
		owner, err := p.s.ReadOwner(c.ctx, 0)
		if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			c.fail("the owner key is not readable: %v", err)
			return nil
		}
		if owner.Process == p.name {
			p.claim = owner
			c.say("%s reads that it has the slice since %d", p.name, owner.Revision)
			break
		}
		if c.takeOwner(p, owner.Revision) == Stored {
			break
		}
	}
	_, revision, err := p.s.ReadRow(c.ctx, 0, "session")
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		c.fail("the row is not readable: %v", err)
	}
	p.rowRevision = revision
	return p
}

func (c *ownersCase) takeOwner(p *sliceProcess, revision uint64) Outcome {
	issued, began := c.requests+1, c.landings
	owner, answer, err := p.s.TakeOwner(c.ctx, 0, p.name, revision)
	c.say("%s takes the slice over number %d: %s", p.name, revision, shown(answer, err))
	if answer.Outcome == Stored {
		p.claim = owner
		c.claimed = max(c.claimed, issued)
		if answer.Seq <= revision && c.suspect == "" {
			c.suspect = "a claim is reported as stored under the number that it was to replace"
		}
		c.reported(ownerKey, answer, p.name, began)
	}
	return answer.Outcome
}

// underClaim repeats one write until it is stored: after a write without an answer once the owner key is
// written again, and after a refusal once the owner key is read again.
func (c *ownersCase) underClaim(p *sliceProcess, what, key, value string, write func() (Answer, error)) {
	for !p.ended && c.fault == "" {
		began := c.landings
		answer, err := write()
		c.say("%s writes %s under its claim %d: %s", p.name, what, p.claim.Revision, shown(answer, err))
		switch answer.Outcome {
		case Stored:
			c.reported(key, answer, value, began)
			return
		case Unknown:
			for !p.ended && c.fault == "" && c.takeOwner(p, p.claim.Revision) != Stored {
				c.readClaim(p)
			}
		default:
			c.readClaim(p)
		}
	}
}

func (c *ownersCase) readClaim(p *sliceProcess) {
	owner, err := p.s.ReadOwner(c.ctx, 0)
	switch {
	case err != nil:
		c.fail("the owner key is not readable: %v", err)
	case owner.Process != p.name:
		c.say("%s reads that %s has the slice, and ends", p.name, owner.Process)
		p.ended = true
	default:
		p.claim = owner
		c.say("%s reads its claim's number, %d", p.name, owner.Revision)
	}
}

func (c *ownersCase) write(p *sliceProcess) {
	again := c.oneIn(3)
	next := func(last *uint64) uint64 {
		if !again || *last == 0 {
			c.value++
			*last = c.value
		}
		return *last
	}
	switch c.r.IntN(5) {
	case 0:
		n := next(&p.place)
		c.underClaim(p, fmt.Sprintf("place %d", n), placeKey, fmt.Sprint(n), func() (Answer, error) { return p.s.WritePlace(c.ctx, 0, placeAt(n), p.claim) })
		if place, _, err := p.s.ReadPlace(c.ctx, 0); err == nil && place.Began.LogSeq != c.began {
			c.fail("a later place moves where the slice began")
		}
	case 1, 2:
		n := next(&p.mark)
		mark := native.FanoutBehind{LogID: "log", LogSeq: n, List: []byte(`{"session":"session"}`), ListLogSeq: 2, ListLogID: "log", ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine}
		c.underClaim(p, fmt.Sprintf("mark %d", n), markKey, fmt.Sprint(n), func() (Answer, error) { return p.s.WriteBehind(c.ctx, 0, "session", mark, p.claim) })
	case 3:
		c.underClaim(p, "the mark's end", markKey, "", func() (Answer, error) { return p.s.EndBehind(c.ctx, 0, "session", p.claim) })
	case 4:
		row := copyRow()
		row.LogSeq = next(&p.row)
		for !p.ended && c.fault == "" {
			began := c.landings
			answer, err := p.s.WriteRow(c.ctx, 0, "session", row, p.rowRevision)
			c.say("%s writes row %d over number %d: %s", p.name, row.LogSeq, p.rowRevision, shown(answer, err))
			if answer.Outcome == Stored {
				p.rowRevision = answer.Seq
				c.reported(rowKey, answer, fmt.Sprint(row.LogSeq), began)
				return
			}
			if answer.Outcome == Refused {
				if _, p.rowRevision, err = p.s.ReadRow(c.ctx, 0, "session"); err != nil {
					c.fail("the row is not readable: %v", err)
				}
			}
			c.readClaim(p)
		}
	}
}

func shown(answer Answer, err error) string {
	switch answer.Outcome {
	case Stored:
		return fmt.Sprintf("stored as %d", answer.Seq)
	case Refused:
		return fmt.Sprintf("refused at %d", answer.Seq)
	}
	return fmt.Sprintf("no answer (%v)", err)
}

// reported checks a write that is reported as stored: the entry that the answer names holds its value, and
// was the key's newest at some time since the call began, after so many landings.
func (c *ownersCase) reported(key string, answer Answer, value string, began int) {
	if e := c.stored[answer.Seq]; e == nil || e.key != key || e.value != value || e.until != 0 && e.until <= began {
		c.fail("%s is reported as stored and does not hold the value", strings.SplitN(key, ".", 2)[0])
	}
}

type published struct {
	jetstream.JetStream
	publish func(context.Context, *nats.Msg) (*jetstream.PubAck, error)
}

func (p published) PublishMsg(ctx context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return p.publish(ctx, msg)
}

func (c *ownersCase) store(who string, msg *nats.Msg, issued int) (*jetstream.PubAck, error) {
	key := strings.TrimPrefix(msg.Subject, "$KV."+c.bucket+".")
	value := ""
	switch key {
	case ownerKey:
		owner, err := native.DecodeFanoutOwner(msg.Data)
		if err != nil {
			c.fail("the case itself: %v", err)
		}
		value = owner.Process
	case placeKey:
		place, err := native.DecodeFanoutPlace(msg.Data)
		if err != nil {
			c.fail("the case itself: %v", err)
		}
		value = fmt.Sprint(place.LogSeq)
	case rowKey:
		row, err := native.DecodeFanoutRow(msg.Data)
		if err != nil {
			c.fail("the case itself: %v", err)
		}
		value = fmt.Sprint(row.LogSeq)
	case markKey:
		if len(msg.Data) > 0 {
			mark, err := native.DecodeFanoutBehind(msg.Data)
			if err != nil {
				c.fail("the case itself: %v", err)
			}
			value = fmt.Sprint(mark.LogSeq)
		}
	}
	ack, err := c.publishes.PublishMsg(context.Background(), msg, jetstream.WithRetryAttempts(0))
	if err != nil {
		c.say("%s %s %q is refused: %v", who, key, value, err)
		return ack, err
	}
	c.say("%s %s %q lands as %d", who, key, value, ack.Sequence)
	if key != rowKey && issued < c.claimed {
		c.fail("a write of %s from before a claim lands after it", strings.SplitN(key, ".", 2)[0])
	}
	if key == placeKey && c.began == 0 {
		place, _ := native.DecodeFanoutPlace(msg.Data)
		c.began = place.LogSeq
	}
	c.landings++
	if before := c.stored[c.newest[key]]; before != nil {
		before.until = c.landings
	}
	c.stored[ack.Sequence], c.newest[key] = &landed{key: key, value: value}, ack.Sequence
	return ack, nil
}

func (c *ownersCase) landLate() {
	w := c.late[0]
	c.late = c.late[1:]
	_, _ = c.store("late, "+w.who+"'s write of", w.msg, w.issued)
}

func (c *ownersCase) otherProcess(p *sliceProcess, when string) {
	if c.nested || c.calm || c.fault != "" {
		return
	}
	n := 0
	if c.processes[0] == p {
		n = 1
	}
	c.say("%s:", when)
	c.nested = true
	c.turn(n)
	c.nested = false
}

func (c *ownersCase) publish(_ context.Context, p *sliceProcess, msg *nats.Msg) (*jetstream.PubAck, error) {
	who := p.name + "'s write of"
	c.requests++
	issued := c.requests
	if c.calm || c.requests > 60 || c.fault != "" {
		return c.store(who, msg, issued)
	}
	if len(c.late) > 0 && c.oneIn(4) {
		c.landLate()
	}
	key := strings.TrimPrefix(msg.Subject, "$KV."+c.bucket+".")
	if c.oneIn(8) {
		c.otherProcess(p, fmt.Sprintf("before %s's write of %s", p.name, key))
	}
	var ack *jetstream.PubAck
	var err error
	fate := c.r.IntN(10)
	switch fate {
	case 0:
		c.say("%s's write of %s is lost", p.name, key)
		err = nats.ErrTimeout
	case 1, 2:
		c.say("%s's write of %s gets no answer yet", p.name, key)
		c.late = append(c.late, lateWrite{&nats.Msg{Subject: msg.Subject, Header: maps.Clone(msg.Header), Data: msg.Data}, issued, p.name})
		err = nats.ErrTimeout
	default:
		ack, err = c.store(who, msg, issued)
	}
	if c.oneIn(8) {
		c.otherProcess(p, "before "+p.name+" hears of it")
	}
	if len(c.late) > 0 && c.oneIn(4) {
		c.landLate()
	}
	if fate == 3 || fate == 4 {
		c.say("the answer is lost")
		return nil, nats.ErrTimeout
	}
	if err == nil && c.oneIn(20) {
		c.say("%s stops", p.name)
		p.ended = true
		return nil, nats.ErrTimeout
	}
	return ack, err
}
