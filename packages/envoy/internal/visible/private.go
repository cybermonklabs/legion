package visible

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

// ErrPrivateName means that a private name is not one that a private project's Dispatch events have.
var ErrPrivateName = errors.New("the private name is not one of a Dispatch event")

// PrivateName is what a copy's private name says: the one of its two names, its subject and its origin,
// that begins with contracts.PrivatePrefix.
type PrivateName struct {
	// Project is the project that the name belongs to. Only a session whose rights name it may see the
	// copy, also a full member's, and whatever the list of private projects says. Where it is empty, the
	// copy is private and no rights open it.
	Project string
	// Err says why the copy is not the event that its name tells. Then no session may see it, and Project
	// is empty.
	Err error
}

// HasPrivateName reports whether a copy with these two names has a private one.
func HasPrivateName(subject, origin string) bool { return privateNameOf(subject, origin) != "" }

func privateNameOf(subject, origin string) string {
	for _, name := range [...]string{subject, origin} {
		if strings.HasPrefix(name, contracts.PrivatePrefix) {
			return name
		}
	}
	return ""
}

// PrivateEventOwner is what a private name says of its event: the project, the key of the issue and the
// type.
type PrivateEventOwner struct {
	Project, Issue, Kind string
}

// PrivateEventOwnerOf reads a private name without a text. It returns false for a name that is not one of
// a Dispatch event.
func PrivateEventOwnerOf(name string) (PrivateEventOwner, bool) {
	project, issue, kind, valid := contracts.DispatchRecordSubjectParts(name)
	return PrivateEventOwner{Project: project, Issue: issue, Kind: kind}, valid
}

func (o PrivateEventOwner) owns(event map[string]json.RawMessage) bool {
	return roleframe.JSONText(event["project"]) == o.Project && roleframe.JSONText(event["type"]) == o.Kind &&
		roleframe.JSONText(event["issue_key"]) == o.Issue
}

// PrivateName reads the copy's private name. It returns nil where the copy has none, and the text as it
// counts from there on.
//
// The event of a private name belongs to the name's project, also where its issue has a key of another
// one. Where the name does not fit, the text's EventErr is the name's Err.
func (c Copy) PrivateName() (*PrivateName, frameprojects.Text) {
	text, name := c.text, privateNameOf(c.frame.Subject(), c.origin)
	if name == "" {
		return nil, text
	}
	project, err := c.projectOfPrivateName(name)
	if err != nil {
		text.EventErr = err
		return &PrivateName{Err: err}, text
	}
	text.Owner, text.EventErr = project, nil
	return &PrivateName{Project: project}, text
}

func (c Copy) projectOfPrivateName(name string) (string, error) {
	owner, valid := PrivateEventOwnerOf(name)
	if !valid {
		return "", ErrPrivateName
	}
	if c.TooLarge {
		return owner.Project, nil
	}
	text := c.text
	for _, err := range [...]error{text.TopicErr, text.SourceErr, text.RoleErr} {
		if err != nil {
			return "", err
		}
	}
	if text.Topic != name && text.Topic != contracts.PublicForm(name) || text.Source != "dispatch" || text.RoleMark != "" {
		return "", frameprojects.ErrDispatchProjectUnread
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", text.EventErr
	}
	if text.Delivery != nil || !owner.owns(text.Event) {
		return "", frameprojects.ErrDispatchProjectUnread
	}
	return owner.Project, nil
}

func (r Reader) seesPrivate(project string, private PrivateList) sight {
	r.Member = LimitedMember
	return r.sees(project, private)
}
