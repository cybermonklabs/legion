//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type personAnswerStandingFunc func(context.Context, string) (identity.Standing, error)

func (f personAnswerStandingFunc) Standing(ctx context.Context, email string) (identity.Standing, error) {
	return f(ctx, email)
}

func TestThePersonAnswerCarriesTheTimeOfEachRead(t *testing.T) {
	t.Parallel()
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset")
	}
	const (
		ada        = "ada@example.com"
		unreadable = "carol@example.com"
	)
	type answer struct {
		MemberKind     string
		MemberKindAsOf time.Time
		AsOf           time.Time
	}
	issuer := apitest.NewServiceTokenIssuer(t)
	token := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			var read func(string) map[string]json.RawMessage
			var demote func()
			var readStandingTime func(context.Context) time.Time
			var secondRaw map[string]json.RawMessage
			firstRead := true
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				IdentityTestOptions: testserver.IdentityTestOptions{Oidc: issuer.Verifier(t)},
				ProjectsTestOptions: testserver.ProjectsTestOptions{AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}},
				Standing: personAnswerStandingFunc(func(ctx context.Context, email string) (identity.Standing, error) {
					if email == unreadable {
						return identity.Standing{}, errors.New("standing unavailable")
					}
					if firstRead {
						firstRead = false
						demote()
						secondRaw = read(ada)
					}
					return identity.Standing{AsOf: readStandingTime(ctx)}, nil
				}),
			})
			seedHeldAnswerMember(t, database, ada, "full")
			seedHeldAnswerMember(t, database, unreadable, "restricted")
			demote = func() { seedHeldAnswerMember(t, database, ada, "restricted") }
			readStandingTime = func(ctx context.Context) time.Time {
				var at time.Time
				if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&at); err != nil {
					t.Fatalf("read standing time: %v", err)
				}
				return at
			}
			read = func(email string) map[string]json.RawMessage {
				t.Helper()
				response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/"+version+"/access/person?person="+email, nil, token)
				if response.Code != http.StatusOK {
					t.Fatalf("person answer for %s: got %d %s, want 200", email, response.Code, response.Body.String())
				}
				return apitest.DecodeBody[map[string]json.RawMessage](t, response)
			}
			check := func(raw map[string]json.RawMessage, wantKind string) answer {
				t.Helper()
				var got answer
				if err := json.Unmarshal(raw["member_kind"], &got.MemberKind); err != nil || got.MemberKind != wantKind {
					t.Fatalf("member_kind = %s (%v), want %q", raw["member_kind"], err, wantKind)
				}
				if err := json.Unmarshal(raw["member_kind_as_of"], &got.MemberKindAsOf); err != nil || got.MemberKindAsOf.IsZero() {
					t.Errorf("%s answer member_kind_as_of = %q (%v), want a nonzero database time", wantKind, raw["member_kind_as_of"], err)
				}
				if at, ok := raw["as_of"]; ok {
					if err := json.Unmarshal(at, &got.AsOf); err != nil || got.AsOf.IsZero() {
						t.Errorf("%s answer as_of = %s (%v), want a nonzero database time", wantKind, at, err)
					}
				}
				return got
			}

			withoutStanding := read(unreadable)
			check(withoutStanding, "restricted")
			for _, field := range []string{"held", "as_of"} {
				if value, ok := withoutStanding[field]; ok {
					t.Errorf("failed standing read: %s = %s, want absent", field, value)
				}
			}

			first := check(read(ada), "full")
			second := check(secondRaw, "restricted")
			if !first.MemberKindAsOf.Before(second.MemberKindAsOf) {
				t.Errorf("member_kind_as_of: first (full) %v must precede second (restricted) %v", first.MemberKindAsOf, second.MemberKindAsOf)
			}
			if second.AsOf.IsZero() || !first.AsOf.After(second.AsOf) {
				t.Errorf("as_of: first (full) %v must follow second (restricted) %v", first.AsOf, second.AsOf)
			}
		})
	}
}
