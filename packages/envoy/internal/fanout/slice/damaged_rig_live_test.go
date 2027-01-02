//go:build natslive && unix

package slice

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) readsOfMailboxes(name string, take func(seq uint64, answer []byte) []byte) jetstream.JetStream {
	r.t.Helper()
	return r.intercepted(name, func(target string, req *nats.Msg) bool {
		if target != "$JS.API.STREAM.MSG.GET."+native.MailboxStream {
			return false
		}
		answer, err := r.conn.Request(target, req.Data, 5*time.Second)
		if err != nil {
			return true
		}
		var found struct{ Message struct{ Seq uint64 } }
		_ = json.Unmarshal(answer.Data, &found)
		_ = req.Respond(take(found.Message.Seq, answer.Data))
		return true
	})
}

var unreadable = []byte(`{"error":{"code":500,"err_code":10051,"description":"the message block does not open"}}`)

func (r *rig) damaged(name string, seqs ...uint64) jetstream.JetStream {
	r.t.Helper()
	return r.readsOfMailboxes(name, func(seq uint64, answer []byte) []byte {
		if slices.Contains(seqs, seq) {
			return unreadable
		}
		return answer
	})
}

// listedAlone is a leader that still counts an entry which its index of subjects and its reads have lost.
func (r *rig) listedAlone(name string, lost uint64, unread ...uint64) jetstream.JetStream {
	r.t.Helper()
	r.drop(native.MailboxStream, lost)
	return r.intercepted(name, func(target string, req *nats.Msg) bool {
		get, info := "$JS.API.STREAM.MSG.GET."+native.MailboxStream, "$JS.API.STREAM.INFO."+native.MailboxStream
		if target != get && target != info {
			return false
		}
		answer, err := r.conn.Request(target, req.Data, 5*time.Second)
		if err != nil {
			return true
		}
		var found struct{ Message struct{ Seq uint64 } }
		_ = json.Unmarshal(answer.Data, &found)
		if target == info {
			var told, state map[string]json.RawMessage
			_ = json.Unmarshal(answer.Data, &told)
			_ = json.Unmarshal(told["state"], &state)
			delete(state, "num_deleted")
			delete(state, "deleted")
			told["state"], _ = json.Marshal(state)
			answer.Data, _ = json.Marshal(told)
		} else if slices.Contains(unread, found.Message.Seq) {
			answer.Data = unreadable
		}
		_ = req.Respond(answer.Data)
		return true
	})
}

func (r *rig) ownerReading(process string, js jetstream.JetStream) *running {
	r.t.Helper()
	d := r.takeover(process)
	d.Mailboxes = js
	start := testwait.Receive(r.t, "the slice to be taken", r.takingWith(d))
	return r.runner(start, func(_ *Config, d *Dependencies) {
		leader := look.NewStreamLeader(js, native.MailboxStream)
		writer := copywrite.New(js, copywrite.Config{MailboxID: r.mailboxID, QuietOpen: 4})
		r.t.Cleanup(func() {
			ended, cancel := context.WithCancel(context.Background())
			cancel()
			_ = writer.Close(ended)
		})
		d.Mailboxes, d.Writer = js, writer
		d.OwnCopies = look.NewMailboxes(leader, leader, look.Config{
			Judge: look.NewJudge(), Loss: r.stores.Mailboxes.Now.Loss, SignPause: 20 * time.Millisecond, Retry: 20 * time.Millisecond, WrongRetry: 100 * time.Millisecond,
		})
	})
}

func (r *rig) wantBehind(session string, damaged, message uint64) (gap uint64) {
	r.t.Helper()
	after := slices.DeleteFunc(r.copies(session), func(c storedCopy) bool { return c.seq <= damaged })
	if len(after) != 2 || after[0].header.MailboxBefore != damaged || after[0].header.Kind != native.SessionLiveGap ||
		r.gapAt(after[0].seq).Reason != native.FanoutGapRowLost || after[1].header.LogSeq != message {
		r.t.Fatalf("behind copy %d, which nobody can read, stand %+v of %v, want one gap for a lost row that names it, and then message %d", damaged, after, r.entriesOf(session), message)
	}
	return after[0].seq
}
