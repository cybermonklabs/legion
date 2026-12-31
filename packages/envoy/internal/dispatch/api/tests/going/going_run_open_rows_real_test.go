//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARealAnswerThatNamesOneHiddenRecordKeepsEveryOtherRowForItsPerson(t *testing.T) {
	t.Parallel()
	const vaultWords, ferryWords = "Harbour code " + apitest.HarbourCode + " opens the east gate", "Ferry timetable for the winter"
	reads := []struct {
		name, path string
		// seed makes two rows of the read: one that names VAULT-1 and one that names only FERRY records.
		seed func(*testing.T, testserver.CommandWitness)
	}{
		{name: "references", path: "/api/v2/references?" + url.Values{"to": {"dispatch://FERRY-1"}}.Encode(), seed: func(t *testing.T, w testserver.CommandWitness) {
			for _, issue := range []string{"VAULT-1", "FERRY-2"} {
				apitest.RequireCommandStatus(t, "comment on "+issue, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]string{"body": "Read dispatch://FERRY-1 before " + issue}, ""), http.StatusCreated)
			}
			testwait.Until(t, "both mentions of FERRY-1 to be listed", func() (string, bool) {
				res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/references?"+url.Values{"to": {"dispatch://FERRY-1"}}.Encode(), nil, "")
				apitest.RequireCommandStatus(t, "read the mentions of FERRY-1", res, http.StatusOK)
				body := res.Body.String()
				return body, strings.Contains(body, "VAULT-1") && strings.Contains(body, "FERRY-2")
			})
		}},
		{name: "priorities", path: "/api/v2/priorities", seed: func(t *testing.T, w testserver.CommandWitness) {
			apitest.CreateTestPriority(t, w.Alice, map[string]any{"id": "east-gate", "title": "Open the east gate", "description": "The work of VAULT-1"}, "")
			apitest.CreateTestPriority(t, w.Alice, map[string]any{"id": "winter-ferry", "title": ferryWords, "description": "The work of FERRY-1"}, "")
		}},
	}
	for _, read := range reads {
		for _, asker := range []openRowsAsker{openRowsAskers[0], openRowsAskers[len(openRowsAskers)-1]} {
			t.Run(read.name+" as "+asker.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, ferryWords)
				apitest.RequireCommandStatus(t, "file FERRY-2", apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
					map[string]string{"project": apitest.CommandWitnessProject, "title": "Ferry tickets for the spring"}, ""), http.StatusCreated)
				testserver.CreateTestIssue(t, w.Alice, "VAULT", vaultWords)
				read.seed(t, w)
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
				if asker.set != nil {
					asker.set(t, w)
				}
				run := w.Claimed(t, w.Bob, "what is planned")
				answer, err := run.Get(t.Context(), "Read what is planned", read.path)
				if err != nil {
					t.Fatalf("read %s: %v", read.path, err)
				}
				var page struct {
					Items []json.RawMessage `json:"items"`
				}
				if answer.Status != http.StatusOK || answer.Unread != "" || json.Unmarshal(answer.Body, &page) != nil {
					t.Fatalf("bob reads %s as %d %q, want the rows he may see: %s", read.path, answer.Status, answer.Unread, answer.Body)
				}
				var ferry, vault int
				for _, row := range page.Items {
					switch {
					case strings.Contains(string(row), "VAULT"):
						vault++
					case strings.Contains(string(row), "FERRY-"):
						ferry++
					}
				}
				want := 0
				if asker.sees {
					want = 1
				}
				if ferry != 1 || vault != want {
					t.Errorf("bob, %s, is given %d rows that name only FERRY and %d that name VAULT at %s, want 1 and %d: %s",
						asker.name, ferry, vault, read.path, want, answer.Body)
				}
			})
		}
	}
}
