package nativeclient_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// refusalMarker is the refusal marker fan-out stores on mailbox under stream for three copies it
// refused there, the first at t0 and the latest a minute later, at the copies limit.
func refusalMarker(mailbox, stream string) native.FanoutMarker {
	return native.FanoutMarker{
		Kind:            native.MarkerRefusal,
		MailboxSubject:  mailbox,
		MailboxStreamID: stream,
		RefusalCount:    3,
		RefusalFirstMs:  t0.UnixMilli(),
		RefusalLastMs:   t0.Add(time.Minute).UnixMilli(),
		RefusalLimit:    native.RefusalLimitCopies,
		FencePartition:  1,
		FenceSeq:        1,
	}
}

// refusalStored is the header fan-out stores on marker m (native.BuildFanoutMarkerHeader), and the
// marker id it stores m under, read from that header's Nats-Msg-Id.
func refusalStored(t *testing.T, m native.FanoutMarker) (map[string][]string, string) {
	t.Helper()
	h, err := native.BuildFanoutMarkerHeader(m)
	if err != nil {
		t.Fatal(err)
	}
	stored := h.Map()
	return stored, strings.TrimPrefix(stored[native.HeaderNatsMsgID][0], native.FanoutMsgIDPrefix)
}

// refusalNotice is the notice the host gets of refusalMarker(mailbox, …), stored under id.
func (r *rig) refusalNotice(mailbox, id string) nativeclient.RefusalNotice {
	return nativeclient.RefusalNotice{
		Context:        r.ctx,
		MailboxSubject: mailbox,
		MarkerID:       id,
		Count:          3,
		First:          t0,
		Latest:         t0.Add(time.Minute),
		Limit:          native.RefusalLimitCopies,
	}
}

// Rule 25, refusal markers: a refusal marker at m on a live frame of the context's own mailbox,
// above a copy at p, goes to the host as a notice: its mailbox subject, the id fan-out stored it
// under, which the library takes from native.FanoutMarkerID, the count, both times and the limit.
// Nothing moves until the host answers applied or already-applied; a wait gives the notice again
// after Periods.Retry. The write past the marker has outcome accounted with mailbox_seq and read_seq
// at m. The next copy is handled when its Nats-Last-Sequence is m, the marker still standing, or p,
// fan-out having deleted it, and one that names neither starts a catch-up read. Catches: a library
// that passes the marker with no notice, writes past it before the host's answer, receipts it as a
// gap of its own, leaves mailbox_seq below it, or takes only m or only p as the next frame's
// Nats-Last-Sequence.
func TestALiveRefusalMarkerIsANoticeAndTheNextFrameNamesItOrItsPredecessor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		answer nativeclient.HostOutcome
		last   uint64
		read   bool
	}{
		{"the next copy stored while the marker stands", nativeclient.HostApplied, 5, false},
		{"the next copy stored after fan-out deleted the marker", nativeclient.HostApplied, 4, false},
		{"a host that already held the notice", nativeclient.HostAlreadyApplied, 5, false},
		{"a next frame naming neither", nativeclient.HostApplied, 3, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(4))
			r.settle()
			stored, id := refusalStored(t, refusalMarker(r.mailbox, streamA))
			effects := r.live(republished(t, stored, r.mailbox, 5, 4, nil))
			none[nativeclient.WritePosition](t, effects)
			none[nativeclient.Deliver](t, effects)
			none[nativeclient.ReportGap](t, effects)
			none[nativeclient.SendCatchup](t, effects)
			first := one[nativeclient.ReportRefusal](t, effects)
			if want := r.refusalNotice(r.mailbox, id); first.Context != r.ctx || !reflect.DeepEqual(first.Notice, want) {
				t.Fatalf("notice %+v, want %+v", first, want)
			}

			effects = r.host(first.Ticket, nativeclient.HostWait)
			none[nativeclient.WritePosition](t, effects)
			again := one[nativeclient.ReportRefusal](t, r.fire(nativeclient.TimerHost, r.armedAt(effects, nativeclient.TimerHost)))
			if again.Ticket == first.Ticket || !reflect.DeepEqual(again.Notice, first.Notice) {
				t.Fatalf("after a wait the host got %+v, want %+v again under a new ticket", again, first)
			}

			effects = r.host(again.Ticket, c.answer)
			none[nativeclient.SendReceipt](t, effects)
			w, _ := r.accounted(effects)
			if p := w.Position; p.MailboxSeq != 5 || p.ReadSeq != 5 || p.Repeats != 0 {
				t.Fatalf("position %+v, want mailbox_seq and read_seq at the marker 5 and no repeat", p)
			}

			effects = r.live(r.liveCopy(6, c.last))
			if c.read {
				none[nativeclient.Deliver](t, effects)
				if read := one[nativeclient.SendCatchup](t, effects); cursorOf(read.Request) != 5 {
					t.Fatalf("catch-up %+v, want a read from the marker 5", read.Request)
				}
				return
			}
			none[nativeclient.SendCatchup](t, effects)
			if d := one[nativeclient.Deliver](t, effects); d.Copy.MailboxSeq != 6 {
				t.Fatalf("delivered %+v, want the copy at 6", d.Copy)
			}
		})
	}
}

