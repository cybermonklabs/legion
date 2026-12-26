//go:build natslive

package markcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest/batchjson"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func ls11Admission(batch ls11Batch, revision uint64) (uint64, uint64, error) {
	if len(batch.Entries) == 0 || batch.ID == "" || revision == 0 {
		return 0, 0, errors.New("candidate lacks complete members, batch identity or owner revision")
	}
	seen := map[string]bool{}
	var full, without uint64
	for i, entry := range batch.Entries {
		header, err := natsgo.DecodeHeadersMsg(entry.Header)
		if err != nil {
			return 0, 0, err
		}
		last := i == len(batch.Entries)-1
		if entry.Ordinal != i+1 || entry.Batch != batch.ID || header.Get("Nats-Batch-Id") != batch.ID || header.Get("Nats-Batch-Sequence") != strconv.Itoa(i+1) ||
			header.Get("Nats-Expected-Stream") != ls11Stream || header.Get("Nats-Expected-Last-Subject-Sequence-Subject") != ls11Prefix+store.OwnerKey(0) ||
			header.Get("Nats-Expected-Last-Subject-Sequence") != strconv.FormatUint(revision, 10) || (header.Get("Nats-Batch-Commit") == "1") != last ||
			!last && header.Get("Nats-Batch-Commit") != "" || seen[entry.Subject] {
			return 0, 0, errors.New("candidate member has an invalid ordinal, identity, condition or commit boundary")
		}
		seen[entry.Subject] = true
		key := strings.TrimPrefix(entry.Subject, ls11Prefix)
		if key == entry.Subject || key == "" || last && key != listenerwire.CheckpointKey(0) || !last && (strings.HasPrefix(key, "checkpoint.") || strings.HasPrefix(key, "owner.") || strings.HasPrefix(key, "nonce.")) {
			return 0, 0, fmt.Errorf("candidate has an unexpected member %q", entry.Subject)
		}
		if !last && !strings.HasPrefix(key, "context.0.") && !strings.HasPrefix(key, "authority.0.") {
			return 0, 0, fmt.Errorf("candidate contains an unclassified state member %q", entry.Subject)
		}
		for key := range header {
			switch key {
			case "Nats-Batch-Id", "Nats-Batch-Sequence", "Nats-Batch-Commit", "Nats-Expected-Stream", "Nats-Expected-Last-Subject-Sequence-Subject", "Nats-Expected-Last-Subject-Sequence":
			default:
				return 0, 0, fmt.Errorf("candidate has an unqualified extra header %q", key)
			}
		}
		for _, key := range []string{"Nats-Batch-Id", "Nats-Batch-Sequence", "Nats-Expected-Stream", "Nats-Expected-Last-Subject-Sequence-Subject", "Nats-Expected-Last-Subject-Sequence"} {
			if len(header.Values(key)) != 1 {
				return 0, 0, fmt.Errorf("candidate has ambiguous %s", key)
			}
		}
		size := uint64(topology.StoredRecordBytes(len(entry.Subject), len(entry.Header), len(entry.Data)))
		if ^uint64(0)-full < size {
			return 0, 0, errors.New("candidate admission size overflows")
		}
		full += size
		without += size
		if last {
			body, err := batchjson.RemoveFrontier(entry.Data)
			if err != nil {
				return 0, 0, err
			}
			without -= uint64(len(entry.Data) - len(body))
		}
	}
	return full, without, nil
}

func ls11Window(limit int64, used, full, without, inflight uint64) error {
	if limit <= 0 || uint64(limit) < used || inflight != 0 || full <= without || without == 0 {
		return errors.New("room window has no qualified limit, inventory or exclusive admission boundary")
	}
	free := uint64(limit) - used
	if free < without || free >= full {
		return fmt.Errorf("actual room %d is outside [%d,%d)", free, without, full)
	}
	return nil
}

func ls11Outcome(batch ls11Batch) (string, uint64) {
	if len(batch.Entries) == 0 || len(batch.CommitAnswers) != 1 {
		return "unresolved", 0
	}
	paired := func(entry ls11Entry, replies []testnats.Answer) bool {
		e := entry.Exchange
		if e == nil || e.Subject != entry.Subject || !bytes.Equal(e.Header, entry.Header) || !bytes.Equal(e.Data, entry.Data) || len(replies) != 1 {
			return false
		}
		r, err := ls11PairedReply(*e)
		return err == nil && bytes.Equal(r.Header, replies[0].Header) && bytes.Equal(r.Data, replies[0].Data)
	}
	last := batch.Entries[len(batch.Entries)-1]
	if !paired(last, batch.CommitAnswers) {
		return "unresolved", 0
	}
	if len(batch.Entries) > 1 {
		first := batch.Entries[0]
		if !paired(first, batch.FirstAnswers) || len(batch.FirstAnswers[0].Header) != 0 || len(batch.FirstAnswers[0].Data) != 0 || first.Exchange.Replies[0].Read >= last.Exchange.Wrote {
			return "unresolved", 0
		}
	}
	return ls11TerminalOutcome(batch.ID, len(batch.Entries), batch.CommitAnswers)
}

