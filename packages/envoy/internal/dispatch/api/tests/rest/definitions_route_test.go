//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
)

// GET /definitions answers the newest definitions of the caller's own and how many they have in
// all, and under limit=0 that count alone. Another person's between them, and one whose document was
// deleted, take no place under limit and are not counted.
func TestTheListOfDefinitionsHoldsTheCallersNewest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	newest := time.Now().UTC().Truncate(time.Hour)
	first := rig.DefinedAt("alice", newest)
	rig.DefinedAt("bob", newest.Add(-time.Minute))
	pair := []testserver.DefinitionRow{rig.DefinedAt("alice", newest.Add(-2*time.Minute)), rig.DefinedAt("alice", newest.Add(-2*time.Minute))}
	slices.SortFunc(pair, func(a, b testserver.DefinitionRow) int { return strings.Compare(b.ID, a.ID) })
	rig.DefinedAt("alice", newest.Add(-3*time.Minute))
	list := func(query string, total int, want ...testserver.DefinitionRow) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions"+query, nil, "alice")
		if response.Code != http.StatusOK || len(response.Header().Values("Link")) != 0 {
			t.Fatalf("GET /definitions%s: %d %s, Link %q", query, response.Code, response.Body, response.Header().Values("Link"))
		}
		var answer struct {
			Items []graphkit.DefinitionReadForTest `json:"items"`
			Total int                              `json:"total"`
		}
		decoder := json.NewDecoder(response.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&answer); err != nil {
			t.Fatalf("GET /definitions%s answers more than items and total: %v", query, err)
		}
		got, ids := []string{}, []string{}
		for _, read := range answer.Items {
			got = append(got, read.ID)
		}
		for _, row := range want {
			ids = append(ids, row.ID)
		}
		if answer.Items == nil || !slices.Equal(got, ids) || answer.Total != total {
			t.Errorf("GET /definitions%s = %v of %d, want %v of %d", query, got, answer.Total, ids, total)
		}
	}
	list("?limit=2", 4, first, pair[0])
	rig.TakeOffTheList(first)
	list("?limit=2", 3, pair...)
	list("?limit=0", 3)
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions", nil, "carol"); strings.TrimSpace(response.Body.String()) != `{"items":[],"total":0}` {
		t.Errorf("GET /definitions of a person who asked for none: %d %s, want an empty list and 0", response.Code, response.Body)
	}
}

func TestTheListOfDefinitionsRefusesALimitOutsideItsBounds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	for _, row := range []struct{ query, code, text string }{
		{"limit=-1", "INVALID_LIMIT", "from 0 to 200"},
		{"limit=201", "INVALID_LIMIT", "from 0 to 200"},
		{"offset=1", "QUERY_KEY_UNKNOWN", "offset"},
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions?"+row.query, nil, "alice")
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != row.code || !strings.Contains(text, row.text) {
			t.Errorf("GET /definitions?%s: %d %s %q, want 400 %s saying %q", row.query, response.Code, code, text, row.code, row.text)
		}
	}
}

// A definition is its asker's alone at the one address: another person's read and stream of it
// answer as those of a definition that does not exist.
func TestAnotherPersonsReadAndStreamOfADefinitionFindNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	held := rig.DefinedAt("alice", time.Now())
	for _, accept := range []string{"application/json", apitest.EventStream} {
		read := func(id string) (int, string) {
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, apitest.Accepting(accept, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/definitions/"+id, nil, "bob")))
			code, _ := testserver.RefusalOf(t, response)
			return response.Code, code
		}
		for _, id := range []string{held.ID, "00000000-0000-4000-8000-000000000001", "no-uuid"} {
			if status, code := read(id); status != http.StatusNotFound || code != "DEFINITION_NOT_FOUND" {
				t.Errorf("bob's GET of definition %s accepting %s: %d %s, want 404 DEFINITION_NOT_FOUND", id, accept, status, code)
			}
		}
	}
}

func TestTheReadOfADefinitionStreamsWhenItsAcceptNamesAStream(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	held := rig.DefinedAt("alice", time.Now())
	apitest.RequireStreamWhenNamed(t, rig.Handler, "/api/v2/definitions/"+held.ID, "alice")
}

func TestTheReplacedStreamOfADefinitionStillAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	held := rig.DefinedAt("alice", time.Now())
	stream := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/definitions/"+held.ID+"/stream", nil, "alice")
	if frames := apitest.StreamFrames(stream.Body.String()); stream.Code != http.StatusOK || !slices.Equal(frames, []string{"end {}"}) {
		t.Errorf("the stream at its replaced address: %d %q, want one end frame", stream.Code, frames)
	}
}
