//go:build unix

package fanouttest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The order a takeover keeps among its requests, read from its replica's trace of its storage
// connection (SocketTrace): the part of the trace a takeover of one partition sent (TakeoverWindow),
// the order its mailbox-fence deletes and its state reads keep
// (RequireMailboxFenceDeletesAfterTheirReads, RequireStateFromTheWitnessedCheckpoint), and the
// reads it sends together (RequireSentTogether).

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
		return e.Subject == mailbox && bytes.Contains(e.Header, copied) && e.Stored()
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
// partition's mailbox fence is written only after two reads, in this order, made since the fence's
// previous store or delete, or, for the install's first delete, since its read of the fence's
// current version: a read at ENVOY_MAILBOXES' leader whose answer is the message at the delete's
// sequence on the fence's subject; then, written once that answer was read, a STREAM.INFO of
// ENVOY_MAILBOXES, which its leader answers with the stream's identity, answered before the delete
// is written. A delete sent again after one of the same sequence that drew no answer is sent with
// no reads of its own (store's deleteVersion). It answers the deleted sequences, in the order first
// deleted.
func RequireMailboxFenceDeletesAfterTheirReads(t testing.TB, window []Exchange, partition uint32) []uint64 {
	t.Helper()
	subject := native.MailboxFenceSubject(uint64(partition))
	current := LastRead(subject)
	var deleted []uint64
	previous := -1
	for d, del := range window {
		if del.Subject != MailboxDelete {
			continue
		}
		seq := deletedSeq(t, d, del)
		resent := previous >= 0 && firstAnswer(window[previous]) >= del.Wrote && deletedSeq(t, previous, window[previous]) == seq
		previous = d
		if resent {
			continue
		}
		deleted = append(deleted, seq)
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
		read, identity := -1, -1
		for i, e := range window[:d] {
			last, ok := e.Last()
			if e.Wrote <= since || !ok || last.Read >= del.Wrote {
				continue
			}
			switch e.Subject {
			case MessageGet(native.MailboxStream):
				if msg, err := messageOf(last.Data); err == nil && msg.Subject == subject && msg.Seq == seq {
					read = i
				}
			case StreamInfo(native.MailboxStream):
				identity = i
			}
		}
		if read < 0 || identity < 0 || window[identity].Wrote <= firstAnswer(window[read]) {
			t.Fatalf("the delete at %d of the trace, of the mailbox-fence version at %d, was written after a read at the leader of that version (at %d, -1 for none) and a read of the identity of %s (at %d, -1 for none), each answered since the fence's last write or read at %d; want both, the identity read written once the version read was answered:\n%s",
				d, seq, read, native.MailboxStream, identity, since, Describe(window))
		}
	}
	return deleted
}

// deletedSeq is the sequence del, the request at d of a trace, deletes.
func deletedSeq(t testing.TB, d int, del Exchange) uint64 {
	t.Helper()
	var request struct {
		Seq uint64 `json:"seq"`
	}
	if err := json.Unmarshal(del.Data, &request); err != nil {
		t.Fatalf("the delete at %d of the trace is no delete by sequence, %q: %v", d, del.Data, err)
	}
	return request.Seq
}

// Request names a request a trace test looks for: its subject, and a fragment of its payload, ""
// for any payload.
type Request struct{ Subject, Data string }

// Since are the requests of exchanges written at or after mark (SocketTrace.Mark).
func Since(exchanges []Exchange, mark int) []Exchange {
	i := slices.IndexFunc(exchanges, func(e Exchange) bool { return e.Wrote >= mark })
	if i < 0 {
		return nil
	}
	return exchanges[i:]
}

// find is the index in window of the earliest request that req names and taken does not hold, or
// -1.
func find(window []Exchange, req Request, taken []int) int {
	for i, e := range window {
		if e.Subject == req.Subject && strings.Contains(string(e.Data), req.Data) && !slices.Contains(taken, i) {
			return i
		}
	}
	return -1
}

// firstAnswer is the position of e's first answer, or past every position where none came.
func firstAnswer(e Exchange) int {
	if len(e.Replies) == 0 {
		return math.MaxInt
	}
	return e.Replies[0].Read
}

