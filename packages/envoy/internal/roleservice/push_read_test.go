package roleservice_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

type pushHolder struct {
	what   string
	change func(*rolelease.Caller)
}

var pushHolders = []pushHolder{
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

func pushScene(t *testing.T, h pushHolder) (*scene, rolelease.Caller) {
	s, by := plainScene(t), agent(sessionA)
	h.change(&by)
	s.holds(by)
	s.world.Private("SECRET", rolelease.No)
	s.world.Private("OPEN", rolelease.Yes)
	return s, by
}

func TestATextOfEachSourceIsPushedIfAndOnlyIfItsHolderReadsIt(t *testing.T) {
	for _, h := range pushHolders {
		for _, from := range []struct {
			what string
			by   rolelease.Caller
		}{
			{"session", sender}, {"unnamed", rolelease.Caller{Kind: rolelease.CallerUnnamed}},
			{"listener", rolelease.Caller{Kind: rolelease.CallerListener, Principal: "listener-a", SeesAll: true}},
			{"daemon", daemon}, {"dispatch", dispatch},
		} {
			for _, source := range []string{"agent", "github", "slack", "ghostwispr", "linear", "dispatch ACME-4", "dispatch SECRET-1", "dispatch OPEN-1"} {
				t.Run(h.what+"/"+from.what+"/"+source, func(t *testing.T) {
					s, by := pushScene(t, h)
					got := s.send(from.by, "m-1", func(ask *roleservice.SendRequest) {
						ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
							item.Source, item.DedupeKey, item.EventID, item.PayloadSummary = source, "m-1", "event-of-m-1", "please look"
							var issue string
							if n, _ := fmt.Sscanf(source, "dispatch %s", &issue); n == 1 {
								item.Source, item.Payload = "dispatch", eventOn(issue, "comment.created", `{}`)
							}
						})
					})
					pushed := len(s.world.Pushes()) > 0
					last := s.readsOn(by)
					if pushed != (len(s.copies) > 0) {
						t.Errorf("pushed %t, read %d copies, the page says %s; the sender heard %s", pushed, len(s.copies), last.Result, got.Result)
					}
				})
			}
		}
	}
}

func TestEachEventIsPushedIfAndOnlyIfItsHolderReadsIt(t *testing.T) {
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
	for _, h := range pushHolders {
		for _, kind := range contracts.DispatchEventTypes {
			for _, issue := range []string{"ACME-1", "OPEN-1"} {
				t.Run(h.what+"/"+kind+"/"+issue, func(t *testing.T) {
					s, by := pushScene(t, h)
					var pushed []string
					for i, payload := range payloads {
						id, before := fmt.Sprintf("m-%d", i), len(s.world.Pushes())
						s.send(dispatch, id, eventIn(t, id, issue, kind, payload))
						if len(s.world.Pushes()) > before {
							pushed = append(pushed, "event-of-"+id)
						}
					}
					s.readsOn(by)
					var read []string
					for _, c := range s.copies {
						read = append(read, eventOf(t, c.Body))
					}
					for i, payload := range payloads {
						event := fmt.Sprintf("event-of-m-%d", i)
						if p, r := slices.Contains(pushed, event), slices.Contains(read, event); p != r {
							t.Errorf("pushed %t, read %t: %s", p, r, payload)
						}
					}
				})
			}
		}
	}
}
