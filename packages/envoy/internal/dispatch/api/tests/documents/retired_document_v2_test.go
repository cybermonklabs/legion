//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireRetiredHeader(t *testing.T, what string, response *httptest.ResponseRecorder, retired bool) {
	t.Helper()
	var want []string
	if retired {
		want = []string{contracts.DispatchDocumentRetiredValue}
	}
	if got := response.Header().Values(contracts.DispatchDocumentRetiredHeader); !slices.Equal(got, want) {
		t.Errorf("%s: status %d carries %s %q, want %q", what, response.Code, contracts.DispatchDocumentRetiredHeader, got, want)
	}
}

func requireRetiredRow(t *testing.T, what string, row map[string]json.RawMessage, retired bool) {
	t.Helper()
	value, held := row["retired"]
	if held != retired || (retired && string(value) != "true") {
		t.Errorf("%s: the row's retired is %q (held %t), want true on a retired document and no member on a standing one", what, value, held)
	}
}

func TestTheV2ReadOfARetiredDocumentSaysThatItIsRetired(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "RDR")
	issue := apitest.CreateSpecIssue(t, handler, "RDR", "The spec.\n")
	documents := []model.Artifact{
		testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's saved notes.\n"),
		testserver.CreateProjectDocument(t, handler, "RDR", "design.md", "The project's saved design.\n"),
	}
	citing := testserver.UploadIssueDocument(t, handler, issue.Key, "citations.md",
		"See dispatch://"+issue.Key+"/artifact/"+documents[0].Slug+" for the notes and dispatch://"+issue.Key+"/spec for the spec.\n")
	testserver.SettlePendingDocuments(t, database, served)
	testserver.SettleServed(t, served)

	read := func(what, target, etag string) *httptest.ResponseRecorder {
		t.Helper()
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: etag})
		if response.Code != http.StatusOK && response.Code != http.StatusNotModified {
			t.Fatalf("%s: GET %s: %d %s", what, target, response.Code, response.Body.String())
		}
		return response
	}
	for _, document := range documents {
		standing := read("standing", "/api/v2/artifacts/"+document.ID, "")
		requireRetiredHeader(t, "a standing document", standing, false)
		requireRetiredRow(t, "a standing document", apitest.DecodeBody[map[string]json.RawMessage](t, standing), false)
		apitest.RetireTestDocument(t, database, document.ID)
	}
	testserver.SettleServed(t, served)

	for _, document := range documents {
		for _, target := range []string{"/api/v2/artifacts/" + document.ID, "/api/v2/artifacts/" + document.ID + "?include=text,blocks"} {
			retired := read("retired", target, "")
			requireRetiredHeader(t, target, retired, true)
			requireRetiredRow(t, target, apitest.DecodeBody[map[string]json.RawMessage](t, retired), true)
			tag := apitest.ListETagOf(t, retired, target)
			unchanged := read("unchanged", target, tag)
			apitest.RequireNotModified(t, unchanged, tag, target)
			requireRetiredHeader(t, target+" unchanged", unchanged, true)
		}
		old := read("the old read", "/api/v1/artifacts/"+document.ID, "")
		requireRetiredHeader(t, "the old read", old, true)
		requireRetiredRow(t, "the old read", apitest.DecodeBody[map[string]json.RawMessage](t, old), false)
	}

	references := read("the references", "/api/v2/artifacts/"+citing.ID+"/references?direction=out", "")
	requireRetiredHeader(t, "the references", references, false)
	cited := map[string]map[string]json.RawMessage{}
	for _, reference := range apitest.DecodeBody[core.PageForTest[struct {
		Artifact map[string]json.RawMessage `json:"artifact"`
	}]](t, references).Items {
		cited[string(reference.Artifact["id"])] = reference.Artifact
	}
	for _, want := range []struct {
		id      string
		retired bool
	}{{documents[0].ID, true}, {issue.PrimaryArtifactID, false}} {
		row, held := cited[strconv.Quote(want.id)]
		if !held {
			t.Fatalf("the references name no document %s: %s", want.id, references.Body.String())
		}
		requireRetiredRow(t, "a cited document", row, want.retired)
	}
}

