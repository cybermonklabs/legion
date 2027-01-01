package visible

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

// TextFor returns the copy's text as it counts for reader. A message that a person wrote to the reader's
// session alone and Dispatch's announcement of its start are of no project, so they have no EventErr, and
// only the list of projects that protect such a message (frameprojects.Text.Protected and its Login) decides
// who may see it. The text of a private name is the one that PrivateName returns.
func (c Copy) TextFor(reader Reader) frameprojects.Text {
	private, text := c.PrivateName()
	if private != nil {
		return text
	}
	return c.publicTextFor(reader)
}

func (c Copy) publicTextFor(reader Reader) frameprojects.Text {
	text := c.text
	if errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		direct, err := c.DirectTo(reader)
		switch {
		case err != nil:
			text.EventErr = err
		case direct, text.Event == nil && dispatchAnnouncement(c.frame.Subject(), text.Topic, text.Data):
			text.EventErr = nil
		}
	}
	return text
}

// ProjectFacts returns the projects of the copy's subjects and text for reader. An error means that
// those facts cannot place the copy in a project, so any project can decide whether it may be shown.
func (c Copy) ProjectFacts(reader Reader) ([]string, error) {
	if err := c.refusal(); err != nil {
		return nil, err
	}
	return c.projectsOf(c.TextFor(reader))
}

func (c Copy) projectsOf(text frameprojects.Text) ([]string, error) {
	_, isForm := contracts.PerSessionFormOf(c.frame.Subject())
	agent := strings.HasPrefix(c.frame.Subject(), contracts.AgentTopicPrefix)
	read := unmarkedProjects
	if agent || isForm {
		read = frameprojects.Text.Projects
	}
	named, err := read(text)
	if err != nil {
		return nil, err
	}
	if isForm {
		named = append(named, contracts.SubjectProjects(text.Topic)...)
	}
	if !agent {
		named = append(named, contracts.SubjectProjects(c.frame.Subject())...)
	}
	if c.origin != c.frame.Subject() {
		named = append(named, contracts.SubjectProjects(c.origin)...)
	}
	return named, nil
}

func unmarkedProjects(text frameprojects.Text) ([]string, error) {
	if text.TopicErr != nil {
		return nil, text.TopicErr
	}
	event, err := text.EventProjects()
	if err != nil {
		return nil, err
	}
	return append(contracts.SubjectProjects(text.Topic), event...), nil
}

func dispatchAnnouncement(subject, topic string, data []byte) bool {
	if subject != contracts.DispatchServerStartedSubject || topic != contracts.DispatchServerStartedSubject {
		return false
	}
	raw, present, err := roleframe.Field(data, "payload")
	if err != nil || !present || !json.Valid([]byte(raw)) {
		return false
	}
	fields, err := roleframe.JSONObject(json.RawMessage(raw))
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
