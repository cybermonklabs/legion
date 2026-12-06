package routes

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// notDispatchWrites names each write the server mounts that changes no Dispatch state, with why:
// it opens no transaction, so no conflict can start a second attempt of it.
var notDispatchWrites = map[string]string{
	"POST " + rumForwardPath: "the browser posts RUM batches to a fixed intake; it changes no Dispatch state",
}

func TestEveryWriteMountRunsAsAttempts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if err := store.NewPgPeopleStore(database.Pool, testSigningKey, nil).SignIn(t.Context(), "alice@d.example", "refresh-token"); err != nil {
		t.Fatal(err)
	}
	people := newMemoryPeople()
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey, People: people, Identity: identity.HeaderIdentity{People: people},
		Store: database, Lifetime: t.Context(), TestHooksEnabled: true,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var numbers []int
	ctx.apiDeps.BeforeWriteAttemptForTest = func(r *http.Request, number int) error {
		if r.Header.Get("X-Test-Write-Attempt") == "" {
			return nil
		}
		numbers = append(numbers, number)
		if number == 1 {
			return storetest.SerializationFailure(r.Context(), database.Pool)
		}
		return errors.New("stop before running this route's handler")
	}
	mux := &recordingMux{}
	_, background := mount(ctx, mux)
	cleanupRouterBackground(t, background)
	send := func(method, path, body string, probe bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://dispatch.test"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Dispatch-User", "alice@d.example")
		if probe {
			r.Header.Set("X-Test-Write-Attempt", "1")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := send(http.MethodPost, "/api/v1/projects", `{"key":"ATT","title":"Attempts","name":"Attempts"}`, false); w.Code != 201 {
		t.Fatalf("seed project: %d %s", w.Code, w.Body.String())
	}
	if w := send(http.MethodPost, "/api/v1/issues", `{"project":"ATT","title":"Issue for the mounted route walk"}`, false); w.Code != 201 {
		t.Fatalf("seed issue: %d %s", w.Code, w.Body.String())
	}
	wildcard := regexp.MustCompile(`\{[^{}]+\}`)
	methods := []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete}
	checked := 0
	for _, mount := range mux.patterns {
		method, pattern, named := strings.Cut(mount, " ")
		if !named {
			if mount == githubapi.Prefix {
				for _, method := range methods {
					checked++
					numbers = nil
					w := send(method, mount+"repos/o/r", "", true)
					if !slices.Equal(numbers, []int{1, 2}) {
						t.Errorf("%s %s had attempts %v: %d %s", method, mount, numbers, w.Code, w.Body.String())
					}
				}
			}
			continue
		}
		if !slices.Contains(methods, method) || strings.HasPrefix(pattern, "/_test/") || notDispatchWrites[mount] != "" {
			continue
		}
		checked++
		path := wildcard.ReplaceAllStringFunc(pattern, func(field string) string {
			switch field {
			case "{key}":
				if strings.Contains(pattern, "/projects/") {
					return "ATT"
				}
				return "ATT-1"
			case "{kind}":
				return "issue"
			case "{attempt}", "{number}":
				return "1"
			default:
				return "8b332353-4d8b-4e13-8477-3fb8433ccc88"
			}
		})
		state := "open"
		switch pattern {
		case "/api/v2/asks/{id}/state":
			state = "resolved"
		case "/api/v2/credential-requests/{id}/state":
			state = "dismissed"
		case "/api/v2/issues/{key}/decisions/{block_id}/state":
			state = "kept"
		case "/api/v2/messages/{id}/deliveries/{attempt}/state":
			state = "accepted"
		case "/api/v2/results/{id}/state":
			state = "retracted"
		}
		numbers = nil
		w := send(method, path, fmt.Sprintf(`{"state":%q}`, state), true)
		if !slices.Equal(numbers, []int{1, 2}) {
			t.Errorf("%s had attempts %v: %d %s", mount, numbers, w.Code, w.Body.String())
		}
	}
	if checked < 5 {
		t.Fatalf("walk checked only %d writes", checked)
	}
}