func ls11TerminalOutcome(id string, count int, replies []testnats.Answer) (string, uint64) {
	if id == "" || count < 1 || len(replies) != 1 || len(replies[0].Header) != 0 {
		return "unresolved", 0
	}
	var answer struct {
		Stream   string           `json:"stream"`
		Sequence uint64           `json:"seq"`
		Batch    string           `json:"batch"`
		Count    int              `json:"count"`
		Error    *natsgo.APIError `json:"error"`
	}
	if json.Unmarshal(replies[0].Data, &answer) != nil || answer.Error != nil && (answer.Stream != "" && answer.Stream != ls11Stream || answer.Sequence != 0 || answer.Batch != "" || answer.Count != 0) {
		return "unresolved", 0
	}
	if answer.Error != nil {
		if answer.Error.Code <= 0 || answer.Error.ErrorCode == 0 {
			return "unresolved", 0
		}
		if answer.Error.Code == 503 && answer.Error.ErrorCode == 10077 && answer.Error.Description == "maximum bytes exceeded" {
			return "maximum-bytes refusal", 0
		}
		return "other server refusal", 0
	}
	if answer.Stream != ls11Stream || answer.Batch != id || answer.Count != count || answer.Sequence < uint64(count) {
		return "unresolved", 0
	}
	return "admitted", answer.Sequence
}

func ls11FixtureTotals(b *ls11Baseline) {
	b.Subjects = map[string]uint64{}
	b.State.Messages, b.State.Bytes = uint64(len(b.Messages)), 0
	for _, message := range b.Messages {
		b.Subjects[message.Subject]++
		b.State.Bytes += uint64(topology.StoredRecordBytes(len(message.Subject), len(message.Header), len(message.Data)))
	}
	b.State.NumSubjects = uint64(len(b.Subjects))
	b.State.Deleted = nil
	b.State.NumDeleted = 0
	if len(b.Messages) > 0 {
		b.State.First, b.State.FirstTime = b.Messages[0].Sequence, b.Messages[0].Time
		last := b.Messages[len(b.Messages)-1]
		b.State.Last, b.State.LastTime = last.Sequence, last.Time
		for seq := b.State.First; seq < b.State.Last; seq++ {
			if !slices.ContainsFunc(b.Messages, func(m ls11Stored) bool { return m.Sequence == seq }) {
				b.State.Deleted = append(b.State.Deleted, seq)
			}
		}
		b.State.NumDeleted = uint64(len(b.State.Deleted))
	}
}

func ls11Calibrated(before, after ls11Baseline, batch ls11Batch, sequence uint64) error {
	if err := ls11Inventory(before); err != nil {
		return fmt.Errorf("before calibration: %w", err)
	}
	if err := ls11Inventory(after); err != nil {
		return fmt.Errorf("after calibration: %w", err)
	}
	var config struct {
		History   int64           `json:"max_msgs_per_subject"`
		Storage   string          `json:"storage"`
		Discard   string          `json:"discard"`
		Atomic    bool            `json:"allow_atomic"`
		Transform json.RawMessage `json:"subject_transform"`
		Republish json.RawMessage `json:"republish"`
		Counter   bool            `json:"allow_msg_counter"`
		Schedules bool            `json:"allow_msg_schedules"`
	}
	if json.Unmarshal(before.Config, &config) != nil || config.History != 1 || config.Storage != "file" || config.Discard != "new" || !config.Atomic || config.Counter || config.Schedules ||
		len(config.Transform) != 0 && string(config.Transform) != "null" || len(config.Republish) != 0 && string(config.Republish) != "null" ||
		before.Leader != after.Leader || !before.Created.Equal(after.Created) || !bytes.Equal(before.Config, after.Config) || sequence != before.State.Last+uint64(len(batch.Entries)) || after.State.Last != sequence {
		return errors.New("calibration has different admission settings, owner interval or sequence accounting")
	}
	if !reflect.DeepEqual(before.State.Lost, after.State.Lost) {
		return errors.New("calibration changed lost-message evidence")
	}
	changed := map[string]bool{}
	for _, entry := range batch.Entries {
		if changed[entry.Subject] {
			return errors.New("calibration has duplicate subjects")
		}
		changed[entry.Subject] = true
	}
	want := map[uint64]ls11Stored{}
	for _, old := range before.Messages {
		if !changed[old.Subject] {
			want[old.Sequence] = old
		}
	}
	var incoming uint64
	for i, entry := range batch.Entries {
		seq := before.State.Last + uint64(i) + 1
		var actual *ls11Stored
		for j := range after.Messages {
			if after.Messages[j].Sequence == seq {
				actual = &after.Messages[j]
			}
		}
		if actual == nil || actual.Subject != entry.Subject || !bytes.Equal(actual.Header, entry.Header) || !bytes.Equal(actual.Data, entry.Data) || actual.Time.IsZero() {
			return fmt.Errorf("calibration member %d does not qualify raw/stored subject, header and body equality", i+1)
		}
		want[seq] = *actual
		incoming += uint64(topology.StoredRecordBytes(len(actual.Subject), len(actual.Header), len(actual.Data)))
	}
	var bytesAfter uint64
	counts := map[string]uint64{}
	for _, message := range after.Messages {
		expected, ok := want[message.Sequence]
		if !ok || !reflect.DeepEqual(message, expected) {
			return errors.New("calibration contains an unaccounted competing write, deletion or expiry")
		}
		delete(want, message.Sequence)
		counts[message.Subject]++
		bytesAfter += uint64(topology.StoredRecordBytes(len(message.Subject), len(message.Header), len(message.Data)))
	}
	if len(want) != 0 || bytesAfter != after.State.Bytes || after.State.Messages != uint64(len(after.Messages)) || !reflect.DeepEqual(counts, after.Subjects) {
		return errors.New("calibration inventory or byte totals are incomplete")
	}
	var overwritten uint64
	for _, old := range before.Messages {
		if changed[old.Subject] {
			overwritten += uint64(topology.StoredRecordBytes(len(old.Subject), len(old.Header), len(old.Data)))
		}
	}
	if before.State.Bytes < overwritten || before.State.Bytes-overwritten+incoming != after.State.Bytes {
		return errors.New("calibration does not account for complete incoming and overwritten bytes")
	}
	return nil
}

