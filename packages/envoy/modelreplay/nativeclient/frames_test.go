package nativeclient

import (
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The frames the replay hands the machine, built as the machine's own tests build them: a stored
// copy's header from the contract's native.BuildFanoutCopyHeader, a marker's as a hand-written map
// of the headers a marker frame carries (without the writer's own lines
// native.BuildFanoutMarkerHeader adds), a republished frame from the stored header with the headers
// NATS adds on a republish, and a catch-up frame from native.BuildServiceFrame.

const (
	// sourceStream is ENVOY_NOTIFICATIONS' identity. The model's restores of it lose records but
	// keep their positions, so the identity never changes.
	sourceStream = "src-1"
	// predatingSourceStream is an earlier identity of ENVOY_NOTIFICATIONS, which holds the record of
	// a registration a profile starts with (the model's position 0), at its first sequence: a
	// marker names no sequence 0.
	predatingSourceStream = "src-0"
	project               = "INFRA"
	// contextCap is the deployment's context cap, under which fan-out writes a copy's
	// Envoy-Session-Contexts.
	contextCap = 4
)

// Every model registration lands under the source identity its marker names.
var registrationStream, predatingRegistrationStream = func() (string, string) {
	stream, err := native.RegistrationStream(sourceStream)
	if err != nil {
		panic(err)
	}
	predating, err := native.RegistrationStream(predatingSourceStream)
	if err != nil {
		panic(err)
	}
	return stream, predating
}()

// markerSource is the source identity and sequence that the marker of the model's registration at
// record position reg names.
func markerSource(reg int) (string, uint64) {
	if reg == 0 {
		return predatingSourceStream, 1
	}
	return sourceStream, uint64(reg)
}

// pairOf is the pair of the model's registration at record position reg, as its marker names it.
func pairOf(reg int) native.ContextRetirementPair {
	if reg == 0 {
		return native.ContextRetirementPair{Seq: 1, Stream: predatingRegistrationStream}
	}
	return native.ContextRetirementPair{Seq: uint64(reg), Stream: registrationStream}
}

// t0 is the start of the model's retention epoch 0.
var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// epochTime is the catch-up service's time at the start of the model's retention epoch e: one
// tick of the model's clock is the mailbox retention, a session copy's Nats-TTL. A negative epoch,
// the model's watermark of none, is the zero time.
func epochTime(e int) time.Time {
	if e < 0 {
		return time.Time{}
	}
	return t0.Add(time.Duration(e) * mailboxRetention)
}

var mailboxRetention = func() time.Duration {
	d, err := time.ParseDuration(native.FanoutCopyTTL)
	if err != nil {
		panic(err)
	}
	return d
}()

// streamName is the mailbox_stream_id of the model's mailbox stream sid.
func streamName(sid int) string {
	return fmt.Sprintf("mbx-%d", sid)
}

// originSubject is the source subject of a message of the model's topic.
func originSubject(topic string) string {
	return "notifications.model." + topic
}

// storedHeader is the header fan-out stores on mailbox item it, written to mailbox under stream;
// contexts are the context ids of the item's session, which a copy names.
func storedHeader(m *modelState, it mailboxItem, mailbox, stream string, contexts []string) (map[string][]string, []byte, error) {
	switch it.kind {
	case "copy":
		if it.src < 1 || it.src > len(m.stream) {
			return nil, nil, fmt.Errorf("copy of source %d, no position of the %d-record stream", it.src, len(m.stream))
		}
		h, err := copyHeader(mailbox, stream, it.src, m.stream[it.src-1].topic, contexts)
		if err != nil {
			return nil, nil, err
		}
		body, err := envelopeBody(it.src, m.stream[it.src-1].topic)
		return h, body, err
	case "register":
		source, seq := markerSource(it.src)
		return map[string][]string{
			native.HeaderNatsTTL:         {native.FanoutCopyTTL},
			native.HeaderMarker:          {native.MarkerRegistration},
			native.HeaderMailboxStreamID: {stream},
			native.HeaderSourceStreamID:  {source},
			native.HeaderSourceSeq:       {native.FormatSequence(seq)},
		}, nil, nil
	case "rebuild_complete":
		return map[string][]string{
			native.HeaderNatsTTL:         {native.FanoutCopyTTL},
			native.HeaderMarker:          {native.MarkerRebuildComplete},
			native.HeaderMailboxStreamID: {stream},
		}, nil, nil
	case native.GapKindStreamReplaced, native.GapKindRepositoryWithheld:
		return map[string][]string{
			native.HeaderNatsTTL:         {native.FanoutCopyTTL},
			native.HeaderMarker:          {native.MarkerGap},
			native.HeaderGapKind:         {it.kind},
			native.HeaderMailboxStreamID: {stream},
		}, nil, nil
	}
	return nil, nil, fmt.Errorf("mailbox item of kind %q, which no frame carries", it.kind)
}

func copyHeader(mailbox, stream string, src int, topic string, contexts []string) (map[string][]string, error) {
	h, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   originSubject(topic),
		SourceStreamID:  sourceStream,
		SourceSeq:       uint64(src),
		Sender:          "s9",
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("publication-%d", src)),
		OriginProject:   project,
		MailboxSubject:  mailbox,
		MailboxStreamID: stream,
		SessionContexts: contexts,
		ContextCap:      contextCap,
		FenceSeq:        1,
	})
	if err != nil {
		return nil, err
	}
	return h.Map(), nil
}

func envelopeBody(src int, topic string) ([]byte, error) {
	return json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("event-%d", src),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("source-%d", src),
		Topic:          originSubject(topic),
		DedupeKey:      fmt.Sprintf("dedupe-%d", src),
		IssuedAt:       t0.Unix(),
		PayloadSummary: fmt.Sprintf("message %d", src),
		TraceID:        "trace",
	})
}

// storedAt is when mailbox message seq was stored in epoch at.
func storedAt(at int, seq uint64) time.Time {
	return epochTime(max(at, 0)).Add(time.Duration(seq) * time.Millisecond)
}

// republished is the frame NATS republishes of the message stored at seq on mailbox with header
// stored: the stored header, with Nats-Stream, Nats-Subject, Nats-Sequence, Nats-Time-Stamp and
// the subject's predecessor in Nats-Last-Sequence.
func republished(stored map[string][]string, mailbox string, seq, last uint64, at time.Time) (map[string][]string, error) {
	stamp, err := native.FormatNatsTimeStamp(at)
	if err != nil {
		return nil, err
	}
	h := maps.Clone(stored)
	h[native.HeaderNatsStream] = []string{native.MailboxStream}
	h[native.HeaderNatsSubject] = []string{mailbox}
	h[native.HeaderNatsSequence] = []string{native.FormatSequence(seq)}
	h[native.HeaderNatsTimeStamp] = []string{stamp}
	h[native.HeaderNatsLastSequence] = []string{native.FormatSequence(last)}
	return h, nil
}

// catchupFrame is the frame of catch-up request id of the message stored at seq on mailbox with
// header stored, read from stream, whose chain predecessor is last.
func catchupFrame(stored map[string][]string, mailbox string, seq uint64, at time.Time, stream, id string, last uint64, retentionGap bool) (map[string][]string, error) {
	h, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: seq, StoredAt: at, Headers: stored},
		ReadStreamID: stream,
		RequestID:    id,
		LastSequence: last,
		RetentionGap: retentionGap,
	})
	if err != nil {
		return nil, err
	}
	return h.Map(), nil
}
