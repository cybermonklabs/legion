package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestTheMailboxStreamHoldsSessionMailAlone(t *testing.T) {
	t.Parallel()
	onHubs(t, 1, []hubRow{
		{"the first creation has reversible settings and keeps its republish", mailboxFirstCreation},
		{"a copy is conditional on the session's last copy", mailboxConditionalCopies},
		{"a message with a Nats-TTL is refused", mailboxRefusesMessageTTL},
		{"role mail and control records are not captured", mailboxRefusesOtherFamilies},
		{"the age ends a copy", mailboxAgeEndsMessages},
		{"a full stream refuses a copy and drops nothing", mailboxFullRefusesCopies},
	})
}

const (
	sessionCopySubject = "notifications.envoy.mailbox.session.ses_a.rights_1"
	sessionOtherRights = "notifications.envoy.mailbox.session.ses_a.rights_2"
	sessionAllRights   = "notifications.envoy.mailbox.session.ses_a.*"
)

func (h *hub) mailboxStream(t *testing.T, change func(*nats.StreamConfig)) topology.Store {
	t.Helper()
	row := rowNamed(t, topology.MailboxStream)
	stream := *row.Stream
	stream.MaxBytes = 1 << 20
	if change != nil {
		change(&stream)
	}
	row.Stream = &stream
	h.put(t, row)
	return row
}

func mailboxMessage(subject string, data []byte, header map[string]string) *nats.Msg {
	msg := nats.NewMsg(subject)
	msg.Data = data
	for name, value := range header {
		msg.Header.Set(name, value)
	}
	return msg
}

type mailboxAck struct {
	Sequence uint64         `json:"seq"`
	Error    *nats.APIError `json:"error"`
}

func (h *hub) mailboxPut(t *testing.T, msg *nats.Msg) mailboxAck {
	t.Helper()
	answer, err := h.modern.Conn().RequestMsgWithContext(testwait.Context(t), msg)
	if err != nil {
		t.Fatalf("put on %s: %v", msg.Subject, err)
	}
	var ack mailboxAck
	if err := json.Unmarshal(answer.Data, &ack); err != nil {
		t.Fatalf("the answer to a put on %s, %q, is no acknowledgement: %v", msg.Subject, answer.Data, err)
	}
	return ack
}

func (h *hub) requireMailboxHolds(t *testing.T, want uint64) {
	t.Helper()
	if state := h.streamInfo(t, topology.MailboxStream).State; state.Msgs != want || (want > 0 && state.FirstSeq != 1) {
		t.Fatalf("ENVOY_MAILBOXES holds %d messages from sequence %d, want %d from 1", state.Msgs, state.FirstSeq, want)
	}
}

func mailboxFirstCreation(t *testing.T, h *hub) {
	row := h.mailboxStream(t, nil)
	held := h.streamInfo(t, row.Name()).Config
	if held.AllowMsgTTL || held.DenyPurge {
		t.Errorf("the first provisioning made ENVOY_MAILBOXES with per-message TTLs %t and purges denied %t, which the server never takes back; want both false", held.AllowMsgTTL, held.DenyPurge)
	}
	if held.AllowDirect || held.MaxAge != 72*time.Hour || !slices.Equal(held.Subjects, []string{"notifications.envoy.mailbox.session.>"}) {
		t.Errorf("the first provisioning made ENVOY_MAILBOXES on %v with an age of %s and direct gets %t, want session mail alone, 72 hours and none", held.Subjects, held.MaxAge, held.AllowDirect)
	}
	id := held.Metadata[topology.StreamIDMetadataKey]
	if !streamID.MatchString(id) {
		t.Fatalf("first provisioning gave identity %q, want a fresh 32-hex identity", id)
	}
	sub, err := h.modern.Conn().SubscribeSync("envoy.live.session.>")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := h.modern.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, []byte(sessionCopySubject), nil)); ack.Error != nil {
		t.Fatalf("plain put on %s: %v", sessionCopySubject, ack.Error)
	}
	live, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil || live.Subject != "envoy.live.session.ses_a.rights_1" || string(live.Data) != sessionCopySubject {
		t.Fatalf("republish delivered %v (%v), want the session copy alone", live, err)
	}
	if err := h.modern.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if waiting, _, err := sub.Pending(); err != nil || waiting != 0 {
		t.Fatalf("%d more messages were republished (%v), want the session copy alone", waiting, err)
	}
	if changes, err := h.apply(t, []topology.Store{row}); err != nil || len(changes) != 0 {
		t.Fatalf("second apply returned %v (%v), want nothing", changes, err)
	}
	if got := h.streamInfo(t, row.Name()).Config.Metadata[topology.StreamIDMetadataKey]; got != id {
		t.Fatalf("apply changed identity %s to %q", id, got)
	}
	if differences := h.check(t, []topology.Store{row}); len(differences) != 0 {
		t.Fatalf("check after first provisioning: %v", differences)
	}
	if err := h.admin.PurgeStream(row.Name(), nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("the stream of the first provisioning refuses a purge for good: %v", err)
	}
	h.requireMailboxHolds(t, 0)
}

