package native

import (
	"fmt"
	"slices"
	"unicode/utf8"
)

// DecodeDeadLetter refuses incomplete routing or copy identities before a position may advance.
func DecodeDeadLetter(body []byte) (DeadLetter, error) {
	r := readRecord("dead letter", body, 0)
	r.keys([]string{"form", "identity", "recipient", "mailbox_stream_id", "reason", "sender_routing"})
	d := DeadLetter{Form: r.matching("form", func(s string) bool {
		return s == DeadLetterFormSession || s == DeadLetterFormRole || s == DeadLetterFormInherited
	}, "a dead-letter form")}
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
		d.Recipient.Project = recipient.matching("project", func(s string) bool { return s != "" && utf8.ValidString(s) }, "a project")
		d.Recipient.Role = recipient.matching("role", ValidSubjectToken, "a role")
		mailbox, err := RoleMailboxSubject(d.Recipient.Project, d.Recipient.Role)
		if err != nil || mailbox != d.Identity.MailboxSubject {
			r.fail("role identity does not name its recipient's mailbox")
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
		sid, ctx, ok := parseSessionMailbox(d.Identity.MailboxSubject)
		if !ok || (d.Form == DeadLetterFormSession && (sid != d.Recipient.SessionID || ctx != d.Recipient.Context)) || (d.Form == DeadLetterFormInherited && sid == d.Recipient.SessionID) {
			r.fail("copy mailbox does not match the dead-letter form")
		}
	}
	d.MailboxStreamID = r.streamIdentity("mailbox_stream_id")
	reason := r.object("reason", r.fields["reason"])
	reason.keys([]string{"kind"}, "case")
	nonempty := func(s string) bool { return s != "" && utf8.ValidString(s) }
	d.Reason.Kind = reason.matching("kind", nonempty, "a refusal reason")
	if reason.has("case") {
		d.Reason.Case = reason.matching("case", func(s string) bool {
			return slices.Contains([]string{AgentInputRefusalRoleMailbox, AgentInputRefusalOtherSession, AgentInputRefusalProjectMismatch, AgentInputRefusalUnsupportedVersionOrKind, AgentInputRefusalMalformed}, s)
		}, "an agent-input refusal case")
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

// EncodeDeadLetter has no payload field; only the identity and sender routing survive a refusal.
func EncodeDeadLetter(d DeadLetter) ([]byte, error) {
	raw, err := encodeRecord(d, d.Identity.Context, d.Identity.MailboxSubject, d.Recipient.SessionID, d.Recipient.Context, d.Recipient.Project, d.Recipient.Role, d.MailboxStreamID, d.Reason.Kind, d.Reason.Case, d.SenderRouting.SessionID, d.SenderRouting.Subject)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeDeadLetter(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DeadLetterIdentity excludes stream incarnation so a repeated inherited report names the same record.
func DeadLetterIdentity(d DeadLetter) (string, error) {
	if _, err := EncodeDeadLetter(d); err != nil {
		return "", err
	}
	raw, err := encodeRecord(d.Identity, d.Identity.Context, d.Identity.MailboxSubject)
	if err != nil {
		return "", fmt.Errorf("dead-letter identity: %w", err)
	}
	return string(raw), nil
}
