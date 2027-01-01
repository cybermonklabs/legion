//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestADocumentIsRenamedAndRemovedByEachCredentialAlikeAtBothOfItsAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	apitest.RequireTaken(t, "create project PUB", rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "PUB", "name": "PUB"}), http.StatusCreated)
	issues := map[string]string{
		"a document of the scoped token's project": rig.Issue(t, apitest.BrokerTestProject, "Documents that two addresses name", nil),
		"a document of another public project":     rig.Issue(t, "PUB", "Documents that two addresses name", nil),
		"a document of a private project":          rig.Issue(t, apitest.PrivateTestProject, "Documents that two addresses name", nil),
		"a document that does not exist":           "",
	}
	left := func(t *testing.T, id string) string {
		t.Helper()
		var held string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce((select name || ' ' || slug from artifacts where id = $1::text::uuid), 'no document') || '; ' ||
			       coalesce((select string_agg(type || ' by ' || (actor ->> 'kind') || ' ' || (actor ->> 'id'), ', ' order by id)
			                 from events where artifact_id = $1::text::uuid or payload -> 'artifact' ->> 'id' = $1::text), 'no event')
		`, id).Scan(&held); err != nil {
			t.Fatalf("read what the write left of %s: %v", id, err)
		}
		return held
	}
	statuses, sent := map[int]int{}, 0
	for _, caller := range rig.AddressCallers(t) {
		for _, state := range slices.Sorted(maps.Keys(issues)) {
			for _, method := range []string{http.MethodPatch, http.MethodDelete} {
				sent++
				number := sent
				t.Run(method+"/"+caller.Name+"/"+state, func(t *testing.T) {
					answered := func(address string) (string, string) {
						word := fmt.Sprintf("%s%d", address, number)
						id := apitest.MissingDocument
						if issues[state] != "" {
							id = apitest.EmptyDocument(t, rig.Handler, issues[state], "Notes at "+word).ID
						}
						body := caller.Body
						if method == http.MethodPatch {
							members := map[string]any{}
							if body != "" {
								if err := json.Unmarshal([]byte(body), &members); err != nil {
									t.Fatalf("decode the caller's body %s: %v", body, err)
								}
							}
							members["name"] = "Renamed at " + word
							encoded, err := json.Marshal(members)
							if err != nil {
								t.Fatalf("encode the caller's body: %v", err)
							}
							body = string(encoded)
						}
						answer := rig.Answer(caller, method, "/api/v2/"+address+"/"+id, body, "")
						statuses[answer.Code]++
						names := strings.NewReplacer("/api/v2/"+address+"/"+id, "its-address", id, "its-id", id[:8], "its-short-id", word, "its-word")
						return apitest.AnswerText(answer, names), apitest.WithoutIDsAndTimes(left(t, id), names)
					}
					replaced, replacedLeft := answered("artifacts")
					final, finalLeft := answered("documents")
					if final != replaced {
						t.Errorf("the final address answers\n%s\nwant, as the address it replaces,\n%s", final, replaced)
					}
					if finalLeft != replacedLeft {
						t.Errorf("the final address left %q, want %q as the address it replaces", finalLeft, replacedLeft)
					}
				})
			}
		}
	}
	for _, status := range []int{http.StatusOK, http.StatusNoContent, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		if statuses[status] == 0 {
			t.Errorf("no request was answered %d, so the comparison holds no such answer; the answers were %v", status, statuses)
		}
	}
}
