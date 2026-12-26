//go:build natslive

package senderbudget_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// writeRecord writes record under sid's key as the test writer, a writer of the shared format of
// its own with the store account's writer credential: the record encoded by listenerwire's
// encoder, written by the bus's conditional stream write on the key's subject, conditional on
// last, with the per-message TTL ttl, as the role service writes it.
func (r *budgetRig) writeRecord(sid string, record listenerwire.CatchupBudgetRecord, last uint64, ttl time.Duration) {
	r.t.Helper()
	writer := &bus.Client{Conn: r.cluster.Connect(r.t, 2, r.cluster.Writer)}
	if _, err := writer.PublishIfLastSubjectSequence(testnats.Context(r.t), budgetStream, bus.SubjectWrite{
		Subject: keySubject(sid),
		Header:  map[string][]string{jetstream.MsgTTLHeader: {ttl.String()}},
		Data:    encode(r.t, record),
	}, "", last); err != nil {
		r.t.Fatalf("write the record of %s as the test writer: %v", sid, err)
	}
}

// keys are the subjects of the keys the bucket holds, sorted, read from its stream's leader.
func (r *budgetRig) keys() []string {
	r.t.Helper()
	stream, err := r.js.Stream(testnats.Context(r.t), budgetStream)
	if err != nil {
		r.t.Fatalf("open the budget stream: %v", err)
	}
	info, err := stream.Info(testnats.Context(r.t), jetstream.WithSubjectFilter(keySubject(">")))
	if err != nil {
		r.t.Fatalf("read the budget stream's keys: %v", err)
	}
	var keys []string
	for subject := range info.State.Subjects {
		keys = append(keys, subject)
	}
	slices.Sort(keys)
	return keys
}

// Direct and role sends of one session take their messages from one record and never pass one
// burst plus the refill: at one message a minute and a burst of 6, a session's direct charges,
// through clients on each of two catch-up replicas' servers, and its role sends, by the test writer
// (writeRecord), which reads the record and writes it back less one message, take turns until the
// burst is spent, each leaving one message fewer at the same refill time by a write that carries a
// TTL of one refill time, 6 minutes. The next direct charge is refused through either server. A
// minute later the one message refilled goes to a role send, and another minute later to a direct
// charge, and each time the next direct charge is refused.
func TestDirectAndRoleSendsShareOneRecord(t *testing.T) {
	const burst = 6
	const refill = burst * time.Minute
	r := newBudgetRig(t, 1, burst)
	r.start(0)
	r.start(1)
	senders := []*sender{r.sender(0, senderA), r.sender(1, senderA)}
	start := uint64(r.clock.now().UnixMicro())
	minute := uint64(time.Minute.Microseconds())
	requireRecord := func(what string, want listenerwire.CatchupBudgetRecord) {
		t.Helper()
		if _, record, ttl := r.written(senderA); record != want || ttl != refill {
			t.Fatalf("%s left the record %+v with the TTL %v, want %+v with %v", what, record, ttl, want, refill)
		}
	}
	for n := range burst {
		left := listenerwire.CatchupBudgetRecord{Balance: uint64(burst - n - 1), RefilledMicros: start}
		if n%2 == 0 {
			senders[n/2%2].counted()
			requireRecord(fmt.Sprintf("send %d, a direct charge,", n+1), left)
			continue
		}
		msg, record, _ := r.written(senderA)
		record.Balance--
		r.writeRecord(senderA, record, msg.Sequence, refill)
		requireRecord(fmt.Sprintf("send %d, a role send,", n+1), left)
	}
	refused := func(after string) {
		t.Helper()
		for _, s := range senders {
			if retry := s.limited(); retry != uint64(time.Minute/time.Millisecond) {
				t.Errorf("%s a direct charge retries after %d ms, want the minute until the budget holds a message again", after, retry)
			}
		}
	}
	refused("once the burst is spent")
	r.clock.advance(time.Minute)
	msg, _, _ := r.written(senderA)
	r.writeRecord(senderA, listenerwire.CatchupBudgetRecord{RefilledMicros: start + minute}, msg.Sequence, refill)
	refused("once a role send took the message of the first minute")
	r.clock.advance(time.Minute)
	senders[0].counted()
	requireRecord("the direct charge of the second minute's message", listenerwire.CatchupBudgetRecord{RefilledMicros: start + 2*minute})
	refused("once a direct charge took the message of the second minute")
}

