//go:build unix

package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The order a takeover keeps among its requests, read from its replica's trace of its storage
// connection (SocketTrace): the part of the trace a takeover of one partition sent (TakeoverWindow),
// and the order its mailbox-fence deletes and its state reads keep
// (RequireMailboxFenceDeletesAfterTheirReads, RequireStateFromTheWitnessedCheckpoint).

// TakeoverWindow is the part of exchanges, a replica's trace of its storage connection, that a
// takeover of partition sent: from the round of liveness reads whose read of the partition's key
// answered the key gone, to its store of the copy of the source at src into mailbox, both included.
// The round's reads go out together, so a read of another slot's key in it may be written before
// the partition's.
func TakeoverWindow(t testing.TB, exchanges []Exchange, partition uint32, mailbox string, src uint64) []Exchange {
	t.Helper()
	gone := slices.IndexFunc(exchanges, func(e Exchange) bool {
		last, ok := e.Last()
		return e.Subject == DirectLastGet(LivenessStream, LivenessSubject(store.LivenessKey(partition))) && ok && strings.HasPrefix(last.Status, "NATS/1.0 404")
	})
	if gone < 0 {
		t.Fatalf("the trace holds no read of partition %d's liveness key that found it gone:\n%s", partition, Describe(exchanges))
	}
	start := gone
	for start > 0 && strings.HasPrefix(exchanges[start-1].Subject, DirectLastGet(LivenessStream, "")) && answeredAfter(exchanges[start-1], exchanges[gone].Wrote) {
		start--
	}
	copied := []byte(native.HeaderSourceSeq + ": " + strconv.FormatUint(src, 10) + "\r\n")
	end := slices.IndexFunc(exchanges[gone:], func(e Exchange) bool {
		return e.Subject == mailbox && bytes.Contains(e.Header, copied)
	})
	if end < 0 {
		t.Fatalf("the trace holds no copy of the source at %d into %s after the liveness read:\n%s", src, mailbox, Describe(exchanges[start:]))
	}
	return exchanges[start : gone+end+1]
}

// answeredAfter reports whether e's first answer was read after position at, or none was.
func answeredAfter(e Exchange, at int) bool {
	return len(e.Replies) == 0 || e.Replies[0].Read > at
}

// Describe is exchanges, one line each: its index, its position, when it was written from the
// first's write, its subject and request, and its last answer's position, time and status.
func Describe(exchanges []Exchange) string {
	if len(exchanges) == 0 {
		return "  (no request)\n"
	}
	origin := exchanges[0].WroteAt
	var out strings.Builder
	for i, e := range exchanges {
		fmt.Fprintf(&out, "  %3d @%-5d %10v %s %s", i, e.Wrote, e.WroteAt.Sub(origin).Round(10*time.Microsecond), e.Subject, clip(e.Data))
		if last, ok := e.Last(); ok {
			fmt.Fprintf(&out, " -> @%d %v %q %s", last.Read, last.ReadAt.Sub(origin).Round(10*time.Microsecond), last.Status, clip(last.Data))
		}
		out.WriteString("\n")
	}
	return out.String()
}

// clip is data on one line, cut at 100 bytes.
func clip(data []byte) string {
	s := strings.ReplaceAll(string(data), "\r\n", " ")
	if len(s) > 100 {
		s = s[:100] + "…"
	}
	return s
}

// MailboxDelete is the subject of fan-out's delete of a message of ENVOY_MAILBOXES.
const MailboxDelete = "$JS.API.STREAM.MSG.DELETE." + native.MailboxStream

