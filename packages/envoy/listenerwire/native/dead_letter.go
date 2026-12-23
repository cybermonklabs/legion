package native

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// deadLetterKeys are the fields of every dead-letter record, and holderKeys the holder pair that a
// role-form record carries beside them and no other form does.
var (
	deadLetterKeys = []string{"form", "identity", "recipient", "mailbox_stream_id", "reason", "sender_routing"}
	holderKeys     = []string{"holder", "holder_generation", "holder_epoch"}
)

// DecodeDeadLetter refuses incomplete routing or copy identities before a position may advance.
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
		// RoleDeadLetterSubject holds the recipient to the role mailbox's grammar, and its prefix is as
		// long as RoleMailboxPrefix, so the recipient's mailbox subject needs no rule of its own here.
		if d.Identity.MailboxSubject != subjectspec.RoleMailboxPrefix+d.Recipient.Project+"."+d.Recipient.Role {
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
	if (d.Reason.Kind == subjectspec.AgentInputRefused) != (d.Reason.Case != "") {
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

// EncodeDeadLetter has no payload field; only the identity and sender routing survive a refusal.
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

// roleCopyIdentity is a role-form record's copy identity.
type roleCopyIdentity struct {
	MailboxStreamID string `json:"mailbox_stream_id"`
	MailboxSubject  string `json:"mailbox_subject"`
	MailboxSeq      uint64 `json:"mailbox_seq"`
}

// DeadLetterIdentity names the copy a record refused, so a repeated report names the same record. A
// session or inherited form's is the refusing context with the copy's mailbox subject and sequence,
// so copies from two predecessors' mailboxes at one sequence are two. A role form's is the mailbox
// stream identity with the mailbox subject and sequence, and no part of the holder pair: a record a
// replica stores after a holder change names the first writer's copy, and a reused subject and
// sequence under another stream identity is another copy.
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