// Rule 25, refusal markers: in a catch-up read a refusal marker comes between a copy and the copy
// whose Envoy-Mailbox-Predecessor names that first copy, each frame chained to the one before it
// in the read. The marker is released in mailbox order once the copy below it is handled, with the
// notice a live frame gives, although a catch-up frame carries no Nats-Msg-Id. The write past it
// has outcome accounted and comes only after the host's applied answer, and the read then gives
// the copy after it with no gap: no chain break, no read again and no gap report. Catches: a
// library that gives a notice only for live frames, reads the id from Nats-Msg-Id, waits for a
// predecessor of the marker, or takes the marker as a link of the predecessor chain.
func TestARefusalMarkerInACatchupReadIsReleasedInMailboxOrder(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(4))
	read := r.connect(4).Request.RequestID
	stored, id := refusalStored(t, refusalMarker(r.mailbox, streamA))
	after := copyHeader(t, r.mailbox, streamA, 7)
	predecessor, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: 5, UnixMs: storedAt(5).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	after[native.HeaderMailboxPredecessor] = []string{predecessor}

	var seen []nativeclient.Effect
	step := func(effects []nativeclient.Effect) []nativeclient.Effect {
		seen = append(seen, effects...)
		return effects
	}
	step(r.live(r.catchCopy(read, r.mailbox, 5, 4)))
	step(r.live(serviceFrame(t, stored, r.mailbox, 6, streamA, read, 5, nil)))
	step(r.live(serviceFrame(t, after, r.mailbox, 7, streamA, read, 6, envelopeBody(t, 7))))
	step(r.readDone(read, 7, 7))
	none[nativeclient.ReportRefusal](t, seen)
	below := one[nativeclient.Deliver](t, seen)
	if below.Copy.MailboxSeq != 5 {
		t.Fatalf("delivered %+v, want the copy at 5 first", below.Copy)
	}

	effects := step(r.written(one[nativeclient.WritePosition](t, step(r.host(below.Ticket, nativeclient.HostApplied))).Write))
	none[nativeclient.WritePosition](t, effects)
	none[nativeclient.Deliver](t, effects)
	notice := one[nativeclient.ReportRefusal](t, effects)
	if want := r.refusalNotice(r.mailbox, id); !reflect.DeepEqual(notice.Notice, want) {
		t.Fatalf("notice %+v, want %+v", notice.Notice, want)
	}

	effects = step(r.host(notice.Ticket, nativeclient.HostApplied))
	w, confirmed := r.accounted(effects)
	step(confirmed)
	if p := w.Position; p.MailboxSeq != 6 || p.ReadSeq != 6 {
		t.Fatalf("position %+v, want mailbox_seq and read_seq at the marker 6", p)
	}
	if d := one[nativeclient.Deliver](t, confirmed); d.Copy.MailboxSeq != 7 {
		t.Fatalf("delivered %+v, want the copy at 7 after the marker", d.Copy)
	}
	if slices.Contains(counts(seen), nativeclient.CountChainBreak) {
		t.Fatalf("the read broke its chain at the marker: %s", show(seen))
	}
	none[nativeclient.SendCatchup](t, seen)
	none[nativeclient.ReportGap](t, seen)
}