type ls11Observer struct {
	trace   *fanouttest.SocketTrace
	raw     *testnats.RecordedPublishes
	ingress []*testnats.ClientIngress
	server  string
	client  uint64
	pinned  *store.PinnedClient
	conn    *natsgo.Conn
	cutAt   time.Time
	ended   bool
	dialer  *ls11TraceDialer
}

func (o *ls11Observer) batches(t *testing.T, id string) []ls11Batch {
	t.Helper()
	var ingress []testnats.IngressPublish
	for _, recorder := range o.ingress {
		for _, entry := range recorder.Publishes(t) {
			if entry.Server == o.server && entry.Client == o.client && entry.Header.Get("Nats-Batch-Id") == id {
				ingress = append(ingress, entry)
			}
		}
	}
	slices.SortStableFunc(ingress, func(a, b testnats.IngressPublish) int { return a.At.Compare(b.At) })
	var raw []testnats.Publish
	for _, publish := range o.raw.Publishes() {
		header, err := natsgo.DecodeHeadersMsg(publish.Header)
		if err == nil && header.Get("Nats-Batch-Id") == id {
			raw = append(raw, publish)
		}
	}
	var exchanges []fanouttest.Exchange
	for _, exchange := range o.trace.Exchanges() {
		header, err := natsgo.DecodeHeadersMsg(exchange.Header)
		if err == nil && header.Get("Nats-Batch-Id") == id {
			exchanges = append(exchanges, exchange)
		}
	}
	batches, err := ls11JoinBatches(raw, ingress, exchanges)
	if err != nil {
		t.Fatalf("complete writer evidence: %v", err)
	}
	return batches
}

func (o *ls11Observer) held(t *testing.T, held *testnats.Withheld) ls11Batch {
	t.Helper()
	testwait.Receive(t, "the actual checkpoint commit at the transport boundary", held.Held())
	frames, err := held.PublishEvidence()
	if err != nil || len(frames) != 1 {
		t.Fatalf("held checkpoint frames %+v: %v", frames, err)
	}
	frame := frames[0]
	header, err := natsgo.DecodeHeadersMsg(frame.Header)
	if err != nil {
		t.Fatal(err)
	}
	id := header.Get("Nats-Batch-Id")
	last, err := strconv.Atoi(header.Get("Nats-Batch-Sequence"))
	if err != nil || last < 1 || header.Get("Nats-Batch-Commit") != "1" {
		t.Fatal("held candidate has no final batch ordinal")
	}
	out := ls11Batch{ID: id}
	for _, recorder := range o.ingress {
		for _, entry := range recorder.Publishes(t) {
			if entry.Server != o.server || entry.Client != o.client || entry.Header.Get("Nats-Batch-Id") != id {
				continue
			}
			ordinal, err := strconv.Atoi(entry.Header.Get("Nats-Batch-Sequence"))
			if err != nil || ordinal >= last {
				t.Fatal("held candidate has unproved ingress order")
			}
			var raw []byte
			for _, p := range o.raw.Evidence() {
				h, err := natsgo.DecodeHeadersMsg(p.Header)
				if err == nil && h.Get("Nats-Batch-Id") == id && h.Get("Nats-Batch-Sequence") == strconv.Itoa(ordinal) && p.Subject == entry.Subject {
					if raw != nil || !bytes.Equal(p.Data, entry.Data) || !reflect.DeepEqual(h, entry.Header) {
						t.Fatal("held member has duplicate or different raw subject/header/body evidence")
					}
					raw = p.Header
				}
			}
			if raw == nil {
				t.Fatal("held member lacks exact raw headers")
			}
			out.Entries = append(out.Entries, ls11Entry{Batch: id, Ordinal: ordinal, Subject: entry.Subject, Header: raw, Data: entry.Data, At: entry.At, Server: entry.Server, Client: entry.Client})
		}
	}
	slices.SortFunc(out.Entries, func(a, b ls11Entry) int { return a.Ordinal - b.Ordinal })
	out.Entries = append(out.Entries, ls11Entry{Batch: id, Ordinal: last, Subject: frame.Subject, Header: frame.Header, Data: frame.Data})
	if len(out.Entries) != last {
		t.Fatalf("held candidate has %d members, final ordinal %d", len(out.Entries), last)
	}
	traced, err := ls11TracePublishes(o.raw.Evidence(), o.trace.Exchanges())
	if err != nil {
		t.Fatal(err)
	}
	for i, publish := range o.raw.Evidence() {
		h, err := natsgo.DecodeHeadersMsg(publish.Header)
		if err != nil || h.Get("Nats-Batch-Id") != id {
			continue
		}
		ordinal, err := strconv.Atoi(h.Get("Nats-Batch-Sequence"))
		if err != nil || ordinal < 1 || ordinal > len(out.Entries) {
			t.Fatal("held batch has an invalid raw ordinal")
		}
		entry := &out.Entries[ordinal-1]
		if exchange, found := traced[i]; found {
			entry.Exchange, entry.ExpectsReply = &exchange, true
			if ordinal == last {
				if len(exchange.Replies) != 0 {
					t.Fatal("unforwarded held commit already has a reply")
				}
			} else {
				reply, err := ls11PairedReply(exchange)
				if err != nil || len(reply.Data) != 0 {
					t.Fatal("held batch has no unique empty opening acknowledgement")
				}
				entry.Replies = []testnats.Answer{{Data: reply.Data}}
				out.FirstAnswers = entry.Replies
			}
		} else if ordinal == 1 || ordinal == last {
			t.Fatal("held batch is missing its opening or commit socket request")
		}
	}
	return out
}

