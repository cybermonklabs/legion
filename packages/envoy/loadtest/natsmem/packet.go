package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// PacketBuilder builds the same source form for a fill and its +1 boundary control. Implementations
// return ordinary nats.Msg packets; the rig always uses nats.go's normal non-batch publish path.
// SourcePacketBuilder is the executable default, including the real Slack normalizers.
type PacketBuilder interface {
	Build(member MixtureMember, ordinal uint64, longer bool, bodyTarget int) (*nats.Msg, error)
}

type SourcePacketBuilder struct{}

const syntheticIssuedAt = int64(1796954100836)

func (SourcePacketBuilder) Build(member MixtureMember, ordinal uint64, longer bool, bodyTarget int) (*nats.Msg, error) {
	p := member.Packet
	subject, err := renderTemplate(p.SubjectTemplate, ordinal, longer)
	if err != nil {
		return nil, err
	}
	key, err := renderTemplate(p.KeyTemplate, ordinal, longer)
	if err != nil {
		return nil, err
	}
	suffix, err := renderTemplate(p.SuffixTemplate, ordinal, longer)
	if err != nil {
		return nil, err
	}
	if err := syntheticSubject(subject); err != nil {
		return nil, err
	}
	if p.Envelope == "raw_record" {
		return rawRecordPacket(member, subject, key)
	}
	var item contracts.Envelope
	if p.Envelope == "slack" {
		item, err = slackPacketEnvelope(subject, key)
		if err != nil {
			return nil, err
		}
	} else {
		payload := "synthetic notification"
		item = contracts.MessageEnvelope(contracts.Message{Text: payload, Payload: &payload}, subject, key)
	}
	msgID := ""
	switch p.IDForm {
	case "forward", "literal_template":
		msgID = bus.ForwardMsgID(key, subject) + suffix
	case "role_forward":
		holder, ok := strings.CutPrefix(subject, notificationAgentPrefix)
		if !ok || strings.Contains(holder, ".") {
			return nil, fmt.Errorf("role_forward requires a LegacyAgentSubject, found %q", subject)
		}
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
		msgID = bus.ForwardMsgID(item.DedupeKey, subject) + suffix
	case "kept":
		role, _, ok := bus.ParseKeptRoleSubject(subject)
		if !ok || role == "" {
			return nil, fmt.Errorf("kept member has no complete role claim key in %q", subject)
		}
		msgID = bus.KeptMsgID(key, role) + suffix
	case "key_template":
		msgID = key
	default:
		return nil, fmt.Errorf("member %s cannot build id_form %q for an envelope", member.ID, p.IDForm)
	}
	if strings.TrimSpace(msgID) != msgID || strings.ContainsAny(msgID, "\r\n") {
		return nil, fmt.Errorf("member %s ID would be changed by the header codec", member.ID)
	}
	if err := item.Validate(); err != nil {
		return nil, fmt.Errorf("member %s constructed envelope: %w", member.ID, err)
	}
	data, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	if p.BodyBytesTarget != nil {
		bodyTarget = *p.BodyBytesTarget
	}
	// Padding is payload only, never a truncated producer field or a replacement body. A real
	// Slack bound already exceeds the captured mean because its upstream key occurs twice.
	if len(data) < bodyTarget {
		item.Payload += strings.Repeat("x", bodyTarget-len(data))
		data, err = json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if len(data) != bodyTarget {
			return nil, fmt.Errorf("member %s real JSON cannot be padded exactly to body target %d (got %d)", member.ID, bodyTarget, len(data))
		}
	}
	headers := nats.Header{jetstream.MsgIDHeader: {msgID}}
	if p.KeepFor != "" {
		duration, _ := keepDuration(p.KeepFor)
		keep := bus.KeepFor(duration, key)
		// Keep.header is private; these are its exact two exported header names and values.
		headers.Set(bus.KeptKeepForHeader, keep.For.String())
		headers.Set(bus.KeptKeepKeyHeader, keep.Key)
	}
	msg := &nats.Msg{Subject: subject, Header: headers, Data: data}
	if err := checkPacketWidths(member, msg, longer); err != nil {
		return nil, err
	}
	return msg, nil
}