// RequireSentTogether fails t unless window holds a request that each of requests names, a
// different one for each, the earliest such, and each two of them went out together: each was
// written before the other's first answer was read. what names the reads.
func RequireSentTogether(t testing.TB, what string, window []Exchange, requests ...Request) {
	t.Helper()
	var at []int
	for _, req := range requests {
		i := find(window, req, at)
		if i < 0 {
			t.Fatalf("%s: the trace holds no request on %s holding %q beside the %d found before it:\n%s", what, req.Subject, req.Data, len(at), Describe(window))
		}
		at = append(at, i)
	}
	for x, i := range at {
		for _, j := range at[x+1:] {
			a, b := window[i], window[j]
			if a.Wrote >= firstAnswer(b) || b.Wrote >= firstAnswer(a) {
				t.Fatalf("%s: the requests at %d (%s) and %d (%s) of the trace went out one after the other's answer, want both sent before either answer:\n%s",
					what, i, a.Subject, j, b.Subject, Describe(window))
			}
		}
	}
}

// RequireSentAfterAnswer fails t unless window's earliest request that then names was written
// once the earliest request that first names was answered. what names the two.
func RequireSentAfterAnswer(t testing.TB, what string, window []Exchange, first, then Request) {
	t.Helper()
	i, j := find(window, first, nil), find(window, then, nil)
	if i < 0 || j < 0 {
		t.Fatalf("%s: the trace holds a request on %s at %d and one on %s at %d (-1 for none), want both:\n%s", what, first.Subject, i, then.Subject, j, Describe(window))
	}
	if window[j].Wrote <= firstAnswer(window[i]) {
		t.Fatalf("%s: the request at %d (%s) was written before the answer to the one at %d (%s):\n%s", what, j, then.Subject, i, first.Subject, Describe(window))
	}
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

func RequireStateFromTheWitnessedCheckpoint(t testing.TB, window []Exchange, partition uint32) {
	t.Helper()
	checkpoint := StateSubject(listenerwire.CheckpointKey(partition))
	active := find(window, Request{StateSubject(store.OwnerKey(partition)), `"phase":"active"`}, nil)
	if active < 0 {
		t.Fatalf("the trace holds no activation of partition %d:\n%s", partition, Describe(window))
	}
	witness := -1
	var sequence uint64
	for i, e := range window[:active] {
		if e.Subject == checkpoint && bytes.Contains(e.Header, []byte(batchCommit)) && e.Stored() {
			witness = i
			reply, _ := e.Last()
			var ack struct {
				Sequence uint64 `json:"seq"`
			}
			_ = json.Unmarshal(reply.Data, &ack)
			sequence = ack.Sequence
		}
	}
	if witness < 0 {
		t.Fatalf("partition %d activated without an acknowledged checkpoint witness:\n%s", partition, Describe(window))
	}
	commit := window[witness]
	identity := headerValue(commit.Header, "Envoy-Checkpoint-Stream-Id")
	stored := headerValue(commit.Header, "Envoy-Checkpoint-Stored-Seq")
	if identity == "" || stored == "" {
		t.Fatalf("partition %d's witness lacks its stored-sequence or stream-identity proof:\n%s", partition, Describe(window))
	}
	prefixes := []string{store.ContextPrefix(partition), "authority." + strconv.FormatUint(uint64(partition), 10) + ".", "nonce." + strconv.FormatUint(uint64(partition), 10) + "."}
	if partition == listenerwire.RouterSlot {
		prefixes = []string{store.RoutingPrefix}
	}
	listed := map[string]bool{}
	for _, prefix := range prefixes {
		filter := StateSubject(prefix + ">")
		var pages []Exchange
		for _, e := range window[witness+1 : active] {
			var request struct {
				Filter string `json:"subjects_filter"`
			}
			if e.Subject == StreamInfo(StateStream) && json.Unmarshal(e.Data, &request) == nil && request.Filter == filter {
				pages = append(pages, e)
			}
		}
		if len(pages) == 0 {
			t.Fatalf("partition %d took an absence without a listing of %s:\n%s", partition, filter, Describe(window))
		}
		total := -1
		subjects := map[string]bool{}
		for _, e := range pages {
			last, ok := e.Last()
			var page struct {
				jetstream.StreamInfo
				Total  int             `json:"total"`
				Offset int             `json:"offset"`
				Error  json.RawMessage `json:"error"`
			}
			var request struct {
				Offset int `json:"offset"`
			}
			_ = json.Unmarshal(e.Data, &request)
			if !ok || json.Unmarshal(last.Data, &page) != nil || len(page.Error) != 0 || page.Config.Name != StateStream ||
				page.Config.Metadata[bus.StreamIDMetadataKey] != identity || page.State.LastSeq < sequence ||
				page.Cluster == nil || page.Cluster.Leader == "" || slices.ContainsFunc(page.Cluster.Replicas, func(peer *jetstream.PeerInfo) bool { return peer != nil && peer.Name == page.Cluster.Leader }) ||
				page.Offset != request.Offset || page.Total < 0 || total >= 0 && total != page.Total ||
				len(page.State.Subjects) != min(100000, page.Total-page.Offset) ||
				e.Wrote <= firstAnswer(commit) || last.Read >= window[active].Wrote {
				t.Fatalf("partition %d took a value or absence from an unproved listing of %s:\n%s", partition, filter, Describe(window))
			}
			total = page.Total
			for subject, count := range page.State.Subjects {
				if subjects[subject] || !bus.SubjectContains(filter, subject) || count == 0 {
					t.Fatalf("partition %d's listing of %s holds a repeated, unrelated or empty subject:\n%s", partition, filter, Describe(window))
				}
				subjects[subject], listed[subject] = true, true
			}
		}
		if len(subjects) != total {
			t.Fatalf("partition %d took an absence from an incomplete listing of %s:\n%s", partition, filter, Describe(window))
		}
	}
	delete(listed, checkpoint)
	received := map[string]bool{}
	chunks := 0
	for _, chunk := range window[witness+1 : active] {
		var request struct {
			Subjects []string `json:"multi_last"`
			Through  uint64   `json:"up_to_seq"`
		}
		if chunk.Subject != "$JS.API.DIRECT.GET."+StateStream || json.Unmarshal(chunk.Data, &request) != nil || !slices.Contains(request.Subjects, checkpoint) {
			continue
		}
		chunks++
		asked, answered := map[string]bool{}, map[string]bool{}
		for _, subject := range request.Subjects {
			if asked[subject] || subject != checkpoint && (!listed[subject] || received[subject]) {
				t.Fatalf("partition %d's state chunk asks for a repeated or unlisted subject:\n%s", partition, Describe(window))
			}
			asked[subject] = true
		}
		if request.Through != sequence || chunk.Wrote <= firstAnswer(commit) {
			t.Fatalf("partition %d's state chunk does not follow its exact checkpoint witness:\n%s", partition, Describe(window))
		}
		for i, reply := range chunk.Replies {
			if reply.Status != "" && reply.Status != "NATS/1.0" {
				if i != len(chunk.Replies)-1 || !strings.HasPrefix(reply.Status, "NATS/1.0 204") || headerValue(reply.Header, "Nats-Num-Pending") != "0" || len(answered) != len(asked) || reply.Read >= window[active].Wrote {
					t.Fatalf("partition %d used an incomplete state chunk:\n%s", partition, Describe(window))
				}
				continue
			}
			subject := headerValue(reply.Header, "Nats-Subject")
			seq, err := strconv.ParseUint(headerValue(reply.Header, "Nats-Sequence"), 10, 64)
			_, timeErr := time.Parse(time.RFC3339Nano, headerValue(reply.Header, "Nats-Time-Stamp"))
			operation := headerValue(reply.Header, "KV-Operation")
			if !asked[subject] || answered[subject] || err != nil || seq == 0 || seq > sequence || timeErr != nil || headerValue(reply.Header, "Nats-Stream") != StateStream ||
				operation != "" && operation != "DEL" && operation != "PURGE" {
				t.Fatalf("partition %d used an unsupported state value or absence:\n%s", partition, Describe(window))
			}
			if subject == checkpoint && (seq != sequence || !bytes.Equal(reply.Data, commit.Data) ||
				headerValue(reply.Header, "Envoy-Checkpoint-Stored-Seq") != stored || headerValue(reply.Header, "Envoy-Checkpoint-Stream-Id") != identity) {
				t.Fatalf("partition %d's state chunk lacks its full checkpoint witness:\n%s", partition, Describe(window))
			}
			answered[subject] = true
			if subject != checkpoint {
				received[subject] = true
			}
		}
		last, ok := chunk.Last()
		if !ok || !strings.HasPrefix(last.Status, "NATS/1.0 204") {
			t.Fatalf("partition %d used a state chunk without its successful terminator:\n%s", partition, Describe(window))
		}
	}
	if chunks == 0 || len(received) != len(listed) {
		t.Fatalf("partition %d did not prove every listed state value or marker:\n%s", partition, Describe(window))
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

func (e Exchange) Stored() bool {
	reply, ok := e.Last()
	if !ok {
		return false
	}
	var ack struct {
		Sequence uint64          `json:"seq"`
		Error    json.RawMessage `json:"error"`
	}
	return json.Unmarshal(reply.Data, &ack) == nil && ack.Sequence != 0 && len(ack.Error) == 0
}

type RequestKind struct {
	Name string
	Request
	Header, WithoutHeader, SubjectPrefix string
}

func ReplicaLossRequestKinds(mailboxes []string, wakeLane string, routed bool) []RequestKind {
	var kinds []RequestKind
	add := func(name, subject, data string) {
		kinds = append(kinds, RequestKind{Name: name, Request: Request{Subject: subject, Data: data}})
	}
	for p, mailbox := range mailboxes {
		token := strconv.Itoa(p)
		owner, checkpoint := StateSubject("owner."+token), StateSubject("checkpoint."+token)
		live := LivenessSubject(token)
		copyFence, mailboxFence := native.CopyFenceSubject(uint64(p)), native.MailboxFenceSubject(uint64(p))
		add("liveness direct", DirectLastGet(LivenessStream, live), "")
		add("owner index", StreamInfo(StateStream), IndexRead(owner))
		add("owner get", MessageGet(StateStream), LastRead(owner))
		add("owner write", owner, "{")
		add("checkpoint get", MessageGet(StateStream), LastRead(checkpoint))
		add("checkpoint write", checkpoint, "{")
		add("liveness index", StreamInfo(LivenessStream), IndexRead(live))
		add("liveness get", MessageGet(LivenessStream), LastRead(live))
		add("liveness write", live, "{")
		add("copy-fence get", MessageGet(bus.Stream), LastRead(copyFence))
		add("copy-fence write", copyFence, "{")
		add("mailbox-fence get", MessageGet(native.MailboxStream), LastRead(mailboxFence))
		add("mailbox-fence versions", MessageGet(native.MailboxStream), fmt.Sprintf(`"next_by_subj":%q`, mailboxFence))
		add("mailbox-fence write", mailboxFence, "{")
		for _, prefix := range []string{"context.", "authority.", "nonce.", "wake."} {
			add("state index", StreamInfo(StateStream), IndexRead(StateSubject(prefix+token+".>")))
		}
		add("state chunk", "$JS.API.DIRECT.GET."+StateStream, fmt.Sprintf(`"multi_last":[%q`, checkpoint))
		add("authority state", StateSubject("authority."+token+".INFRA"), "{")
		add("authority floor get", MessageGet(StateStream), LastRead(StateSubject("authority."+token+".INFRA")))
		add("authority floor index", StreamInfo(StateStream), IndexRead(StateSubject("authority."+token+".INFRA")))
		if !routed {
			durable := bus.Stream + ".envoy-fanout-p" + token
			add("source consumer", "$JS.API.CONSUMER.INFO."+durable, "")
			add("source pull", "$JS.API.CONSUMER.MSG.NEXT."+durable, `"expires":`)
			add("source batch", "$JS.API.CONSUMER.MSG.NEXT."+durable, `"no_wait":true`)
		} else {
			subject := "envoy.fanout.v1.route.partition." + token
			add("copy route", subject, `"step":"copy"`)
			add("commit route", subject, `"step":"commit"`)
		}
		for _, bucket := range []string{native.PresenceBucket, native.PositionsBucket} {
			durable := "KV_" + bucket + ".envoy-fanout-" + bucket + "-p" + token
			add("reader consumer", "$JS.API.CONSUMER.INFO."+durable, "")
			add("reader reset", "$JS.API.CONSUMER.RESET."+durable, `{"seq":`)
			add("reader pull", "$JS.API.CONSUMER.MSG.NEXT."+durable, `"expires":`)
			add("reader batch", "$JS.API.CONSUMER.MSG.NEXT."+durable, `"no_wait":true`)
		}
		add("mailbox head", MessageGet(native.MailboxStream), LastRead(mailbox))
		for _, marker := range []string{native.MarkerTerm, native.MarkerRegistration} {
			kinds = append(kinds, RequestKind{Name: "mailbox " + marker + " marker", Request: Request{Subject: mailbox}, Header: native.HeaderMarker + ": " + marker + "\r\n"})
		}
		kinds = append(kinds, RequestKind{Name: "mailbox copy", Request: Request{Subject: mailbox}, Header: native.HeaderSourceSeq + ": ", WithoutHeader: native.HeaderMarker + ": "})
		kinds = append(kinds, RequestKind{Name: "context state write", SubjectPrefix: StateSubject("context." + token + ".")})
		kinds = append(kinds, RequestKind{Name: "recovery point write", SubjectPrefix: StateSubject("point." + token + ".")})
		for _, subject := range []string{StateSubject("checkpoint." + token), mailbox} {
			stream := StateStream
			if subject == mailbox {
				stream = native.MailboxStream
			}
			add("empty-subject guard", StreamInfo(stream), IndexRead(subject))
		}
		add("copy-fence guard", StreamInfo(bus.Stream), IndexRead(native.CopyFenceSubject(uint64(p))))
		add("mailbox-fence guard", StreamInfo(native.MailboxStream), IndexRead(native.MailboxFenceSubject(uint64(p))))
	}
	for _, stream := range []string{StateStream, LivenessStream, bus.Stream, native.MailboxStream, topology.ControlStream, "KV_envoy_context_records", "KV_" + native.PresenceBucket, "KV_" + native.PositionsBucket} {
		add("stream status", StreamInfo(stream), "{}")
	}
	add("state bucket open", StreamInfo(StateStream), "")
	add("liveness bucket open", StreamInfo(LivenessStream), "")
	add("context record", MessageGet("KV_envoy_context_records"), `"last_by_subj":`)
	add("mailbox-fence delete", MailboxDelete, `"no_erase":true`)
	add("control-fence get", MessageGet(topology.ControlStream), LastRead(store.ControlFenceSubject))
	add("control-fence write", store.ControlFenceSubject, "{")
	add("control-fence guard", StreamInfo(topology.ControlStream), IndexRead(store.ControlFenceSubject))
	add("control pass get", MessageGet(topology.ControlStream), LastRead(store.ControlPassSubject))
	add("control pass index", StreamInfo(topology.ControlStream), IndexRead(store.ControlPassSubject))
	add("control predecessor", MessageGet(topology.ControlStream), `{"seq":`)
	add("authority pass get", MessageGet(bus.Stream), LastRead(native.AuthorityPassSubject))
	add("authority pass index", StreamInfo(bus.Stream), IndexRead(native.AuthorityPassSubject))
	add("control validation", store.ControlPassSubject, "")
	add("authority validation", native.AuthorityPassSubject, "")
	add("authority index get", MessageGet(bus.Stream), LastRead(native.AuthorityIndexSubject))
	add("authority index listing", StreamInfo(bus.Stream), IndexRead(native.AuthorityIndexSubject))
	add("authority index write", native.AuthorityIndexSubject, "{")
	add("notifications tip", MessageGet(bus.Stream), LastRead(">"))
	add("source read", MessageGet(bus.Stream), `{"seq":`)
	add("control pass", store.ControlPassSubject, "{")
	add("authority pass", native.AuthorityPassSubject, "{")
	kinds = append(kinds, RequestKind{Name: "wake store", Request: Request{Subject: wakeLane, Data: `{"event_id":`}, Header: jetstream.MsgIDHeader + ": "})
	if routed {
		owner, checkpoint, live := StateSubject("owner.router"), StateSubject("checkpoint.router"), LivenessSubject("router")
		add("router owner index", StreamInfo(StateStream), IndexRead(owner))
		add("router owner get", MessageGet(StateStream), LastRead(owner))
		add("router owner write", owner, "{")
		add("router checkpoint get", MessageGet(StateStream), LastRead(checkpoint))
		add("router checkpoint write", checkpoint, "{")
		add("router liveness direct", DirectLastGet(LivenessStream, live), "")
		add("router liveness index", StreamInfo(LivenessStream), IndexRead(live))
		add("router liveness get", MessageGet(LivenessStream), LastRead(live))
		add("router liveness write", live, "{")
		add("router fence get", MessageGet(bus.Stream), LastRead(native.CopyFencePrefix+"router"))
		add("router fence write", native.CopyFencePrefix+"router", "{")
		add("router fence guard", StreamInfo(bus.Stream), IndexRead(native.CopyFencePrefix+"router"))
		add("router checkpoint guard", StreamInfo(StateStream), IndexRead(checkpoint))
		kinds = append(kinds, RequestKind{Name: "router routing write", SubjectPrefix: StateSubject(store.RoutingPrefix)})
		add("router state index", StreamInfo(StateStream), IndexRead(StateSubject(store.RoutingPrefix+">")))
		add("router state chunk", "$JS.API.DIRECT.GET."+StateStream, fmt.Sprintf(`"multi_last":[%q`, checkpoint))
		add("router consumer", "$JS.API.CONSUMER.INFO."+bus.Stream+".envoy-fanout-router", "")
		add("router pull", "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".envoy-fanout-router", `"expires":`)
		add("router batch", "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".envoy-fanout-router", `"no_wait":true`)
	}
	return kinds
}

func LogTakeoverRequests(t testing.TB, window []Exchange, kinds []RequestKind, labels ...Label) {
	t.Helper()
	subjects, counts := map[string]int{}, map[string]int{}
	var problems strings.Builder
	for _, e := range window {
		subjects[e.Subject]++
		var matched []string
		for _, kind := range kinds {
			subject := e.Subject == kind.Subject || kind.SubjectPrefix != "" && strings.HasPrefix(e.Subject, kind.SubjectPrefix)
			payload := kind.Data == "" && len(e.Data) == 0 || kind.Data != "" && strings.Contains(string(e.Data), kind.Data) || kind.SubjectPrefix != "" || kind.Header != "" && kind.Data == ""
			if subject && payload && (kind.Header == "" || bytes.Contains(e.Header, []byte(kind.Header))) && (kind.WithoutHeader == "" || !bytes.Contains(e.Header, []byte(kind.WithoutHeader))) {
				matched = append(matched, kind.Name)
			}
		}
		if len(matched) != 1 {
			fmt.Fprintf(&problems, "%s %s matched %d request kinds %v\n", e.Subject, clip(e.Data), len(matched), matched)
		} else {
			counts[matched[0]]++
		}
	}
	describe := func(counts map[string]int) string {
		names := make([]string, 0, len(counts))
		for name := range counts {
			names = append(names, name)
		}
		slices.Sort(names)
		var out strings.Builder
		for _, name := range names {
			fmt.Fprintf(&out, "  %3d %s\n", counts[name], name)
		}
		return out.String()
	}
	t.Logf("takeover requests:\n%scounts per subject:\n%scounts per kind:\n%s", DescribeTakeover(window, labels...), describe(subjects), describe(counts))
	if problems.Len() != 0 {
		t.Fatalf("takeover request classification failed:\n%s", problems.String())
	}
}

// RequireTakeoverBranches fails t unless the takeover of partition in window ran its branches in
// their order and sent its independent reads together. Each read's answer must be held for the
// together checks to mean anything: window must come from a link that adds
// TakeoverRoundTrip to each round trip.
func RequireTakeoverBranches(t testing.TB, window []Exchange, partition uint32, labels ...Label) {
	t.Helper()
	requireTakeover(t, window, partition, true, labels...)
}

// RequireTakeoverOrder is RequireTakeoverBranches without its checks that independent reads went
// out together, for a window from a link that adds no latency: there a read's answer can arrive
// before a goroutine started beside it writes its own request, so those checks would measure the
// scheduler rather than the code.
func RequireTakeoverOrder(t testing.TB, window []Exchange, partition uint32, labels ...Label) {
	t.Helper()
	requireTakeover(t, window, partition, false, labels...)
}

func requireTakeover(t testing.TB, window []Exchange, partition uint32, together bool, labels ...Label) {
	t.Helper()
	owner := StateSubject(store.OwnerKey(partition))
	checkpoint := StateSubject(listenerwire.CheckpointKey(partition))
	live := LivenessSubject(store.LivenessKey(partition))
	copyFence, mailboxFence := native.CopyFenceSubject(uint64(partition)), native.MailboxFenceSubject(uint64(partition))
	ownerIndex := Request{StreamInfo(StateStream), IndexRead(owner)}
	acquiring := Request{owner, `"phase":"acquiring"`}
	active := Request{owner, `"phase":"active"`}
	direct := Request{DirectLastGet(LivenessStream, live), ""}
	fenceGet := Request{MessageGet(bus.Stream), LastRead(copyFence)}
	mailboxGet := Request{MessageGet(native.MailboxStream), LastRead(mailboxFence)}
	gone := find(window, direct, nil)
	if gone < 0 {
		t.Fatalf("the takeover holds no opening liveness read:\n%s", DescribeTakeover(window, labels...))
	}
	opening := Since(window, firstAnswer(window[gone])+1)
	reads := []Request{ownerIndex, fenceGet, mailboxGet, {MessageGet(StateStream), LastRead(checkpoint)}, direct}
	if partition == 0 {
		reads = append(reads, Request{MessageGet(topology.ControlStream), LastRead(store.ControlFenceSubject)})
	}
	if together {
		RequireSentTogether(t, "takeover opening reads", opening, reads...)
	}
	RequireSentAfterAnswer(t, "owner compare-and-set", opening, ownerIndex, acquiring)
	RequireSentAfterAnswer(t, "liveness guard after the free-check read", opening, direct, Request{StreamInfo(LivenessStream), IndexRead(live)})
	requireGuardBefore(t, "owner guard", opening, StateStream, owner, acquiring, true)
	requireGuardBefore(t, "free-check liveness guard", opening, LivenessStream, live, acquiring, true)
	if find(opening, Request{checkpoint, ""}, nil) >= 0 {
		requireGuardBefore(t, "initial checkpoint guard", opening, StateStream, checkpoint, Request{checkpoint, ""}, false)
	}

	acquired := find(opening, acquiring, nil)
	fencing := Since(opening, firstAnswer(opening[acquired])+1)
	RequireSentAfterAnswer(t, "copy-fence install", fencing, fenceGet, Request{copyFence, ""})
	RequireSentAfterAnswer(t, "ordered fence installs", fencing, Request{copyFence, ""}, mailboxGet)
	mailboxRead := fencing[find(fencing, mailboxGet, nil)]
	if reply, ok := mailboxRead.Last(); ok {
		if _, err := messageOf(reply.Data); err == nil {
			versions := Request{MessageGet(native.MailboxStream), NextRead(0, mailboxFence)}
			RequireSentAfterAnswer(t, "mailbox-fence versions", fencing, mailboxGet, versions)
			RequireSentAfterAnswer(t, "mailbox-fence install", fencing, versions, Request{mailboxFence, ""})
		}
	}
	requireGuardBefore(t, "copy-fence guard", fencing, bus.Stream, copyFence, Request{copyFence, ""}, false)
	requireGuardBefore(t, "mailbox-fence guard", fencing, native.MailboxStream, mailboxFence, Request{mailboxFence, ""}, false)
	if partition == 0 {
		controlGet := Request{MessageGet(topology.ControlStream), LastRead(store.ControlFenceSubject)}
		RequireSentAfterAnswer(t, "ordered control-fence install", fencing, Request{mailboxFence, ""}, controlGet)
		RequireSentAfterAnswer(t, "control-fence install", fencing, controlGet, Request{store.ControlFenceSubject, ""})
		RequireSentAfterAnswer(t, "activation after control fence", fencing, Request{store.ControlFenceSubject, ""}, active)
		requireGuardBefore(t, "control-fence guard", fencing, topology.ControlStream, store.ControlFenceSubject, Request{store.ControlFenceSubject, ""}, false)
	} else {
		RequireSentAfterAnswer(t, "activation after mailbox fence", fencing, Request{mailboxFence, ""}, active)
	}

	witness := slices.IndexFunc(fencing, func(e Exchange) bool {
		return e.Subject == checkpoint && bytes.Contains(e.Header, []byte(batchCommit))
	})
	if witness < 0 {
		t.Fatalf("the takeover holds no checkpoint witness commit:\n%s", DescribeTakeover(window, labels...))
	}
	state := fencing[witness:]
	var indexes []Request
	for _, prefix := range []string{store.ContextPrefix(partition), "authority." + strconv.FormatUint(uint64(partition), 10) + ".", "nonce." + strconv.FormatUint(uint64(partition), 10) + "."} {
		index := Request{StreamInfo(StateStream), IndexRead(StateSubject(prefix + ">"))}
		indexes = append(indexes, index)
		RequireSentAfterAnswer(t, "state index after its witness", state, Request{checkpoint, ""}, index)
		RequireSentAfterAnswer(t, "state chunk after its index", state, index, Request{"$JS.API.DIRECT.GET." + StateStream, checkpoint})
	}
	if together {
		RequireSentTogether(t, "witnessed state indexes", state, indexes...)
	}
	activated := find(fencing, active, nil)
	activation := Since(fencing, firstAnswer(fencing[activated])+1)
	if find(activation, Request{live, ""}, nil) >= 0 {
		RequireSentAfterAnswer(t, "first liveness renewal after its leader read", activation, Request{MessageGet(LivenessStream), LastRead(live)}, Request{live, ""})
		requireGuardBefore(t, "first-renewal liveness guard", activation, LivenessStream, live, Request{live, ""}, false)
	}
	mailbox := window[len(window)-1].Subject
	requireGuardBefore(t, "mailbox term-marker guard", activation, native.MailboxStream, mailbox, Request{mailbox, ""}, false)
	RequireTakeoverFenceDeletes(t, window, partition, labels...)
	RequireStateFromTheWitnessedCheckpoint(t, window, partition)
}

func requireGuardBefore(t testing.TB, what string, window []Exchange, stream, subject string, write Request, required bool) {
	t.Helper()
	end := find(window, write, nil)
	if end < 0 {
		t.Fatalf("%s: the trace holds no write on %s:\n%s", what, write.Subject, Describe(window))
	}
	index, get := IndexRead(subject), LastRead(subject)
	previous := -1
	guarded, needsGet, needsIndex := false, false, false
	fail := func(why string) {
		t.Fatalf("%s: %s:\n%s", what, why, Describe(window))
	}
	for i, e := range window[:end] {
		isIndex := e.Subject == StreamInfo(stream) && string(e.Data) == index
		isGet := e.Subject == MessageGet(stream) && string(e.Data) == get
		if !isIndex && !isGet {
			continue
		}
		if (guarded || isIndex) && previous >= 0 && e.Wrote <= firstAnswer(window[previous]) {
			fail("a guard read preceded the previous read's answer")
		}
		reply, ok := e.Last()
		if !ok {
			fail("a guard read drew no answer")
		}
		if isIndex {
			if needsGet {
				fail("a listed subject was not read at its leader")
			}
			var answer struct {
				jetstream.StreamInfo
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(reply.Data, &answer) != nil || answer.Config.Name != stream || len(answer.Error) != 0 {
				fail("a subject-index answer was unavailable")
			}
			guarded, needsIndex = true, false
			needsGet = answer.State.Subjects[subject] > 0
		} else {
			if guarded && (!needsGet || needsIndex) {
				fail("a leader read did not follow an index that listed the subject")
			}
			_, err := messageOf(reply.Data)
			needsGet = false
			needsIndex = err != nil
			required = required || needsIndex
		}
		previous = i
	}
	if required && !guarded || needsGet || needsIndex {
		fail("the write lacks a completed expect-empty guard")
	}
	if guarded && window[end].Wrote <= firstAnswer(window[previous]) {
		fail("the write preceded the guard's final answer")
	}
}

func ThroughReplacedDelete(t testing.TB, exchanges, window []Exchange, replaced uint64) []Exchange {
	t.Helper()
	start := slices.IndexFunc(exchanges, func(e Exchange) bool { return e.Wrote == window[0].Wrote && e.Subject == window[0].Subject })
	end := slices.IndexFunc(exchanges, func(e Exchange) bool {
		return e.Wrote > window[len(window)-1].Wrote && e.Subject == MailboxDelete && strings.HasPrefix(string(e.Data), fmt.Sprintf(`{"seq":%d,`, replaced))
	})
	if start < 0 || end < start {
		t.Fatalf("the trace holds no cleanup delete of the replaced mailbox-fence version at %d:\n%s", replaced, Describe(exchanges))
	}
	return exchanges[start : end+1]
}

func RequireTakeoverFenceDeletes(t testing.TB, window []Exchange, partition uint32, labels ...Label) {
	t.Helper()
	var own []Exchange
	for _, e := range window {
		if slot := PartitionOf(e, labels...); slot == "" || slot == strconv.FormatUint(uint64(partition), 10) {
			own = append(own, e)
		}
	}
	RequireMailboxFenceDeletesAfterTheirReads(t, own, partition)
}

func LogTakeoverCopy(t testing.TB, window []Exchange, renewed time.Time, storedAfter time.Duration) {
	t.Helper()
	copied := window[len(window)-1]
	reply, _ := copied.Last()
	t.Logf("first stored copy: mailbox %s, source_seq %s, server stored at %s (%v after renewal); request at %s, successful ACK at %s (%v after renewal)",
		copied.Subject, headerValue(copied.Header, native.HeaderSourceSeq), renewed.Add(storedAfter).Format(time.RFC3339Nano), storedAfter,
		copied.WroteAt.Format(time.RFC3339Nano), reply.ReadAt.Format(time.RFC3339Nano), reply.ReadAt.Sub(renewed))
}
