package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

func TestARestrictedMembersSpecFormNamesNoUninvitedPerson(t *testing.T) {
	t.Parallel()
	f := newNamedPersonFixture(t)
	body := "# Names\n\n" +
		formRequirement("author", "Dispatch names Alice Harper.") +
		formRequirement("silent", "Dispatch names Nolan Pierce.") +
		formRequirement("unlisted", "Dispatch names Fiona Bennett.") +
		formRequirement("email", "Dispatch names nobody-yet@example.com.")
	created := f.send(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]string{"name": "names.md", "content": body}, accessRestricted)
	if created.Code != http.StatusCreated {
		t.Fatalf("upload document: %d %s", created.Code, created.Body.String())
	}
	id := decodeBody[artifactUploadResponse](t, created).Artifact.ID
	path := "/api/v1/artifacts/" + id + "/spec-form?version=1"
	check := func(login string, want []string) {
		t.Helper()
		read := f.send(t, http.MethodGet, path, nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("spec form as %s: %d %s", login, read.Code, read.Body.String())
		}
		answer := decodeBody[specFormRead](t, read)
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
	check(accessOwner, []string{"author", "email", "silent", "unlisted"})
	check(accessRestricted, []string{"author", "email"})
}