func mailboxConditionalCopies(t *testing.T, h *hub) {
	h.mailboxStream(t, nil)
	first := h.mailboxPut(t, mailboxMessage(sessionCopySubject, []byte("first"), nil))
	if first.Error != nil {
		t.Fatal(first.Error)
	}
	put := func(last uint64, value string) mailboxAck {
		return h.mailboxPut(t, mailboxMessage(sessionOtherRights, []byte(value), map[string]string{
			"Nats-Expected-Last-Subject-Sequence":         strconv.FormatUint(last, 10),
			"Nats-Expected-Last-Subject-Sequence-Subject": sessionAllRights,
		}))
	}
	if next := put(first.Sequence, "next"); next.Error != nil || next.Sequence != first.Sequence+1 {
		t.Fatalf("conditional copy: %+v", next)
	}
	if stale := put(first.Sequence, "stale"); stale.Error == nil {
		t.Fatalf("a stale condition stored a copy: %+v", stale)
	}
	h.requireMailboxHolds(t, 2)
}

func mailboxRefusesMessageTTL(t *testing.T, h *hub) {
	h.mailboxStream(t, nil)
	ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, []byte("x"), map[string]string{"Nats-TTL": "72h"}))
	if ack.Error == nil || ack.Error.ErrorCode != 10166 {
		t.Errorf("a Nats-TTL on %s got %+v, want error 10166", sessionCopySubject, ack)
	}
	h.requireMailboxHolds(t, 0)
}

func mailboxRefusesOtherFamilies(t *testing.T, h *hub) {
	h.mailboxStream(t, nil)
	notifications := rowNamed(t, topology.Stream)
	notifications.Stream.MaxBytes = 1 << 20
	h.put(t, notifications)
	for _, subject := range []string{
		"notifications.envoy.mailbox.role.INFRA.reviewer.copy_1",
		"notifications.envoy.mailbox.role.0.INFRA.reviewer.copy_1",
		"notifications.envoy.mailbox.fence.0",
		bus.MailboxHoldBarrier,
		"notifications.envoy.control.catchup.witness",
		"notifications.envoy.catchup.witness",
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.context.ses_a.ctx_a",
		"notifications.envoy.retire.0",
		"notifications.envoy.fanout.owner.0",
		"notifications.envoy.authority.pass",
		"notifications.envoy.deadletter.r.INFRA.reviewer",
	} {
		answer, err := h.modern.Conn().RequestMsgWithContext(testwait.Context(t), mailboxMessage(subject, []byte("x"), nil))
		if !errors.Is(err, nats.ErrNoResponders) {
			t.Errorf("put on %s returned %v (%v), want no stream", subject, answer, err)
		}
	}
	h.requireMailboxHolds(t, 0)
	if n := h.streamInfo(t, topology.Stream).State.Msgs; n != 0 {
		t.Fatalf("notifications stored %d removed-family messages", n)
	}
	if _, err := h.admin.StreamInfo(topology.ControlStream, nats.Context(testwait.Context(t))); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("ENVOY_CONTROL exists or could not be judged: %v", err)
	}
}

func mailboxAgeEndsMessages(t *testing.T, h *hub) {
	h.mailboxStream(t, func(config *nats.StreamConfig) {
		config.MaxAge /= time.Duration((72 * time.Hour).Seconds())
		config.Duplicates = min(config.Duplicates, max(config.MaxAge, time.Second))
	})
	if ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, []byte("x"), nil)); ack.Error != nil {
		t.Fatal(ack.Error)
	}
	testwait.Eventually(t, "the stream age ends the copy", func() bool {
		return h.streamInfo(t, topology.MailboxStream).State.Msgs == 0
	})
}

func mailboxFullRefusesCopies(t *testing.T, h *hub) {
	h.mailboxStream(t, nil)
	data := bytes.Repeat([]byte("x"), 200<<10)
	for i := range 5 {
		if ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, data, nil)); ack.Error != nil {
			t.Fatalf("copy %d: %v", i+1, ack.Error)
		}
	}
	ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, data, nil))
	if ack.Error == nil || ack.Error.ErrorCode != 10077 || !strings.Contains(ack.Error.Description, "maximum bytes exceeded") {
		t.Fatalf("copy past byte limit: %+v", ack)
	}
	h.requireMailboxHolds(t, 5)
	for sequence := uint64(1); sequence <= 5; sequence++ {
		got, err := h.admin.GetMsg(topology.MailboxStream, sequence, nats.Context(testwait.Context(t)))
		if err != nil || !bytes.Equal(got.Data, data) {
			t.Fatalf("refusal lost copy %d: %v (%v)", sequence, got, err)
		}
	}
}
