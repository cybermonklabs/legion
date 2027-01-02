//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type (
	shelfPlace struct {
		Row int `json:"row"`
	}
	shelfJar struct {
		Title string     `json:"title"`
		Place shelfPlace `json:"place"`
	}
	shelfLabel struct {
		Words string `json:"words"`
	}
	shelfStock struct {
		Jars   []shelfJar            `json:"jars"`
		Labels map[string]shelfLabel `json:"labels,omitempty"`
		Notes  freeNotes             `json:"notes,omitzero"`
	}
	stockShelfInput struct {
		Project string `path:"key"`
		Body    shelfStock
	}
	stockedShelf struct {
		Jars int `json:"jars"`
	}
	stockShelfOutput struct{ Body stockedShelf }
)

type freeNotes struct{ Count int }

func (notes *freeNotes) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	err := json.Unmarshal(data, &members)
	notes.Count = len(members)
	return err
}

func (freeNotes) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeObject, AdditionalProperties: true}
}

const shelfStockMaxBytes = 400

// TestAWriteThatHumaReadsIsReadStrictlyWhereItAsks sends a body to an operation whose body Huma
// reads: a member that the operation's type does not declare is named by its path, at each depth.
func TestAWriteThatHumaReadsIsReadStrictlyWhereItAsks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`); err != nil {
		t.Fatal(err)
	}
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[stockShelfInput, stockShelfOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/scratch-shelves", Description: "Stock a shelf of a project.", DefaultStatus: http.StatusCreated},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2,
			BodyLimit: routing.BodyLimit{Bytes: shelfStockMaxBytes, Code: apicode.RequestTooLarge, Message: "the stock of a shelf is too large"},
		},
	})
	runs := 0
	server := apptest.New(t, apptest.WithDatabase(database), apptest.WithModule(apptest.Serving("scratch",
		routing.Bind(operation, func(_ context.Context, in *stockShelfInput) (*stockShelfOutput, error) {
			runs++
			return &stockShelfOutput{Body: stockedShelf{Jars: len(in.Body.Jars)}}, nil
		}, scratchHooks))))
	send := func(t *testing.T, body, key string, strictly bool) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2/projects/ACME/scratch-shelves", strings.NewReader(body))
		request.Header.Set(identity.UserHeader, "alice")
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		if strictly {
			request.Header.Set("Prefer", routing.StrictReadingPreference)
		}
		runs = 0
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	refusalIn := func(t *testing.T, response *httptest.ResponseRecorder) routing.UndeclaredMembersBody {
		t.Helper()
		var refused routing.UndeclaredMembersBody
		if err := json.Unmarshal(response.Body.Bytes(), &refused); err != nil {
			t.Fatalf("answered %d %s: %v", response.Code, response.Body, err)
		}
		if media := response.Header().Get("Content-Type"); media != "application/problem+json" {
			t.Errorf("the refusal is %q, want application/problem+json", media)
		}
		return refused
	}
	saysStrictly := func(response *httptest.ResponseRecorder) bool {
		return slices.Contains(response.Header().Values("Preference-Applied"), routing.StrictReadingPreference)
	}
	const fits = `{"jars":[{"title":"plum","place":{"row":2}}],"labels":{"front":{"words":"jam"}},"notes":{"of":"today"}}`

	for _, test := range []struct{ name, body, want string }{
		{"beside the members", `{"jars":[],"colour":"red"}`, "colour"},
		{"in an item of a list", `{"jars":[{"title":"plum"},{"title":"fig","titel":"pear"}]}`, "jars[1].titel"},
		{"in an object of an item", `{"jars":[{"title":"plum","place":{"row":2,"rwo":3}}]}`, "jars[0].place.rwo"},
		{"whose case is another", `{"jars":[{"title":"plum","Place":{"row":2}}]}`, "jars[0].Place"},
		{"in a value of a map", `{"jars":[],"labels":{"front":{"words":"jam","wrods":"jelly"}}}`, "labels.front.wrods"},
	} {
		t.Run("a member "+test.name, func(t *testing.T) {
			response := send(t, test.body, "", true)
			if refused := refusalIn(t, response); response.Code != http.StatusBadRequest || refused.Code != apicode.InvalidInput.Name() || !slices.Equal(refused.Undeclared, []string{test.want}) {
				t.Errorf("answered %d %s, want 400 INVALID_INPUT that names %q alone", response.Code, response.Body, test.want)
			}
			if runs != 0 || !saysStrictly(response) {
				t.Errorf("the handler ran %d times and the answer says %q, want no run and %q", runs, response.Header().Values("Preference-Applied"), routing.StrictReadingPreference)
			}
			if response := send(t, test.body, "", false); response.Code != http.StatusCreated || runs != 1 || saysStrictly(response) {
				t.Errorf("without the word: answered %d %s after %d runs of the handler, want 201 after one, and no word of a strict reading", response.Code, response.Body, runs)
			}
		})
	}

	t.Run("a body that fits", func(t *testing.T) {
		if response := send(t, fits, "", true); response.Code != http.StatusCreated || runs != 1 || !saysStrictly(response) {
			t.Errorf("answered %d %s after %d runs of the handler, want 201 after one, which says that it was read strictly", response.Code, response.Body, runs)
		}
	})

	t.Run("the key after a refusal", func(t *testing.T) {
		const key = "a-shelf-stocked-once"
		if response := send(t, strings.Replace(fits, "labels", "lables", 1), key, true); response.Code != http.StatusBadRequest {
			t.Fatalf("answered %d %s, want 400", response.Code, response.Body)
		}
		if response := send(t, fits, key, true); response.Code != http.StatusCreated || runs != 1 {
			t.Errorf("the corrected body under the same key answered %d %s after %d runs of the handler, want 201 after one", response.Code, response.Body, runs)
		}
	})

	for name, body := range map[string]string{
		"a body that ends early":   `{"colour":"red"`,
		"a member of a wrong type": `{"jars":"none","colour":"red"}`,
		"a body that is too large": `{"jars":[],"colour":"` + strings.Repeat("r", shelfStockMaxBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			without, with := send(t, body, "", false), send(t, body, "", true)
			if without.Code < http.StatusBadRequest || with.Code != without.Code || with.Body.String() != without.Body.String() || saysStrictly(with) || runs != 0 {
				t.Errorf("answered %d %s with the word and %d %s without it, want one refusal, which says nothing of a strict reading", with.Code, with.Body, without.Code, without.Body)
			}
		})
	}
}