func ls11StartObserved(t *testing.T, h *heldRun, opts service.Options, ingress []*testnats.ClientIngress, gate *ls11CommitGate) *ls11Observer {
	t.Helper()
	trace := &fanouttest.SocketTrace{}
	dialer := &ls11TraceDialer{trace: trace}
	if gate != nil {
		gate.trace = trace
		opts.CommitHook = gate.enter
	}
	conn, proxy := h.r.ConnectFanout(t, 0, natsgo.SetCustomDialer(dialer), natsgo.CustomInboxPrefix(store.InboxPrefix), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(time.Second))
	opts.Pinned = h.r.KeepPinned(t, proxy.URL())
	f := &Fanout{Holder: opts.Settings.Holder, Proxy: proxy, conn: conn, owners: map[uint32]*scan.Partition{}}
	turn := opts.HoldHooks.Turn
	opts.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		f.mu.Lock()
		f.owners[partition] = p
		f.mu.Unlock()
		if turn != nil {
			turn(ctx, partition, p)
		}
	}
	observer := &ls11Observer{trace: trace, raw: proxy.RecordPublishEvidence(ls11Prefix), ingress: ingress, server: conn.ConnectedServerId(), pinned: opts.Pinned, conn: conn, dialer: dialer}
	var err error
	observer.client, err = conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	f.Service, err = service.Run(conn, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Stop(t) })
	if gate != nil {
		t.Cleanup(gate.open)
	}
	h.f = f
	h.scraper.Watch(t, f)
	return observer
}

func ls11AwaitBatch(t *testing.T, o *ls11Observer, id string) ls11Batch {
	t.Helper()
	var out ls11Batch
	testwait.Until(t, "the exact held commit's terminal response", func() (string, bool) {
		for _, e := range o.trace.Exchanges() {
			header, err := natsgo.DecodeHeadersMsg(e.Header)
			if err == nil && header.Get("Nats-Batch-Id") == id && header.Get("Nats-Batch-Commit") == "1" && len(e.Replies) != 0 {
				for _, batch := range o.batches(t, id) {
					if batch.ID == id {
						out = batch
						return id, true
					}
				}
			}
		}
		return id, false
	})
	return out
}

func ls11Read(t *testing.T, h *heldRun) ls11Baseline {
	t.Helper()
	b, err := ls11ReadBaseline(testnats.Context(t), h.r.Ops.Conn(ls11Stream))
	if err != nil {
		t.Fatal(err)
	}
	expiries, err := ls11Expiries(b)
	if err != nil || len(expiries) != 0 {
		t.Fatalf("admission state has unqualified TTL/expiry work: %+v, %v", expiries, err)
	}
	return b
}

func ls11OwnerRevision(t *testing.T, b ls11Baseline, holder string) uint64 {
	t.Helper()
	for _, message := range b.Messages {
		if message.Subject != ls11Prefix+store.OwnerKey(0) {
			continue
		}
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](message.Data)
		if err != nil || owner.Holder != holder || string(owner.Phase) != "active" {
			t.Fatalf("stored owner %+v: %v", owner, err)
		}
		return message.Sequence
	}
	t.Fatal("admission inventory contains no current owner")
	return 0
}

func ls11SourceBoundary(t *testing.T, h *heldRun, first uint64) *jetstream.ConsumerInfo {
	t.Helper()
	cp, ok := checkpointRecord(t, h.r, 0)
	if !ok || cp.SourceSeq >= first {
		t.Fatalf("constrained checkpoint %+v (found %t) passed source %d", cp, ok, first)
	}
	consumer, err := h.r.Ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, scan.Durable(0))
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(testnats.Context(t))
	if err != nil || info.AckFloor.Stream >= first {
		t.Fatalf("constrained source acknowledgement boundary %+v: %v; first owed source %d", info, err, first)
	}
	return info
}

type ls11FullEvidence struct {
	Version                                                                     int
	Calibration                                                                 ls11Batch
	CalibrationBefore, CalibrationAfter                                         ls11Baseline
	Candidate                                                                   ls11Batch
	Before, After                                                               ls11Baseline
	FullBytes, WithoutFrontierBytes                                             uint64
	Room                                                                        int64
	Frontier, HeldFrom                                                          time.Time
	FirstSource, LastSource                                                     uint64
	CrashAt, RestartAt, AttemptAt, ReleaseAt, RecoveredAt, EndedAt, HoldEndedAt time.Time
	RestartHolder, RestartPhase, RestartOutcome                                 string
	CrashError                                                                  string
	RestartExchange                                                             fanouttest.Exchange
	RestartExchanges                                                            []fanouttest.Exchange
	RestartBeforeRelease                                                        ls11Baseline
	CrashAfter                                                                  ls11Baseline
	Publishes, RestartPublishes                                                 []testnats.PublishEvidence
	Ingress                                                                     []testnats.IngressPublish
	Samples                                                                     []Sample
	SourceBefore, SourceAfter, SourceRestart                                    *jetstream.ConsumerInfo
	Writers                                                                     []ls11WriterEvidence
	AcceptedCheckpoints                                                         []ls11AcceptedCheckpoint
	CensusError                                                                 string
	CalibrationRouted, CandidateRouted, Routed                                  []fanouttest.SocketDelivery

	RetryBoundary                          ls11RetryBoundary
	Retry                                  ls11RetryOperation
	RetryError                             string
	GateBeforeCut, GateAtCut, GateAfterCut ls11CommitLedger
}

