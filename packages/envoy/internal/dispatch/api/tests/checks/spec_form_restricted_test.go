//go:build testhooks

package checks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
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
	id := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, created).Artifact.ID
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
	id := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, created).Artifact.ID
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