// A stopped sender's record stays one refill time after its last write and no longer, on the
// server's own TTL: at 60 messages a minute and a burst of 10, refill time 10 s, a sender spends its
// whole burst at one moment of the service's clock and stops. 9 seconds after its last write the
// bucket still holds that write, with the empty balance; another sender writes then; and 15 seconds
// after the stopped sender's last write its key is gone and the bucket holds the other sender's
// alone. The service's clock has not moved, and the stopped sender's next charge is counted from a
// full budget, written conditional on 0.
func TestAStoppedSendersRecordStaysOneRefillTime(t *testing.T) {
	const why = "the server drops a record at its Nats-TTL on its own wall clock, which no test clock moves"
	r := newBudgetRig(t, 60, 10)
	r.start(0)
	r.start(1)
	stopped, late := r.sender(0, senderA), r.sender(1, senderB)
	for range 10 {
		stopped.counted()
	}
	last, _, _ := r.written(senderA)
	testwait.Span(t, time.Until(last.Time.Add(9*time.Second)), why)
	msg, held := r.stored(senderA)
	if since := time.Since(last.Time); since >= 10*time.Second {
		t.Fatalf("the read 9 s after the stopped sender's last write ended %v after it, past its TTL of 10s", since)
	}
	if !held || msg.Sequence != last.Sequence || r.decode(senderA, msg).Balance != 0 {
		t.Fatalf("9 s after the stopped sender's last write the bucket holds its record %t, want the one at %d with an empty balance", held, last.Sequence)
	}
	late.counted()
	testwait.Span(t, time.Until(last.Time.Add(15*time.Second)), why)
	if keys := r.keys(); !slices.Equal(keys, []string{keySubject(senderB)}) {
		t.Fatalf("15 s after the stopped sender's last write the bucket holds the keys %v, want only %s, the one sender that wrote within one refill time", keys, keySubject(senderB))
	}
	stopped.counted()
	if msg, record, _ := r.written(senderA); condition(msg) != "0" || record.Balance != 9 {
		t.Errorf("the first charge after the stopped sender's record expired was written conditional on %q with the balance %d, want 0 and 9, a full budget less one", condition(msg), record.Balance)
	}
}