// slackPacketEnvelope invokes the actual normalizers. No literal body or caller-selected ID
// replaces SlackEnvelope's source_event_id, dedupe_key or channel/thread topic construction.
func slackPacketEnvelope(subject, key string) (contracts.Envelope, error) {
	parts := strings.Split(subject, ".")
	if len(parts) != 5 && len(parts) != 7 || parts[0] != "notifications" || parts[1] != "slack" {
		return contracts.Envelope{}, fmt.Errorf("Slack member subject is not a normal channel/thread shape: %q", subject)
	}
	upstream, ok := strings.CutPrefix(key, "slack.")
	if !ok || upstream == "" {
		return contracts.Envelope{}, fmt.Errorf("Slack member key must be slack.<upstream>")
	}
	kind := parts[len(parts)-1]
	eventType := "message"
	if kind == "mention" {
		eventType = "app_mention"
	} else if kind != "message" {
		return contracts.Envelope{}, fmt.Errorf("Slack member kind %q is not message or mention", kind)
	}
	event := map[string]any{
		"type":    eventType,
		"channel": parts[3],
		"user":    "synthetic",
		"ts":      "1000000000.000000",
		"text":    "synthetic notification",
	}
	if len(parts) == 7 {
		if parts[4] != "thread" {
			return contracts.Envelope{}, fmt.Errorf("Slack thread member lacks its thread token")
		}
		event["thread_ts"] = parts[5]
	}
	input := contracts.SlackEnvelopeInput{
		Body:    map[string]any{"team_id": parts[2], "event_id": upstream, "event": event},
		EventID: strings.Repeat("a", 32),
		TraceID: strings.Repeat("b", 32),
	}
	var item contracts.Envelope
	if len(parts) == 7 {
		item = contracts.SlackEnvelopes(input)[0]
	} else {
		item = contracts.SlackEnvelope(input)
	}
	item.IssuedAt = syntheticIssuedAt
	if item.Topic != subject || item.DedupeKey != key {
		return contracts.Envelope{}, fmt.Errorf("real Slack constructor disagrees with synthetic subject/key widths or sanitization")
	}
	return item, nil
}

func keepDuration(raw string) (time.Duration, bool) {
	return bus.ParseKeepFor(raw)
}

