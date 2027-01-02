//go:build natslive

package waya

//ci:reads tests/models/way-a/way_a_stays.qnt the traces of testdata/fanout_stays.qnt import it

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// stays is the state of module wayAStays.
type stays struct {
	Mailbox     []stayEntry `model:"mbox"`
	Writer      stayWriter  `model:"wr"`
	SubagentGap bool        `model:"subbed"`
	Late        int         `model:"lates"`
	Stops       int         `model:"stops"`
}

type stayEntry struct {
	Kind   string `model:"kind"`
	Source int    `model:"src"`
	Stay   int    `model:"stay"`
}

type stayWriter struct {
	Read    int   `model:"pos"`
	Waiting []int `model:"buf"`
	Known   int   `model:"known"`
	Floor   int   `model:"top"`
}

const presentStay = 2

// writerArm gives the real writer of copies the messages that the model's writer reads, lets its writes land in the
// model's order, and stores what other writers store. A session's mailbox is the whole stream here, so an entry's number
// is its place in the model's list.
type writerArm struct {
	*fanoutRig
	name    string
	gate    *gate
	writer  *copywrite.Writer
	stop    func()
	answers map[int]chan copywrite.Result
}

func newWriterArm(t *testing.T, start stays) *writerArm {
	t.Helper()
	r := newFanoutRig(t)
	a := &writerArm{fanoutRig: r, name: r.session("S")}
	for i := range start.Mailbox {
		require.NoError(t, a.stores(start.Mailbox[:i+1]))
	}
	a.begins()
	t.Cleanup(func() { a.stop() })
	return a
}

func (a *writerArm) begins() {
	ctx, kill := context.WithCancel(a.ctx)
	a.gate, a.answers = newGate(ctx.Done()), map[int]chan copywrite.Result{}
	a.writer = copywrite.New(gatedMail{JetStream: a.js, gate: a.gate, rig: a.fanoutRig}, copywrite.Config{
		MailboxID: a.fanoutRig.stores.Mailboxes.ID(), QuietOpen: 1, RequestTimeout: time.Hour,
	})
	a.writer.Known(a.name, 0, 0)
	writer := a.writer
	a.stop = func() {
		kill()
		_ = writer.Close(ctx)
	}
}

func (*writerArm) Name() string { return "the writer of copies" }

func (*writerArm) Actions() []string {
	return []string{"read", "writeCopy", "restart", "lateCopy", "lateGap", "subGap"}
}

func (a *writerArm) Carry(ctx context.Context, step StepOf[stays]) error {
	var err error
	switch step.Action {
	case "read":
		a.sends(step.After.Writer.Read)
	case "writeCopy":
		var held *heldWrite
		if held, err = a.gate.next(ctx, copyWrite, a.name); err == nil {
			err = a.gate.land(ctx, held, len(step.After.Mailbox) > len(step.Before.Mailbox))
		}
	case "restart":
		a.stop()
		a.begins()
	default:
		err = a.stores(step.After.Mailbox)
	}
	if err != nil {
		return err
	}
	return errors.Join(a.holds(ctx, step.After.Mailbox), a.waits(ctx, step.After.Writer))
}

func stayMessageID(log int) string { return fmt.Sprintf("%064x", log) }

func (a *writerArm) sends(log int) {
	answer := make(chan copywrite.Result, 1)
	a.answers[log] = answer
	a.writer.Send(route.Copy{
		Session: a.name, Context: fanouttest.FixtureContext(a.name), Kind: native.SessionMailCopyKindMessage, ListSeq: 1,
		Change: presentStay, MessageID: stayMessageID(log), Body: []byte("{}"),
	}, route.Message{LogID: a.fanoutRig.stores.Log.ID(), Seq: uint64(log), StoredAt: 1}, func(r copywrite.Result) { answer <- r })
}

