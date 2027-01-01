//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestThePersonAnswerCarriesHeld(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	const (
		ada        = "ada@example.com"
		bob        = "bob@example.com"
		unreadable = "carol@example.com"
	)
	adaRead := time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC)
	bobRead := adaRead.Add(time.Minute)
	issuer := apitest.NewServiceTokenIssuer(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		IdentityTestOptions: testserver.IdentityTestOptions{Oidc: issuer.Verifier(t)},
		ProjectsTestOptions: testserver.ProjectsTestOptions{AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}},
		Standing: testserver.HoldStandingAnswers{
			ada: {Held: true, AsOf: adaRead},
			bob: {AsOf: bobRead},
		},
	})
	for _, person := range []string{ada, bob, unreadable} {
		seedHeldAnswerMember(t, database, person, "full")
	}
	account := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			person string
			held   string
			asOf   string
		}{
			{ada, "true", `"2025-01-02T03:04:05Z"`},
			{bob, "false", `"2025-01-02T03:05:05Z"`},
			{unreadable, "", ""},
		} {
			t.Run(version+"/"+row.person, func(t *testing.T) {
				response := apitest.AgentRequest(t, handler, http.MethodGet, version+"/access/person?person="+row.person, nil, account)
				if response.Code != http.StatusOK {
					t.Fatalf("person answer: got %d %s, want 200", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
				for key, want := range map[string]string{
					"person": strconv.Quote(row.person), "member_kind": `"full"`,
					"held": row.held, "as_of": row.asOf, "not_held_until": "",
				} {
					if got := string(answer[key]); got != want {
						t.Errorf("%s's %s = %q, want %q (empty means absent)", row.person, key, got, want)
					}
				}
			})
		}
	}
}

func seedHeldAnswerMember(t testing.TB, database *store.Store, email, kind string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, email, kind); err != nil {
		t.Fatalf("seed member %s: %v", email, err)
	}
}
