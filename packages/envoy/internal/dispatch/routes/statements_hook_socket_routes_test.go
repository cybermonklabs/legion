package routes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Socket replay matches the live socket's GET mount before entering its chain: a missing route
// or a redirect reads no identity or subscription data. Escaping an ordinary segment still
// reaches the socket, authenticates the cookie again and records the events subscription's SQL;
// escaping a separator does not turn that one segment into the mount's two segments.
func TestTheStatementsHookMatchesTheLiveSocketRoute(t *testing.T) {
	t.Parallel()
	rig := newStatementsRig(t, nil)
	rig.created(t, "/api/v1/projects", map[string]string{"key": "ROUTE", "name": "Route"})
	whoami := rig.serve(testwait.Context(t), http.MethodGet, "/auth/whoami", nil, nil)
	head := whoamiAnswerOf(t, whoami).EventHead
	frame := fmt.Sprintf(`{"type":"subscribe","sub":"feed","view":{"kind":"events"},"resume":{"since":%q}}`, head)

	for _, row := range []struct {
		name   string
		target string
		status int
	}{
		{"a_trailing_slash", "/ws/live/", http.StatusNotFound},
		{"a_dot_segment", "/ws/./live", http.StatusTemporaryRedirect},
		{"an_escaped_separator", "/ws%2flive", http.StatusNotFound},
		{"the_canonical_path", "/ws/live?web_build=/assets/index-statements-route.js", http.StatusSwitchingProtocols},
		{"an_escaped_first_segment", "/%77s/live?web_build=/assets/index-statements-route.js", http.StatusSwitchingProtocols},
		{"an_escaped_second_segment", "/ws/l%69ve?web_build=/assets/index-statements-route.js", http.StatusSwitchingProtocols},
	} {
		t.Run(row.name, func(t *testing.T) {
			wantCode := ""
			if row.status != http.StatusSwitchingProtocols {
				recorder := &store.StatementRecorder{}
				direct := rig.serve(store.RecordStatements(testwait.Context(t), recorder), http.MethodGet, row.target, nil, nil)
				if direct.Code != row.status {
					t.Fatalf("GET %s: status=%d body=%s, want %d", row.target, direct.Code, direct.Body.String(), row.status)
				}
				if statements := recorder.Seal(); len(statements) != 0 {
					t.Errorf("GET %s sent SQL before refusing the socket route:\n%s", row.target, strings.Join(statements, "\n"))
				}
				if direct.Code >= http.StatusBadRequest {
					var refusal struct {
						Code string `json:"code"`
					}
					if err := json.Unmarshal(direct.Body.Bytes(), &refusal); err != nil || refusal.Code == "" {
						t.Fatalf("GET %s answered no JSON refusal code: %s", row.target, direct.Body.String())
					}
					wantCode = refusal.Code
				}
			}

			input := map[string]any{"method": http.MethodGet, "path": row.target, "frames": []string{frame}}
			answer := rig.replay(t, input, nil)
			if answer.Status != row.status || answer.ErrorCode != wantCode {
				t.Fatalf("the replay of GET %s answered %d %q, want %d %q", row.target, answer.Status, answer.ErrorCode, row.status, wantCode)
			}
			if row.status != http.StatusSwitchingProtocols {
				if len(answer.Statements) != 0 || len(answer.Relations) != 0 || len(answer.Reasons) != 0 {
					t.Errorf("the replay of GET %s recorded SQL for an unmounted socket: statements=%v relations=%v reasons=%v", row.target, answer.Statements, answer.Relations, answer.Reasons)
				}
				return
			}
			for _, relation := range []string{"user_sessions", "events"} {
				if !slices.Contains(answer.Relations, relation) {
					t.Errorf("the replay of GET %s reads %v, want %s among them", row.target, answer.Relations, relation)
				}
				if _, found := statementWith(answer.Statements, relation); !found {
					t.Errorf("the replay of GET %s recorded no SQL for %s:\n%s", row.target, relation, strings.Join(answer.Statements, "\n"))
				}
			}
		})
	}
}
