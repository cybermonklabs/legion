//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

func differences(place string, message, listed any) []string {
	switch message := message.(type) {
	case map[string]any:
		other, object := listed.(map[string]any)
		if !object {
			break
		}
		names := maps.Clone(message)
		maps.Copy(names, other)
		var found []string
		for _, name := range slices.Sorted(maps.Keys(names)) {
			held, inMessage := message[name]
			answered, inList := other[name]
			switch {
			case !inList:
				found = append(found, fmt.Sprintf("%s.%s is in the message alone: %s", place, name, encoded(held)))
			case !inMessage:
				found = append(found, fmt.Sprintf("%s.%s is in the list alone: %s", place, name, encoded(answered)))
			default:
				found = append(found, differences(place+"."+name, held, answered)...)
			}
		}
		return found
	case []any:
		other, list := listed.([]any)
		if !list || len(message) != len(other) {
			break
		}
		var found []string
		for index, held := range message {
			found = append(found, differences(fmt.Sprintf("%s[%d]", place, index), held, other[index])...)
		}
		return found
	}
	if said, answered := encoded(message), encoded(listed); said != answered {
		return []string{fmt.Sprintf("%s is %s in the message and %s in the list", place, said, answered)}
	}
	return nil
}

func encoded(value any) string {
	text, _ := json.Marshal(value)
	return string(text)
}

func TestAnIssuesMessageSaysWhatTheEventListAnswersItsProject(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		private bool
	}{
		{name: "one project is private", private: true},
		{name: "every project is public"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			names := hiddenNames{
				owner:   rig.Issue(t, apitest.BrokerTestProject, "The issue of every event", nil),
				issue:   rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil),
				session: uuid.NewString(), project: apitest.PrivateTestProject,
			}
			apitest.SeedExec(t, rig.Database, "place the hidden agent", `insert into session_projects (session_id, project_key) values ($1, $2)`,
				names.session, apitest.PrivateTestProject)
			apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
			const daemon = "the-daemon-of-the-visible-project"
			rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
			events := storeRecordedEvents(t, rig, names, fmt.Sprintf(
				`{"kind":"session","id":%q,"origin":{"host":"omp","machine":"a-machine","cwd":"/a/folder","session_title":%q},"project":%q}`,
				names.session, hiddenAgentTitle, names.project))
			if test.private {
				rig.MakePrivate(t)
				testserver.SettleServed(t, rig.Served)
			}

			publisher := &apitest.RecordingOutboxPublisher{}
			testserver.RunOutboxBeside(t, rig.Deps, publisher, func(deps *outbox.Deps) {
				deps.RoleClaims, deps.Sessions = apitest.ClaimedRole{}, apitest.ClaimedRole{}
			})
			ids := slices.Sorted(maps.Keys(events))
			subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, names.owner, "")
			testwait.Until(t, "the outbox to send each recorded event", func() (string, bool) {
				var waiting int
				var first string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(type || ' ' || id), '') from event_delivery
					where id = any($1) and published_at is null
						and not exists (select from unnest(published_destinations) sent where starts_with(sent, $2))`, ids, subject).Scan(&waiting, &first); err != nil {
					t.Fatalf("count the events that are not sent: %v", err)
				}
				return fmt.Sprintf("%d wait, %s among them", waiting, first), waiting == 0
			})
			said := map[string]contracts.Envelope{}
			publisher.Mu.Lock()
			for _, item := range publisher.Items {
				if strings.HasPrefix(item.Topic, subject) {
					said[item.SourceEventID] = item
				}
			}
			publisher.Mu.Unlock()

			listed := map[int64]map[string]any{}
			path := "/api/v1/issues/" + names.owner + "/events"
			for cursor := 0; ; {
				response := rig.Send(t, daemon, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=%d", path, cursor, core.MaxEventPageForTest), nil)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				rows := eventItems(t, path, response)
				for _, row := range rows {
					var event map[string]any
					if err := json.Unmarshal(row, &event); err != nil {
						t.Fatal(err)
					}
					listed[int64(event["id"].(float64))], cursor = event, int(event["seq"].(float64))
				}
				if len(rows) < core.MaxEventPageForTest {
					break
				}
			}
			for _, id := range ids {
				event := events[id]
				answer, served := listed[id]
				item, sent := said[fmt.Sprint(id)]
				if !served || !sent {
					t.Logf("%s (%s): served=%t sent=%t", event.recording, event.kind, served, sent)
					continue
				}
				var message map[string]any
				if err := json.Unmarshal([]byte(item.Payload), &message); err != nil {
					t.Fatal(err)
				}
				if found := differences(event.kind, message, answer); len(found) != 0 {
					t.Errorf("%s:\n  %s", event.recording, strings.Join(found, "\n  "))
				}
			}
		})
	}
}
