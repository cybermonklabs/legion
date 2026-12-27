// Package frameprojects reads which projects a stored message names, and cuts what a reader may
// not see out of a Dispatch event. It holds no list of private projects and decides nothing about
// a message: its caller compares the projects with what the reader may see.
package frameprojects

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// ErrDispatchProjectUnread identifies a Dispatch message that cannot be placed in a project.
var ErrDispatchProjectUnread = errors.New("the project of the Dispatch message cannot be read")

const dispatchStartedSubject = "notifications.dispatch.server.started"

// Read returns the projects that a message stored on subject and relayed to sessionID names, and
// its Dispatch event where that event names a project.
//
// An error means that the message can be of any project: ErrAmbiguousKey, ErrPrototypeKey,
// ErrDispatchProjectUnread, or roleframe.ErrUnreadable for a message on an agent subject.
func Read(sessionID, subject string, data []byte) (named []string, event Event, err error) {
	topic, _, err := Field(data, "topic")
	if err != nil {
		return nil, Event{}, err
	}
	if strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		if _, _, err := Field(data, "role"); err != nil {
			return nil, Event{}, err
		}
		frame, err := roleframe.Read(data)
		if err != nil {
			return nil, Event{}, err
		}
		topic, topicErr := roleframe.FieldText("topic", frame.Topic)
		mark, markErr := roleframe.FieldText("role", frame.Mark)
		if topicErr != nil || markErr != nil {
			return nil, Event{}, roleframe.ErrUnreadable
		}
		if !strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			named = OfTopic(topic)
		}
		roles := []string{frame.Role}
		if mark != "" {
			claim, _ := contracts.RoleClaimOf(mark)
			roles = append(roles, claim.Key)
		}
		for _, role := range roles {
			if project, _ := contracts.ParseRoleClaimKey(role); project != "" && project != contracts.NoProject {
				named = append(named, project)
			}
		}
	} else {
		named = append(OfTopic(subject), OfTopic(topic)...)
	}
	source, _, err := Field(data, "source")
	if err != nil {
		return nil, Event{}, err
	}
	if source != "dispatch" {
		return named, Event{}, nil
	}
	event, found, err := ReadEvent(data)
	switch {
	case err != nil:
		return nil, Event{}, err
	case !found:
		if dispatchAnnouncement(subject, topic, data) {
			return named, Event{}, nil
		}
		return nil, Event{}, ErrDispatchProjectUnread
	case event.Project != "":
		if event.Project != contracts.NoProject {
			named = append(named, event.Project)
		}
		if event.Child != "" {
			named = append(named, event.Child)
		}
		return named, event, nil
	}
	direct, err := event.DirectMessageTo(sessionID)
	switch {
	case err != nil:
		return nil, Event{}, err
	case !direct || !sessionsOwnAgentSubject(sessionID, subject):
		return nil, Event{}, ErrDispatchProjectUnread
	}
	return named, Event{}, nil
}

// OfTopic returns the projects that a topic or a topic filter names in its own text.
func OfTopic(topic string) []string {
	var named []string
	add := func(project string) {
		if project != "" && project != contracts.NoProject && !slices.Contains(named, project) {
			named = append(named, project)
		}
	}
	if project, _, ok := contracts.SubjectProject(topic); ok {
		add(project)
	}
	if rest, isIssue := strings.CutPrefix(topic, contracts.DispatchIssueTopicPrefix); isIssue {
		if first, after, found := strings.Cut(rest, "."); found && first == "*" {
			key, _, _ := strings.Cut(after, ".")
			if project, isKey := contracts.IssueProject(key); isKey {
				add(project)
			}
		}
	}
	if lane, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix); isRole && !strings.ContainsAny(lane, "*>") {
		claim, _ := contracts.RoleClaimOf(lane)
		add(claim.Project)
	}
	return named
}

func dispatchAnnouncement(subject, topic string, data []byte) bool {
	if subject != dispatchStartedSubject || topic != dispatchStartedSubject {
		return false
	}
	raw, present, err := Field(data, "payload")
	if err != nil || !present || !json.Valid([]byte(raw)) {
		return false
	}
	fields, err := exactJSONObject(json.RawMessage(raw))
	if err != nil || !jsonKeysAmong(fields, "commit", "started_at", "emits", "emits_fields") {
		return false
	}
	for _, key := range []string{"commit", "started_at"} {
		var text string
		if value := fields[key]; len(value) == 0 || value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return false
		}
	}
	for _, key := range []string{"emits", "emits_fields"} {
		value, present := fields[key]
		if !present {
			continue
		}
		var entries []string
		if json.Unmarshal(value, &entries) != nil {
			return false
		}
		for _, entry := range entries {
			if entry == "" {
				return false
			}
			if key == "emits_fields" {
				event, field, found := strings.Cut(entry, ":")
				if !found || event == "" || field == "" || strings.Contains(field, ":") ||
					strings.ContainsAny(entry, "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff") {
					return false
				}
			}
		}
	}
	return true
}

func sessionsOwnAgentSubject(sessionID, subject string) bool {
	if subject == contracts.LegacyAgentSubject(sessionID) {
		return true
	}
	rest, found := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	_, target, cut := strings.Cut(rest, ".")
	return found && cut && target == sessionID
}