// rawRecordPacket encodes the actual exported record types. A CAS record (casRecordOf) is
// returned as its subject's first write, with no Nats-Msg-Id and the expectation 0, for its
// widths and accounting: the run writes every one through recordWriter, the producers' own
// exported writers, which carry each write's real expectation.
func rawRecordPacket(member MixtureMember, subject, key string) (*nats.Msg, error) {
	var record any
	switch {
	case casRecordOf(member) != noCASRecord:
		if member.Packet.KeepFor != "" || key != "" {
			return nil, fmt.Errorf("member %s: a CAS record carries no key and no keep headers", member.ID)
		}
		_, data, err := casRecordValue(member, subject, 0)
		if err != nil {
			return nil, err
		}
		if target := member.Packet.BodyBytesTarget; target != nil && *target != len(data) {
			return nil, fmt.Errorf("member %s raw record body is %d bytes and has no source padding field for target %d", member.ID, len(data), *target)
		}
		msg := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{nats.ExpectedLastSubjSeqHdr: {"0"}}}
		return msg, checkPacketWidths(member, msg, false)
	case strings.Contains(member.Constructor, "recordResumeFloorAt"):
		if member.Packet.IDForm != "key_template" || !hexOfLength(key, 32) || !strings.HasPrefix(subject, bus.SessionResumeSubjectPrefix) {
			return nil, fmt.Errorf("member %s resume record needs its raw32hex ID and SessionResumeSubject", member.ID)
		}
		// The widths are the table's canonical body (65 B): an 8-digit floor, and the 32-hex
		// stream identity of the capture head's bus/stream.go (id.New), longer than the rig base's
		// 22-byte nuid (internal/topology/apply.go), so the longer eligible form is the one stored.
		record = bus.SessionResumeRecord{Floor: 10_000_000, StreamID: strings.Repeat("a", 32)}
	case strings.Contains(member.Constructor, "PublishKeptCopyExpiry"), strings.Contains(member.Constructor, "KeptExpiryMsgID"):
		role, ok := strings.CutPrefix(subject, bus.KeptExpiredSubjectPrefix)
		prefix := "envoy.kept-expired." + role + "."
		decimal, hasKey := strings.CutPrefix(key, prefix)
		sequence, err := strconv.ParseUint(decimal, 10, 64)
		if !ok || !hasKey || err != nil || sequence == 0 || key != bus.KeptExpiryMsgID(role, sequence) || member.Packet.IDForm != "key_template" {
			return nil, fmt.Errorf("member %s expiry record disagrees with KeptExpiredSubject/KeptExpiryMsgID", member.ID)
		}
		// Role and Sequence come from the member's subject and ID. The other fields take the
		// table's canonical widths: 32-byte event ids, a 228-byte dedupe key (the longest kept
		// key it determined), attempt 1 and 13-digit millisecond times.
		record = bus.KeptCopyExpiry{
			EventID:       strings.Repeat("a", 32),
			SourceEventID: strings.Repeat("b", 32),
			Role:          role,
			Attempt:       1,
			DedupeKey:     strings.Repeat("c", 228),
			Sequence:      sequence,
			KeptAt:        syntheticIssuedAt,
			DroppedAt:     syntheticIssuedAt + int64(time.Hour/time.Millisecond),
		}
	default:
		return nil, fmt.Errorf("member %s (%s) names no supported raw record constructor", member.ID, member.Constructor)
	}
	data, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	// These records have no padding field. JSON whitespace is not what json.Marshal on their
	// source path writes; do not substitute a message envelope or invent record fields.
	if target := member.Packet.BodyBytesTarget; target != nil && *target != len(data) {
		return nil, fmt.Errorf("member %s raw record body is %d bytes and has no source padding field for target %d", member.ID, len(data), *target)
	}
	msg := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{jetstream.MsgIDHeader: {key}}}
	return msg, checkPacketWidths(member, msg, false)
}

func syntheticSubject(subject string) error {
	if subject == "" || strings.HasPrefix(subject, ".") || strings.HasSuffix(subject, ".") || strings.Contains(subject, "..") || strings.ContainsAny(subject, " \t\r\n*>") {
		return fmt.Errorf("invalid synthetic publish subject %q", subject)
	}
	return nil
}

func checkPacketWidths(member MixtureMember, msg *nats.Msg, longer bool) error {
	idBytes := member.IDBytes
	if longer {
		idBytes++
	}
	if msg == nil {
		return fmt.Errorf("member %s packet builder returned no packet", member.ID)
	}
	if len(msg.Subject) != member.SubjectBytes || len(msg.Header.Get(jetstream.MsgIDHeader)) != idBytes {
		return fmt.Errorf("member %s built subject/id bytes %d/%d, require %d/%d", member.ID, len(msg.Subject), len(msg.Header.Get(jetstream.MsgIDHeader)), member.SubjectBytes, idBytes)
	}
	return nil
}

func packetAccounting(msg *nats.Msg) PacketAccounting {
	headerBytes := msg.Size() - len(msg.Subject) - len(msg.Reply) - len(msg.Data)
	idBytes := len(msg.Header.Get(jetstream.MsgIDHeader))
	extra := headerBytes - 27 - idBytes
	if idBytes == 0 {
		// No Nats-Msg-Id line: every header byte past the block's 12-byte frame is extra.
		extra = max(headerBytes-12, 0)
	}
	return PacketAccounting{
		SubjectBytes: len(msg.Subject), IDBytes: idBytes, BodyBytes: len(msg.Data),
		HeaderBytes: headerBytes, ExtraHeaderBytes: extra,
	}
}
