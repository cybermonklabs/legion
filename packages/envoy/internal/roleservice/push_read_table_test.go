package roleservice_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/rolelease"
)

type tabHolder struct {
	what   string
	change func(*rolelease.Caller)
}

var tabHolders = []tabHolder{
	{"full", func(*rolelease.Caller) {}},
	{"limited", func(by *rolelease.Caller) { by.Limited = true }},
	{"limited, of three projects", func(by *rolelease.Caller) { by.Limited, by.Projects = true, []string{"ACME", "SECRET", "OPEN"} }},
	{"behind a listener of ACME", func(by *rolelease.Caller) {
		by.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
	}},
	{"behind it, and limited", func(by *rolelease.Caller) {
		by.Limited, by.Ceiling = true, rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
	}},
	{"of three projects", func(by *rolelease.Caller) { by.Projects = []string{"ACME", "SECRET", "OPEN"} }},
}

func tabScene(t *testing.T, h tabHolder) (*scene, rolelease.Caller) {
	s, by := plainScene(t), agent(sessionA)
	h.change(&by)
	s.holds(by)
	s.world.Private("SECRET", rolelease.No)
	s.world.Private("OPEN", rolelease.Yes)
	return s, by
}

func TestPrintWhatEachHolderIsPushedAndReads(t *testing.T) {
	payloads := []string{`{}`, `null`, `"x"`, `[]`, `7`}
	for _, member := range []string{
		"approval_followers", "ask_sessions", "author", "body", "deliveries", "holders", "mentions", "previous_holders", "references_changed",
		"references_changed_truncated_projects", "requested_by", "result_sources", "results", "roles", "session_id", "suppressed_authors", "target",
	} {
		for _, value := range []string{`7`, `"x"`, `["x"]`, `[{"target":"role:SECRET.reviewer","session_id":7}]`, `{"kind":7,"id":7}`, `"role:OPEN.reviewer"`, `["OPEN"]`, `["SECRET"]`} {
			payloads = append(payloads, `{"`+member+`":`+value+`}`)
		}
	}
	payloads = append(payloads, `{"event_projects":["OPEN"]}`, `{"event_projects":["SECRET"]}`, `{"event_projects":["ACME"]}`, `{"event_projects":["ACME",""]}`, `{"event_projects":"ACME"}`)
	for _, role := range []string{"role:SECRET.reviewer", "role:OPEN.reviewer", "role:ACME.reviewer", "role:legion-secret-secret-1-reviewer", "role:nobody", "role:", "session:x"} {
		for _, session := range []string{"", sessionA, sessionB} {
			payloads = append(payloads, `{"target":"`+role+`","session_id":"`+session+`","state":"stored"}`)
		}
	}
	payloads = append(payloads, `{"event_projects":["ACME","SECRET"]}`, `{"event_projects":["ACME","OPEN"]}`, `{"event_projects":["OPEN",""]}`, `{"event_projects":["no project"]}`, `{"event_projects":[]}`, `{"event_projects":null}`, `{"event_projects":[7]}`, `{"event_projects":["acme"]}`)
	for _, h := range tabHolders {
		for _, kind := range contracts.DispatchEventTypes {
			for _, issue := range []string{"ACME-1", "OPEN-1"} {
				s, by := tabScene(t, h)
				pushed := map[int]bool{}
				for i, payload := range payloads {
					id, before := fmt.Sprintf("m-%d", i), len(s.world.Pushes())
					s.send(dispatch, id, eventIn(t, id, issue, kind, payload))
					pushed[i] = len(s.world.Pushes()) > before
				}
				s.readsOn(by)
				var read []string
				for _, c := range s.copies {
					read = append(read, eventOf(t, c.Body))
				}
				for i, payload := range payloads {
					fmt.Printf("TAB\t%s\t%s\t%s\t%s\tpushed %t read %t\n", h.what, kind, issue, payload, pushed[i], slices.Contains(read, fmt.Sprintf("event-of-m-%d", i)))
				}
			}
		}
	}
}
