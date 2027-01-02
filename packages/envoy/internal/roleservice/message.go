package roleservice

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrInvalidSend refuses a send that can never be taken as it is. A repeat of it gets the same error.
var ErrInvalidSend = errors.New("the send cannot be taken")

const daemonNotices = "notifications.envoy.kept.daemon."

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

type message struct {
	id      string
	eventID string
	body    []byte
	words   string
	asks    rolelease.Delivery
	record  rolelease.CopyRecord
}

func newMessage(by rolelease.Caller, role rolelease.Role, public rolelease.Public, ask SendRequest, now time.Time) (message, error) {
	var stated contracts.Envelope
	if err := json.Unmarshal(native.StatedEnvelope(ask.Envelope), &stated); err != nil {
		return message{}, fmt.Errorf("%w: its envelope cannot be read: %w", ErrInvalidSend, err)
	}
	from := rolelease.Sender{Kind: by.Kind, Principal: by.Principal, Session: stated.SourceSession}
	if by.Kind == rolelease.CallerSession {
		from = rolelease.Sender{Kind: by.Kind, Session: by.Session}
	}
	m := message{id: rolelease.CopyID(from, ask.ID, role)}
	item, body, err := textOf(by, m.id, stated, ask.Envelope, now)
	if err != nil {
		return message{}, fmt.Errorf("%w: its envelope: %w", ErrInvalidSend, err)
	}
	m.eventID, m.body, m.words, m.asks = item.EventID, body, wordsOf(role, body), deliveryOf(item.Payload)
	lane := ""
	if by.Kind == rolelease.CallerDaemon {
		project := strings.ToUpper(by.Principal)
		if !contracts.IsLegionDaemonSession(contracts.LegionDaemonSessionPrefix + project) {
			return message{}, fmt.Errorf("%w: the identity of the daemon is no project's token", ErrInvalidSend)
		}
		lane = daemonNotices + project + "." + role.Key()
	}
	m.record, err = rolelease.NewCopy(rolelease.Message{
		To: role, Public: public, From: from,
		ID: ask.ID, Origin: ask.Origin, Mentions: mentionsOf(role, ask.Origin, body),
		NoticeID: id.New(), NoticeEventID: id.New(), DaemonLane: lane,
	})
	if err != nil {
		return message{}, fmt.Errorf("%w: %w", ErrInvalidSend, err)
	}
	return m, nil
}

func textOf(by rolelease.Caller, copyID string, item contracts.Envelope, sent []byte, now time.Time) (contracts.Envelope, []byte, error) {
	if by.Kind == rolelease.CallerDispatch {
		return item, sent, item.Validate()
	}
	eventID := id.Keyed(copyID)
	if by.Kind == rolelease.CallerSession || by.Kind == rolelease.CallerUnnamed {
		if strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) || strings.HasPrefix(item.DedupeKey, contracts.TakeoverKeyPrefix) {
			return item, nil, fmt.Errorf("the dedupe key %q is a listener's", item.DedupeKey)
		}
		item = sessionText(by.Session, item, now)
		item.SourceEventID, item.TraceID = eventID, eventID
	}
	item.EventID = eventID
	if err := item.Validate(); err != nil {
		return item, nil, err
	}
	body, err := json.Marshal(item)
	return item, body, err
}

func sessionText(session string, stated contracts.Envelope, now time.Time) contracts.Envelope {
	said := contracts.Message{
		Source: stated.Source, SourceSession: session, Text: stated.PayloadSummary, InReplyTo: stated.InReplyTo,
		Supersedes: stated.Supersedes, Urgency: stated.Urgency, ExpectsReply: stated.ExpectsReply, ExpiresAt: stated.ExpiresAt,
	}
	if stated.Payload != "" {
		said.Payload = &stated.Payload
	}
	item := contracts.MessageEnvelope(said, stated.Topic, stated.DedupeKey)
	item.IssuedAt = now.UnixMilli()
	if session != "" {
		item.Sender = &contracts.EnvelopeSender{SessionID: session}
	}
	return item
}

func wordsOf(role rolelease.Role, text []byte) string {
	var item contracts.Envelope
	if json.Unmarshal(text, &item) != nil {
		return ""
	}
	return rolelease.WordsOf(role, item.PayloadSummary, item.Payload)
}

func storedText(body []byte) (item contracts.Envelope, err error) {
	text := native.StatedEnvelope(body)
	if text == nil {
		text = body
	}
	return item, json.Unmarshal(text, &item)
}

func deliveryOf(payload string) rolelease.Delivery {
	mode, err := native.DeliveryMode(payload)
	return rolelease.Delivery{Asked: mode != "" || err != nil, Mode: mode}
}

func mentionsOf(role rolelease.Role, origin string, text []byte) rolelease.Mentions {
	read := frameprojects.Read(text)
	named, err := read.Projects()
	for _, project := range read.UndeliveredProjects(frameprojects.Reader{}) {
		if !projectKey.MatchString(project) {
			err = frameprojects.ErrDispatchProjectUnread
			continue
		}
		named = append(named, project)
	}
	if err == nil {
		err = hiddenFromAll(role, named, text)
	}
	return rolelease.Mentions{Projects: append(named, contracts.SubjectProjects(origin)...), Placed: err == nil, Login: read.Login}
}

func hiddenFromAll(role rolelease.Role, named []string, text []byte) error {
	copied, err := storedCopy(role, text)
	if err != nil {
		return err
	}
	copied.Login = ""
	every := append(slices.Clone(named), role.Project)
	reader := visible.Reader{Projects: every, RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true, NoToken: true}
	return visible.Judge(reader, visible.PrivateList{State: visible.ListWhole, Projects: every}, copied).Err
}
