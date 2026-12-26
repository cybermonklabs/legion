//go:build natslive

package markcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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
	Server      string
	Client      uint64
	Connections int
	Publishes   []testnats.PublishEvidence
	Ingress     []testnats.IngressPublish
	Exchanges   []fanouttest.Exchange
	Reconnects  uint64
	CutAt       time.Time
	Ended       bool
}

type ls11ConnectionEvidence struct {
	Server      string
	Client      uint64
	Connections int
	Reconnects  uint64
}

type ls11RetryBoundary struct {
	Held                       ls11Batch
	Before                     ls11Baseline
	Holder                     string
	FirstSource                uint64
	Frontier                   time.Time
	Writer                     ls11WriterEvidence
	Observer                   ls11ConnectionEvidence
	Gate                       ls11CommitLedger
	PublishFrom, PublishHeld   int
	HeldThrough, PausedThrough int
	PausedAt                   time.Time
	WriterBarrier              fanouttest.SocketBarrier
	RoutedFrom, RoutedThrough  fanouttest.SocketBarrier
	Routed                     []fanouttest.SocketDelivery
}

type ls11RetryAttempt struct {
	Batch      ls11Batch
	Routed     []fanouttest.SocketDelivery
	OwnerIndex fanouttest.Exchange
	OwnerRead  fanouttest.Exchange
}

type ls11RetryOperation struct {
	Attempts []ls11RetryAttempt
}

