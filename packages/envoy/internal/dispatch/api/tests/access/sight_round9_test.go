//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var sightID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func sightFlat(body string, session string) map[string]string {
	body = strings.ReplaceAll(body, session, "<session>")
	body = sightID.ReplaceAllString(sightTimes.ReplaceAllString(body, "<time>"), "<id>")
	flat := map[string]string{}
	var decoded any
	if json.Unmarshal([]byte(body), &decoded) != nil {
		flat["(body)"] = body
		return flat
	}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			flat[path+"[]"] = fmt.Sprintf("%d entries", len(value))
			for at, inner := range value {
				walk(fmt.Sprintf("%s[%d]", path, at), inner)
			}
		default:
			flat[path] = fmt.Sprint(value)
		}
	}
	walk("", decoded)
	delete(flat, "write_recipients.event_ids[0]")
	return flat
}

func (w *sightWriteWalk) sightAgentOf(session, person, project string) *testserver.TourCaller {
	w.t.Helper()
	caller := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.Projects = person, session, []string{project}
	w.tour.BrokerSays(session, answer)
	return &testserver.TourCaller{Token: session, Broker: caller}
}

func (w *sightWriteWalk) direct() {
	w.t.Helper()
	const pattern, nobodys = "/agents/{session_id}/messages", "session-that-nobody-holds"
	hidden := w.f.HiddenSession
	for _, writer := range []sightWriter{
		{who: "member", login: apitest.SightControl},
		{who: "agent-of-HIDDEN", login: apitest.SightControl, agent: &w.f.HiddenAgent},
		{who: "outsider", login: apitest.SightOutsider},
		{who: "restricted", login: apitest.SightRestricted},
		{who: "outsiders-agent-for-SEEN", login: "outsiders-agent-for-SEEN", agent: w.sightAgentOf("session-of-outsider-1", apitest.SightOutsider, apitest.SightSeen)},
		{who: "outsiders-agent-for-HIDDEN", login: "outsiders-agent-for-HIDDEN", agent: w.sightAgentOf("session-of-outsider-2", apitest.SightOutsider, apitest.SightHidden)},
		{who: sightAgentReader, login: sightAgentReader, agent: &w.f.SeenAgent},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			name := http.MethodPost + " " + version + pattern
			route, mounted := w.routes[name]
			if !mounted {
				fmt.Printf("NO_ROUTE %s | a direct post\n", name)
				continue
			}
			path := func(session string) string { return version + "/agents/" + session + "/messages" }
			text := "A direct word from " + writer.who + " by " + version + "."
			post := func(session string) (int, string) {
				response := w.send(writer, sightWrite{step: "a direct post", method: http.MethodPost, path: path(session), body: map[string]any{"body": text, "delivery": "btw"}})
				if session == hidden {
					w.f.NoteWrite(route, writer.who, "HIDDEN", response.Code)
					if writer.who != "member" && writer.who != "agent-of-HIDDEN" {
						w.checkLeaks(route, apitest.SightCall{Target: path(session) + " (a direct post)", Sent: []string{session, text}}, writer.login, response)
					}
				}
				return response.Code, response.Body.String()
			}
			status, body := post(hidden)
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			stored := w.f.Lookup(`select count(*)::text from messages where body = $1`, text)
			delivery := w.f.Lookup(`select coalesce(string_agg(d.state || coalesce(': ' || d.error, ''), ', '), 'none') from message_deliveries d join messages m on m.id = d.message_id where m.body = $1`, text)
			var made struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(body), &made)
			nobodyStatus, nobodyBody := post(nobodys)
			here, there := sightFlat(body, hidden), sightFlat(nobodyBody, nobodys)
			var differs []string
			for _, field := range slices.Sorted(maps.Keys(here)) {
				if there[field] != here[field] {
					differs = append(differs, fmt.Sprintf("%s (%.60q, there %.60q)", field, here[field], there[field]))
				}
			}
			for _, field := range slices.Sorted(maps.Keys(there)) {
				if _, held := here[field]; !held {
					differs = append(differs, fmt.Sprintf("%s (absent, there %.60q)", field, there[field]))
				}
			}
			compared := "answers as for an id nobody holds"
			if status != nobodyStatus || len(differs) > 0 {
				compared = fmt.Sprintf("an id nobody holds gets %d; differs in %s", nobodyStatus, strings.Join(differs, ", "))
			}
			byID := "no id"
			if made.ID != "" {
				read := w.send(writer, sightWrite{step: "the read of it", method: http.MethodGet, path: version + "/messages/" + made.ID})
				byID = fmt.Sprintf("by its id %d", read.Code)
			}
			list := w.send(writer, sightWrite{step: "the read of the conversation", method: http.MethodGet, path: path(hidden)})
			fmt.Printf("DIRECT %s %s | %d | stored %s | delivery %s | %s | read back %s, conversation %d with it %t | %.300s\n", writer.who, name, status, stored, delivery, compared,
				byID, list.Code, strings.Contains(list.Body.String(), text), strings.TrimSpace(strings.ReplaceAll(body, "\n", " ")))
		}
	}
}
