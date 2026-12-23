package githubevent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// githubEvent is the subject the intake publishes a GitHub event of repository on, owner/name as
// GitHub writes it, and the event's stored envelope, its payload naming the repository as every
// GitHub event's payload does (contracts' githubPayload).
func githubEvent(t *testing.T, repository string) (string, []byte) {
	t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	subject := contracts.GithubRepositoryPrefix(owner, name) + ".pr.1"
	data, err := json.Marshal(map[string]string{
		"topic":   subject,
		"source":  "github",
		"payload": fmt.Sprintf(`{"kind":"pr","action":"opened","repo":%q}`, repository),
	})
	if err != nil {
		t.Fatal(err)
	}
	return subject, data
}

// A subject writes a dot in a repository's name as an underscore, so the events of each row's
// repositories publish on one subject; an answer names only the events of the repositories it
// names, each event held to the repository its own payload names (Repository), not to its
// subject's tokens.
func TestAnAnswerNamesOnlyTheEventsOfTheRepositoryItNames(t *testing.T) {
	t.Parallel()
	type event struct {
		repository string
		named      bool
	}
	for _, tc := range []struct {
		name   string
		answer []string
		events []event
	}{
		{"acme/site.io and acme/site_io, with an answer naming acme/site_io", []string{"acme/site_io"},
			[]event{{"acme/site_io", true}, {"acme/site.io", false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subjects := map[string]bool{}
			for _, e := range tc.events {
				owner, name, _ := strings.Cut(e.repository, "/")
				subjects[contracts.GithubRepositoryPrefix(owner, name)] = true
			}
			if len(subjects) != 1 {
				t.Fatalf("UNKNOWN: the row's events publish on %v, not one subject, so the row cannot tell an event's own repository from its subject's", subjects)
			}
			for _, e := range tc.events {
				subject, data := githubEvent(t, e.repository)
				owner, name, named, err := Repository(subject, data)
				if err != nil || !named || owner+"/"+name != e.repository {
					t.Fatalf("Repository(%s) = %q, %q, %t, %v; want %s", data, owner, name, named, err, e.repository)
				}
				if got := Named(tc.answer, owner, name); got != e.named {
					t.Errorf("Named(%q, %q, %q) = %t, want %t", tc.answer, owner, name, got, e.named)
				}
			}
		})
	}
}
