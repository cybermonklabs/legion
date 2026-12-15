package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// The repository writer of these tests: an App beside the cancel App, with its own installation on
// acme/web and every write grant the merge bot's writes need.
const (
	writerTestAppID        = 5150
	writerTestClientID     = "Iv1.writer"
	writerTestInstallation = 99
)

func (f *cancelGitHub) addWriterApp() {
	f.change(func(f *cancelGitHub) {
		f.installations[writerTestClientID] = writerTestInstallation
		f.grants[writerTestClientID] = map[string]string{"actions": "write", "checks": "write", "contents": "write", "pull_requests": "write", "workflows": "write", "metadata": "read"}
	})
}

// Each of a repository writer's write tokens is minted by the repository's name, for that
// repository alone and with exactly the permissions its write needs, and every request the mint
// sends is signed by the App's JWT: no installation-wide token is minted to read the repository's
// ID first, so a mint spends nothing of the installation's budget. Each token is registered under
// its installation, the scope its write is then sent and held under. The installation-wide token
// itself is refused, sending nothing. The control is the same App's ordinary client, whose mint of
// the same token first mints the installation-wide token and reads the repository with it.
func TestARepositoryWriterMintsEachTokenForOneRepositoryByName(t *testing.T) {
	t.Parallel()
	type mint func(context.Context, string, string) (string, time.Time, error)
	rows := func(c *Client) []struct {
		name, body string
		mint       mint
	} {
		return []struct {
			name, body string
			mint       mint
		}{
			{"checks", `{"permissions":{"checks":"write"},"repositories":["web"]}`, c.RepositoryChecksToken},
			{"contents", `{"permissions":{"contents":"write"},"repositories":["web"]}`, c.RepositoryContentsWriteToken},
			{"queue", `{"permissions":{"contents":"write","pull_requests":"write"},"repositories":["web"]}`, c.RepositoryQueueToken},
			{"workflows", `{"permissions":{"contents":"write","workflows":"write"},"repositories":["web"]}`, c.RepositoryWorkflowsWriteToken},
			{"queue of a workflow change", `{"permissions":{"contents":"write","pull_requests":"write","workflows":"write"},"repositories":["web"]}`, c.RepositoryQueueWorkflowsToken},
		}
	}
	app := func(t *testing.T) *auth.AppConfig {
		_, pemText := testKeyPEM(t)
		return &auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}
	}
	jwtOnly := func(lines []string) bool {
		return !slices.ContainsFunc(lines, func(line string) bool { return !strings.HasSuffix(line, " jwt "+writerTestClientID) })
	}

	fake := startCancelGitHub(t)
	fake.addWriterApp()
	writer, err := NewRepositoryWriter(app(t), fake.server.URL)
	if err != nil {
		t.Fatalf("new repository writer: %v", err)
	}
	for _, row := range rows(writer) {
		sent, bodies := len(fake.sent()), len(fake.mintBodies())
		token, _, err := row.mint(t.Context(), "acme", "web")
		if err != nil {
			t.Fatalf("%s token: %v", row.name, err)
		}
		if got := fake.since(sent); !jwtOnly(got) || !slices.Contains(got, "POST /app/installations/99/access_tokens jwt "+writerTestClientID) {
			t.Errorf("%s token sent %q, want only the App's JWT calls, a mint among them", row.name, got)
		}
		if got := fake.mintBodies()[bodies:]; !slices.Equal(got, []string{row.body}) {
			t.Errorf("%s token mint bodies %q, want %q", row.name, got, row.body)
		}
		if scope := writer.TokenScope(token); scope != InstallationScope(writerTestInstallation) {
			t.Errorf("%s token's scope %q, want %q", row.name, scope, InstallationScope(writerTestInstallation))
		}
	}
	sent := len(fake.sent())
	if _, err := writer.Token(t.Context(), writerTestInstallation); !errors.Is(err, errRepositoryTokensOnly) {
		t.Errorf("installation-wide token: %v, want errRepositoryTokensOnly", err)
	}
	if _, err := writer.RepositoryToken(t.Context(), "acme", "web"); !errors.Is(err, errRepositoryTokensOnly) {
		t.Errorf("repository's installation token: %v, want errRepositoryTokensOnly", err)
	}
	if got := fake.since(sent); slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "/access_tokens") }) {
		t.Errorf("a refused installation-wide token sent a mint: %q", got)
	}

	t.Run("control: the ordinary client of the same App reads the repository with an installation-wide token", func(t *testing.T) {
		t.Parallel()
		fake := startCancelGitHub(t)
		fake.addWriterApp()
		fake.change(func(f *cancelGitHub) {
			f.answer["GET /repos/acme/web"] = func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"id":11,"full_name":"acme/web"}`)
			}
		})
		ordinary, err := New(app(t), fake.server.URL)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows(ordinary) {
			sent := len(fake.sent())
			if _, _, err := row.mint(t.Context(), "acme", "web"); err != nil {
				t.Fatalf("%s token: %v", row.name, err)
			}
			if got := fake.since(sent); jwtOnly(got) {
				t.Errorf("the ordinary client's %s mint sent only JWT calls %q, so the check above could not fail", row.name, got)
			}
		}
		if got := fake.mintBodies(); slices.ContainsFunc(got, func(body string) bool { return strings.Contains(body, `"repositories"`) }) {
			t.Errorf("the ordinary client named a repository by its name in %q, so the bodies above could not fail", got)
		}
	})
}

// A staging push token of a workflow change needs Workflows write beside Contents write. An
// installation whose grant lacks either is refused with the permission it lacks, and no mint is
// sent.
func TestAWorkflowsWriteTokenNeedsBothGrants(t *testing.T) {
	t.Parallel()
	for lacked, want := range map[string]error{"workflows": ErrNoWorkflowsWrite, "contents": ErrNoContentsWrite} {
		t.Run(lacked, func(t *testing.T) {
			t.Parallel()
			fake := startCancelGitHub(t)
			fake.addWriterApp()
			fake.change(func(f *cancelGitHub) { f.grants[writerTestClientID][lacked] = "read" })
			_, pemText := testKeyPEM(t)
			writer, err := NewRepositoryWriter(&auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}, fake.server.URL)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := writer.RepositoryWorkflowsWriteToken(t.Context(), "acme", "web"); !errors.Is(err, want) {
				t.Errorf("a grant without %s write: %v, want %v", lacked, err, want)
			}
			if got := fake.mintBodies(); len(got) != 0 {
				t.Errorf("a grant without %s write sent mints %q, want none", lacked, got)
			}
		})
	}
}

// RepositoryWritesGranted proves a write set from the installation's grant alone: it answers nil
// for a grant that holds each write and the missing write's error otherwise, and in neither case
// mints a token. Every call it sends is under the App's JWT.
func TestRepositoryWritesGrantedMintsNothing(t *testing.T) {
	t.Parallel()
	for lacked, want := range map[string]error{"": nil, "workflows": ErrNoWorkflowsWrite, "contents": ErrNoContentsWrite, "actions": ErrNoActionsWrite} {
		t.Run(lacked, func(t *testing.T) {
			t.Parallel()
			fake := startCancelGitHub(t)
			fake.addWriterApp()
			if lacked != "" {
				fake.change(func(f *cancelGitHub) { f.grants[writerTestClientID][lacked] = "read" })
			}
			_, pemText := testKeyPEM(t)
			writer, err := NewRepositoryWriter(&auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}, fake.server.URL)
			if err != nil {
				t.Fatal(err)
			}
			err = writer.RepositoryWritesGranted(t.Context(), "acme", "web", "contents", "workflows", "actions")
			if want == nil && err != nil || want != nil && !errors.Is(err, want) {
				t.Errorf("a grant without %q write: %v, want %v", lacked, err, want)
			}
			if got := fake.mintBodies(); len(got) != 0 {
				t.Errorf("the grant read sent mints %q, want none", got)
			}
			for _, line := range fake.sent() {
				if !strings.HasSuffix(line, " jwt "+writerTestClientID) {
					t.Errorf("the grant read sent %q, a call not under the App's JWT", line)
				}
			}
		})
	}
}

// A repository writer's mint names its repository, and GitHub's answer to such a mint lists it, so
// a writer refuses an answer that lists none rather than read the list with the new token: every
// call of its mints is the App's JWT's. The control is the cancel App's client, which reads such a
// list with the token (TestCancelTokensAreRepositoryScoped's "an answer that omits the
// repositories is read under the new token").
func TestARepositoryWriterRefusesAMintAnswerThatListsNoRepository(t *testing.T) {
	t.Parallel()
	fake := startCancelGitHub(t)
	fake.addWriterApp()
	fake.change(func(f *cancelGitHub) {
		f.mintAnswer = func(answer map[string]any) { delete(answer, "repositories") }
	})
	_, pemText := testKeyPEM(t)
	writer, err := NewRepositoryWriter(&auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}, fake.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := writer.RepositoryChecksToken(t.Context(), "acme", "web")
	if err == nil || token != "" {
		t.Errorf("a mint answer with no repository list gave %q, %v; want a refusal", token, err)
	}
	for _, line := range fake.sent() {
		if !strings.HasSuffix(line, " jwt "+writerTestClientID) {
			t.Errorf("the writer sent %q, a call not under the App's JWT", line)
		}
	}
}

// A repository writer hands out a token only when GitHub's answer covers its one repository: an
// answer naming another repository, a second one beside it, or every repository of the
// installation is refused, and nothing more is sent.
func TestARepositoryWriterRefusesAMintAnswerForAnyOtherRepository(t *testing.T) {
	t.Parallel()
	set := func(field string, value any) func(map[string]any) {
		return func(answer map[string]any) { answer[field] = value }
	}
	for name, answer := range map[string]func(map[string]any){
		"another repository":       set("repositories", []map[string]any{{"id": 22, "full_name": "acme/other"}}),
		"a second repository":      set("repositories", []map[string]any{{"id": 11, "full_name": "acme/web"}, {"id": 22, "full_name": "acme/other"}}),
		"every repository":         set("repository_selection", "all"),
		"an empty repository list": set("repositories", []map[string]any{}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := startCancelGitHub(t)
			fake.addWriterApp()
			fake.change(func(f *cancelGitHub) { f.mintAnswer = answer })
			_, pemText := testKeyPEM(t)
			writer, err := NewRepositoryWriter(&auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}, fake.server.URL)
			if err != nil {
				t.Fatal(err)
			}
			token, _, err := writer.RepositoryContentsWriteToken(t.Context(), "acme", "web")
			if err == nil || token != "" {
				t.Errorf("the mint answer gave %q, %v; want a refusal", token, err)
			}
			for _, line := range fake.sent() {
				if !strings.HasSuffix(line, " jwt "+writerTestClientID) {
					t.Errorf("the writer sent %q, a call not under the App's JWT", line)
				}
			}
		})
	}
}

// GraphQLScope holds a limit the primary App met with a token no installation names, so it holds
// the primary App's queries, and no other App's: a repository writer's queries read the writer
// App's own GraphQL scope, `graphql:app:<id>`, and its token's installation scope instead. The
// control is the primary client, which the same limit holds, so the limits can hold a query.
func TestARepositoryWriterQueriesApartFromThePrimaryAppsGraphQLScope(t *testing.T) {
	t.Parallel()
	const query = "query { viewer { login } }"
	for _, row := range []struct {
		held        string
		writerHeld  bool
		primaryHeld bool
	}{
		{held: GraphQLScope, primaryHeld: true},
		{held: "graphql:" + AppIDScope(writerTestAppID), writerHeld: true},
		{held: GraphQLInstallationScope(writerTestInstallation), writerHeld: true},
	} {
		t.Run(row.held, func(t *testing.T) {
			t.Parallel()
			fake := startCancelGitHub(t)
			fake.addWriterApp()
			fake.change(func(f *cancelGitHub) {
				f.answer["POST /graphql"] = func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprint(w, `{"data":{"viewer":{"login":"writer"}}}`)
				}
			})
			limits := &holdingLimits{held: row.held}
			_, pemText := testKeyPEM(t)
			writer, err := NewRepositoryWriter(&auth.AppConfig{ID: writerTestAppID, ClientID: writerTestClientID, PEM: pemText}, fake.server.URL, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			token, _, err := writer.RepositoryQueueToken(t.Context(), "acme", "web")
			if err != nil {
				t.Fatalf("queue token: %v", err)
			}
			_, _, _, err = writer.GraphQL(t.Context(), token, query, nil)
			if limited, held := AsRateLimit(err); (held && limited.Held) != row.writerHeld || !held && err != nil {
				t.Errorf("the writer's query under a limit on %s: %v; want held %t", row.held, err, row.writerHeld)
			}
			primary, err := New(&auth.AppConfig{ClientID: cancelTestClientID, PEM: pemText}, fake.server.URL, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			_, _, _, err = primary.GraphQL(t.Context(), "ghs_not_minted_here", query, nil)
			if limited, held := AsRateLimit(err); (held && limited.Held) != row.primaryHeld || !held && err != nil {
				t.Errorf("the primary client's query under a limit on %s: %v; want held %t", row.held, err, row.primaryHeld)
			}
		})
	}
}

// A repository writer needs the App's client ID, private key and numeric ID; it refuses an App
// short of any of them.
func TestARepositoryWriterNeedsTheWholeApp(t *testing.T) {
	t.Parallel()
	_, pemText := testKeyPEM(t)
	for name, app := range map[string]*auth.AppConfig{
		"no App":       nil,
		"no client ID": {ID: writerTestAppID, PEM: pemText},
		"no key":       {ID: writerTestAppID, ClientID: writerTestClientID},
		"no ID":        {ClientID: writerTestClientID, PEM: pemText},
	} {
		if client, err := NewRepositoryWriter(app, "http://127.0.0.1:1"); err == nil || client != nil {
			t.Errorf("%s: %v, %v; want a refusal", name, client, err)
		}
	}
}