// A budget write whose acknowledgement is lost takes one message or two, never more, and its
// charge is counted: catch-up writes a charge conditional on the key's last sequence, and once the
// first attempt goes unacknowledged it reads the record again and writes on what it reads, so
// whichever of the two attempts reaches the stream second is refused. The replica's proxy holds
// the first attempt back. In one row it holds the resend too and releases both in the order sent,
// so the first lands at 1, its acknowledgement coming after catch-up stopped waiting for it, and
// the resend is refused; the read after that refusal finds the record the first attempt stored and
// takes a second message, so the record ends at 2, conditional on 1, with the burst of 2 spent. In
// the other only the first is held, so the resend lands at 1 and is the record, with one message
// left, and the first, released after the answer, is refused. The operator's subscriptions see each
// attempt and the stream's answer to the second, which no caller waits for, so the test reads the
// record once that refusal has come.
func TestALostBudgetWriteAcknowledgementTakesOneMessageOrTwo(t *testing.T) {
	for _, row := range []struct {
		name        string
		resendFirst bool
		// at is the sequence the record ends at, condition the last sequence its write names and
		// balance what it holds.
		at        uint64
		condition string
		balance   uint64
	}{
		{"the first attempt lands and the resend is refused", false, 2, "1", 0},
		{"the resend lands and the first attempt is refused after it", true, 1, "0", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBudgetRig(t, 10, 2)
			p := r.start(0)
			s := r.sender(0, senderA)
			ctx := testnats.Context(t)
			operator := r.js.Conn()
			attempts, err := operator.SubscribeSync(keySubject(senderA))
			if err != nil {
				t.Fatalf("subscribe to the budget key's subject: %v", err)
			}
			answers, err := operator.SubscribeSync("_INBOX.>")
			if err != nil {
				t.Fatalf("subscribe to the store account's inboxes: %v", err)
			}
			if err := operator.FlushWithContext(ctx); err != nil {
				t.Fatalf("flush the operator's subscriptions: %v", err)
			}
			contains := ""
			if row.resendFirst {
				// The resend is made after the clock moves, so only the first attempt's record is
				// refilled to this moment.
				contains = fmt.Sprintf(`"t":%d`, r.clock.now().UnixMicro())
			}
			withheld := p.proxy.Withhold(keySubject(senderA), contains)
			t.Cleanup(withheld.Release)
			request := listenerwire.CatchupChargeRequest{RequestID: id.New(), Source: senderbudget.AgentSource}
			subject, body := s.subject(), encode(t, request)
			type reply struct {
				msg *natsgo.Msg
				err error
			}
			replies := make(chan reply, 1)
			go func() {
				msg, err := s.conn.RequestWithContext(ctx, subject, body)
				replies <- reply{msg, err}
			}()
			testwait.Receive(t, "catch-up's first write of the charge to be held back", withheld.Held())
			if row.resendFirst {
				r.clock.advance(time.Microsecond)
			} else {
				sent := 0
				testwait.Until(t, "catch-up to resend its unacknowledged write", func() (int, bool) {
					sent += p.writes(t, senderA)
					return sent, sent >= 2
				})
				withheld.Release()
			}
			got := testwait.Receive(t, "the charge's answer", replies)
			if got.err != nil {
				t.Fatalf("send the charge: %v", got.err)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupChargeAnswer](got.msg.Data)
			if err != nil || answer.RequestID != request.RequestID || answer.Result == nil || !answer.Result.Counted {
				t.Fatalf("the charge whose write was resent was answered %s (%v), want it counted", got.msg.Data, err)
			}
			withheld.Release()
			first, err := attempts.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read the attempt that reached the stream first: %v", err)
			}
			second, err := attempts.NextMsgWithContext(ctx)
			if err != nil {
				t.Fatalf("read the attempt that reached the stream second: %v", err)
			}
			for _, msg := range []*natsgo.Msg{first, second} {
				if msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" || msg.Header.Get(jetstream.MsgTTLHeader) != "12s" || msg.Header.Get(jetstream.MsgIDHeader) != "" {
					t.Errorf("an attempt of the budget write carries the headers %v, want the condition 0, the TTL 12s and no Nats-Msg-Id", msg.Header)
				}
			}
			var stored, refused struct {
				Sequence uint64              `json:"seq"`
				Error    *jetstream.APIError `json:"error"`
			}
			for found := 0; found < 2; {
				msg, err := answers.NextMsgWithContext(ctx)
				if err != nil {
					t.Fatalf("read the stream's answers to the two attempts: %v", err)
				}
				var into any
				switch msg.Subject {
				case first.Reply:
					into = &stored
				case second.Reply:
					into = &refused
				default:
					continue
				}
				if err := json.Unmarshal(msg.Data, into); err != nil {
					t.Fatalf("decode the stream's answer %q: %v", msg.Data, err)
				}
				found++
			}
			if stored.Error != nil || stored.Sequence != 1 {
				t.Errorf("the stream answered the attempt that reached it first %+v at %d, want it stored at 1", stored.Error, stored.Sequence)
			}
			if refused.Error == nil || (refused.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence && refused.Error.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
				t.Errorf("the stream answered the attempt that reached it second %+v at %d, want it refused as a write after the sequence it names", refused.Error, refused.Sequence)
			}
			atOne, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](first.Data)
			if err != nil || atOne.Balance != 1 {
				t.Errorf("the attempt stored at 1 holds %s (%v), want the balance 1", first.Data, err)
			}
			msg, record, _ := r.written(senderA)
			if msg.Sequence != row.at || condition(msg) != row.condition || record.Balance != row.balance {
				t.Errorf("the record is at %d, written conditional on %q, with the balance %d, want it at %d, conditional on %s, with the balance %d", msg.Sequence, condition(msg), record.Balance, row.at, row.condition, row.balance)
			}
		})
	}
}

// A charge whose write landed but whose acknowledgement does not come is answered counted, not
// unavailable, and takes two messages, never more: at a burst of 3 the replica's proxy holds back
// the stream's acknowledgement of a fresh sender's first write, stored at 1 with 2 messages left;
// once catch-up stops waiting for it, it reads that record and decides the charge again on it, so
// the record ends at 2, conditional on 1, with 1 message left.
func TestAChargeWhoseLandedWriteGoesUnacknowledgedIsCounted(t *testing.T) {
	r := newBudgetRig(t, 10, 3)
	p := r.start(0)
	s := r.sender(0, senderA)
	withheld := p.proxy.WithholdPublishAck(budgetStream, 1)
	t.Cleanup(withheld.Release)
	s.counted()
	if msg, record, _ := r.written(senderA); msg.Sequence != 2 || condition(msg) != "1" || record.Balance != 1 {
		t.Errorf("the record is at %d, written conditional on %q, with the balance %d, want it at 2, conditional on 1, with the balance 1", msg.Sequence, condition(msg), record.Balance)
	}
}
