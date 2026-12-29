package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestVerifiedSignInNamesReachThePeopleDirectory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rig := newDomainSignInRig(t)
	options := rig.options
	options.Store = database
	options.People = peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	options.AgentTokens = sharedAgentTokens(t, "agent-token")
	ctx, err := BuildAppContext(withDocuments(t, options))
	if err != nil {
		t.Fatal(err)
	}
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)

	for _, person := range []struct{ email, name, subject string }{
		{"sam.one@example.com", "Sam One", "subject-one"},
		{"sam.two@example.com", "Sam Two", "subject-two"},
	} {
		claims := googleClaims(person.subject)
		claims["email"], claims["name"] = person.email, person.name
		rig.issuer.SignInAs(claims)
		location, cookie := rig.startOn(t, handler, ctx.SigningKey, "http://dispatch.test/auth/start")
		code, state := rig.issuer.Authorize(t, location.String())
		response := callbackOn(handler, code, state, cookie)
		if response.Code != http.StatusFound {
			t.Fatalf("sign-in %s: %d %s", person.email, response.Code, response.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/people", nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("directory: %d %s", response.Code, response.Body.String())
	}
	var people []struct {
		Name  *string `json:"name"`
		Email string  `json:"email"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &people); err != nil {
		t.Fatal(err)
	}
	if len(people) != 2 || people[0].Email != "sam.one@example.com" || people[0].Name == nil || *people[0].Name != "Sam One" || people[1].Email != "sam.two@example.com" || people[1].Name == nil || *people[1].Name != "Sam Two" {
		t.Fatalf("directory = %#v", people)
	}
}
