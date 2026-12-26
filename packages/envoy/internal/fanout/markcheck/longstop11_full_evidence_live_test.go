//go:build natslive

package markcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/batchjson"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

type ls11WriterEvidence struct {
	Server     string
	Client     uint64
	Publishes  []testnats.PublishEvidence
	Ingress    []testnats.IngressPublish
	Exchanges  []fanouttest.Exchange
	Reconnects uint64
	CutAt      time.Time
	Ended      bool
}

func (o *ls11Observer) evidence(t *testing.T) ls11WriterEvidence {
	t.Helper()
	out := ls11WriterEvidence{Server: o.server, Client: o.client, Publishes: o.raw.Evidence(), Exchanges: o.trace.Exchanges()}
	out.Reconnects = o.conn.Stats().Reconnects
	out.CutAt, out.Ended = o.cutAt, o.ended
	for _, recorder := range o.ingress {
		for _, entry := range recorder.Publishes(t) {
			if entry.Server == o.server && entry.Client == o.client {
				out.Ingress = append(out.Ingress, entry)
			}
		}
	}
	slices.SortStableFunc(out.Ingress, func(a, b testnats.IngressPublish) int { return a.At.Compare(b.At) })
	return out
}

func ls11PairedReply(e fanouttest.Exchange) (fanouttest.Reply, error) {
	if len(e.Replies) != 1 || e.Wrote < 0 || e.Replies[0].Read <= e.Wrote {
		return fanouttest.Reply{}, errors.New("request has a missing, duplicate or causally unordered reply")
	}
	r := e.Replies[0]
	if len(r.Header) != 0 || r.Status != "" && r.Status != "NATS/1.0" {
		return r, errors.New("request has an unqualified transport/status reply")
	}
	return r, nil
}

func ls11TracePublishes(publishes []testnats.PublishEvidence, exchanges []fanouttest.Exchange) (map[int]fanouttest.Exchange, error) {
	var requests []fanouttest.Exchange
	for _, e := range exchanges {
		if strings.HasPrefix(e.Subject, ls11Prefix) {
			requests = append(requests, e)
		}
	}
	out := map[int]fanouttest.Exchange{}
	next := 0
	seenReplies := map[string]bool{}
	for i, p := range publishes {
		if !strings.HasPrefix(p.Subject, ls11Prefix) || p.Reply == "" {
			continue
		}
		if seenReplies[p.Reply] || next == len(requests) {
			return out, fmt.Errorf("publish %d has a reused reply subject or missing socket request", i)
		}
		seenReplies[p.Reply] = true
		e := requests[next]
		next++
		if p.Subject != e.Subject || !bytes.Equal(p.Header, e.Header) || !bytes.Equal(p.Data, e.Data) {
			return out, fmt.Errorf("publish %d differs from its ordered socket request", i)
		}
		out[i] = e
	}
	if next != len(requests) {
		return out, errors.New("socket requests have no complete proxy publish evidence")
	}
	return out, nil
}

func ls11SingleOutcome(e fanouttest.Exchange) (string, uint64, error) {
	r, err := ls11PairedReply(e)
	if err != nil {
		return "unresolved", 0, err
	}
	var answer struct {
		Stream   string           `json:"stream"`
		Sequence uint64           `json:"seq"`
		Batch    string           `json:"batch"`
		Count    int              `json:"count"`
		Error    *natsgo.APIError `json:"error"`
	}
	if json.Unmarshal(r.Data, &answer) != nil || answer.Batch != "" || answer.Count != 0 || answer.Stream != "" && answer.Stream != ls11Stream {
		return "unresolved", 0, errors.New("nonbatch write has an ambiguous stream/batch response")
	}
	if answer.Error != nil {
		if answer.Sequence != 0 || answer.Error.Code <= 0 || answer.Error.ErrorCode == 0 {
			return "unresolved", 0, errors.New("nonbatch refusal has ambiguous numeric identity")
		}
		if answer.Error.Code == 503 && answer.Error.ErrorCode == 10077 && answer.Error.Description == "maximum bytes exceeded" {
			return "maximum-bytes refusal", 0, nil
		}
		return "other server refusal", 0, nil
	}
	if answer.Stream != ls11Stream || answer.Sequence == 0 {
		return "unresolved", 0, errors.New("nonbatch write has no explicit acknowledgement")
	}
	return "admitted", answer.Sequence, nil
}

