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

// The two events that say which projects they are of in a member for the listener alone
// (contracts.ListenerFields).
const (
	UndeliveredEventType = "role.undelivered"
	CheckStateEventType  = "check.state_changed"
)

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
	// Frame is the text as the relay reads a role message. It is empty where the role cannot be read.
	Frame    roleframe.Frame
	frameErr error

	// Event is the event of a message whose source is Dispatch, and Delivery how it is delivered to
	// one session. Both are nil for every other message.
	Event    map[string]json.RawMessage
	Delivery json.RawMessage
	// Owner is the project of the event. Second is that of the other issue that the event names
	// (contracts.DispatchSecondIssueField), where it is another project: such an event is of both.
	Owner, Second string
	// Undelivered is the projects that a role.undelivered says its own event has
	// (contracts.UndeliveredProjectsField), and nil where it does not say them. EventProjects leaves
	// them out: who may not see one of them may still see the project of the notice.
	Undelivered []string
	// EventErr says why a Dispatch message has no Owner.
	EventErr error
}

// Read reads the text of a message once.
func Read(data []byte) Text {
	text := Text{Data: data}
	text.Topic, _, text.TopicErr = roleframe.Field(data, "topic")
	text.RoleMark, _, text.RoleErr = roleframe.Field(data, "role")
	text.Frame, text.frameErr = roleframe.Read(data)
	text.Source, _, text.SourceErr = roleframe.Field(data, "source")
	if text.SourceErr == nil && text.Source == "dispatch" {
		text.readEvent()
	}
	return text
}

func (t *Text) readEvent() {
	t.Event, t.Delivery, t.EventErr = dispatchFrameEvent(t.Data)
	if t.EventErr != nil {
		return
	}
	if t.Event != nil {
		t.Owner, t.Second, t.Undelivered, t.EventErr = dispatchEventProjects(t.Event)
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

func dispatchEventProjects(event map[string]json.RawMessage) (owner, second string, undelivered []string, err error) {
	owner, issueKey := roleframe.JSONText(event["project"]), roleframe.JSONText(event["issue_key"])
	if issueKey != "" {
		issueProject, ok := contracts.IssueProject(issueKey)
		if !ok || (owner != "" && owner != issueProject) {
			return "", "", nil, ErrDispatchProjectUnread
		}
		owner = issueProject
	}
	kind := roleframe.JSONText(event["type"])
	field := contracts.DispatchSecondIssueField(kind)
	if field == "" && kind != UndeliveredEventType {
		return owner, "", nil, nil
	}
	fields, err := roleframe.JSONObject(event["payload"])
	if err != nil {
		return "", "", nil, err
	}
	if kind == UndeliveredEventType {
		if raw := fields[contracts.UndeliveredProjectsField]; raw != nil && json.Unmarshal(raw, &undelivered) != nil {
			return "", "", nil, ErrDispatchProjectUnread
		}
		return owner, "", undelivered, nil
	}
	project, ok := contracts.IssueProject(roleframe.JSONText(fields[field]))
	if !ok || issueKey == "" {
		return "", "", nil, ErrDispatchProjectUnread
	}
	if project != owner {
		second = project
	}
	return owner, second, nil, nil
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
	if t.Second != "" {
		named = append(named, t.Second)
	}
	return named, nil
}

// Projects returns every project that a role message names: by its topic, by the role of its topic
// and of its mark, and by its Dispatch event. A project that is named twice stands in it twice.
//
// An error means that the message can be of any project. That holds for a text whose role cannot be
// read (roleframe.ErrUnreadable), and by default for a person's direct message to a session, for a
// post to one session that a later Dispatch build writes as a comment with no issue and no
// document, and for Dispatch's announcement of its start (ErrDispatchProjectUnread): those three
// are of no project, but only the subject and the reader show it, which the text does not name.
func (t Text) Projects() ([]string, error) {
	switch {
	case t.TopicErr != nil:
		return nil, t.TopicErr
	case t.RoleErr != nil:
		return nil, t.RoleErr
	case t.frameErr != nil:
		return nil, t.frameErr
	}
	topic, topicErr := roleframe.FieldText("topic", t.Frame.Topic)
	mark, markErr := roleframe.FieldText("role", t.Frame.Mark)
	if topicErr != nil || markErr != nil {
		return nil, roleframe.ErrUnreadable
	}
	var named []string
	if !strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		named = contracts.SubjectProjects(topic)
	}
	roles := []string{t.Frame.Role}
	if mark != "" {
		claim, _ := contracts.RoleClaimOf(mark)
		roles = append(roles, claim.Key)
	}
	for _, role := range roles {
		if project, _ := contracts.ParseRoleClaimKey(role); project != "" && project != contracts.NoProject {
			named = append(named, project)
		}
	}
	event, err := t.EventProjects()
	if err != nil {
		return nil, err
	}
	return append(named, event...), nil
}
