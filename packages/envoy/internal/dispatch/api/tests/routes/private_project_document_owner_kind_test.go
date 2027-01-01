//go:build testhooks

package routes_test

import (
	"cmp"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type otherKindInput struct {
	name, number, query string
}

func otherKindInputs(route core.ApiRouteForTest) []otherKindInput {
	inputs := []otherKindInput{{name: "plainly", number: "1"}, {name: "with include_deleted=x", number: "1", query: "?include_deleted=x"}}
	if strings.Contains(route.Pattern, "{number}") {
		inputs = append(inputs, otherKindInput{name: "at version 0", number: "0"})
	}
	return inputs
}

var otherKindAnswers = map[string]string{
	"GET /api/v1/issues/{key}/artifacts/{slug}":                     "200 with the project document's row, versions and approval",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              "200 with the project document's blocks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                "200 with the project document's markdown and asks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   "200 with that version of the project document",
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   "200 with the issue's spec's row, versions and approval",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            "200 with the spec's blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           "200 with the spec's id, project, slug, name, kind and latest version",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              "200 with the spec's markdown",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": "200 with that version of the spec",
}

const notesSlug = "notes-md"

func aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T, routes []core.ApiRouteForTest) {
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	notes := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Private.Issue+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n\nThe notes of " + rig.Private.Issue + ".\n"}, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "upload "+rig.Private.Issue+"'s notes", notes, http.StatusCreated)
	if slug := apitest.DecodeBody[struct {
		Artifact struct {
			Slug    string `json:"slug"`
			Primary bool   `json:"primary"`
		} `json:"artifact"`
	}](t, notes).Artifact; slug.Slug != notesSlug || slug.Primary {
		t.Fatalf("%s's notes have the slug %q and primary %v, want %q and not primary", rig.Private.Issue, slug.Slug, slug.Primary, notesSlug)
	}
	rig.AwaitHandbookAskOpened(t, rig.Private)
	denied := rig.DeniedCallers(t)
	owner := apitest.DocumentCaller{Name: "the project's owner at a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }}
	callers := []apitest.DocumentCaller{denied[0], denied[1], owner}
	as := testserver.MissingPlace.As(rig.Private, rig.Private, "")
	for _, route := range routes {
		if route.DocumentOwner == api.DocumentOwnerNoneForTest || !strings.Contains(route.Pattern, "{slug}") {
			continue
		}
		name := route.Method + " " + route.Pattern
		if owned := rig.Answer(owner, route.Method, rig.Private.Path(route.Pattern), "", ""); owned.Code != http.StatusOK {
			t.Errorf("%s: the owner's read of the private project's document by its own path answers %d %s, want 200",
				name, owned.Code, strings.TrimSpace(owned.Body.String()))
		}
		notFound := rig.Answer(denied[0], route.Method, testserver.MissingPlace.Path(route.Pattern), "", "")
		for _, caller := range callers {
			for _, input := range otherKindInputs(route) {
				private, missing := rig.Private, testserver.MissingPlace
				private.Number, missing.Number = input.number, input.number
				if caller.Name != owner.Name {
					own := rig.Answer(caller, route.Method, private.Path(route.Pattern)+input.query, "", "")
					answer := rig.Answer(caller, route.Method, missing.Path(route.Pattern)+input.query, "", "")
					if fault, _ := apitest.HiddenAnswerFault(own, answer, notFound, as, as, false); fault != "" {
						t.Errorf("%s %s by the document's own path, %s: the private project's document %s", name, input.name, caller.Name, fault)
					}
				}
				issueSlugs := []string{rig.Private.IssueSlug}
				if strings.Contains(route.Pattern, "/projects/{key}") {
					issueSlugs = append(issueSlugs, notesSlug)
				}
				for _, slug := range issueSlugs {
					private.IssueSlug, missing.IssueSlug = slug, slug
					path := private.OtherKindPath(route.Pattern) + input.query
					before := rig.DocumentState(t)
					hidden := rig.Answer(caller, route.Method, path, "", "")
					answer := rig.Answer(caller, route.Method, missing.OtherKindPath(route.Pattern)+input.query, "", "")
					if differences := apitest.AnswerDifferences(hidden, answer, as); len(differences) > 0 {
						t.Errorf("%s %s at %s, %s: the private project's document %s (a lookup by ref_key alone answers %s)",
							name, input.name, path, caller.Name, strings.Join(differences, "; "), cmp.Or(otherKindAnswers[name], "as a missing document"))
					}
					if after := rig.DocumentState(t); after != before {
						t.Errorf("%s %s at %s, %s: the request changed the private project's documents:\nbefore:\n%s\nafter:\n%s",
							name, input.name, path, caller.Name, before, after)
					}
				}
			}
		}
	}
}

func aSlugPathOfItsOwnKindReachesItsDocument(t *testing.T, routes []core.ApiRouteForTest) {
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	rig.AwaitHandbookAskOpened(t, rig.Private)
	rig.AwaitHandbookAskOpened(t, rig.Public)
	browser := func(login string) apitest.DocumentCaller {
		return apitest.DocumentCaller{Name: login + " at a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }}
	}
	token := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token", nil).Token
	byToken := apitest.DocumentCaller{Name: apitest.UnlistedPerson + " by a personal token", Present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }}
	specID := func(place testserver.DocumentPlace) string {
		t.Helper()
		read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, place.Path("/api/v1/issues/{key}/artifacts/{slug}"), nil, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "read "+place.Issue+"'s spec", read, http.StatusOK)
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, read).ID
	}
	owners := []struct {
		place   testserver.DocumentPlace
		readers []apitest.DocumentCaller
		specID  string
	}{
		{rig.Private, []apitest.DocumentCaller{browser(apitest.BrokerTestPerson), browser(apitest.ListedPerson)}, specID(rig.Private)},
		{rig.Public, []apitest.DocumentCaller{browser(apitest.BrokerTestPerson), browser(apitest.ListedPerson), browser(apitest.UnlistedPerson), byToken}, specID(rig.Public)},
	}
	for _, route := range routes {
		if route.DocumentOwner == api.DocumentOwnerNoneForTest || !strings.Contains(route.Pattern, "{slug}") {
			continue
		}
		name := route.Method + " " + route.Pattern
		for _, owner := range owners {
			path := owner.place.Path(route.Pattern)
			sentence, id := "The handbook of "+owner.place.Project+".", owner.place.Document
			if strings.Contains(route.Pattern, "/issues/{key}") {
				sentence, id = "The spec of "+owner.place.Project+".", owner.specID
			}
			_, after, _ := strings.Cut(route.Pattern, "{slug}")
			byID := owner.place
			byID.Document = id
			for _, reader := range owner.readers {
				read := rig.Answer(reader, route.Method, path, "", "")
				body := apitest.ReadTimeField.ReplaceAllString(read.Body.String(), "")
				same := rig.Answer(reader, route.Method, byID.Path("/api/v1/artifacts/{id}"+after), "", "")
				if read.Code != http.StatusOK || !strings.Contains(body, sentence) && !strings.Contains(body, id) &&
					(same.Code != http.StatusOK || body != apitest.ReadTimeField.ReplaceAllString(same.Body.String(), "")) {
					t.Errorf("%s at %s, %s: answers %d %.300s, want 200 with %q, its id %s or the read by that id", name, path, reader.Name, read.Code, strings.TrimSpace(body), sentence, id)
				}
			}
		}
	}
}