func TestTheV2DocumentListsTellAStandingFileNameFromARetiredSlug(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "RDL")
	issue := apitest.CreateSpecIssue(t, handler, "RDL", "The spec.\n")
	for _, owner := range []struct {
		list     string
		standing []string
		upload   func(name string) model.Artifact
	}{
		{"/api/v2/issues/" + issue.Key + "/artifacts?limit=50", []string{issue.PrimaryArtifactID}, func(name string) model.Artifact {
			return testserver.UploadIssueDocument(t, handler, issue.Key, name, "The issue's document.\n")
		}},
		{"/api/v2/projects/RDL/artifacts?issue=none", nil, func(name string) model.Artifact {
			return testserver.CreateProjectDocument(t, handler, "RDL", name, "The project's document.\n")
		}},
	} {
		retired, replacement := owner.upload("notes.md"), owner.upload("replacement.md")
		if retired.Slug == retired.Name {
			t.Fatalf("the document's slug %q is its file name, so slug= cannot tell the two apart", retired.Slug)
		}
		testserver.SettlePendingDocuments(t, database, served)
		requireListed := func(when, target string, want []string, retiredRow string) {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: GET %s: %d %s", when, target, response.Code, response.Body.String())
			}
			requireRetiredHeader(t, target, response, false)
			page := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response)
			var got []string
			for _, row := range page.Items {
				id, err := strconv.Unquote(string(row["id"]))
				if err != nil {
					t.Fatalf("%s: GET %s: a row's id is %s: %v", when, target, row["id"], err)
				}
				got = append(got, id)
				requireRetiredRow(t, when+": GET "+target, row, id == retiredRow)
			}
			if !slices.Equal(got, want) || page.Total != len(want) {
				t.Errorf("%s: GET %s lists %v of %d, want %v", when, target, got, page.Total, want)
			}
		}
		bySlug, byName := owner.list+"&slug="+retired.Slug, owner.list+"&slug="+retired.Name
		requireListed("before the retirement", byName, []string{retired.ID}, "")

		apitest.RetireTestDocument(t, database, retired.ID)
		requireListed("retired", owner.list, append(slices.Clone(owner.standing), replacement.ID), "")
		requireListed("retired", bySlug, []string{retired.ID}, retired.ID)
		requireListed("retired", byName, nil, "")

		if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = $2 where id = $1::uuid`, replacement.ID, retired.Name); err != nil {
			t.Fatalf("give the standing document the retired one's file name: %v", err)
		}
		requireListed("replaced", byName, []string{replacement.ID}, "")
	}
}

func TestAnIssuesListAnswersTheDocumentsOfSeveralSlugsInOneRead(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "RDS")
	issue := apitest.CreateSpecIssue(t, handler, "RDS", "The spec.\n")
	ids := map[string]string{"spec": issue.PrimaryArtifactID}
	slugs := map[string]string{"spec": "spec"}
	for _, name := range []string{"notes.md", "plan.md", "twin-a.md", "twin-b.md", "left.md", "retired.md"} {
		document := testserver.UploadIssueDocument(t, handler, issue.Key, name, "The document "+name+".\n")
		ids[name], slugs[name] = document.ID, document.Slug
	}
	testserver.SettlePendingDocuments(t, database, served)
	if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = 'twin.md' where id = any($1::uuid[])`,
		[]string{ids["twin-a.md"], ids["twin-b.md"]}); err != nil {
		t.Fatalf("give two documents one file name: %v", err)
	}
	apitest.RetireTestDocument(t, database, ids["retired.md"])
	other := apitest.CreateSpecIssue(t, handler, "RDS", "Another issue's spec.\n")

	list := "/api/v2/issues/" + issue.Key + "/artifacts?"
	for _, read := range []struct {
		what  string
		slugs []string
		want  []string
	}{
		{"two slugs", []string{slugs["plan.md"], "spec"}, []string{"spec", "plan.md"}},
		{"a slug and a file name", []string{slugs["notes.md"], "plan.md"}, []string{"notes.md", "plan.md"}},
		{"a slug that nothing has", []string{slugs["notes.md"], "no-such-document"}, []string{"notes.md"}},
		{"no slug that anything has", []string{"no-such-document", "nor-this"}, nil},
		{"two documents of one file name", []string{"twin.md", "spec"}, []string{"spec", "twin-a.md", "twin-b.md"}},
		{"one document by its slug and its file name", []string{slugs["notes.md"], "notes.md"}, []string{"notes.md"}},
		{"a retired document by its slug", []string{slugs["retired.md"], "spec"}, []string{"spec", "retired.md"}},
		{"a retired document by its file name", []string{"retired.md", "spec"}, []string{"spec"}},
		{"an empty slug beside one", []string{"", "spec"}, []string{"spec"}},
	} {
		target := list + url.Values{"slug": read.slugs}.Encode()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: %d %s", read.what, target, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[core.PageForTest[model.Artifact]](t, response)
		var got, want []string
		for _, row := range page.Items {
			got = append(got, row.ID)
		}
		for _, name := range read.want {
			want = append(want, ids[name])
		}
		if !slices.Equal(got, want) || page.Total != len(want) {
			t.Errorf("%s: GET %s lists %v of %d, want %v; the other issue's spec is %s", read.what, target, got, page.Total, want, other.PrimaryArtifactID)
		}
	}

	most := slices.Repeat([]string{"spec"}, contracts.ReferenceTargetsMax)
	for _, read := range []struct {
		slugs  []string
		status int
		code   string
	}{{most, http.StatusOK, ""}, {append(slices.Clone(most), "spec"), http.StatusBadRequest, "CAP_EXCEEDED"}} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, list+url.Values{"slug": read.slugs}.Encode(), nil, "alice")
		if code := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response).Code; response.Code != read.status || code != read.code {
			t.Errorf("a list of %d slugs answers %d %q, want %d %q", len(read.slugs), response.Code, code, read.status, read.code)
		}
	}
}

