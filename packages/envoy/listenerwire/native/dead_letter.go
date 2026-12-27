package native

import (
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

var (
	deadLetterKeys = []string{"form", "identity", "recipient", "mailbox_stream_id", "reason", "sender_routing"}
	holderKeys     = []string{"holder", "holder_generation", "holder_epoch"}
)

// UnopenedNotice is what the sender of a message that ended as UnopenedReason reads, whichever
// service tells it. at is when the message's dead letter was stored, written in UTC to the second,
// so that a notice sent again says the same.
func UnopenedNotice(at time.Time) string {
	return "The agent had your message and did not confirm it. It is not known whether the agent acted on it. By " +
		at.UTC().Format(time.RFC3339) +
		" the agent had not opened it again, and it is not sent again by itself. The agent may still open it. Check what was done before you send it again."
}

func DecodeDeadLetter(body []byte) (DeadLetter, error) {
	r := readRecord("dead letter", body, 0)
	r.keys(deadLetterKeys, holderKeys...)
	d := DeadLetter{Form: r.word("form", deadLetterForms)}
	if d.Form == DeadLetterFormRole {
		r.keys(slices.Concat(deadLetterKeys, holderKeys))
	} else {
		r.keys(deadLetterKeys)
	}
	identity := r.object("identity", r.fields["identity"])
	if d.Form == DeadLetterFormRole {
		identity.keys([]string{"mailbox_subject", "mailbox_seq"})
	} else {
		identity.keys([]string{"context", "mailbox_subject", "mailbox_seq"})
		d.Identity.Context = identity.matching("context", ValidContextID, "a context id")
	}
	d.Identity.MailboxSubject = identity.matching("mailbox_subject", validOriginSubject, "a mailbox subject")
	d.Identity.MailboxSeq = identity.integer("mailbox_seq", JSONSequenceMax)
	if d.Identity.MailboxSeq == 0 {
		r.fail("mailbox_seq must be positive")
	}
	recipient := r.object("recipient", r.fields["recipient"])
	if d.Form == DeadLetterFormRole {
		recipient.keys([]string{"project", "role"})
		recipient.decode("project", &d.Recipient.Project, "a string")
		recipient.decode("role", &d.Recipient.Role, "a string")
		if _, err := RoleDeadLetterSubject(d.Recipient.Project, d.Recipient.Role); err != nil {
			r.fail("recipient names no role's dead-letter subject")
		}
		if d.Identity.MailboxSubject != RoleMailboxPrefix+d.Recipient.Project+"."+d.Recipient.Role {
			r.fail("role identity does not name its recipient's mailbox")
		}
		d.DeadLetterHolder = &DeadLetterHolder{
			Holder:           r.session("holder"),
			HolderGeneration: r.integer("holder_generation", JSONSequenceMax),
			HolderEpoch:      r.integer("holder_epoch", JSONSequenceMax),
		}
	} else {
		recipient.keys([]string{"session_id", "context"})
		d.Recipient.SessionID = recipient.session("session_id")
		d.Recipient.Context = recipient.matching("context", ValidContextID, "a context id")
		if _, err := DeadLetterSubject(d.Recipient.SessionID, d.Recipient.Context); err != nil {
			r.fail("%v", err)
		}
		if d.Identity.Context != d.Recipient.Context {
			r.fail("identity does not name the refusing context")
		}
		sid, _, ok := parseSessionMailbox(d.Identity.MailboxSubject)
		if !ok || (d.Form == DeadLetterFormSession && sid != d.Recipient.SessionID) || (d.Form == DeadLetterFormInherited && sid == d.Recipient.SessionID) {
			r.fail("copy mailbox does not match the dead-letter form")
		}
	}
	d.MailboxStreamID = r.streamIdentity("mailbox_stream_id")
	reason := r.object("reason", r.fields["reason"])
	reason.keys([]string{"kind"}, "case")
	nonempty := func(s string) bool { return s != "" && utf8.ValidString(s) }
	d.Reason.Kind = reason.matching("kind", nonempty, "a refusal reason")
	if reason.has("case") {
		d.Reason.Case = reason.word("case", agentInputRefusalCases)
	}
	if (d.Reason.Kind == AgentInputRefused) != (d.Reason.Case != "") {
		r.fail("agent_input_refused requires its case, and other reasons carry none")
	}
	routing := r.object("sender_routing", r.fields["sender_routing"])
	routing.keys([]string{"session_id", "subject"})
	d.SenderRouting.SessionID = routing.matching("session_id", nonempty, "a sender session id")
	d.SenderRouting.Subject = routing.matching("subject", validOriginSubject, "a sender routing subject")
	if err := r.failed(); err != nil {
		return DeadLetter{}, err
	}
	return d, nil
}

func EncodeDeadLetter(d DeadLetter) ([]byte, error) {
	texts := []string{d.Identity.Context, d.Identity.MailboxSubject, d.Recipient.SessionID, d.Recipient.Context, d.Recipient.Project, d.Recipient.Role, d.MailboxStreamID, d.Reason.Kind, d.Reason.Case, d.SenderRouting.SessionID, d.SenderRouting.Subject}
	if d.DeadLetterHolder != nil {
		texts = append(texts, d.Holder)
	}
	raw, err := encodeRecord(d, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeDeadLetter(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

type roleCopyIdentity struct {
	MailboxStreamID string `json:"mailbox_stream_id"`
	MailboxSubject  string `json:"mailbox_subject"`
	MailboxSeq      uint64 `json:"mailbox_seq"`
}

func DeadLetterIdentity(d DeadLetter) (string, error) {
	if _, err := EncodeDeadLetter(d); err != nil {
		return "", err
	}
	var identity any = d.Identity
	if d.Form == DeadLetterFormRole {
		identity = roleCopyIdentity{MailboxStreamID: d.MailboxStreamID, MailboxSubject: d.Identity.MailboxSubject, MailboxSeq: d.Identity.MailboxSeq}
	}
	raw, err := encodeRecord(identity, d.MailboxStreamID, d.Identity.Context, d.Identity.MailboxSubject)
	if err != nil {
		return "", fmt.Errorf("dead-letter identity: %w", err)
	}
	return string(raw), nil
}
