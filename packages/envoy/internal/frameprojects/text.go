// Package frameprojects reads which projects the text of a stored message names, and cuts what a
// reader may not see out of a Dispatch event. It knows neither the subject that a message is stored
// on nor its reader, and it holds no list of private projects: its caller compares the projects with
// what the reader may see.
package frameprojects

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrDispatchProjectUnread identifies a Dispatch message whose text places it in no project.
var ErrDispatchProjectUnread = errors.New("the project of the Dispatch message cannot be read")

// ErrProtectedProjectsUnread identifies a Dispatch message whose list of protecting projects
// (contracts.ProtectedProjectsField) is not one that native.ParseProtectedProjects reads. Nobody gets such a
// message, also while no project is private: a later build can hold it to other readers in a form that this
// one does not know.
var ErrProtectedProjectsUnread = errors.New("the projects that protect the Dispatch message cannot be read")

// The two events that say which projects they are of in a member for the listener alone
// (contracts.ListenerFields).
const (
	UndeliveredEventType = "role.undelivered"
	CheckStateEventType  = "check.state_changed"
)

// Text is one reading of a message's text. A field that two readers can read differently is empty, and its
// error is roleframe.ErrAmbiguousKey or roleframe.ErrPrototypeKey. Only Role is set beside a TopicErr or a
// RoleErr, since it is the role that the relay reads, which takes the last of two equal keys.
//
// Event and Delivery are nil for a message that is not Dispatch's. Owner is the project of the event, and
// Second the other project of an event that is of two. Undelivered are the projects of the event that a
// role.undelivered tells of, and it is empty where the event does not say them. Protected are the projects
// that the event lists as protecting its item (contracts.ProtectedProjectsField), each of which a reader has
// to see, and Login is what the same list asks of the reader's login. No method counts Login's projects as
// projects of the message. Both are set also where EventErr is ErrDispatchProjectUnread, since an event of no
// project can list them.
//
// SourceProjects are what WithoutListenerFields returned when the text was stored without them. The caller sets
// them, since the text no longer says them, and leaves them empty where nobody knows them. A reader who sees them
// all sees each result of a check and each changed reference of the text that does not say its project.
type Text struct {
	Data []byte

	Topic      string
	TopicErr   error
	RoleMark   string
	RoleErr    error
	Source     string
	SourceErr  error
	Role       string
	roleUnread error

	Event         map[string]json.RawMessage
	Delivery      json.RawMessage
	Owner, Second string
	Undelivered   []string
	Protected     []string
	Login         native.LoginEntry
	EventErr      error

	SourceProjects []string
}

// Read reads the text of a message once.
func Read(data []byte) Text {
	frame, err := roleframe.Read(data)
	return ReadFrame(data, frame, err)
}

// ReadFrame reads the text of a message whose frame a caller has read: frame and err are the answer of
// roleframe.Read for data.
func ReadFrame(data []byte, frame roleframe.Frame, err error) Text {
	text := Text{Data: data}
	text.Topic, _, text.TopicErr = roleframe.Field(data, "topic")
	text.RoleMark, _, text.RoleErr = roleframe.Field(data, "role")
	text.Role, text.roleUnread = roleOf(frame, err)
	text.Source, _, text.SourceErr = roleframe.Field(data, "source")
	if text.SourceErr == nil && text.Source == "dispatch" {
		text.readEvent()
	}
	return text
}

func roleOf(frame roleframe.Frame, err error) (string, error) {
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
		protected, err := protectedProjects(t.Event)
		if err != nil {
			t.EventErr = err
			return
		}
		t.Protected, t.Login = protected.Projects, protected.Login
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

func protectedProjects(event map[string]json.RawMessage) (native.ProtectedProjects, error) {
	raw, named := event[contracts.ProtectedProjectsField]
	if !named {
		return native.ProtectedProjects{}, nil
	}
	var entries []string
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return native.ProtectedProjects{}, ErrProtectedProjectsUnread
	}
	protected, err := native.ParseProtectedProjects(entries)
	if err != nil {
		return native.ProtectedProjects{}, ErrProtectedProjectsUnread
	}
	return protected, nil
}

// ProtectedProjects returns what the Dispatch event of a stored message lists as protecting its item
// (contracts.ProtectedProjectsField), and nothing for a message that lists none. An error means that the
// message can list some that cannot be read. An event of no readable project is no such error.
func ProtectedProjects(data []byte) (native.ProtectedProjects, error) {
	if !bytes.Contains(data, []byte(contracts.ProtectedProjectsField)) {
		return native.ProtectedProjects{}, nil
	}
	text := Read(data)
	switch {
	case text.SourceErr != nil:
		return native.ProtectedProjects{}, text.SourceErr
	case text.EventErr != nil && !errors.Is(text.EventErr, ErrDispatchProjectUnread):
		return native.ProtectedProjects{}, text.EventErr
	}
	return native.ProtectedProjects{Projects: text.Protected, Login: text.Login}, nil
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

// UndeliveredProjects returns the projects, beside the event's own, that the delivery of which the event tells is of. A session that
// may not see each of them does not get the message. For a notice that an event reached no session (UndeliveredEventType) they are
// those of that event, with "" for one that the notice does not tell. For an event that tells what became of a delivery to a role
// (contracts.IsDispatchReceiptEvent) they are those that the role's name gives, with "" where its payload cannot be read, and none for
// the reader whom the delivery reached. It returns nil for every other message.
func (t Text) UndeliveredProjects(reader Reader) []string {
	switch kind := roleframe.JSONText(t.Event["type"]); {
	case contracts.IsDispatchReceiptEvent(kind):
		payload, err := roleframe.JSONObject(t.Event["payload"])
		if err != nil {
			return []string{""}
		}
		role, routed := strings.CutPrefix(roleframe.JSONText(payload["target"]), "role:")
		if session := roleframe.JSONText(payload["session_id"]); !routed || session != "" && reader.Is(session) {
			return nil
		}
		return slices.DeleteFunc(legionclaim.RoleProjects(role), func(project string) bool { return project == t.Owner })
	case kind != UndeliveredEventType:
		return nil
	case len(t.Undelivered) == 0:
		return []string{""}
	}
	return t.Undelivered
}

// EventProjects returns the projects of the message's Dispatch event, those that it lists as protecting
// its item among them, and none for a message of another source. A project that is named twice stands in
// it twice. An error means that the message can be of any project.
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
	return append(named, t.Protected...), nil
}

// Projects returns every project that a role message names: by its topic, by the role of its topic
// and of its mark, and by its Dispatch event. A project that is named twice stands in it twice.
//
// An error means that the message can be of any project. That holds for a text whose role cannot be
// read (roleframe.ErrUnreadable), and by default for a person's direct message to a session, for a
// post to one session that a later Dispatch build writes as a comment with no issue and no
// document, and for Dispatch's announcement of its start (ErrDispatchProjectUnread): those three
// are of no project, but only the subject and the reader show it, which the text does not name. A
// Dispatch record whose project and issue key disagree is of the project of the private subject it
// is stored on, where it has one, and the text does not show where it is stored
// (ErrDispatchProjectUnread).
func (t Text) Projects() ([]string, error) {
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
	event, err := t.EventProjects()
	if err != nil {
		return nil, err
	}
	return append(named, event...), nil
}
