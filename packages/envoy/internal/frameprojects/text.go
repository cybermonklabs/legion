// Package frameprojects reads which projects the text of a stored message names, and cuts what a
// reader may not see out of a Dispatch event. It knows neither the subject that a message is stored
// on nor its reader, and it holds no list of private projects: its caller compares the projects with
// what the reader may see.
package frameprojects

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// ErrDispatchProjectUnread identifies a Dispatch message whose text places it in no project.
var ErrDispatchProjectUnread = errors.New("the project of the Dispatch message cannot be read")

// Text is one reading of a message's text. A field that two readers can read differently is empty,
// and its error is roleframe.ErrAmbiguousKey or roleframe.ErrPrototypeKey.
type Text struct {
	Data []byte

	Topic     string
	TopicErr  error
	RoleMark  string
	RoleErr   error
	Source    string
	SourceErr error
	// Role is the key of the role that the relay reads: that of the topic, or else that of the mark.
	// The relay takes the last of two equal keys, so Role can be set beside a TopicErr or a RoleErr.
	Role       string
	roleUnread error

	// Event is the event of a message whose source is Dispatch, and Delivery how it is delivered to
	// one session. Both are nil for every other message.
	Event    map[string]json.RawMessage
	Delivery json.RawMessage
	// Owner is the project of the event. Child is that of the issue that a child event tells its
	// parent of, where it is another one: such an event is of both.
	Owner, Child string
	// EventErr says why a Dispatch message has no Owner.
	EventErr error
}

// Read reads the text of a message once.
func Read(data []byte) Text {
	text := Text{Data: data}
	text.Topic, _, text.TopicErr = roleframe.Field(data, "topic")
	text.RoleMark, _, text.RoleErr = roleframe.Field(data, "role")
	text.Role, text.roleUnread = readRole(data)
	text.Source, _, text.SourceErr = roleframe.Field(data, "source")
	if text.SourceErr == nil && text.Source == "dispatch" {
		text.readEvent()
	}
	return text
}

func readRole(data []byte) (string, error) {
	frame, err := roleframe.Read(data)
	if err != nil {
		return "", err
	}
	_, topicErr := roleframe.FieldText("topic", frame.Topic)
	_, markErr := roleframe.FieldText("role", frame.Mark)
	if topicErr != nil || markErr != nil {
		return frame.Role, roleframe.ErrUnreadable
	}
	return frame.Role, nil
}

func (t *Text) readEvent() {
	t.Event, t.Delivery, t.EventErr = dispatchFrameEvent(t.Data)
	if t.EventErr != nil {
		return
	}
	if t.Event != nil {
		t.Owner, t.Child, t.EventErr = dispatchEventProjects(t.Event)
	}
	if t.EventErr == nil && t.Owner == "" {
		t.EventErr = ErrDispatchProjectUnread
	}
}

func dispatchFrameEvent(data []byte) (event map[string]json.RawMessage, delivery json.RawMessage, err error) {
	payload, named, err := roleframe.Payload(data)
	if err != nil || !named {
		return nil, nil, err
	}
	frame, err := roleframe.JSONObject(payload)
	if err != nil || frame == nil {
		return nil, nil, err
	}
	event = frame
	if raw, targeted := frame["delivery"]; targeted {
		if len(frame) != 2 || frame["event"] == nil {
			return nil, nil, nil
		}
		if event, err = roleframe.JSONObject(frame["event"]); err != nil || event == nil {
			return nil, nil, err
		}
		delivery = raw
	}
	if !contracts.DispatchPayloadIsEvent(payload) {
		return nil, nil, nil
	}
	return event, delivery, nil
}

func dispatchEventProjects(event map[string]json.RawMessage) (owner, child string, err error) {
	owner, issueKey := roleframe.JSONText(event["project"]), roleframe.JSONText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", ErrDispatchProjectUnread
		}
		owner = issueProject
	}
	if contracts.IsDispatchChildEvent(roleframe.JSONText(event["type"])) {
		fields, err := roleframe.JSONObject(event["payload"])
		if err != nil {
			return "", "", err
		}
		childProject, ok := contracts.IssueProject(roleframe.JSONText(fields[contracts.DispatchChildKeyField]))
		if !ok || issueKey == "" {
			return "", "", ErrDispatchProjectUnread
		}
		if childProject != owner {
			child = childProject
		}
	}
	return owner, child, nil
}

// EventProjects returns the projects of the message's Dispatch event, and none for a message of
// another source. An error means that the message can be of any project.
func (t Text) EventProjects() ([]string, error) {
	if t.SourceErr != nil {
		return nil, t.SourceErr
	}
	if t.EventErr != nil {
		return nil, t.EventErr
	}
	var named []string
	if t.Owner != "" && t.Owner != contracts.NoProject {
		named = append(named, t.Owner)
	}
	if t.Child != "" {
		named = append(named, t.Child)
	}
	return named, nil
}

// RoleProjects returns every project that a role message names by its topic, by the role of its topic
// and by that of its mark. It leaves out the projects of the Dispatch event. A project that is named
// twice stands in it twice.
//
// An error means that the message can be of any project. It is roleframe.ErrUnreadable for a text
// whose role cannot be read, and for one whose topic or mark is no text.
func (t Text) RoleProjects() ([]string, error) {
	switch {
	case t.TopicErr != nil:
		return nil, t.TopicErr
	case t.RoleErr != nil:
		return nil, t.RoleErr
	case t.roleUnread != nil:
		return nil, t.roleUnread
	}
	var named []string
	if !strings.HasPrefix(t.Topic, contracts.AgentTopicPrefix) {
		named = contracts.SubjectProjects(t.Topic)
	}
	roles := []string{t.Role}
	if t.RoleMark != "" {
		claim, _ := contracts.RoleClaimOf(t.RoleMark)
		roles = append(roles, claim.Key)
	}
	for _, role := range roles {
		if project, _ := contracts.ParseRoleClaimKey(role); project != "" && project != contracts.NoProject {
			named = append(named, project)
		}
	}
	return named, nil
}

// Projects returns every project that a role message names: those of RoleProjects and those of
// EventProjects.
//
// An error means that the message can be of any project. A person's direct message to a session and
// Dispatch's announcement of its start get that answer too (ErrDispatchProjectUnread): those two are
// of no project, but only the subject and the reader show it, which the text does not name.
func (t Text) Projects() ([]string, error) {
	named, err := t.RoleProjects()
	if err != nil {
		return nil, err
	}
	event, err := t.EventProjects()
	if err != nil {
		return nil, err
	}
	return append(named, event...), nil
}
