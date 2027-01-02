package serviceside

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	holdersLetter = "role-unread-holder."
	unreadText    = "No server can read the stored text any more, and nobody read the message."
)

// EndUnread ends a copy that nobody can read. It tells the sender and the role's holder first and writes the outcome
// then: an outcome that names the end is not ended again, so nobody would hear of it after a stop in between. What it
// tells has fixed ids, so a repeat tells nobody twice. The first end stands, since the write is conditional on the outcome
// that was read.
//
// The holder's letter names the role, so for a project that is not public it lies under the project, as a sender's notice
// does. The letter to a session that sent the message has words of its own, since the one for an expiry says that the
// message waited for 72 hours.
func (s *Side) EndUnread(ctx context.Context, unread rolemove.Unreadable) rolemove.WriteResult {
	notSent := func(err error) rolemove.WriteResult { return atleader.Refused("nothing was written: " + err.Error()) }
	if unread.Store.Kind != rolemove.StoreMailbox || !ofSide(unread.Store) || unread.StoredID == "" || unread.Sequence == 0 {
		return wrongSide("end of such a copy")
	}
	mailbox, err := s.mailbox(ctx, unread)
	if err != nil {
		return notSent(err)
	}
	noted, err := s.outcome(ctx, unread.StoredID)
	switch {
	case err != nil:
		return notSent(err)
	case noted.spoiled:
		return notSent(fmt.Errorf("the leader of %s lists the outcome of the copy %s and cannot read it", s.ended.Name, unread.StoredID))
	case noted.outcome.EndedIn(mailbox):
		return rolemove.WriteResult{State: rolemove.WriteDone, Revision: noted.revision}
	}
	holder, err := s.holder(ctx, unread.Role)
	if err != nil {
		return notSent(err)
	}
	now := s.now()
	letters, err := s.letters(ctx, unread, noted, holder, now)
	if err != nil {
		return notSent(err)
	}
	for _, letter := range letters {
		if said := s.log.Write(ctx, letter); said.State != rolemove.WriteDone {
			said.Cause = fmt.Sprintf("the end of the copy %s is not told on %s: %s", unread.StoredID, letter.Subject, said.Cause)
			return said
		}
	}
	value, err := rolelease.EncodeOutcome(rolelease.EndOutcome(noted.outcome, rolelease.Outcome{
		Mailbox: mailbox, Ended: rolelease.EndExpired, Sequence: unread.Sequence, EndedAt: now.Truncate(time.Millisecond),
	}))
	if err != nil {
		return notSent(err)
	}
	subject := outcomeSubjects + unread.StoredID
	return s.stores.Write(ctx, atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, bus.LastOn{Subject: subject, Sequence: noted.revision}))
}

func (s *Side) mailbox(ctx context.Context, unread rolemove.Unreadable) (string, error) {
	from := s.mail[unread.Store.Number].from
	listed, err := from.Count(ctx, unread.Subject)
	if err != nil {
		return "", err
	}
	if listed.Subjects[unread.Subject] == 0 {
		return "", fmt.Errorf("the leader of %s has no copy on %s any more", from.Name, unread.Subject)
	}
	if name := listed.Metadata[bus.StreamIDMetadataKey]; name != "" {
		return name, nil
	}
	return "", fmt.Errorf("the stream %s has no identity", from.Name)
}

func (s *Side) holder(ctx context.Context, role rolelease.Role) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	subject := leaseSubjects + role.Key()
	_, lost, err := s.leases.catchUp(ctx, func() bool { return true })
	if err != nil {
		return "", err
	}
	if slices.Contains(lost, subject) {
		return "", fmt.Errorf("the leader of %s lists %s and cannot read it", s.leases.from.Name, subject)
	}
	lease, stands, err := leaseOf(role, s.leases.held[subject])
	if err != nil || !stands || lease.Holder == nil {
		return "", err
	}
	return lease.Holder.Session, nil
}

func (s *Side) letters(ctx context.Context, unread rolemove.Unreadable, noted noted, holder string, now time.Time) ([]*nats.Msg, error) {
	var letters []*nats.Msg
	add := func(subject, id string, body []byte) {
		letters = append(letters, &nats.Msg{Subject: subject, Data: body, Header: nats.Header{
			nats.MsgIdHdr: {id}, nats.ExpectedStreamHdr: {bus.Stream},
		}})
	}
	if noted.outcome != nil && noted.outcome.Sent != nil {
		if notice, somebody := noted.outcome.Sent.Notice(rolelease.EndExpired); somebody {
			body, err := sendersLetter(unread, noted, notice, now)
			if err != nil {
				return nil, err
			}
			add(notice.Subject, notice.ID, body)
		}
	}
	if holder != "" {
		key := holdersLetter + unread.StoredID
		body, err := json.Marshal(letter(holder, id.Keyed(key), key, now,
			"A message to role "+unread.Role.Key()+", which you hold, ended unread.",
			"Envoy dropped a message that was sent to role "+unread.Role.Key()+", which you hold. "+unreadText+" Its sender can send it again."))
		if err != nil {
			return nil, err
		}
		add(s.holdersSubject(ctx, unread.Role, holder), key, body)
	}
	return letters, nil
}

func (s *Side) holdersSubject(ctx context.Context, role rolelease.Role, holder string) string {
	if role.Project == contracts.NoProject || rolemove.PublicBut(s.private(ctx))(role.Project) == rolelease.Yes {
		return contracts.AgentTopicPrefix + holder
	}
	return strings.Replace(bus.RoleNoticeSubjects, "*.*", role.Project+"."+holder, 1)
}

func sendersLetter(unread rolemove.Unreadable, noted noted, notice rolelease.Notice, now time.Time) ([]byte, error) {
	sent := noted.outcome.Sent
	eventID := noted.outcome.Answer.EventID
	if notice.Reader == rolelease.CallerDispatch || notice.Reader == rolelease.CallerDaemon {
		text, err := json.Marshal(contracts.Envelope{
			EventID: eventID, SourceEventID: sent.SourceEventID, DedupeKey: sent.DedupeKey, SourceSession: sent.From.Session,
			Topic: contracts.RoleTopicPrefix + unread.Role.Key(), PayloadSummary: unreadText,
		})
		if err != nil {
			return nil, err
		}
		return rolerecord.Notice(rolerecord.Ended{
			Role: unread.Role, Body: text, Record: rolelease.CopyRecord{From: sent.From}, Sequence: unread.Sequence, First: noted.at, At: now,
		}, notice)
	}
	return json.Marshal(letter(sent.From.Session, notice.EventID, notice.ID, now,
		"Envoy dropped your message to role "+unread.Role.Key()+": nobody can read it any more.",
		strings.Join([]string{
			"Envoy dropped a message that you published to role " + unread.Role.Key() + ".",
			"The event ID of the message is " + rolenotice.ShownEventID(eventID) + ".",
			unreadText,
			"The key of the message is " + rolenotice.ShownValue(sent.DedupeKey) + ". Send the message again with a new key if it still matters.",
		}, "\n")))
}

func letter(reader, eventID, key string, now time.Time, summary, text string) contracts.Envelope {
	return contracts.Envelope{
		EventID: eventID, Source: "envoy", SourceEventID: eventID, Topic: contracts.LegacyAgentSubject(reader), DedupeKey: key,
		IssuedAt: now.UnixMilli(), PayloadSummary: summary, Payload: text, TraceID: id.Keyed(eventID),
	}
}
