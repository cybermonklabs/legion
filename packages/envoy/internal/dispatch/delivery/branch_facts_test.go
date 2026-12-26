package delivery

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func TestTheRepositoryReadKeepsItsForkAndItsName(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	answers := map[string]string{
		"acme/widgets": `{"id":7,"full_name":"acme/widgets","default_branch":"main","fork":true,"visibility":"private"}`,
		"acme/plain":   `{"full_name":"Acme/Plain","default_branch":"main","fork":false}`,
		"acme/old":     `{"full_name":"acme/new","default_branch":"main","fork":false}`,
	}
	for repo, answer := range answers {
		fake.handle("GET /repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, answer)
		})
	}
	client := fake.newTestClient()
	ctx := t.Context()
	for _, row := range []struct {
		repo, name string
		fork       bool
	}{
		{"acme/widgets", "acme/widgets", true},
		{"acme/plain", "Acme/Plain", false},
		{"acme/old", "acme/new", false},
	} {
		want := githubapp.RepositoryAnswer{DefaultBranch: "main", FullName: row.name, Fork: row.fork}
		if got, err := readRepository(ctx, client, row.repo); got != want || err != nil {
			t.Errorf("readRepository(%s) = %+v, %v; want %+v", row.repo, got, err, want)
		}
	}
}