func ls11RetryFamily(boundary ls11RetryBoundary) (ls11RetryOperation, error) {
	var out ls11RetryOperation
	w := boundary.Writer
	validBarrier := func(b fanouttest.SocketBarrier) bool {
		return b.Conn == 1 && b.Wrote >= 0 && b.Read > b.Wrote && b.ReceivedBytes > 0 && !b.WroteAt.IsZero() && !b.ReadAt.Before(b.WroteAt)
	}
	if !validBarrier(boundary.WriterBarrier) || !validBarrier(boundary.RoutedFrom) || !validBarrier(boundary.RoutedThrough) ||
		boundary.WriterBarrier.Wrote < boundary.PausedThrough || boundary.WriterBarrier.WroteAt.Before(boundary.PausedAt) ||
		boundary.RoutedThrough.WroteAt.Before(boundary.WriterBarrier.ReadAt) || boundary.RoutedFrom.ReadAt.After(boundary.Before.At) ||
		boundary.RoutedThrough.ReceivedBytes <= boundary.RoutedFrom.ReceivedBytes || boundary.RoutedThrough.Read <= boundary.RoutedFrom.Read {
		return out, errors.New("operation lacks ordered writer and routed-observer barriers")
	}
	if w.Connections != 1 || boundary.Observer.Server != w.Server || boundary.Observer.Client == 0 ||
		boundary.Observer.Client == w.Client || boundary.Observer.Connections != 1 || boundary.Observer.Reconnects != 0 {
		return out, errors.New("operation lacks distinct same-server writer and observer identities on unchanged single connections")
	}
	if w.Server == "" || w.Client == 0 || w.Reconnects != 0 || w.Ended || !w.CutAt.IsZero() || len(w.Publishes) != len(w.Ingress) ||
		boundary.PublishFrom < 0 || boundary.PublishHeld <= boundary.PublishFrom || boundary.PublishHeld > len(w.Publishes) ||
		boundary.HeldThrough <= 0 || boundary.PausedThrough < boundary.HeldThrough || boundary.PausedAt.IsZero() {
		return out, errors.New("operation has no complete single-process held-to-paused writer boundary")
	}
	if err := ls11Inventory(boundary.Before); err != nil {
		return out, err
	}
	traced, err := ls11TracePublishes(w.Publishes, w.Exchanges)
	if err != nil {
		return out, err
	}
	if len(boundary.Held.Entries) != boundary.PublishHeld-boundary.PublishFrom || boundary.Held.ID == "" {
		return out, errors.New("held anchor does not contain every selected member")
	}
	firstWrite := boundary.Held.Entries[0].Exchange
	if firstWrite == nil {
		return out, errors.New("held operation has no opening request")
	}
	var raw []testnats.Publish
	for i := boundary.PublishFrom; i < len(w.Publishes); i++ {
		p, in := w.Publishes[i], w.Ingress[i]
		header, err := natsgo.DecodeHeadersMsg(p.Header)
		if err != nil || !strings.HasPrefix(p.Subject, ls11Prefix) || header.Get("Nats-Batch-Id") == "" ||
			p.Subject != in.Subject || !bytes.Equal(p.Data, in.Data) || !reflect.DeepEqual(header, in.Header) ||
			in.Server != w.Server || in.Client != w.Client || in.At.IsZero() || in.At.After(boundary.PausedAt) ||
			i > boundary.PublishFrom && in.At.Before(w.Ingress[i-1].At) {
			return out, fmt.Errorf("operation publish %d has no unique ordered raw/ingress occurrence", i)
		}
		if e, found := traced[i]; found {
			reply, err := ls11PairedReply(e)
			if err != nil || e.Wrote < firstWrite.Wrote || e.Wrote >= boundary.PausedThrough || reply.Read >= boundary.PausedThrough ||
				len(p.Replies) != 1 || !bytes.Equal(p.Replies[0].Header, reply.Header) || !bytes.Equal(p.Replies[0].Data, reply.Data) {
				return out, fmt.Errorf("operation publish %d has no complete pre-pause proxy/socket reply: %v", i, err)
			}
		} else if len(p.Replies) != 0 {
			return out, errors.New("replyless operation member has fabricated proxy replies")
		}
		if i < boundary.PublishHeld {
			held := boundary.Held.Entries[i-boundary.PublishFrom]
			if held.Subject != p.Subject || !bytes.Equal(held.Header, p.Header) || !bytes.Equal(held.Data, p.Data) ||
				held.Batch != boundary.Held.ID || held.Ordinal != i-boundary.PublishFrom+1 {
				return out, errors.New("selected raw member differs from the frozen held operation anchor")
			}
			if held.ExpectsReply {
				e, found := traced[i]
				if !found || held.Exchange == nil || held.Exchange.Wrote != e.Wrote || e.Wrote >= boundary.HeldThrough {
					return out, errors.New("held member lacks its original socket request")
				}
			}
		}
		raw = append(raw, p.Publish)
	}
	lastHeld := boundary.Held.Entries[len(boundary.Held.Entries)-1]
	if lastHeld.Exchange == nil || len(lastHeld.Exchange.Replies) != 0 || len(boundary.Held.CommitAnswers) != 0 {
		return out, errors.New("selected commit was not held before its first server response")
	}
	var exchanges []fanouttest.Exchange
	for _, e := range w.Exchanges {
		if e.Wrote < firstWrite.Wrote || e.Wrote >= boundary.PausedThrough {
			continue
		}
		if strings.HasPrefix(e.Subject, ls11Prefix) {
			exchanges = append(exchanges, e)
		}
	}
	batches, err := ls11JoinBatches(raw, w.Ingress[boundary.PublishFrom:], exchanges)
	if err != nil || len(batches) == 0 || batches[0].ID != boundary.Held.ID {
		return out, fmt.Errorf("operation has no complete anchored attempt family: %w", err)
	}
	batchIDs := make(map[string]bool, len(batches))
	for _, batch := range batches {
		batchIDs[batch.ID] = true
	}
	var interval []fanouttest.SocketDelivery
	for _, d := range boundary.Routed {
		if d.End <= 0 {
			return out, errors.New("routed delivery lacks its stream byte offset")
		}
		if d.Conn != boundary.RoutedFrom.Conn {
			return out, errors.New("routed operation crosses observer connections")
		}
		if d.End <= boundary.RoutedFrom.ReceivedBytes {
			if header, err := natsgo.DecodeHeadersMsg(d.Header); err == nil && batchIDs[header.Get("Nats-Batch-Id")] {
				return out, errors.New("operation delivery predates its closed start barrier")
			}
			continue
		}
		if d.End > boundary.RoutedThrough.ReceivedBytes {
			return out, errors.New("routed operation has delivery outside its causally closed prefix")
		}
		interval = append(interval, d)
	}
	revision := ls11RetryRevision(boundary.Held)
	cursor, routedCount := 0, 0
	for _, batch := range batches {
		if len(batch.Entries) != len(boundary.Held.Entries) {
			return out, errors.New("retry changes complete operation membership")
		}
		if _, _, err := ls11Admission(batch, revision); err != nil {
			return out, err
		}
		for i, entry := range batch.Entries {
			want := boundary.Held.Entries[i]
			header, err := natsgo.DecodeHeadersMsg(entry.Header)
			if err != nil {
				return out, err
			}
			expected, err := natsgo.DecodeHeadersMsg(want.Header)
			if err != nil {
				return out, err
			}
			header.Del("Nats-Batch-Id")
			expected.Del("Nats-Batch-Id")
			if entry.Ordinal != want.Ordinal || entry.Subject != want.Subject || !bytes.Equal(entry.Data, want.Data) || !reflect.DeepEqual(header, expected) {
				return out, errors.New("retry changes a member's non-ID semantics")
			}
		}
		checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](batch.Entries[len(batch.Entries)-1].Data)
		if err != nil || checkpoint.SourceSeq < boundary.FirstSource || !checkpoint.EndsFrontierAt.Equal(boundary.Frontier) {
			return out, errors.New("attempt checkpoint drops or moves the frontier or source boundary")
		}
		outcome, sequence := ls11Outcome(batch)
		var terminal struct {
			Stream string `json:"stream"`
		}
		if outcome != "maximum-bytes refusal" || sequence != 0 || json.Unmarshal(batch.CommitAnswers[0].Data, &terminal) != nil || terminal.Stream != ls11Stream {
			return out, errors.New("attempt lacks its own strict numeric capacity refusal on the expected stream")
		}
		correlation := ls11Manifest{Candidate: batch, Before: boundary.Before, FirstSource: boundary.FirstSource, Frontier: boundary.Frontier}
		if err := ls11Correlate(&correlation, boundary.Holder); err != nil {
			return out, err
		}
		routed, err := ls11RoutedBatch(batch, interval)
		if err != nil {
			return out, err
		}
		for i, d := range routed {
			if routedCount+i >= len(interval) || !reflect.DeepEqual(d, interval[routedCount+i]) {
				return out, errors.New("routed attempts are interleaved or have unconsumed deliveries")
			}
		}
		routedCount += len(routed)
		if len(out.Attempts) > 0 {
			previous := out.Attempts[len(out.Attempts)-1]
			if batch.Entries[0].Exchange.Wrote <= previous.OwnerRead.Replies[0].Read {
				return out, errors.New("retry starts before its preceding guarded own-key read")
			}
		}
		last := batch.Entries[len(batch.Entries)-1].Exchange
		cursor = last.Replies[0].Read
		index, read, err := ls11RetryOwnerRead(boundary, cursor)
		if err != nil {
			return out, err
		}
		cursor = read.Replies[0].Read
		out.Attempts = append(out.Attempts, ls11RetryAttempt{Batch: batch, Routed: routed, OwnerIndex: index, OwnerRead: read})
	}
	if routedCount != len(interval) || cursor >= boundary.PausedThrough {
		return out, errors.New("operation has extra routed work or no final own-key read before its pause")
	}
	if err := ls11RetryLedger(boundary, out); err != nil {
		return out, err
	}
	return out, nil
}