func ls11FullCase(t *testing.T) {
	t.Helper()
	evidence := &ls11FullEvidence{Version: 3}
	h := startHeldRun(t, RigOptions{MarksMaxBytes: 64 << 10})
	var observer, restarted *ls11Observer
	var ingress []*testnats.ClientIngress
	gate := ls11NewCommitGate(nil)
	routed := ls11StartRouted(t, h)
	defer func() {
		evidence.Samples = h.scraper.Samples()
		evidence.Routed = routed.Deliveries()
		if observer != nil {
			evidence.Writers = []ls11WriterEvidence{observer.evidence(t)}
			evidence.Publishes = observer.raw.Evidence()
			evidence.GateAfterCut = gate.ledger()
		}
		if restarted != nil {
			evidence.Writers = append(evidence.Writers, restarted.evidence(t))
			evidence.RestartPublishes = restarted.raw.Evidence()
			evidence.RestartExchanges = restarted.trace.Exchanges()
		}
		for _, recorder := range ingress {
			evidence.Ingress = append(evidence.Ingress, recorder.Publishes(t)...)
		}
		if dir := os.Getenv("LONGSTOP11_FULL_ARTIFACT_DIR"); dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Errorf("create full-eleventh artifact directory: %v", err)
			} else if raw, err := json.MarshalIndent(evidence, "", "  "); err != nil {
				t.Errorf("encode full-eleventh artifact: %v", err)
			} else if err := os.WriteFile(filepath.Join(dir, "full-eleventh.json"), raw, 0o600); err != nil {
				t.Errorf("write full-eleventh artifact: %v", err)
			}
		}
		raw, err := json.Marshal(evidence)
		if err != nil {
			t.Errorf("encode full-eleventh evidence: %v", err)
		} else {
			t.Logf("LONGSTOP11_FULL_EVIDENCE %s", raw)
		}
	}()
	h.stop(t)
	filler := h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	for _, server := range h.r.Servers {
		ingress = append(ingress, server.RecordClientPublishes(t, ls11Prefix))
	}
	at := h.stopped.Add(h.l.keep - h.l.threshold + h.l.threshold/5)
	testwait.Span(t, time.Until(at), "fan-out stays stopped until S + K - T and a fifth of T")
	turns := &longStopTurns{calls: make(chan func(context.Context, *scan.Partition), 1)}
	opts := h.quietOptions()
	opts.HoldHooks.Turn = turns.turn
	observer = ls11StartObserved(t, h, opts, ingress, gate)
	h.started = time.Now()
	if h.started.Sub(h.stopped) >= h.l.keep {
		t.Fatal("initial held owner did not start before S + K")
	}
	h.awaitGate(t, "the initial reconcile genuinely to hold ends", false)
	evidence.Frontier = awaitFrontier(t, h.r, "the initial held frontier to commit", 0)
	firstFrontier, ok := h.r.FanoutAt(t, listenerwire.CheckpointKey(0))
	if !ok {
		t.Fatal("initial frontier has no stored checkpoint")
	}
	evidence.HeldFrom = firstFrontier.Time
	h.l.requireFiring(t, "before state capacity is constrained", h.scraper.Samples(), map[time.Time]bool{time.Now(): true})

	calibrationHold := h.f.Proxy.Withhold(ls11Prefix+listenerwire.CheckpointKey(0), "Nats-Batch-Commit: 1")
	defer calibrationHold.Release()
	probe, err := h.r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_calibration", []byte(`{"test":"held same-run calibration"}`))
	if err != nil {
		t.Fatal(err)
	}
	calibration := observer.held(t, calibrationHold)
	evidence.CalibrationBefore = ls11Read(t, h)
	revision := ls11OwnerRevision(t, evidence.CalibrationBefore, h.f.Holder)
	if _, _, err := ls11Admission(calibration, revision); err != nil {
		t.Fatal(err)
	}
	var next *testnats.Withheld
	var raise func()
	ls11Turn(t, turns, func() {
		calibrationHold.Release()
		evidence.Calibration = ls11AwaitBatch(t, observer, calibration.ID)
		if outcome, _ := ls11Outcome(evidence.Calibration); outcome != "admitted" {
			t.Fatalf("same-run calibration outcome %s", outcome)
		}
		evidence.CalibrationRouted = ls11AwaitRouted(t, routed.SocketTrace, evidence.Calibration)
	}, func() uint64 {
		evidence.CalibrationAfter = ls11Read(t, h)
		_, sequence := ls11Outcome(evidence.Calibration)
		if err := ls11Calibrated(evidence.CalibrationBefore, evidence.CalibrationAfter, evidence.Calibration, sequence); err != nil {
			t.Fatal(err)
		}
		calibrationFull, calibrationWithout, err := ls11RoutedAdmission(evidence.Calibration, evidence.CalibrationRouted, revision)
		if err != nil || calibrationFull <= calibrationWithout || calibrationWithout > uint64(^uint64(0)>>1) {
			t.Fatalf("same-run full calibration arithmetic: %v", err)
		}
		evidence.Room = int64(calibrationWithout + (calibrationFull-calibrationWithout)/2)
		raise = fanouttest.FillFanoutTo(t, h.r.Ops, evidence.Room)
		next = h.f.Proxy.Withhold(ls11Prefix+listenerwire.CheckpointKey(0), "Nats-Batch-Commit: 1")
		ls11ArmCommitGate(t, gate)
		for i := range 3 {
			seq, err := h.r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_unfollowed", []byte(`{"test":"unfollowed `+strconv.Itoa(i)+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			if evidence.FirstSource == 0 {
				evidence.FirstSource = seq
			}
			evidence.LastSource = seq
		}
		evidence.RetryBoundary.RoutedFrom = ls11FlushBoundary(t, routed.conn, routed.SocketTrace)
		return evidence.LastSource
	})
	defer next.Release()
	defer raise()
	h.r.AwaitCheckpointPast(t, 0, probe)
	candidate := observer.held(t, next)
	evidence.RetryBoundary.Held = candidate
	evidence.RetryBoundary.PublishFrom, evidence.RetryBoundary.PublishHeld, evidence.RetryBoundary.HeldThrough = ls11HeldBoundary(t, observer, candidate)
	cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](candidate.Entries[len(candidate.Entries)-1].Data)
	if err != nil || cp.SourceSeq < evidence.FirstSource || !cp.EndsFrontierAt.Equal(evidence.Frontier) {
		t.Fatalf("actual held target checkpoint %+v: %v; want constrained-source progress with unchanged frontier", cp, err)
	}
	evidence.Before = ls11Read(t, h)
	if err := ls11Inventory(evidence.Before); err != nil {
		t.Fatalf("actual target inventory: %v", err)
	}
	evidence.Candidate = candidate
	revision = ls11OwnerRevision(t, evidence.Before, h.f.Holder)
	var config struct {
		MaxBytes int64 `json:"max_bytes"`
	}
	if err := json.Unmarshal(evidence.Before.Config, &config); err != nil {
		t.Fatal(err)
	}
	inflight, err := ls11Inflight(observer.raw.Evidence(), observer.trace.Exchanges(), candidate.ID)
	if err != nil {
		t.Fatal(err)
	}
	evidence.SourceBefore = ls11SourceBoundary(t, h, evidence.FirstSource)
	ls11RequireNoNonce(t, observer.raw.Evidence(), evidence.Before.At, time.Time{})
	evidence.RetryBoundary.Before, evidence.RetryBoundary.Holder = evidence.Before, h.f.Holder
	evidence.RetryBoundary.FirstSource, evidence.RetryBoundary.Frontier = evidence.FirstSource, evidence.Frontier
	resumeOld := ls11Pause(t, turns, next.Release)
	defer resumeOld()
	ls11CloseRetryBoundary(t, &evidence.RetryBoundary, observer, routed, gate)
	evidence.Retry, err = ls11RetryFamily(evidence.RetryBoundary)
	if err != nil {
		evidence.RetryError = err.Error()
		t.Fatalf("actual complete refused checkpoint operation: %v", err)
	}
	evidence.Candidate, evidence.CandidateRouted = evidence.Retry.Attempts[0].Batch, evidence.Retry.Attempts[0].Routed
	evidence.FullBytes, evidence.WithoutFrontierBytes, err = ls11RoutedAdmission(evidence.Candidate, evidence.CandidateRouted, revision)
	if err != nil {
		t.Fatalf("actual routed target admission: %v", err)
	}
	if err := ls11Window(config.MaxBytes, evidence.Before.State.Bytes, evidence.FullBytes, evidence.WithoutFrontierBytes, inflight); err != nil {
		t.Fatal(err)
	}
	evidence.After = ls11Read(t, h)
	if !ls11SameBaseline(evidence.Before, evidence.After) {
		t.Fatal("full refusal changed committed admission state")
	}
	correlation := ls11Manifest{Candidate: evidence.Candidate, Before: evidence.Before, FirstSource: evidence.FirstSource, Frontier: evidence.Frontier}
	if err := ls11Correlate(&correlation, h.f.Holder); err != nil {
		t.Fatal(err)
	}
	evidence.SourceAfter = ls11SourceBoundary(t, h, evidence.FirstSource)
	if !ls11SameSource(evidence.SourceBefore, evidence.SourceAfter) {
		t.Fatal("refused target changed the consumer's delivered or acknowledged state")
	}
	ls11RequireNoNonce(t, observer.raw.Evidence(), evidence.Before.At, evidence.After.At)
	evidence.GateBeforeCut = gate.ledger()
	closedBoundary := evidence.RetryBoundary
	closedBoundary.Gate = evidence.GateBeforeCut
	if err := ls11RetryLedger(closedBoundary, evidence.Retry); err != nil {
		t.Fatal(err)
	}
	old := h.f
	h.scraper.Watch(t, nil)
	evidence.CrashAt = time.Now()
	observer.cutAt = evidence.CrashAt
	if err := old.Crash(t, func() {
		evidence.GateAtCut = gate.ledger()
		observer.pinned.Close()
	}, gate.open, resumeOld); err != nil {
		evidence.CrashError = err.Error()
		t.Logf("intentional crash drain returned: %v", err)
	}
	testwait.Receive(t, "the crashed writer's process to join", old.Done())
	observer.ended = true
	evidence.GateAfterCut = gate.ledger()
	closedBoundary.Gate = evidence.GateAtCut
	if err := ls11RetryLedger(closedBoundary, evidence.Retry); err != nil {
		t.Fatal(err)
	}
	evidence.CrashAfter = ls11Read(t, h)
	if !ls11SameBaseline(evidence.After, evidence.CrashAfter) {
		t.Fatal("crashed writer changed committed state before the restart")
	}
	evidence.RestartAt = time.Now()
	restartOptions := h.quietOptions()
	restartOptions.HoldHooks.Turn = turns.turn
	restarted = ls11StartObserved(t, h, restartOptions, ingress, nil)
	evidence.RestartHolder = h.f.Holder
	if h.f == old || h.f.Holder == old.Holder || !h.f.conn.IsConnected() {
		t.Fatal("constrained restart did not create a new connected process")
	}
	testwait.Until(t, "the restarted process's actual constrained acquisition or Start result", func() (string, bool) {
		for _, exchange := range restarted.trace.Exchanges() {
			if !strings.HasPrefix(exchange.Subject, ls11Prefix) || len(exchange.Replies) != 1 {
				continue
			}
			reply := exchange.Replies[0]
			var answer struct {
				Sequence uint64           `json:"seq"`
				Error    *natsgo.APIError `json:"error"`
			}
			if json.Unmarshal(reply.Data, &answer) != nil || answer.Error == nil {
				continue
			}
			if answer.Error.Code != 503 || answer.Error.ErrorCode != 10077 || answer.Error.Description != "maximum bytes exceeded" || answer.Sequence != 0 || len(reply.Header) != 0 || reply.Read <= exchange.Wrote || reply.ReadAt.Before(evidence.RestartAt) {
				t.Fatalf("restart write has a noncapacity or ambiguous outcome on %s: %s", exchange.Subject, reply.Data)
			}
			evidence.AttemptAt = reply.ReadAt
			evidence.RestartExchange = exchange
			evidence.RestartOutcome = "maximum-bytes refusal"
			header, err := natsgo.DecodeHeadersMsg(exchange.Header)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case exchange.Subject == ls11Prefix+store.OwnerKey(0):
				evidence.RestartPhase = "owner-key acquisition"
			case bytes.Contains(exchange.Header, []byte("Envoy-Checkpoint-Stored-Seq")):
				evidence.RestartPhase = "checkpoint witness"
			case header.Get("Nats-Batch-Commit") == "1":
				evidence.RestartPhase = "acquisition/recovery checkpoint before successful Start"
			default:
				t.Fatalf("unclassified constrained restart refusal on %s", exchange.Subject)
			}
			return evidence.RestartPhase, true
		}
		if slices.Contains(h.f.Owned(), uint32(0)) && h.f.Owner(0) != nil {
			evidence.AttemptAt, evidence.RestartOutcome, evidence.RestartPhase = time.Now(), "successful acquisition/recovery/Start", "running owner"
			return evidence.RestartPhase, true
		}
		return "no completed attempt observed", false
	})
	constrained := ls11Read(t, h)
	evidence.RestartBeforeRelease = constrained
	var constrainedConfig struct {
		MaxBytes int64 `json:"max_bytes"`
	}
	if json.Unmarshal(constrained.Config, &constrainedConfig) != nil || constrainedConfig.MaxBytes != config.MaxBytes {
		t.Fatal("constrained restart changed the state byte limit")
	}
	evidence.SourceRestart = ls11SourceBoundary(t, h, evidence.FirstSource)
	if cp, ok := checkpointRecord(t, h.r, 0); !ok || !cp.EndsFrontierAt.Equal(evidence.Frontier) {
		t.Fatalf("constrained restart checkpoint %+v (found %t) changed the frontier", cp, ok)
	}
	if evidence.AttemptAt.Before(evidence.RestartAt) || time.Since(evidence.RestartAt) >= scan.AcquisitionFastPhase-scan.AcquisitionFastWaitMax {
		t.Fatal("release did not follow a bounded real attempt inside the acquisition fast phase")
	}
	evidence.ReleaseAt = time.Now()
	raise()
	testwait.Until(t, "successful acquisition, recovery and Start after room release", func() ([]uint32, bool) {
		owned := h.f.Owned()
		return owned, slices.Contains(owned, uint32(0)) && h.f.Owner(0) != nil
	})
	evidence.RecoveredAt = time.Now()
	h.awaitGate(t, "the recovered process genuinely to hold ends after room release", false)
	h.r.AwaitCheckpointPast(t, 0, evidence.LastSource)
	ls11RequireNoCopies(t, h, evidence.FirstSource, evidence.LastSource)
	if cp, ok := checkpointRecord(t, h.r, 0); !ok || !cp.EndsFrontierAt.Equal(evidence.Frontier) {
		t.Fatalf("post-release checkpoint %+v (found %t) changed the retained frontier", cp, ok)
	}
	h.awaitCollected(t)
	evidence.EndedAt = time.Now()
	ls11Turn(t, turns, nil, func() uint64 {
		message, ok := h.r.FanoutAt(t, listenerwire.CheckpointKey(0))
		if !ok {
			t.Fatal("held checkpoint disappeared before the reconcile release input")
		}
		evidence.Writers = []ls11WriterEvidence{observer.evidence(t), restarted.evidence(t)}
		evidence.AcceptedCheckpoints, err = ls11CheckpointCensus(evidence.Writers)
		if err != nil {
			evidence.CensusError = err.Error()
			t.Fatal(err)
		}
		if err := ls11HeldCheckpoints(evidence.AcceptedCheckpoints, evidence.Frontier, firstFrontier.Sequence, message.Sequence, evidence.ReleaseAt, evidence.FirstSource); err != nil {
			t.Fatal(err)
		}
		evidence.HoldEndedAt = time.Now()
		h.r.FreeMarks(t, filler)
		return 0
	})
	h.r.AwaitMarksOn(t, h.f)
	h.l.requireFiring(t, "after room was freed while the reconcile still held", h.scraper.Samples(), map[time.Time]bool{evidence.EndedAt: true})
	requireStandsThrough(t, h.r, "A after the eleventh's holds ended", heldSession, 1, standsFor)
	requireNoUnhandledHour(t, h.r, "A's collected retired heads take no copies", h.scraper.Samples())
	requireLagLabels(t, h.scraper.Samples(), 1)
	var judgeTimes []time.Time
	for when := h.started.Truncate(judgeStep).Add(judgeStep); when.Before(evidence.EndedAt); when = when.Add(judgeStep) {
		judgeTimes = append(judgeTimes, when)
	}
	for i, fired := range h.l.firing(t, h.scraper.Samples(), judgeTimes...) {
		if !fired {
			t.Errorf("continuous eleventh alert is quiet at %s", judgeTimes[i])
		}
	}
	if _, err := fanouttest.NewOperator(t, h.r.Rig, 0, h.r.Ops).End(testnats.Context(t), nativeaccounts.RigOwner, heldSession, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatal(err)
	}
	requireEnded(t, "operator end after the eleventh hold", endAnswered(t, h.r, "operator end", heldSession, endKey(t, heldSession, true), native.MarkEndCaseB, 2), native.MarkEndCaseB, 2)
}

func ls11Inflight(publishes []testnats.PublishEvidence, exchanges []fanouttest.Exchange, target string) (uint64, error) {
	traced, err := ls11TracePublishes(publishes, exchanges)
	if err != nil {
		return 0, err
	}
	open := map[string]uint64{}
	counts := map[string]int{}
	for i, publish := range publishes {
		if !strings.HasPrefix(publish.Subject, ls11Prefix) {
			continue
		}
		header := natsgo.Header{}
		if len(publish.Header) != 0 {
			header, err = natsgo.DecodeHeadersMsg(publish.Header)
			if err != nil {
				return 0, err
			}
		}
		batch := header.Get("Nats-Batch-Id")
		if batch == target {
			continue
		}
		size := uint64(topology.StoredRecordBytes(len(publish.Subject), len(publish.Header), len(publish.Data)))
		if batch == "" {
			e, found := traced[i]
			if !found {
				return size, errors.New("competing nonbatch write has no socket request")
			}
			if _, _, err := ls11SingleOutcome(e); err != nil {
				return size, err
			}
			continue
		}
		ordinal, err := strconv.Atoi(header.Get("Nats-Batch-Sequence"))
		if err != nil || ordinal != counts[batch]+1 {
			return size, errors.New("competing batch has incomplete or duplicate members")
		}
		counts[batch]++
		open[batch] += size
		switch {
		case header.Get("Nats-Batch-Commit") == "1":
			e, found := traced[i]
			if !found {
				return open[batch], errors.New("competing batch has no terminal socket request")
			}
			reply, err := ls11PairedReply(e)
			if err != nil {
				return open[batch], err
			}
			if outcome, _ := ls11TerminalOutcome(batch, counts[batch], []testnats.Answer{{Data: reply.Data}}); outcome == "unresolved" {
				return open[batch], errors.New("competing batch has an unknown terminal outcome")
			}
			delete(open, batch)
		case ordinal == 1:
			e, found := traced[i]
			if !found {
				return open[batch], errors.New("competing batch has no opening socket request")
			}
			reply, err := ls11PairedReply(e)
			if err != nil {
				return open[batch], err
			}
			if len(reply.Data) != 0 {
				if outcome, _, err := ls11SingleOutcome(e); err != nil || outcome == "admitted" {
					return open[batch], errors.New("competing batch has an ambiguous opening refusal")
				}
				delete(open, batch)
			}
		case publish.Reply != "":
			return open[batch], errors.New("competing interior member unexpectedly requests a reply")
		}
	}
	var inflight uint64
	for _, size := range open {
		inflight += size
	}
	return inflight, nil
}

func ls11RequireNoCopies(t *testing.T, h *heldRun, first, last uint64) {
	t.Helper()
	for _, context := range h.contexts {
		for _, copy := range h.r.Copies(t, context) {
			seq, err := strconv.ParseUint(natsgo.Header(copy.Header).Get(native.HeaderSourceSeq), 10, 64)
			if err != nil || seq >= first && seq <= last {
				t.Fatalf("unfollowed sources produced an unexpected mailbox copy: %+v, %v", copy, err)
			}
		}
	}
}

func ls11RequireNoNonce(t *testing.T, publishes []testnats.PublishEvidence, from, to time.Time) {
	t.Helper()
	for _, publish := range publishes {
		if publish.At.Before(from) || !to.IsZero() && publish.At.After(to) {
			continue
		}
		if strings.HasPrefix(publish.Subject, ls11Prefix+"nonce.") {
			t.Fatalf("unfollowed-source interval wrote a nonce: %+v", publish)
		}
	}
}

func ls11Turn(t *testing.T, turns *longStopTurns, advance func(), prepare func() uint64) {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	var target uint64
	released := false
	defer func() {
		if !released {
			close(resume)
		}
	}()
	done := make(chan error, 1)
	select {
	case turns.calls <- func(ctx context.Context, p *scan.Partition) {
		close(reached)
		select {
		case <-resume:
		case <-ctx.Done():
			done <- ctx.Err()
			return
		}
		for p.State().Applied.Seq < target {
			if err := p.CopyStep(ctx); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}:
	case <-testwait.Context(t).Done():
		t.Fatal("no real owner turn accepted the fixture boundary")
	}
	if advance != nil {
		advance()
	}
	testwait.Receive(t, "the owner turn to pause", reached)
	target = prepare()
	released = true
	close(resume)
	if err := testwait.Receive(t, "the owner turn to finish its real steps", done); err != nil {
		t.Fatal(err)
	}
}

func ls11SameSource(before, after *jetstream.ConsumerInfo) bool {
	return before != nil && after != nil && before.Stream == after.Stream && before.Name == after.Name && before.Created.Equal(after.Created) &&
		reflect.DeepEqual(before.Config, after.Config) && reflect.DeepEqual(before.Delivered, after.Delivered) && reflect.DeepEqual(before.AckFloor, after.AckFloor) &&
		before.NumAckPending == after.NumAckPending && before.NumRedelivered == after.NumRedelivered && before.NumPending == after.NumPending
}

func ls11Pause(t *testing.T, turns *longStopTurns, advance func()) func() {
	t.Helper()
	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	select {
	case turns.calls <- func(ctx context.Context, _ *scan.Partition) {
		close(reached)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}:
	case <-testwait.Context(t).Done():
		t.Fatal("no owner turn reached the post-refusal observation boundary")
	}
	advance()
	testwait.Receive(t, "the owner to pause after the complete refusal/retry outcome", reached)
	return release
}