func TestTheV2ReadsAtACutHoldNoLaterRetirementAndNoLaterDelete(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "RDC")
	issue := apitest.CreateSpecIssue(t, handler, "RDC", "The spec.\n")
	document := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's saved notes.\n")
	testserver.SettlePendingDocuments(t, database, served)
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.MarkDeleted(t, database, document.ID, 1)
	apitest.UnmarkDeleted(t, database, document.ID)
	apitest.RetireTestDocument(t, database, document.ID)
	testserver.SettleServed(t, served)

	byID, inList := "/api/v2/artifacts/"+document.ID, "/api/v2/issues/"+issue.Key+"/artifacts?slug="+document.Slug
	for _, read := range []struct {
		target     string
		list, text bool
	}{{byID, false, false}, {byID + "?include=text", false, true}, {inList, true, false}} {
		for _, when := range []struct {
			name, target string
			retired      bool
			deletes      string
		}{{"at the cut", testserver.WithAsOf(t, read.target, cut), false, "0"}, {"now", read.target, true, "1"}} {
			what := when.name + ": GET " + when.target
			response := apitest.DispatchRequest(t, handler, http.MethodGet, when.target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", what, response.Code, response.Body.String())
			}
			requireRetiredHeader(t, what, response, when.retired && !read.list)
			var row map[string]json.RawMessage
			if read.list {
				rows := apitest.DecodeBody[core.PageForTest[map[string]json.RawMessage]](t, response).Items
				if len(rows) != 1 {
					t.Fatalf("%s lists %d documents, want the one at the slug: %s", what, len(rows), response.Body.String())
				}
				row = rows[0]
			} else {
				row = apitest.DecodeBody[map[string]json.RawMessage](t, response)
			}
			requireRetiredRow(t, what, row, when.retired)
			if got := string(row["delete_count"]); read.text && got != when.deletes {
				t.Errorf("%s answers the delete_count %q, want %s", what, got, when.deletes)
			}
		}
	}
}
