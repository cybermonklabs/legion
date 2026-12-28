package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestTask64SupportedAnchorWriters(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSpec := func(project, title string) (string, string) {
		key := rig.issue(t, project, title, map[string]any{"spec": title})
		response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
		requireTaken(t, "read the seeded issue", response, http.StatusOK)
		id := decodeBody[struct {
			ID string `json:"primary_artifact_id"`
		}](t, response).ID
		if _, err := uuid.Parse(id); err != nil {
			t.Fatalf("issue %s has no document ID: %v", key, err)
		}
		return key, id
	}
	const title = "Visible anchor control text."
	const foreignTitle = "Anchor text of the other issue."
	issue, ownDoc := seedSpec(brokerTestProject, title)
	_, foreignDoc := seedSpec(privateTestProject, foreignTitle)
	if ownDoc == foreignDoc {
		t.Fatal("fixture returned the same document for two issues")
	}
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, kind := range []string{"asks", "comments"} {
			t.Run(version+"/"+kind, func(t *testing.T) {
				path := fmt.Sprintf("/api/%s/issues/%s/%s", version, issue, kind)
				body := func(doc, quote string) map[string]any {
					input := map[string]any{"anchor": map[string]string{"artifact": doc, "quote": quote}}
					if kind == "asks" {
						input["question"] = "Does the write accept this anchor?"
					} else {
						input["body"] = "Request to anchor this comment."
					}
					return input
				}
				refused := rig.asPerson(t, http.MethodPost, path, body(foreignDoc, foreignTitle))
				requireTaken(t, "cannot anchor on the other issue's document", refused, http.StatusNotFound)
				permitted := rig.asPerson(t, http.MethodPost, path, body(ownDoc, title))
				requireTaken(t, "can anchor on the owning issue's document", permitted, http.StatusCreated)
			})
		}
	}
}
