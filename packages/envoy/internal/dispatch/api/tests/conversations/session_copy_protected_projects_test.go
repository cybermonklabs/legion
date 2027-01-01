//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func storeKeys(t *testing.T, database *store.Store, update, id string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), update, id)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", update, err)
	}
}

func TestACopyForASessionNamesTheHiddenProjectsOfItsItem(t *testing.T) {
	t.Parallel()
	const (
		projects = `
			insert into projects (key, name, default_assignee) values
				('BACK', 'Back', 'alice'), ('OPEN', 'Open', 'alice'), ('OTHER', 'Other', 'alice'), ('SOON', 'Soon', 'alice')`
		hidden = `
			update projects set visibility = 'private', owner = 'alice' where key = 'OTHER';
			insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values
				('BACK', 1, 'preparing', 'alice', now()), ('BACK', 2, 'cancelled', 'alice', now()),
				('SOON', 1, 'cancelled', 'alice', now()), ('SOON', 2, 'preparing', 'alice', now())`
		preparing = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('SOON', 1, 'preparing', 'alice', now())`
		private   = `update projects set visibility = 'private', owner = 'alice' where key = 'TEST'`
	)
	type write func(t *testing.T, handler http.Handler, database *store.Store, issue string) (id string)
	direct := func(session, keys string) write {
		return func(t *testing.T, handler http.Handler, database *store.Store, _ string) string {
			t.Helper()
			id := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, session, map[string]any{"body": "Please look.", "delivery": "steer"}, "alice")).ID
			storeKeys(t, database, `update messages set `+keys+` where id = $1`, id)
			return id
		}
	}
	onIssue := func(t *testing.T, handler http.Handler, issue string, body map[string]any) string {
		t.Helper()
		body["body"], body["target"], body["delivery"] = "Please look.", "session:s2", "steer"
		return apitest.CreateIssueMessage(t, handler, issue, body, "alice").ID
	}
	for _, test := range []struct {
		name   string
		write  write
		states string
		want   []string
	}{
		{
			name: "a direct message that no project protects", states: hidden,
			write: direct("s2", `owner = 'person:alice', target_project_keys = '{}', copied_project_keys = '{}'`),
		},
		{
			name: "a direct message of several projects", states: hidden, want: []string{"OTHER", "SOON"},
			write: direct("s2", `owner = 'person:alice', target_project_keys = '{SOON,OPEN,BACK,OTHER}', copied_project_keys = '{}'`),
		},
		{
			name: "a direct message while a project is only being prepared", states: preparing, want: []string{"SOON"},
			write: direct("s2", `owner = 'person:alice', target_project_keys = '{SOON,OTHER}', copied_project_keys = '{}'`),
		},
		{
			name:  "a direct message of several projects while each is public",
			write: direct("s2", `owner = 'person:alice', target_project_keys = '{SOON,OTHER}', copied_project_keys = '{}'`),
		},
		{
			name: "a direct message from an agent of a private project, its second projects undecided", states: hidden, want: []string{"OTHER"},
			write: direct("s2", `owner = 'session:worker', target_project_keys = null, copied_project_keys = '{OTHER}'`),
		},
		{
			name: "a direct message for an agent that no store holds", states: hidden, want: []string{"OTHER"},
			write: direct("ghost", `owner = 'person:alice', target_project_keys = '{OTHER}', copied_project_keys = '{}'`),
		},
		{
			name: "a message whose attempt only a reader of every project may read", states: hidden,
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				id := onIssue(t, handler, issue, map[string]any{})
				storeKeys(t, database, `update message_deliveries set target_project_keys = '{*}' where message_id = $1`, id)
				return id
			},
		},
		{
			name: "a message on an issue of a private project", states: private, want: []string{"TEST"},
			write: func(t *testing.T, handler http.Handler, _ *store.Store, issue string) string {
				return onIssue(t, handler, issue, map[string]any{})
			},
		},
		{
			name: "a reply that quotes the outbox's note", states: hidden, want: []string{"OTHER", "SOON"},
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				var note string
				if err := database.Pool.QueryRow(t.Context(), `
					insert into messages (issue_key, author, body)
					values ($1, '{"kind":"system","id":"dispatch-outbox"}', 'Dispatch did not deliver 1 event.') returning id::text
				`, issue).Scan(&note); err != nil {
					t.Fatalf("store the outbox's note: %v", err)
				}
				id := onIssue(t, handler, issue, map[string]any{"in_reply_to": note})
				apitest.SeedExec(t, database, "the words that the reply quotes",
					`update messages set replies_to_quote = 'did not deliver', replies_to_occurrence = 0 where id = $1`, id)
				return id
			},
		},
		{
			name: "a mention in a comment", states: hidden, want: []string{"OTHER"},
			write: func(t *testing.T, handler http.Handler, database *store.Store, issue string) string {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
					"body": "Please look.", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
				}, "alice")
				id := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the issue", response, http.StatusCreated)).ID
				storeKeys(t, database, `
					update events set target_project_keys = '{OTHER}', copied_project_keys = '{}'
					where type = 'comment.created' and payload ->> 'id' = $1`, id)
				return id
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.StoppedAndLive(t)
			handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
			issue := testserver.CreateTestIssue(t, handler, "TEST", "Rebuild the quay")
			apitest.SeedExec(t, database, "the other projects", projects)
			id := test.write(t, handler, database, issue)
			if test.states != "" {
				apitest.SeedExec(t, database, "the state of the projects", test.states)
			}
			testserver.RelayOutOfItsRetries(t, database, id)
			testserver.AwaitIntentsSettled(t, database, id)

			var copies []string
			for _, sent := range listener.SentTo("s2") {
				payload, _ := sent["payload"].(string)
				copies = append(copies, payload)
			}
			for _, queued := range publishedBy(t, deps) {
				copies = append(copies, queued.Payload)
			}
			if len(copies) != 1 {
				t.Fatalf("the post left in %d copies, want one: %q", len(copies), copies)
			}
			var frame struct {
				Event struct {
					Protected []string `json:"protected_projects"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(copies[0]), &frame); err != nil {
				t.Fatalf("decode the copy %s: %v", copies[0], err)
			}
			if !slices.Equal(frame.Event.Protected, test.want) || strings.Count(copies[0], "protected_projects") != min(len(test.want), 1) {
				t.Errorf("the copy's event names the hidden projects %q, want %q and nothing outside the event: %s", frame.Event.Protected, test.want, copies[0])
			}
		})
	}
}