// waits compares what the writer still has to write. The model takes every message at or below the floor out of the
// writer's memory, and the writer then counts each as stored.
func (a *writerArm) waits(ctx context.Context, want stayWriter) error {
	waiting := map[int]bool{}
	for _, log := range want.Waiting {
		waiting[log] = true
	}
	for log, answer := range a.answers {
		if waiting[log] {
			continue
		}
		select {
		case got := <-answer:
			if got.Answer.Outcome != copywrite.Stored {
				return fmt.Errorf("the writer ends message %d with %+v (%v), and the model has it stored", log, got.Answer, got.Err)
			}
			delete(a.answers, log)
		case <-ctx.Done():
			return fmt.Errorf("message %d still waits, and the model's writer has %v: %w", log, want.Waiting, ctx.Err())
		}
	}
	if len(want.Waiting) == 0 {
		return nil
	}
	held, err := a.gate.next(ctx, copyWrite, a.name)
	if err != nil {
		return err
	}
	if held.copy.LogSeq != uint64(want.Waiting[0]) || held.condition != uint64(want.Known) || held.copy.Change != presentStay {
		return fmt.Errorf("the writer sends %s, and the model's writer has %+v", held, want)
	}
	return nil
}

// stores writes the last entry of a mailbox of the model as another writer does.
func (a *writerArm) stores(mailbox []stayEntry) error {
	entry, before := mailbox[len(mailbox)-1], len(mailbox)-1
	header := native.CopyHeader{
		MailboxID: a.fanoutRig.stores.Mailboxes.ID(), MailboxBefore: uint64(before), LogID: a.fanoutRig.stores.Log.ID(),
		MessageID: stayMessageID(1000 + before), Kind: native.SessionLiveGap, Change: uint64(entry.Stay),
	}
	body := []byte("{}")
	var err error
	switch entry.Kind {
	case "copy":
		header.Kind, header.LogSeq, header.LogTime = native.SessionMailCopyKindMessage, uint64(entry.Source), 1
		header.ListSeq, header.MessageID = 1, stayMessageID(entry.Source)
	case "gap":
		body, err = native.FanoutGap{Reason: native.FanoutGapListChainBroken, LastLostLogSeq: uint64(entry.Source), Since: 1}.Encode()
	case "sub":
		body, err = native.FanoutGap{Reason: native.FanoutGapSubagentMailBeforeList, Since: 1}.Encode()
	}
	if err != nil {
		return err
	}
	lines, err := header.Encode()
	if err != nil {
		return err
	}
	subject, err := native.SessionMailboxSubject(a.name, fanouttest.FixtureContext(a.name))
	if err != nil {
		return err
	}
	msg := &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: body}
	msg.Header.Set(jetstream.ExpectedLastSeqHeader, strconv.Itoa(before))
	_, err = a.js.PublishMsg(a.ctx, msg)
	return err
}

func (a *writerArm) holds(ctx context.Context, want []stayEntry) error {
	end, err := a.mailboxEnd(ctx)
	if err != nil {
		return err
	}
	if end != uint64(len(want)) {
		return fmt.Errorf("the mailbox ends at %d, and the model's at %d", end, len(want))
	}
	for i, entry := range want {
		_, header, gap, err := a.entryAt(ctx, uint64(i+1))
		if err != nil {
			return err
		}
		got := stayEntry{Kind: "copy", Source: int(header.LogSeq), Stay: int(header.Change)}
		if header.Kind == native.SessionLiveGap {
			got.Kind, got.Source = "gap", int(gap.LastLostLogSeq)
			if gap.Reason == native.FanoutGapSubagentMailBeforeList {
				got.Kind = "sub"
			}
		}
		if got != entry || header.MailboxBefore != uint64(i) {
			return fmt.Errorf("the mailbox holds %+v at %d, which names %d before it, and the model %+v", got, i+1, header.MailboxBefore, entry)
		}
	}
	return nil
}

// TestTheWriterTakesItsFloorFromThePresentStay carries out the histories of module wayAStays on the real writer alone: a
// slice that runs gives a session's first stay and its next one to one writer, so it cannot start from these mailboxes.
func TestTheWriterTakesItsFloorFromThePresentStay(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		module string
		steps  int
	}{{"staysMoved", 11}, {"staysRestarted", 10}, {"staysLateCopy", 6}} {
		t.Run(history.module, func(t *testing.T) {
			t.Parallel()
			trace := tracesOf[stays](t, "fanout_stays.qnt", history.module, 1, history.steps)[0]
			arm := newWriterArm(t, trace.Start)
			require.NoError(t, Replay(arm.ctx, trace, arm))
		})
	}
}