type ls11AcceptedCheckpoint struct {
	Server                           string
	Client                           uint64
	Batch                            string
	Ordinal                          int
	Sequence                         uint64
	Subject                          string
	Header, Data                     []byte
	IngressAt, AttemptAt, AnsweredAt time.Time
	Terminal                         fanouttest.Exchange
}

func ls11CheckpointCensus(writers []ls11WriterEvidence) ([]ls11AcceptedCheckpoint, error) {
	var out []ls11AcceptedCheckpoint
	seenSequences := map[uint64]bool{}
	for _, w := range writers {
		if w.Ended {
			delivered, err := ls11DeliveredWriter(w)
			if err != nil {
				return out, err
			}
			w = delivered
		}
		traced, err := ls11TracePublishes(w.Publishes, w.Exchanges)
		if err != nil {
			return out, err
		}
		if w.Server == "" || w.Client == 0 || w.Reconnects != 0 || len(w.Publishes) != len(w.Ingress) {
			return out, fmt.Errorf("writer %s/%d has missing raw delivery: %d publishes, %d ingress", w.Server, w.Client, len(w.Publishes), len(w.Ingress))
		}
		raw := make([]testnats.Publish, 0, len(w.Publishes))
		for i, p := range w.Publishes {
			in := w.Ingress[i]
			if in.Server != w.Server || in.Client != w.Client || p.Subject != in.Subject || !bytes.Equal(p.Data, in.Data) {
				return out, fmt.Errorf("writer %s/%d publish %d has a different ingress identity, subject or body", w.Server, w.Client, i)
			}
			header := natsgo.Header(nil)
			if len(p.Header) != 0 {
				header, err = natsgo.DecodeHeadersMsg(p.Header)
				if err != nil {
					return out, err
				}
			}
			if !reflect.DeepEqual(header, in.Header) {
				return out, fmt.Errorf("writer %s/%d publish %d has different ingress headers", w.Server, w.Client, i)
			}
			raw = append(raw, p.Publish)
			if header.Get("Nats-Batch-Id") != "" {
				continue
			}
			e, found := traced[i]
			if !found {
				return out, errors.New("nonbatch state write has no paired socket exchange")
			}
			outcome, sequence, err := ls11SingleOutcome(e)
			if err != nil {
				return out, err
			}
			if outcome == "admitted" && p.Subject == ls11Prefix+listenerwire.CheckpointKey(0) {
				if seenSequences[sequence] {
					return out, errors.New("accepted checkpoint sequence is duplicated")
				}
				seenSequences[sequence] = true
				out = append(out, ls11AcceptedCheckpoint{Server: w.Server, Client: w.Client, Sequence: sequence, Subject: p.Subject, Header: p.Header, Data: p.Data, IngressAt: in.At, AttemptAt: e.WroteAt, AnsweredAt: e.Replies[0].ReadAt, Terminal: e})
			}
		}
		batches, err := ls11JoinBatches(raw, w.Ingress, w.Exchanges)
		if err != nil {
			return out, err
		}
		for _, b := range batches {
			if b.Disposition == "refused at first member" {
				if len(b.Entries) != 1 || b.Entries[0].Exchange == nil {
					return out, errors.New("opening refusal has no complete first request")
				}
				if _, _, err := ls11SingleOutcome(*b.Entries[0].Exchange); err != nil {
					return out, err
				}
				continue
			}
			outcome, sequence := ls11Outcome(b)
			if outcome == "unresolved" {
				return out, fmt.Errorf("batch %s has an unresolved complete terminal outcome", b.ID)
			}
			if outcome != "admitted" {
				continue
			}
			terminal := *b.Entries[len(b.Entries)-1].Exchange
			for _, entry := range b.Entries {
				if entry.Subject != ls11Prefix+listenerwire.CheckpointKey(0) {
					continue
				}
				seq := sequence - uint64(len(b.Entries)) + uint64(entry.Ordinal)
				if seenSequences[seq] {
					return out, errors.New("accepted checkpoint sequence is duplicated")
				}
				seenSequences[seq] = true
				out = append(out, ls11AcceptedCheckpoint{Server: w.Server, Client: w.Client, Batch: b.ID, Ordinal: entry.Ordinal, Sequence: seq, Subject: entry.Subject, Header: entry.Header, Data: entry.Data, IngressAt: entry.At, AttemptAt: terminal.WroteAt, AnsweredAt: terminal.Replies[0].ReadAt, Terminal: terminal})
			}
		}
	}
	slices.SortFunc(out, func(a, b ls11AcceptedCheckpoint) int {
		if a.Sequence < b.Sequence {
			return -1
		}
		if a.Sequence > b.Sequence {
			return 1
		}
		return 0
	})
	return out, nil
}

