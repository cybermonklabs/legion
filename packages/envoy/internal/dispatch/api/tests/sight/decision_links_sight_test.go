//go:build testhooks

package sight_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A decision's link gives a block's text only to a reader who sees its document. To anyone else the link reads as one to a
// block that no document holds, whether the document stands or is deleted.
func TestADecisionsLinkGivesABlocksTextOnlyToAReaderOfItsDocument(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, restricted = apitest.BrokerTestPerson, apitest.UnlistedPerson, apitest.AccessRestricted
		otherProject                 = "ELSE"
		personToken                  = "a-token-scoped-to-its-person"
		shapedWords                  = "The store answers once."
		words                        = "The store answers each reader."
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.CreateProject(t, otherProject)
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))

	private := rig.Issue(t, apitest.PrivateTestProject, "The documents of the private project", nil)
	other := rig.Issue(t, otherProject, "The document of the other project", map[string]any{"parent": private})
	documents := map[string]model.Artifact{}
	var shaped []string
	create := func(issue, name string) string {
		t.Helper()
		document := testserver.CreateIssueDocument(t, rig.Handler, issue, name, "# Terms\n\n:::requirement{#r1}\n"+shapedWords+"\n:::\n")
		shaped = append(shaped, "dispatch://"+issue+"/artifact/"+document.Slug+"#b-r1")
		address := issue + "/" + document.Slug + "#r1"
		documents[address] = document
		return address
	}
	standing, deleted, absent := create(private, "standing.md"), create(private, "deleted.md"), create(private, "absent.md")
	elsewhere := create(other, "elsewhere.md")
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue that decides", map[string]any{"parent": other})
	apitest.RequireTaken(t, "decide on "+issue, rig.Send(t, personToken, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "choices.md", "actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession},
		"content": "# Choices\n\n:::decision{#d1 shaped=\"" + strings.Join(shaped, " ") + "\"}\nOne store for every answer.\n:::\n",
	}), http.StatusCreated)
	for address, document := range documents {
		key, _, _ := strings.Cut(address, "/")
		testserver.EditIssueDocument(t, rig.Handler, key, document.Slug, []map[string]any{{"op": "replace", "find": shapedWords, "with": words}})
	}
	testserver.AwaitSettledDocuments(t, rig.Database)
	apitest.RequireTaken(t, "delete "+deleted,
		rig.AsPerson(t, http.MethodDelete, "/api/v2/artifacts/"+documents[deleted].ID, nil), http.StatusNoContent)
	apitest.SeedExec(t, rig.Database, "remove the row of "+absent, `delete from artifacts where id = $1::uuid`, documents[absent].ID)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, restricted, "restricted", apitest.BrokerTestProject)
	rig.MakePrivate(t)

	for _, path := range []string{"/api/v1/issues/" + issue + "/decisions", "/api/v2/issues/" + issue + "/decisions?include=entries"} {
		// links is each link of login's answer by the address that it names, without that address.
		links := func(login string) map[string]map[string]any {
			t.Helper()
			request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			apitest.RequireTaken(t, login+" reads "+path, response, http.StatusOK)
			answered := map[string]map[string]any{}
			for _, entry := range apitest.DecodeBody[struct {
				Entries []struct {
					Shaped []map[string]any `json:"shaped"`
				} `json:"entries"`
			}](t, response).Entries {
				for _, link := range entry.Shaped {
					to := link["to"].(map[string]any)
					address := to["id"].(string)
					delete(to, "id")
					answered[address] = link
				}
			}
			return answered
		}
		whole := links(member)
		for _, address := range []string{standing, elsewhere} {
			link := whole[address]
			to, _ := link["to"].(map[string]any)
			if text, _ := to["text"].(string); !strings.Contains(text, words) || link["changed_since_tie"] != true || link["text_changed_at"] == nil {
				t.Errorf("%s reads %s of %s as %s, want its text and that it changed after the decision", member, address, path, apitest.AsJSON(t, link))
			}
		}
		if link, answered := whole[deleted]; answered {
			t.Errorf("%s reads %s, of a document deleted, of %s as %s, want no link", member, deleted, path, apitest.AsJSON(t, link))
		}
		unheld, answered := whole[absent]
		if !answered {
			t.Fatalf("%s reads no link to %s, which no document holds, of %s: %s", member, absent, path, apitest.AsJSON(t, whole))
		}
		for _, reader := range []struct {
			login string
			want  map[string]map[string]any
		}{
			{outsider, map[string]map[string]any{standing: unheld, deleted: unheld, absent: unheld, elsewhere: whole[elsewhere]}},
			{restricted, map[string]map[string]any{standing: unheld, deleted: unheld, absent: unheld, elsewhere: unheld}},
		} {
			if got := links(reader.login); !reflect.DeepEqual(got, reader.want) {
				t.Errorf("%s reads the links of %s as %s, want %s", reader.login, path, apitest.AsJSON(t, got), apitest.AsJSON(t, reader.want))
			}
		}
	}
}