// RequireMailboxFenceDeletesAfterTheirReads fails t unless each delete in window of a version of
// partition's mailbox fence is written only once two reads written since the fence's previous store
// or delete, or, for the install's first delete, since its read of the fence's current version,
// were answered: a read at ENVOY_MAILBOXES' leader whose answer is the message at the delete's
// sequence on the fence's subject, and a STREAM.INFO of ENVOY_MAILBOXES, which its leader answers
// with the stream's identity. It answers the deleted sequences, in the order deleted.
func RequireMailboxFenceDeletesAfterTheirReads(t testing.TB, window []Exchange, partition uint32) []uint64 {
	t.Helper()
	subject := native.MailboxFenceSubject(uint64(partition))
	current := LastRead(subject)
	var deleted []uint64
	for d, del := range window {
		if del.Subject != MailboxDelete {
			continue
		}
		var request struct {
			Seq uint64 `json:"seq"`
		}
		if err := json.Unmarshal(del.Data, &request); err != nil {
			t.Fatalf("the delete at %d of the trace is no delete by sequence, %q: %v", d, del.Data, err)
		}
		deleted = append(deleted, request.Seq)
		since := -1
		for i := d - 1; i >= 0 && since < 0; i-- {
			e := window[i]
			switch {
			case e.Subject == subject, e.Subject == MailboxDelete, e.Subject == MessageGet(native.MailboxStream) && string(e.Data) == current:
				since = e.Wrote
				if last, ok := e.Last(); ok {
					since = last.Read
				}
			}
		}
		read, identity := false, false
		for _, e := range window[:d] {
			last, ok := e.Last()
			if e.Wrote <= since || !ok || last.Read >= del.Wrote {
				continue
			}
			switch e.Subject {
			case MessageGet(native.MailboxStream):
				msg, err := messageOf(last.Data)
				read = read || err == nil && msg.Subject == subject && msg.Seq == request.Seq
			case StreamInfo(native.MailboxStream):
				identity = true
			}
		}
		if !read || !identity {
			t.Fatalf("the delete at %d of the trace, of the mailbox-fence version at %d, was written with a read at the leader of that version answered before it %t and a read of the identity of %s answered before it %t, since the fence's last write or read at %d; want both:\n%s",
				d, request.Seq, read, native.MailboxStream, identity, since, Describe(window))
		}
	}
	return deleted
}

// storedMessage is the message a stream message get answers.
type storedMessage struct {
	Subject string `json:"subject"`
	Seq     uint64 `json:"seq"`
}

// messageOf is the message data, a stream message get's answer, holds.
func messageOf(data []byte) (storedMessage, error) {
	var answer struct {
		Message *storedMessage `json:"message"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return storedMessage{}, err
	}
	if answer.Message == nil {
		return storedMessage{}, fmt.Errorf("the answer %q holds no message", data)
	}
	return *answer.Message, nil
}

// batchCommit is the header that marks the last message of a NATS atomic batch.
const batchCommit = "Nats-Batch-Commit:"

// RequireStateFromTheWitnessedCheckpoint fails t unless window reads partition's state, and each
// chunk of it, a direct get of envoy_fanout's stream that names the partition's checkpoint among
// its multi_last subjects, whose answers are the state values the takeover takes, is answered with
// the checkpoint at the witnessed revision: the sequence that the answer to the commit of the
// checkpoint's rewrite acknowledged, read before the chunk was written.
func RequireStateFromTheWitnessedCheckpoint(t testing.TB, window []Exchange, partition uint32) {
	t.Helper()
	checkpoint := StateSubject(store.CheckpointKey(partition))
	chunks := 0
	for c, chunk := range window {
		var request struct {
			Subjects []string `json:"multi_last"`
		}
		if chunk.Subject != "$JS.API.DIRECT.GET."+StateStream || json.Unmarshal(chunk.Data, &request) != nil || !slices.Contains(request.Subjects, checkpoint) {
			continue
		}
		chunks++
		var witnessed uint64
		for _, e := range window[:c] {
			last, ok := e.Last()
			if e.Subject != checkpoint || !bytes.Contains(e.Header, []byte(batchCommit)) || !ok || last.Read >= chunk.Wrote {
				continue
			}
			var ack struct {
				Seq uint64 `json:"seq"`
			}
			if json.Unmarshal(last.Data, &ack) == nil {
				witnessed = ack.Seq
			}
		}
		carried := slices.ContainsFunc(chunk.Replies, func(r Reply) bool {
			return headerValue(r.Header, "Nats-Subject") == checkpoint && headerValue(r.Header, "Nats-Sequence") == strconv.FormatUint(witnessed, 10)
		})
		if witnessed == 0 || !carried {
			t.Fatalf("the state chunk at %d of the trace was answered with %s at the witnessed revision %t; the revision, from the answer to the rewrite's commit read before the chunk was written, is %d (0 for none):\n%s",
				c, checkpoint, carried, witnessed, Describe(window))
		}
	}
	if chunks == 0 {
		t.Fatalf("the takeover read no chunk of partition %d's state:\n%s", partition, Describe(window))
	}
}

// headerValue is the value of the first line of header, a message's header block, that names key.
func headerValue(header []byte, key string) string {
	for _, line := range strings.Split(string(header), "\r\n") {
		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), key) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
