package topology_test

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// ENVOY_MAILBOXES, made from its row on three nats-servers, stores a session's copies as one atomic
// batch, refuses what is not session mail or brings a life of its own, ends the hold's barrier by
// its age, and refuses a copy once it is full.
func TestTheMailboxStreamHoldsSessionMailAlone(t *testing.T) {
	t.Parallel()
	onHubs(t, 1, []hubRow{
		{"a batch on the condition of the session's last copy", theMailboxStreamStoresABatchOnTheSessionsLastCopy},
		{"a message with a Nats-TTL is refused", theMailboxStreamRefusesAMessageWithALifeOfItsOwn},
		{"a role's subject and a fence's are not captured", theMailboxStreamCapturesNoRoleMailAndNoFence},
		{"the age ends the barrier and a copy", theMailboxStreamsAgeEndsTheBarrierAndACopy},
		{"a full stream refuses a copy and a batch and drops nothing", aFullMailboxStreamRefusesACopyAndDropsNothing},
	})
}

const (
	sessionCopySubject = "notifications.envoy.mailbox.session.ses_a.rights_1"
	sessionOtherRights = "notifications.envoy.mailbox.session.ses_a.rights_2"
	sessionAllRights   = "notifications.envoy.mailbox.session.ses_a.*"
)

func (h *hub) mailboxStream(t *testing.T, change func(*nats.StreamConfig)) {
	t.Helper()
	row := atFixtureMsgSize(rowNamed(t, topology.MailboxStream))
	stream := *row.Stream
	change(&stream)
	row.Stream = &stream
	h.put(t, row)
}

func asDeclared(*nats.StreamConfig) {}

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
	Count    int            `json:"count"`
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

// mailboxBatch writes copies of one session as fan-out does, under two of the session's subjects,
// with the condition on the session's last copy on the batch's first and last message: nats-server
// holds a condition only until the message that carries it is stored.
func (h *hub) mailboxBatch(t *testing.T, id string, lastCopy uint64, data []byte) mailboxAck {
	t.Helper()
	const copies = 3
	for i := 1; ; i++ {
		header := map[string]string{"Nats-Batch-Id": id, "Nats-Batch-Sequence": strconv.Itoa(i)}
		if i == 1 || i == copies {
			header["Nats-Expected-Last-Subject-Sequence"] = strconv.FormatUint(lastCopy, 10)
			header["Nats-Expected-Last-Subject-Sequence-Subject"] = sessionAllRights
		}
		if i == copies {
			header["Nats-Batch-Commit"] = "1"
			return h.mailboxPut(t, mailboxMessage(sessionCopySubject, data, header))
		}
		if err := h.modern.Conn().PublishMsg(mailboxMessage(sessionOtherRights, data, header)); err != nil {
			t.Fatalf("publish message %d of batch %s: %v", i, id, err)
		}
	}
}

func (h *hub) requireMailboxHolds(t *testing.T, want uint64) {
	t.Helper()
	if state := h.streamInfo(t, topology.MailboxStream).State; state.Msgs != want || (want > 0 && state.FirstSeq != 1) {
		t.Fatalf("ENVOY_MAILBOXES holds %d messages from sequence %d, want %d from 1", state.Msgs, state.FirstSeq, want)
	}
}

func theMailboxStreamStoresABatchOnTheSessionsLastCopy(t *testing.T, h *hub) {
	h.mailboxStream(t, asDeclared)
	single := h.mailboxPut(t, mailboxMessage(sessionCopySubject, []byte("copy"), nil))
	if single.Error != nil {
		t.Fatalf("a single copy is refused: %v", single.Error)
	}
	if ack := h.mailboxBatch(t, "batch-1", single.Sequence, []byte("copy")); ack.Error != nil || ack.Count != 3 || ack.Sequence != single.Sequence+3 {
		t.Fatalf("a batch of 3 behind copy %d is answered %+v (%v), want its 3 copies stored behind it", single.Sequence, ack, ack.Error)
	}
	h.requireMailboxHolds(t, 4)
	const wrongLastSequence, wrongLastSequenceConstant = 10071, 10164
	ack := h.mailboxBatch(t, "batch-2", single.Sequence, []byte("copy"))
	if ack.Error == nil || (ack.Error.ErrorCode != wrongLastSequence && ack.Error.ErrorCode != wrongLastSequenceConstant) {
		t.Fatalf("a batch on a copy that is no longer the session's last is answered %+v (%v), want a wrong last sequence", ack, ack.Error)
	}
	h.requireMailboxHolds(t, 4)
}

