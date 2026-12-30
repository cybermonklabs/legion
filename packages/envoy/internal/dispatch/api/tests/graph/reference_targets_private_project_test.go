//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type privateReference struct {
	name, private, missing string
	deleted                bool
}

func TestAReferenceTargetOfAPrivateProjectAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document)
	const title = "The documents of " + apitest.PrivateTestProject
	issue, handbook := "dispatch://"+rig.Private.Issue, rig.Private.Address()
	noIssue, noHandbook := "dispatch://"+apitest.MissingIssue, "dispatch://"+apitest.MissingProject+"/artifact/"+rig.Private.DocumentSlug
	var pairs []string
	item := func(name, insert, owner string) (private, missing string) {
		t.Helper()
		private, missing = uuid.NewString(), uuid.NewString()
		apitest.SeedExec(t, rig.Database, name, insert, private, owner, apitest.IdPrefixAuthor, "The "+name+".")
		pairs = append(pairs, missing, private)
		return private, missing
	}
	ask, noAsk := item("ask of the private project's issue",
		`insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`, rig.Private.Issue)
	apitest.SeedAskOpenedEvent(t, rig.Database, rig.Private.Issue, ask)
	comment, noComment := item("comment of the private project's issue",
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, rig.Private.Issue)
	message, noMessage := item("message of the private project's issue",
		`insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, rig.Private.Issue)
	deleted, noDeleted := item("deleted comment of the private project's issue",
		`insert into comments (id, issue_key, author, body, deleted_at, deleted_by) values ($1::uuid, $2, $3::jsonb, $4, now(), $3::jsonb)`, rig.Private.Issue)
	onHandbook, noOnHandbook := item("comment on the private project's handbook",
		`insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`, rig.Private.Document)
	missingAsPrivate := strings.NewReplacer(append(pairs, apitest.MissingIssue, rig.Private.Issue, apitest.MissingProject, apitest.PrivateTestProject)...)
	references := []privateReference{
		{name: "the issue", private: issue, missing: noIssue},
		{name: "the issue's spec", private: issue + "/spec", missing: noIssue + "/spec"},
		{name: "an ask of the issue", private: issue + "/ask/" + ask, missing: noIssue + "/ask/" + noAsk},
		{name: "a comment of the issue", private: issue + "/comment/" + comment, missing: noIssue + "/comment/" + noComment},
		{name: "a message of the issue", private: issue + "/message/" + message, missing: noIssue + "/message/" + noMessage},
		{name: "a block of a comment of the issue its author deleted", private: issue + "/comment/" + deleted + "#b-b1",
			missing: noIssue + "/comment/" + noDeleted + "#b-b1", deleted: true},
		{name: "the project's document", private: handbook, missing: noHandbook},
		{name: "a block of the project's document", private: handbook + "#b-" + apitest.HandbookQuestion, missing: noHandbook + "#b-" + apitest.HandbookQuestion},
		{name: "a comment on the project's document", private: handbook + "/comment/" + onHandbook, missing: noHandbook + "/comment/" + noOnHandbook},
	}
	query := func(of func(privateReference) string) string {
		values := url.Values{}
		for _, reference := range references {
			values.Add("ref", of(reference))
		}
		return values.Encode()
	}
	privateQuery := query(func(reference privateReference) string { return reference.private })
	missingQuery := query(func(reference privateReference) string { return reference.missing })
	callers := append(rig.DeniedCallers(t), rig.CredentialCallers(t)[:2]...)
	members := []apitest.DocumentCaller{
		apitest.ShortIDOwner,
		{Name: "the person the access list names", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.ListedPerson) }},
	}
	for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		for _, caller := range callers {
			hidden := rig.Answer(caller, http.MethodGet, path+"?"+privateQuery, "", "")
			missing := rig.Answer(caller, http.MethodGet, path+"?"+missingQuery, "", "")
			for _, difference := range apitest.AnswerDifferences(hidden, missing, missingAsPrivate) {
				t.Errorf("GET %s, %s: the private project's targets %s", path, caller.Name, difference)
			}
			if hidden.Code != http.StatusOK {
				continue
			}
			for index, member := range referenceTargetMembers(t, hidden) {
				if carried := apitest.CarriedBeyondGone(t, member); carried != "" {
					t.Errorf("GET %s, %s: %s (%s) is answered %s, want only its reference, its kind and gone",
						path, caller.Name, references[index].name, member.Ref, carried)
				}
			}
		}
		for _, caller := range members {
			read := rig.Answer(caller, http.MethodGet, path+"?"+privateQuery, "", "")
			apitest.RequireTaken(t, "GET "+path+", "+caller.Name, read, http.StatusOK)
			answered := referenceTargetMembers(t, read)
			if len(answered) != len(references) {
				t.Fatalf("GET %s, %s: %d members for %d references: %s", path, caller.Name, len(answered), len(references), read.Body.String())
			}
			for index, member := range answered {
				reference := references[index]
				switch {
				case reference.deleted && (!member.Gone || member.DeletedAt == nil):
					t.Errorf("GET %s, %s: %s is answered %+v, want it gone with the delete's mark", path, caller.Name, reference.name, member)
				case !reference.deleted && member.Gone:
					t.Errorf("GET %s, %s: %s is answered gone: %+v", path, caller.Name, reference.name, member)
				}
			}
			if named := answered[0]; named.Name != title || named.Status == "" {
				t.Errorf("GET %s, %s: the issue is answered %+v, want its title %q and its status", path, caller.Name, named, title)
			}
		}
	}
}

func referenceTargetMembers(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}

func TestAReferenceAnswerKeptFromBeforeAProjectWasHiddenIsSentAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with nothing hidden in its references", nil)
	read := func(path, person, tag string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), person)
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		return rig.Serve(request)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	paths := []string{"/api/v1/issues/" + issue + "/references", "/api/v2/reference-targets?ref=" + url.QueryEscape("dispatch://"+issue)}
	kept := map[string]*httptest.ResponseRecorder{}
	for _, path := range paths {
		kept[path] = read(path, "bob", "")
		apitest.RequireTaken(t, path+" with every project public", kept[path], http.StatusOK)
		apitest.RequireTaken(t, path+" again with every project public", read(path, "bob", kept[path].Header().Get("ETag")), http.StatusNotModified)
	}
	rig.MakePrivate(t)
	for _, path := range paths {
		tags := map[string]string{}
		for _, person := range []string{"bob", apitest.BrokerTestPerson} {
			again := read(path, person, kept[path].Header().Get("ETag"))
			apitest.RequireTaken(t, path+" as "+person+" with the tag from before a project was private", again, http.StatusOK)
			if person == "bob" && again.Body.String() != kept[path].Body.String() {
				t.Errorf("control: %s as %s answers %s, want what it answered before: %s", path, person, again.Body, kept[path].Body)
			}
			tags[person] = again.Header().Get("ETag")
			apitest.RequireTaken(t, path+" as "+person+" with the tag of now", read(path, person, tags[person]), http.StatusNotModified)
		}
		if tags["bob"] == tags[apitest.BrokerTestPerson] {
			t.Errorf("%s gives the tag %s to a person who sees the private project and to one who does not", path, tags["bob"])
		}
	}
}