// roleRefusalFrame is the role frame of request, as the role service sends one, of a refusal marker
// stored on roleMailbox at seq after pred under stream: the Envoy- headers of stored, which
// native.BuildFanoutMarkerHeader built, beside a role frame's own lines. BuildServiceFrame builds
// no such frame, since its decoder refuses a refusal marker on a role mailbox.
func roleRefusalFrame(t *testing.T, stored map[string][]string, roleMailbox, stream, request string, seq, pred uint64) map[string][]string {
	t.Helper()
	stamp, err := native.FormatNatsTimeStamp(storedAt(seq))
	if err != nil {
		t.Fatal(err)
	}
	h := map[string][]string{
		native.HeaderNatsStream:       {native.MailboxStream},
		native.HeaderNatsSubject:      {roleMailbox},
		native.HeaderNatsSequence:     {native.FormatSequence(seq)},
		native.HeaderNatsTimeStamp:    {stamp},
		native.HeaderNatsLastSequence: {native.FormatSequence(pred)},
		native.HeaderMailboxStreamID:  {stream},
		native.HeaderFrame:            {native.FrameKindRole},
		native.HeaderFrameRequest:     {request},
		native.HeaderRolePredecessor:  {native.FormatSequence(pred)},
	}
	for name, values := range stored {
		if strings.HasPrefix(name, "Envoy-") && name != native.HeaderMailboxStreamID {
			h[name] = values
		}
	}
	return h
}

// Rule 25, refusal markers: a frame that carries a refusal marker is dropped and counted, gives the
// host nothing and moves no position, when it is of the context's own mailbox on another stream
// than ENVOY_MAILBOXES, of another context's mailbox of the session, of another session's mailbox,
// or a role frame of a role mailbox, the lane fan-out writes no refusal marker on. Catches: a
// library that takes a refusal marker from another stream or another lane, so that a forged marker
// could pass a real one.
func TestARefusalMarkerOfAnotherStreamOrLaneIsDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t, activatedAt(4))
	r.settle()
	stored, _ := refusalStored(t, refusalMarker(r.mailbox, streamA))
	wrongStream := republished(t, stored, r.mailbox, 5, 4, nil)
	wrongStream.header[native.HeaderNatsStream] = []string{"ENVOY_NOTIFICATIONS"}
	siblings, _ := refusalStored(t, refusalMarker(r.siblingMailbox, streamA))
	otherSession, err := native.SessionMailboxSubject("s2", r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	others, _ := refusalStored(t, refusalMarker(otherSession, streamA))
	roleMailbox, err := native.RoleMailboxSubject("INFRA", "legion-infra-architect")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		frame message
		count string
	}{
		{"another stream", wrongStream, nativeclient.CountFrameRefused},
		{"another context's mailbox", republished(t, siblings, r.siblingMailbox, 5, 4, nil), nativeclient.CountNotInView},
		{"another session's mailbox", republished(t, others, otherSession, 5, 4, nil), nativeclient.CountWrongMailbox},
		{"a role mailbox", message{header: roleRefusalFrame(t, stored, roleMailbox, streamA, session+".1.7", 5, 4)}, nativeclient.CountFrameRefused},
	} {
		effects := r.live(c.frame)
		wantCounts(t, effects, c.count)
		none[nativeclient.ReportRefusal](t, effects)
		none[nativeclient.WritePosition](t, effects)
		if v := r.view(); v.MailboxSeq != 4 || v.ReadSeq != 4 {
			t.Fatalf("%s: view %+v, want the position kept at 4", c.name, v)
		}
	}
}