func ls11HeldCheckpoints(records []ls11AcceptedCheckpoint, frontier time.Time, first, last uint64, release time.Time, firstSource uint64) error {
	seenFirst, seenLast := false, false
	for _, record := range records {
		if record.Sequence > last {
			continue
		}
		seenFirst = seenFirst || record.Sequence == first
		seenLast = seenLast || record.Sequence == last
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](record.Data)
		if record.Sequence < first && err == nil && checkpoint.EndsFrontierAt.IsZero() {
			continue
		}
		if err != nil || !checkpoint.EndsFrontierAt.Equal(frontier) {
			return fmt.Errorf("accepted held checkpoint %d drops or moves the frontier: %v", record.Sequence, err)
		}
		if record.AttemptAt.IsZero() || record.AnsweredAt.Before(record.AttemptAt) || record.AttemptAt.Before(release) && checkpoint.SourceSeq >= firstSource {
			return fmt.Errorf("accepted held checkpoint %d has unproved timing or constrained-source progress", record.Sequence)
		}
	}
	if !seenFirst || !seenLast {
		return errors.New("complete accepted checkpoint census does not reach both held-state endpoints")
	}
	return nil
}

func ls11Inventory(b ls11Baseline) error {
	if len(b.Messages) == 0 || b.State.First == 0 || b.State.Last < b.State.First || len(b.State.Lost) != 0 {
		return errors.New("inventory has no complete loss-free stored range")
	}
	counts := map[string]uint64{}
	sequences := map[uint64]bool{}
	var total uint64
	for i, m := range b.Messages {
		if m.Subject == "" || m.Time.IsZero() || m.Sequence < b.State.First || m.Sequence > b.State.Last || i > 0 && b.Messages[i-1].Sequence >= m.Sequence {
			return errors.New("inventory has an invalid, duplicate or unordered stored message")
		}
		sequences[m.Sequence] = true
		counts[m.Subject]++
		total += uint64(topology.StoredRecordBytes(len(m.Subject), len(m.Header), len(m.Data)))
	}
	if b.Messages[0].Sequence != b.State.First || !b.Messages[0].Time.Equal(b.State.FirstTime) || b.Messages[len(b.Messages)-1].Sequence != b.State.Last || !b.Messages[len(b.Messages)-1].Time.Equal(b.State.LastTime) ||
		total != b.State.Bytes || uint64(len(b.Messages)) != b.State.Messages || uint64(len(counts)) != b.State.NumSubjects || !reflect.DeepEqual(counts, b.Subjects) ||
		uint64(len(b.State.Deleted)) != b.State.NumDeleted || b.State.Last-b.State.First+1-b.State.Messages != b.State.NumDeleted {
		return errors.New("inventory range, times, bytes, message/subject totals or deletion counts disagree")
	}
	for i, seq := range b.State.Deleted {
		if seq < b.State.First || seq > b.State.Last || sequences[seq] || i > 0 && b.State.Deleted[i-1] >= seq {
			return errors.New("inventory deletion list is incomplete, unordered or names a stored message")
		}
	}
	return nil
}

