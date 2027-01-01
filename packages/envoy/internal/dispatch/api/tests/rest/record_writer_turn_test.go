//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
)

func TestTheRecordsOfABusyIssueAndTheSettingsOfABusyProjectWaitWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's records", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("constraint %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/constraints",
							body: map[string]any{"standard": fmt.Sprintf("Standard %d", i), "reference": "section 1"},
						}
					}),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("lens %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/lenses",
							body: map[string]any{"on": "dispatch://" + busy, "kind": "trade-off"},
						}
					}),
				),
			}
		}},
		{"a project's settings", func(t *testing.T, process *turnProcess) turnScene {
			repository := func(repo string) turnRequest {
				return turnRequest{
					name: "the default repository " + repo, method: http.MethodPut, target: "/api/v1/projects/TEST/default-repository",
					body: map[string]any{"repo": repo},
				}
			}
			return turnScene{
				holds: repository("acme/held"),
				wait: slices.Concat(
					turnRequests(turnWriters/2, func(i int) turnRequest { return repository(fmt.Sprintf("acme/widgets-%d", i)) }),
					turnRequests(turnWriters/2, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("default assignee %d", i), method: http.MethodPut, target: "/api/v1/projects/TEST/default-assignee",
							body: map[string]any{"assignee": "alice"},
						}
					}),
				),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireTurnScene(t, test.scene)
		})
	}
}
