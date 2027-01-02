//go:build testhooks

package checks_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

func TestARestrictedMembersSpecFormNamesNoUninvitedPerson(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	body := "# Names\n\n" +
		apitest.FormRequirement("author", "Dispatch names Alice Harper.") +
		apitest.FormRequirement("silent", "Dispatch names Nolan Pierce.") +
		apitest.FormRequirement("unlisted", "Dispatch names Fiona Bennett.") +
		apitest.FormRequirement("email", "Dispatch names nobody-yet@example.com.")
	created := f.Send(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts", map[string]string{"name": "names.md", "content": body}, apitest.AccessRestricted)
	if created.Code != http.StatusCreated {
		t.Fatalf("upload document: %d %s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, created).Artifact.ID
	path := "/api/v1/artifacts/" + id + "/spec-form?version=1"
	check := func(login string, want []string) {
		t.Helper()
		read := f.Send(t, http.MethodGet, path, nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("spec form as %s: %d %s", login, read.Code, read.Body.String())
		}
		answer := apitest.DecodeBody[documents.SpecFormReadForTest](t, read)
		if got := answer.Texts[specform.KindStatement]; got != 4 {
			t.Fatalf("spec form as %s read %d statements, want 4", login, got)
		}
		var people []string
		for _, finding := range answer.Findings {
			if finding.Rule == "person" {
				people = append(people, finding.Node)
			}
		}
		slices.Sort(people)
		if !slices.Equal(people, want) {
			t.Errorf("spec form as %s: person findings %v, want %v", login, people, want)
		}
	}
	check(apitest.AccessOwner, []string{"author", "email", "silent", "unlisted"})
	check(apitest.AccessRestricted, []string{"author", "email"})
}

func TestARestrictedMembersSpecFormDoesNotRecognizeHiddenProjectKeys(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	hidden := f.Project(t, "HUSH")
	f.MakePrivate(t, "HUSH")
	body := "# References\n\n" +
		apitest.FormRequirement("visible", "Dispatch reads "+f.Issue+".") +
		apitest.FormRequirement("hidden", "Dispatch reads "+hidden+".") +
		apitest.FormRequirement("unknown", "Dispatch reads NOPROJ-1.")
	created := f.Send(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts", map[string]string{"name": "references.md", "content": body}, apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "upload references", created, http.StatusCreated)
	id := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, created).Artifact.ID
	for _, tc := range []struct {
		login string
		want  []string
	}{
		{apitest.AccessOwner, []string{"hidden", "visible"}},
		{apitest.AccessRestricted, []string{"visible"}},
	} {
		read := f.Send(t, http.MethodGet, "/api/v1/artifacts/"+id+"/spec-form?version=1", nil, tc.login)
		apitest.NamedPersonStatus(t, "read reference findings", read, http.StatusOK)
		var got []string
		for _, finding := range apitest.DecodeBody[documents.SpecFormReadForTest](t, read).Findings {
			if finding.Rule == "dispatch-link" {
				got = append(got, finding.Node)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("issue-key findings as %s: got %v, want %v", tc.login, got, tc.want)
		}
	}
}

func TestTheSpecFormOfADocumentOutsideTheReadersProjectsIsThatOfNone(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	issue := f.Project(t, "HUSH")
	f.MakePrivate(t, "HUSH")
	var document string
	if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&document); err != nil {
		t.Fatalf("read the document of %s: %v", issue, err)
	}
	const none = "00000000-0000-4000-8000-00000000c0de"
	for _, query := range []string{"", "?version=1", "?version=one", "?version=0", "?number=1"} {
		read := func(id, login string) *httptest.ResponseRecorder {
			return f.Send(t, http.MethodGet, "/api/v2/artifacts/"+id+"/spec-form"+query, nil, login)
		}
		held, missing := read(document, apitest.AccessRestricted), read(none, apitest.AccessRestricted)
		if held.Code != missing.Code ||
			strings.ReplaceAll(held.Body.String(), document, none) != missing.Body.String() || !maps.EqualFunc(held.Header(), missing.Header(), slices.Equal) {
			t.Errorf("the spec form with %q: %d %v %s, want that of no document: %d %v %s",
				query, held.Code, held.Header(), held.Body.String(), missing.Code, missing.Header(), missing.Body.String())
		}
		if owned := read(document, apitest.AccessOwner); owned.Code == http.StatusNotFound {
			t.Errorf("the spec form with %q as the project's owner: %d %s, want an answer of the document", query, owned.Code, owned.Body.String())
		}
	}
}