func ls11RetryLedger(boundary ls11RetryBoundary, operation ls11RetryOperation) error {
	gate := boundary.Gate
	if gate.State != "closed" || gate.Armed == nil || gate.Armed.Mark < 0 || gate.Armed.At.IsZero() ||
		gate.Opened != nil || gate.Selected == 0 || len(gate.Invocations) == 0 || len(operation.Attempts) == 0 {
		return errors.New("operation lacks its independently armed and closed commit ledger")
	}
	var selected *ls11CommitInvocation
	for i := range gate.Invocations {
		entry := &gate.Invocations[i]
		if entry.ID != uint64(i+1) || entry.Partition != 0 || entry.Entered.Mark < 0 || entry.Entered.At.IsZero() ||
			i > 0 && (entry.Entered.Mark < gate.Invocations[i-1].Entered.Mark || entry.Entered.At.Before(gate.Invocations[i-1].Entered.At)) {
			return errors.New("commit ledger has missing, unordered or wrong-partition invocation identities")
		}
		if entry.Admission != "refused" && entry.Refusal != "" {
			return errors.New("admitted commit carries a synthetic test-gate refusal")
		}
		switch entry.Admission {
		case "unarmed":
			if selected != nil || entry.ID >= gate.Selected || len(entry.Returns) != 1 || entry.Entered.Mark > gate.Armed.Mark ||
				entry.Returns[0].Mark > gate.Armed.Mark || entry.Returns[0].At.After(gate.Armed.At) {
				return errors.New("arming crossed an admitted invocation that had not returned exactly once")
			}
		case "selected":
			if selected != nil || entry.ID != gate.Selected || entry.Entered.Mark < gate.Armed.Mark || entry.Entered.At.Before(gate.Armed.At) || len(entry.Returns) != 1 {
				return errors.New("selected invocation lacks its unique post-arm entry and exact terminal callback")
			}
			selected = entry
		case "refused":
			if selected == nil || entry.Refusal == "" || len(entry.Returns) != 0 {
				return errors.New("test-gate refusal precedes selection or fabricates a real commit return")
			}
		default:
			return errors.New("another real invocation was admitted while the observation gate had to stay closed")
		}
		for _, terminal := range entry.Returns {
			if terminal.Mark < entry.Entered.Mark || terminal.At.IsZero() || terminal.At.Before(entry.Entered.At) {
				return errors.New("commit return precedes its recorded entry")
			}
		}
	}
	if selected == nil {
		return errors.New("commit ledger omits the selected invocation")
	}
	terminal := selected.Returns[0]
	first := operation.Attempts[0].Batch.Entries[0].Exchange
	if first == nil || selected.Entered.Mark > first.Wrote || selected.Entered.At.After(first.WroteAt) ||
		terminal.Mark <= boundary.HeldThrough || terminal.Mark > boundary.PausedThrough || terminal.At.After(boundary.PausedAt) ||
		terminal.Error == "" || !terminal.Unavailable || terminal.Stopped || terminal.Cancelled {
		return errors.New("selected invocation does not span the held candidate through its real unavailable return before the pause")
	}
	inside := func(exchange fanouttest.Exchange) bool {
		if exchange.Wrote < selected.Entered.Mark || exchange.Wrote >= terminal.Mark || exchange.WroteAt.Before(selected.Entered.At) || exchange.WroteAt.After(terminal.At) {
			return false
		}
		for _, reply := range exchange.Replies {
			if reply.Read < selected.Entered.Mark || reply.Read >= terminal.Mark || reply.ReadAt.Before(selected.Entered.At) || reply.ReadAt.After(terminal.At) {
				return false
			}
		}
		return true
	}
	for _, attempt := range operation.Attempts {
		for _, entry := range attempt.Batch.Entries {
			if entry.Exchange != nil && !inside(*entry.Exchange) {
				return errors.New("attempt write or reply lies outside the independently recorded invocation")
			}
		}
		if !inside(attempt.OwnerIndex) || !inside(attempt.OwnerRead) {
			return errors.New("guarded owner read lies outside the independently recorded invocation")
		}
	}
	for _, exchange := range boundary.Writer.Exchanges {
		if !strings.HasPrefix(exchange.Subject, ls11Prefix) {
			continue
		}
		header, err := natsgo.DecodeHeadersMsg(exchange.Header)
		if err != nil || header.Get("Nats-Batch-Id") == "" {
			continue
		}
		if exchange.Wrote >= selected.Entered.Mark && exchange.Wrote < first.Wrote {
			return errors.New("held candidate is not the selected invocation's first batch")
		}
		if exchange.Wrote >= terminal.Mark && exchange.Wrote < boundary.PausedThrough {
			return errors.New("batch write follows the selected invocation's return inside the frozen interval")
		}
	}
	for i, publish := range boundary.Writer.Publishes {
		if i < boundary.PublishFrom {
			header, err := natsgo.DecodeHeadersMsg(publish.Header)
			if err == nil && header.Get("Nats-Batch-Id") != "" && !publish.At.IsZero() && !publish.At.Before(selected.Entered.At) {
				return errors.New("a raw batch member precedes the held candidate after the selected invocation entered")
			}
			continue
		}
		if publish.At.IsZero() || publish.At.Before(selected.Entered.At) || publish.At.After(terminal.At) ||
			boundary.Writer.Ingress[i].At.Before(selected.Entered.At) || boundary.Writer.Ingress[i].At.After(terminal.At) {
			return errors.New("raw or ingress member lies outside the independently recorded invocation")
		}
	}
	for _, entry := range gate.Invocations {
		if entry.Admission == "refused" && (entry.Entered.Mark < terminal.Mark || entry.Entered.At.Before(terminal.At)) {
			return errors.New("gate refusal precedes the selected invocation's terminal callback")
		}
	}
	return nil
}

