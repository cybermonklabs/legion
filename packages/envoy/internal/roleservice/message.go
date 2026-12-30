package roleservice

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrInvalidSend refuses a send that can never be taken as it is. A repeat of it gets the same error.
var ErrInvalidSend = errors.New("the send cannot be taken")

const (
	daemonNotices = "notifications.envoy.kept.daemon."
	// takenOverKey begins the dedupe key that a listener gives a message which it hands to a new holder.
	takenOverKey = "agent.takeover."
)

// message is a send as the mailbox keeps it.
type message struct {
	id      string
	eventID string
	body    []byte
	record  rolelease.CopyRecord
}

func (e *Engine) message(by rolelease.Caller, role rolelease.Role, ask SendRequest) (message, error) {
	from := rolelease.Sender{Kind: by.Kind, Principal: by.Principal, Session: ask.SourceSession}
	if by.Kind == rolelease.CallerSession {
		from.Session = by.Session
	}
	m := message{id: rolelease.CopyID(from, ask.ID, role)}
	item, body, err := e.text(by, m.id, ask.Envelope)
	if err != nil {
		return message{}, fmt.Errorf("%w: its envelope: %w", ErrInvalidSend, err)
	}
	m.eventID, m.body = item.EventID, body
	lane := ""
	if by.Kind == rolelease.CallerDaemon {
		project := strings.ToUpper(by.Principal)
		if !contracts.IsLegionDaemonSession(contracts.LegionDaemonSessionPrefix + project) {
			return message{}, fmt.Errorf("%w: the identity of the daemon is no project's token", ErrInvalidSend)
		}
		lane = daemonNotices + project + "." + role.Key()
	}
	projects, placed := projectsOf(ask.Origin, body)
	m.record, err = rolelease.NewCopy(rolelease.Message{
		To: role, From: from, ID: ask.ID, Origin: ask.Origin, Mentions: rolelease.Mentions{Projects: projects, Placed: placed},
		NoticeID: randomID(), NoticeEventID: randomID(), DaemonLane: lane,
	})
	if err != nil {
		return message{}, fmt.Errorf("%w: %w", ErrInvalidSend, err)
	}
	return m, nil
}

// text is the envelope that the mailbox keeps, and its bytes. Dispatch's stays as it is.
func (e *Engine) text(by rolelease.Caller, copyID string, stated []byte) (contracts.Envelope, []byte, error) {
	var item contracts.Envelope
	if !utf8.Valid(stated) {
		return item, nil, errors.New("it is no UTF-8")
	}
	if err := json.Unmarshal(stated, &item); err != nil {
		return item, nil, err
	}
	if by.Kind == rolelease.CallerDispatch {
		return item, stated, item.Validate()
	}
	eventID := rolenotice.KeyedEventID(copyID)
	if by.Kind == rolelease.CallerSession {
		if _, publisher := contracts.PublisherOf(item.Source); publisher {
			return item, nil, fmt.Errorf("a session cannot be the source %s", item.Source)
		}
		if strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) || strings.HasPrefix(item.DedupeKey, takenOverKey) {
			return item, nil, fmt.Errorf("the dedupe key %q is a listener's", item.DedupeKey)
		}
		item = e.sessionText(by.Session, item)
		item.SourceEventID, item.TraceID = eventID, eventID
	}
	item.EventID = eventID
	if err := item.Validate(); err != nil {
		return item, nil, err
	}
	body, err := json.Marshal(item)
	return item, body, err
}

// sessionText keeps what the listener's publish route takes from a session, and nothing else.
func (e *Engine) sessionText(session string, stated contracts.Envelope) contracts.Envelope {
	said := contracts.Message{
		Source: stated.Source, SourceSession: session, Text: stated.PayloadSummary, InReplyTo: stated.InReplyTo,
		Supersedes: stated.Supersedes, Urgency: stated.Urgency, ExpectsReply: stated.ExpectsReply, ExpiresAt: stated.ExpiresAt,
	}
	if stated.Payload != "" {
		said.Payload = &stated.Payload
	}
	item := contracts.MessageEnvelope(said, stated.Topic, stated.DedupeKey)
	item.IssuedAt = e.now().UnixMilli()
	item.Sender = &contracts.EnvelopeSender{SessionID: session}
	return item
}

// projectsOf are the projects that a text names, and those of the subject on which it was first
// published. It places no text that can be of any project.
func projectsOf(origin string, text []byte) (projects []string, placed bool) {
	named, err := frameprojects.Read(text).Projects()
	return append(named, contracts.SubjectProjects(origin)...), err == nil
}

func randomID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}
