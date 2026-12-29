//go:build testhooks

package going_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const fieldPatch = "PATCH /api/v2/issues/{key}"
const fieldClaim = "/api/v2/issues/{key}/claim"
const fieldAskFollower = "/api/v2/asks/{id}/followers/{session_id}"

type fieldRegistryCase struct {
	tool, class, undo string
	routes            []string
	undoRoutes        [][]string
	relation          string
}

var fieldRegistryCases = []fieldRegistryCase{
	{"dispatch_issue", "create_plain", "close_created", []string{"POST /api/v2/issues"}, [][]string{{fieldPatch}}, "child_of"},
	{"dispatch_issue_update", "field", "write_back", []string{fieldPatch}, [][]string{{fieldPatch}}, "child_of"},
	{"dispatch_issue_blocker_add", "field", "write_back", []string{fieldPatch}, [][]string{{fieldPatch}}, "blocked_by"},
	{"dispatch_issue_blocker_remove", "field", "write_back", []string{fieldPatch}, [][]string{{fieldPatch}}, "blocked_by"},
	{"dispatch_claim", "claim", "reverse", []string{"DELETE " + fieldClaim, "PUT " + fieldClaim}, [][]string{{"PUT " + fieldClaim}, {"DELETE " + fieldClaim}}, ""},
	{"dispatch_follow", "link", "not_undone", []string{"PUT " + fieldAskFollower}, [][]string{nil}, "followed_by"},
	{"dispatch_unfollow", "link", "not_undone", []string{"DELETE " + fieldAskFollower}, [][]string{nil}, "followed_by"},
	{"dispatch_suggest", "document", "reject_suggestion", []string{"POST /api/v2/issues/{key}/comments", "POST /api/v2/artifacts/{id}/comments"}, [][]string{{"PUT /api/v2/comments/{id}/state"}, nil}, "anchored_to"},
	{"dispatch_doc_edit", "document", "not_undone", []string{"POST /api/v2/artifacts/{id}/edits"}, [][]string{nil}, "mentions"},
}

func TestEveryWriteToolNamesItsRoutes(t *testing.T) {
	t.Parallel()
	mounted := map[string]bool{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method != http.MethodGet && route.Read.Writes != routing.ReadWritesNothing {
			mounted[route.Method+" "+route.Pattern] = true
		}
	}
	for _, want := range fieldRegistryCases {
		t.Run(want.tool, func(t *testing.T) {
			tool, ok := goingtools.Lookup(want.tool)
			if !ok {
				t.Fatalf("field registry has no binding for %s", want.tool)
			}
			if len(tool.Routes) != len(want.routes) {
				t.Fatalf("%s has %d routes, want %v", want.tool, len(tool.Routes), want.routes)
			}
			for index, row := range tool.Routes {
				key := row.Method + " " + row.Pattern
				if key != want.routes[index] || !mounted[key] {
					t.Errorf("row %d names %s, want installed write %s", index, key, want.routes[index])
				}
				if want.relation != "" && !slices.Contains(row.Relations, want.relation) {
					t.Errorf("row %d has relations %v, want %q", index, row.Relations, want.relation)
				}
				undoRoutes := reflect.ValueOf(row).FieldByName("UndoRoutes")
				if !undoRoutes.IsValid() || !reflect.DeepEqual(undoRoutes.Interface(), want.undoRoutes[index]) {
					t.Errorf("row %d undo routes = %v, want %v", index, undoRoutes, want.undoRoutes[index])
				}
				for _, undo := range want.undoRoutes[index] {
					if !mounted[undo] {
						t.Errorf("undo uses an unmounted route %s", undo)
					}
				}
			}
			if want.tool == "dispatch_claim" && (tool.Routes[0].WhenArgument != "release" || tool.Routes[0].WhenValue != true || tool.Routes[1].WhenArgument != "") {
				t.Errorf("claim routes must prefer the guarded release and then the unguarded claim: %+v", tool.Routes)
			}
			for name, value := range map[string]string{"Class": want.class, "Undo": want.undo} {
				field := reflect.ValueOf(tool).FieldByName(name)
				if field.Kind() != reflect.String || field.String() != value {
					t.Errorf("%s metadata %s = %v, want %q", want.tool, name, field, value)
				}
			}
		})
	}
}

func TestTheAgentsCatalogueHoldsNoWriteTool(t *testing.T) {
	t.Parallel()
	reads := goingtools.Reads()
	if len(reads) == 0 {
		t.Fatal("read discovery enumerated nothing")
	}
	wantWrite := map[string]bool{}
	for _, item := range fieldRegistryCases {
		wantWrite[item.tool] = true
	}
	for _, tool := range reads {
		if wantWrite[tool.Spec.Name] {
			t.Errorf("agent read discovery exposes field write %s", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			if route.Method != http.MethodGet {
				t.Errorf("agent read discovery exposes %s %s", route.Method, route.Pattern)
			}
		}
	}
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unapproved field write reached a person route: %s %s", r.Method, r.URL)
		return nil, nil
	})
	for _, item := range fieldRegistryCases {
		tool, found := goingtools.Lookup(item.tool)
		if !found {
			continue
		}
		if _, err := candidateReadForTest(t.Context(), doer, item.tool, tool.Spec.Example); err == nil {
			t.Errorf("candidate reads accepted %s with its declared example", item.tool)
		}
	}
}