func ls11StartRouted(t *testing.T, h *heldRun) *fanouttest.SocketTrace {
	t.Helper()
	trace := &fanouttest.SocketTrace{}
	conn, err := testnats.AwaitConnectSeed(t, h.r.Servers[0].URL(), h.r.OperatorSeed(ls11Stream), trace.Dialer())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	sub, err := conn.Subscribe(ls11Prefix+">", func(*natsgo.Msg) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return trace
}

func ls11RoutedBatch(batch ls11Batch, deliveries []fanouttest.SocketDelivery) ([]fanouttest.SocketDelivery, error) {
	if len(batch.Entries) == 0 || batch.ID == "" {
		return nil, errors.New("routed join requires a complete candidate batch")
	}
	matched := make([]*fanouttest.SocketDelivery, len(batch.Entries))
	positions := make([]int, len(batch.Entries))
	conn := 0
	for i := range deliveries {
		d := deliveries[i]
		if !strings.HasPrefix(d.Subject, ls11Prefix) || len(d.Header) == 0 {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(d.Header)
		if err != nil {
			return nil, err
		}
		if header.Get("Nats-Batch-Id") != batch.ID {
			continue
		}
		ordinal, err := strconv.Atoi(header.Get("Nats-Batch-Sequence"))
		if err != nil || ordinal < 1 || ordinal > len(batch.Entries) || matched[ordinal-1] != nil {
			return nil, fmt.Errorf("routed batch %s has an invalid or duplicate ordinal %d", batch.ID, ordinal)
		}
		if conn != 0 && d.Conn != conn {
			return nil, fmt.Errorf("routed batch %s spans observer connections", batch.ID)
		}
		conn = d.Conn
		entry := batch.Entries[ordinal-1]
		if d.Subject != entry.Subject || !bytes.Equal(d.Data, entry.Data) {
			return nil, fmt.Errorf("routed member %d differs in subject or body", ordinal)
		}
		rawHeader, err := natsgo.DecodeHeadersMsg(entry.Header)
		if err != nil {
			return nil, err
		}
		stripped, err := ls11StripRequestInfo(d.Header)
		if err != nil || !bytes.Equal(stripped, entry.Header) || len(rawHeader.Values("Nats-Request-Info")) != 0 {
			return nil, fmt.Errorf("routed member %d has unexpected raw header changes: %v", ordinal, err)
		}
		copy := d
		matched[ordinal-1] = &copy
		positions[ordinal-1] = i
	}
	out := make([]fanouttest.SocketDelivery, len(batch.Entries))
	for i, d := range matched {
		if d == nil || i > 0 && (positions[i-1] >= positions[i] || matched[i-1].Read > d.Read) {
			return nil, fmt.Errorf("routed batch %s is incomplete or unordered at member %d", batch.ID, i+1)
		}
		out[i] = *d
	}
	return out, nil
}

func ls11RoutedAdmission(batch ls11Batch, routed []fanouttest.SocketDelivery, revision uint64) (uint64, uint64, error) {
	var err error
	routed, err = ls11RoutedBatch(batch, routed)
	if err != nil {
		return 0, 0, err
	}
	if _, _, err := ls11Admission(batch, revision); err != nil {
		return 0, 0, err
	}
	if len(routed) != len(batch.Entries) {
		return 0, 0, errors.New("routed admission lacks every batch member")
	}
	var full, without uint64
	for i, d := range routed {
		entry := batch.Entries[i]
		if d.Subject != entry.Subject || !bytes.Equal(d.Data, entry.Data) || len(d.Header) < len(entry.Header) {
			return 0, 0, errors.New("routed admission member does not match raw candidate")
		}
		size := uint64(topology.StoredRecordBytes(len(d.Subject), len(d.Header), len(d.Data)))
		if ^uint64(0)-full < size {
			return 0, 0, errors.New("routed admission size overflows")
		}
		full += size
		without += size
		if i == len(routed)-1 {
			body, err := batchjson.RemoveFrontier(d.Data)
			if err != nil {
				return 0, 0, err
			}
			without -= uint64(len(d.Data) - len(body))
		}
	}
	return full, without, nil
}

func ls11StripRequestInfo(header []byte) ([]byte, error) {
	if !bytes.HasPrefix(header, []byte("NATS/1.0\r\n")) || !bytes.HasSuffix(header, []byte("\r\n\r\n")) {
		return nil, errors.New("routed header has an invalid framing block")
	}
	out := make([]byte, 0, len(header))
	seen := false
	for _, line := range bytes.SplitAfter(header, []byte("\r\n")) {
		if !bytes.HasPrefix(line, []byte("Nats-Request-Info: ")) {
			out = append(out, line...)
			continue
		}
		if seen {
			return nil, errors.New("routed header repeats Nats-Request-Info")
		}
		seen = true
		value := bytes.TrimSuffix(bytes.TrimPrefix(line, []byte("Nats-Request-Info: ")), []byte("\r\n"))
		var fields map[string]json.RawMessage
		if json.Unmarshal(value, &fields) != nil || len(fields["acc"]) == 0 {
			return nil, errors.New("routed header has unreadable account request information")
		}
		for key := range fields {
			switch key {
			case "acc", "svc", "rtt":
			default:
				return nil, fmt.Errorf("routed request information has an unqualified field %q", key)
			}
		}
	}
	if !seen {
		return nil, errors.New("routed header lacks Nats-Request-Info")
	}
	return out, nil
}

func ls11AwaitRouted(t *testing.T, trace *fanouttest.SocketTrace, batch ls11Batch) []fanouttest.SocketDelivery {
	t.Helper()
	var out []fanouttest.SocketDelivery
	testwait.Until(t, "the passive store-account subscriber to receive every actual batch member", func() (string, bool) {
		var err error
		out, err = ls11RoutedBatch(batch, trace.Deliveries())
		if err != nil {
			return err.Error(), false
		}
		return batch.ID, true
	})
	return out
}

func ls11RoutedInterval(deliveries []fanouttest.SocketDelivery, from, through time.Time, target string) error {
	for _, d := range deliveries {
		if d.ReadAt.Before(from) || d.ReadAt.After(through) {
			continue
		}
		if !strings.HasPrefix(d.Subject, ls11Prefix) {
			return errors.New("routed interval contains an unclassified subject")
		}
		header, err := natsgo.DecodeHeadersMsg(d.Header)
		if err != nil || header.Get("Nats-Batch-Id") != target {
			return fmt.Errorf("routed interval contains a competing or unclassified write on %s", d.Subject)
		}
	}
	return nil
}

func ls11DeliveredWriter(w ls11WriterEvidence) (ls11WriterEvidence, error) {
	if !w.Ended || w.CutAt.IsZero() || len(w.Ingress) > len(w.Publishes) {
		return w, errors.New("writer has no joined cut/delivery boundary")
	}
	remaining := 0
	for _, p := range w.Publishes[:len(w.Ingress)] {
		if p.Reply != "" {
			remaining++
		}
	}
	var requests []fanouttest.Exchange
	for _, e := range w.Exchanges {
		if !strings.HasPrefix(e.Subject, ls11Prefix) {
			requests = append(requests, e)
			continue
		}
		if remaining > 0 {
			remaining--
			requests = append(requests, e)
			continue
		}
		if len(e.Replies) != 0 || e.WroteAt.Before(w.CutAt) {
			return w, errors.New("undelivered socket request has a reply or predates the observed cut")
		}
	}
	if remaining != 0 {
		return w, errors.New("delivered writer prefix has no matching socket requests")
	}
	for _, p := range w.Publishes[len(w.Ingress):] {
		if p.At.Before(w.CutAt) {
			return w, errors.New("missing server delivery predates the observed cut")
		}
	}
	w.Publishes, w.Exchanges = w.Publishes[:len(w.Ingress)], requests
	return w, nil
}