func theMailboxStreamRefusesAMessageWithALifeOfItsOwn(t *testing.T, h *hub) {
	h.mailboxStream(t, asDeclared)
	const messageTTLDisabled = 10166
	for _, subject := range []string{sessionCopySubject, bus.MailboxHoldBarrier} {
		ack := h.mailboxPut(t, mailboxMessage(subject, []byte("x"), map[string]string{"Nats-TTL": "72h"}))
		if ack.Error == nil || ack.Error.ErrorCode != messageTTLDisabled {
			t.Errorf("a message with a Nats-TTL on %s is answered %+v (%v), want the refusal %d", subject, ack, ack.Error, messageTTLDisabled)
		}
	}
	h.requireMailboxHolds(t, 0)
}

func theMailboxStreamCapturesNoRoleMailAndNoFence(t *testing.T, h *hub) {
	h.mailboxStream(t, asDeclared)
	for _, subject := range []string{
		"notifications.envoy.mailbox.role.INFRA.reviewer.copy_1",
		"notifications.envoy.mailbox.role.0.INFRA.reviewer.copy_1",
		"notifications.envoy.mailbox.fence.0",
	} {
		msg := mailboxMessage(subject, []byte("x"), map[string]string{"Nats-Expected-Stream": topology.MailboxStream})
		if answer, err := h.modern.Conn().RequestMsgWithContext(testwait.Context(t), msg); !errors.Is(err, nats.ErrNoResponders) {
			t.Errorf("a put on %s is answered %v (%v), want no stream to take it", subject, answer, err)
		}
	}
	h.requireMailboxHolds(t, 0)
}

// The row's 72 hours run as one second here, so a row without an age never ends either message.
func theMailboxStreamsAgeEndsTheBarrierAndACopy(t *testing.T, h *hub) {
	h.mailboxStream(t, func(config *nats.StreamConfig) {
		config.MaxAge /= time.Duration((72 * time.Hour).Seconds())
		config.Duplicates = min(config.Duplicates, max(config.MaxAge, time.Second))
	})
	for _, subject := range []string{bus.MailboxHoldBarrier, sessionCopySubject} {
		if ack := h.mailboxPut(t, mailboxMessage(subject, []byte(strings.Repeat("h", 22)), nil)); ack.Error != nil {
			t.Fatalf("a plain put on %s is refused: %v", subject, ack.Error)
		}
	}
	testwait.Eventually(t, "ENVOY_MAILBOXES' age ends the barrier and the copy", func() bool {
		return h.streamInfo(t, topology.MailboxStream).State.Msgs == 0
	})
}

func aFullMailboxStreamRefusesACopyAndDropsNothing(t *testing.T, h *hub) {
	h.mailboxStream(t, func(config *nats.StreamConfig) { config.MaxBytes = 1 << 20 })
	data := make([]byte, 200<<10)
	const fit, streamStoreFailed = 5, 10077
	for i := range fit {
		if ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, data, nil)); ack.Error != nil {
			t.Fatalf("copy %d of the %d that fit is refused: %v", i+1, fit, ack.Error)
		}
	}
	ack := h.mailboxPut(t, mailboxMessage(sessionCopySubject, data, nil))
	if ack.Error == nil || ack.Error.ErrorCode != streamStoreFailed || !strings.Contains(ack.Error.Description, "maximum bytes exceeded") {
		t.Fatalf("a copy past the byte limit is answered %+v (%v), want its bytes refused", ack, ack.Error)
	}
	if ack := h.mailboxBatch(t, "past-the-limit", fit, data); ack.Error == nil {
		t.Fatalf("a batch past the byte limit is stored: %+v", ack)
	}
	h.requireMailboxHolds(t, fit)
}