func ls11RetryRevision(held ls11Batch) uint64 {
	if len(held.Entries) == 0 {
		return 0
	}
	header, err := natsgo.DecodeHeadersMsg(held.Entries[0].Header)
	if err != nil {
		return 0
	}
	revision, _ := strconv.ParseUint(header.Get("Nats-Expected-Last-Subject-Sequence"), 10, 64)
	return revision
}

func ls11RetryOwnerRead(boundary ls11RetryBoundary, after int) (fanouttest.Exchange, fanouttest.Exchange, error) {
	var index, read fanouttest.Exchange
	ownerSubject := ls11Prefix + "owner.0"
	for _, e := range boundary.Writer.Exchanges {
		if e.Wrote <= after || e.Wrote >= boundary.PausedThrough {
			continue
		}
		if strings.HasPrefix(e.Subject, ls11Prefix) {
			return index, read, errors.New("next state attempt precedes the guarded owner-index read")
		}
		var request struct {
			Filter string `json:"subjects_filter"`
		}
		if e.Subject == "$JS.API.STREAM.INFO."+ls11Stream && json.Unmarshal(e.Data, &request) == nil && request.Filter == ownerSubject {
			index = e
			break
		}
	}
	reply, err := ls11PairedReply(index)
	if err != nil || reply.Read >= boundary.PausedThrough {
		return index, read, errors.New("operation lacks its complete guarded owner-index reply before the pause")
	}
	var page struct {
		Error   *natsgo.APIError `json:"error"`
		Cluster struct {
			Leader   string `json:"leader"`
			Replicas []struct {
				Name string `json:"name"`
			} `json:"replicas"`
		} `json:"cluster"`
		State struct {
			Last     uint64            `json:"last_seq"`
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	if json.Unmarshal(reply.Data, &page) != nil || page.Error != nil || page.Cluster.Leader == "" || page.Cluster.Leader != boundary.Before.Leader ||
		page.State.Last != boundary.Before.State.Last || page.State.Subjects[ownerSubject] != 1 {
		return index, read, errors.New("guarded owner index is not the unchanged stream leader's positive answer")
	}
	for _, peer := range page.Cluster.Replicas {
		if peer.Name == page.Cluster.Leader {
			return index, read, errors.New("guarded owner index was answered by a replica, not the stream leader")
		}
	}
	for _, e := range boundary.Writer.Exchanges {
		if e.Wrote <= reply.Read || e.Wrote >= boundary.PausedThrough {
			continue
		}
		if strings.HasPrefix(e.Subject, ls11Prefix) {
			return index, read, errors.New("next state attempt precedes the guarded own-key message read")
		}
		var request struct {
			Last string `json:"last_by_subj"`
		}
		if e.Subject == "$JS.API.STREAM.MSG.GET."+ls11Stream && json.Unmarshal(e.Data, &request) == nil && request.Last == ownerSubject {
			read = e
			break
		}
	}
	reply, err = ls11PairedReply(read)
	if err != nil || reply.Read >= boundary.PausedThrough {
		return index, read, errors.New("operation lacks its complete guarded own-key message reply before the pause")
	}
	var answer struct {
		Error   *natsgo.APIError `json:"error"`
		Message ls11Stored       `json:"message"`
	}
	if json.Unmarshal(reply.Data, &answer) != nil || answer.Error != nil {
		return index, read, errors.New("guarded own-key reply is not a readable stored message")
	}
	for _, stored := range boundary.Before.Messages {
		if stored.Subject == ownerSubject && answer.Message.Subject == stored.Subject && answer.Message.Sequence == stored.Sequence &&
			bytes.Equal(answer.Message.Header, stored.Header) && bytes.Equal(answer.Message.Data, stored.Data) && answer.Message.Time.Equal(stored.Time) {
			return index, read, nil
		}
	}
	return index, read, errors.New("guarded own-key reply changes the captured owner's record or revision")
}

func (o *ls11Observer) evidence(t *testing.T) ls11WriterEvidence {
	t.Helper()
	out := ls11WriterEvidence{Server: o.server, Client: o.client, Connections: int(o.dialer.connections.Load()), Publishes: o.raw.Evidence(), Exchanges: o.trace.Exchanges()}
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

type ls11TraceDialer struct {
	trace       *fanouttest.SocketTrace
	connections atomic.Int64
}

func (d *ls11TraceDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.trace.Dial(network, address)
	if err == nil {
		d.connections.Add(1)
	}
	return conn, err
}

type ls11RoutedObserver struct {
	*fanouttest.SocketTrace
	conn   *natsgo.Conn
	dialer *ls11TraceDialer
}

func ls11FlushBoundary(t *testing.T, conn *natsgo.Conn, trace *fanouttest.SocketTrace) fanouttest.SocketBarrier {
	t.Helper()
	mark := trace.Mark()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	barrier, err := trace.Barrier(mark)
	if err != nil {
		t.Fatal(err)
	}
	return barrier
}

func ls11HeldBoundary(t *testing.T, o *ls11Observer, held ls11Batch) (publishFrom, publishHeld, heldThrough int) {
	t.Helper()
	publishes := o.raw.Evidence()
	publishHeld = len(publishes)
	heldThrough = o.trace.Mark()
	if len(held.Entries) == 0 || publishHeld < len(held.Entries) {
		t.Fatalf("held candidate %s lacks recorded raw publishes (%d recorded, %d members)", held.ID, publishHeld, len(held.Entries))
	}
	publishFrom = publishHeld - len(held.Entries)
	return publishFrom, publishHeld, heldThrough
}

func ls11CloseRetryBoundary(t *testing.T, boundary *ls11RetryBoundary, writer *ls11Observer, routed *ls11RoutedObserver, gate *ls11CommitGate) {
	t.Helper()
	if writer.server != routed.conn.ConnectedServerId() || writer.conn.Stats().Reconnects != 0 || routed.conn.Stats().Reconnects != 0 {
		t.Fatal("retry boundary requires writer and routed observer on the same unchanged server")
	}
	boundary.PausedThrough, boundary.PausedAt = writer.trace.Mark(), time.Now()
	boundary.WriterBarrier = ls11FlushBoundary(t, writer.conn, writer.trace)
	boundary.RoutedThrough = ls11FlushBoundary(t, routed.conn, routed.SocketTrace)
	boundary.Writer, boundary.Routed = writer.evidence(t), routed.Deliveries()
	boundary.Observer = routed.identity(t)
	boundary.Gate = gate.ledger()
}

func (o *ls11RoutedObserver) identity(t *testing.T) ls11ConnectionEvidence {
	t.Helper()
	client, err := o.conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	return ls11ConnectionEvidence{Server: o.conn.ConnectedServerId(), Client: client, Connections: int(o.dialer.connections.Load()), Reconnects: o.conn.Stats().Reconnects}
}

func ls11StartRouted(t *testing.T, h *heldRun) *ls11RoutedObserver {
	t.Helper()
	trace := &fanouttest.SocketTrace{}
	dialer := &ls11TraceDialer{trace: trace}
	conn, err := testnats.AwaitConnectSeed(t, h.r.Servers[0].URL(), h.r.OperatorSeed(ls11Stream), natsgo.SetCustomDialer(dialer))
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
	return &ls11RoutedObserver{SocketTrace: trace, conn: conn, dialer: dialer}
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
