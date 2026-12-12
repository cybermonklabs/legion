package streamset

import (
	"fmt"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// MailboxStream is the session mailbox stream. The writer hold protects it in every build, and a
// build with no declared row for it refuses it (MailboxSettings). Naming it here declares no store,
// byte limit or account layout.
const MailboxStream = "ENVOY_MAILBOXES"

// The one republish the writer hold admits, and only on a declared MailboxStream: no broader
// wildcard, other prefix, placeholder or mapping function.
const (
	mailboxSource      = "notifications.envoy.mailbox.session.>"
	mailboxDestination = "envoy.live.session.>"
)

func exactMailboxRepublish(republish *nats.RePublish) bool {
	return republish != nil && republish.Source == mailboxSource &&
		republish.Destination == mailboxDestination && !republish.HeadersOnly
}

// AdmitsMailboxRepublish reports whether info's republish is the one the hold admits: stream is the
// declared MailboxStream, both its declaration and info carry exactly the admitted pair, and info
// passes MailboxSettings. It proves no disjointness: every caller that lets the republish stand
// must also pass MailboxDisjoint over a complete inventory before it changes stored data.
// ServerWrites still names the republish as a server write; each caller drops it by this answer.
func AdmitsMailboxRepublish(stream Stream, info Info) bool {
	return stream.Name == MailboxStream && stream.Config.Name == MailboxStream && info.Config.Name == MailboxStream &&
		exactMailboxRepublish(stream.Config.RePublish) && exactMailboxRepublish(info.Config.RePublish) &&
		MailboxSettings(stream, info) == nil
}

// MailboxSettings refuses each unsafe setting of info, the MailboxStream as read, against stream,
// its declaration (the zero Stream when the build declares none): no declaration at all, a
// republish other than the admitted pair on both sides, sources, a mirror, a subject transform,
// message schedules, subject_delete_marker_ttl, a sealed stream, and allow_msg_ttl its declaration
// does not hold. A server's configuration alone never admits a republish or a TTL, and no caller
// strips a refused setting into a passing reading. It is nil for any other stream.
func MailboxSettings(stream Stream, info Info) error {
	cfg := info.Config
	if cfg.Name != MailboxStream {
		return nil
	}
	if stream.Name != MailboxStream || stream.Config.Name != MailboxStream {
		return fmt.Errorf("%s has no mailbox declaration in this build", MailboxStream)
	}
	if stream.Config.RePublish != nil && cfg.RePublish == nil {
		return fmt.Errorf("%s is missing its declared republish", MailboxStream)
	}
	if cfg.RePublish != nil && (!exactMailboxRepublish(stream.Config.RePublish) || !exactMailboxRepublish(cfg.RePublish)) {
		return fmt.Errorf("%s republish requires a declaration of exactly %q -> %q, with headers_only false", MailboxStream, mailboxSource, mailboxDestination)
	}
	switch {
	case len(cfg.Sources) > 0:
		return fmt.Errorf("%s has sources", MailboxStream)
	case cfg.Mirror != nil:
		return fmt.Errorf("%s has mirror", MailboxStream)
	case cfg.SubjectTransform != nil:
		return fmt.Errorf("%s has subject_transform", MailboxStream)
	case info.AllowMsgSchedules:
		return fmt.Errorf("%s has allow_msg_schedules", MailboxStream)
	case cfg.SubjectDeleteMarkerTTL != 0:
		return fmt.Errorf("%s has subject_delete_marker_ttl", MailboxStream)
	case cfg.Sealed:
		return fmt.Errorf("%s is sealed", MailboxStream)
	case cfg.AllowMsgTTL && !stream.Config.AllowMsgTTL:
		return fmt.Errorf("%s has undeclared allow_msg_ttl", MailboxStream)
	}
	return nil
}

// MailboxDisjoint proves the complete destination language disjoint from every
// declared subject, every protected subject and every listed stream's subjects,
// including the mailbox's own. inventory must come from a complete ListStreams
// reading; equality with a declaration is not a substitute. It also checks a
// declared mailbox before its create, when inventory cannot yet contain it.
func MailboxDisjoint(declared []Stream, inventory []Info, protected []string) error {
	mailbox, declaredMailbox := Find(declared, MailboxStream)
	active := declaredMailbox && mailbox.Config.RePublish != nil
	if declaredMailbox {
		if err := MailboxSettings(mailbox, Info{StreamInfo: nats.StreamInfo{Config: mailbox.Config}}); err != nil {
			return err
		}
	}
	for _, info := range inventory {
		if info.Config.Name != MailboxStream {
			continue
		}
		if err := MailboxSettings(mailbox, info); err != nil {
			return err
		}
		active = active || info.Config.RePublish != nil
	}
	if !active {
		return nil
	}
	check := func(owner, scope string, subjects []string) error {
		if subject, ok := Overlapping(mailboxDestination, subjects); ok {
			return fmt.Errorf("%s republish destination %q overlaps %s%s subject %q", MailboxStream, mailboxDestination, owner, scope, subject)
		}
		return nil
	}
	if err := check("protected", "", protected); err != nil {
		return err
	}
	for _, stream := range declared {
		if err := check(stream.Name, "'s declared", stream.Config.Subjects); err != nil {
			return err
		}
	}
	for _, info := range inventory {
		if err := check(info.Config.Name, "'s listed", info.Config.Subjects); err != nil {
			return err
		}
	}
	return nil
}

// Overlapping is the first of subjects that subject could share a literal subject with, by
// nats-server's own SubjectsCollide, and false for none.
func Overlapping(subject string, subjects []string) (string, bool) {
	for _, other := range subjects {
		if natsserver.SubjectsCollide(subject, other) {
			return other, true
		}
	}
	return "", false
}
