package corecmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type routeOperation struct {
	Parameters []struct {
		In   string `json:"in"`
		Name string `json:"name"`
	} `json:"parameters"`
}

type routeDocument struct {
	Paths map[string]map[string]routeOperation `json:"paths"`
}

func (d routeDocument) check(route tools.Route) error {
	op, ok := d.Paths[route.Path][strings.ToLower(route.Method)]
	if !ok {
		return fmt.Errorf("server lacks %s %s", route.Method, route.Path)
	}
	for _, key := range route.QueryKeys {
		found := false
		for _, p := range op.Parameters {
			if p.In == "query" && p.Name == key {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s %s has no query key %s", route.Method, route.Path, key)
		}
	}
	return nil
}

func TestReadLeafDeclaredRoutes(t *testing.T) {
	files, err := api.RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	docs := make(map[int]routeDocument)
	for _, file := range files {
		if file.Version != 1 && file.Version != 2 {
			continue
		}
		var doc routeDocument
		if err := json.Unmarshal(file.Bytes, &doc); err != nil {
			t.Fatal(err)
		}
		docs[file.Version] = doc
	}
	for _, declaration := range []tools.Declaration{readToolDeclaration(), searchToolDeclaration(), relatedToolDeclaration()} {
		if len(declaration.Steps) == 0 {
			t.Errorf("%s declares no requests", declaration.Tool)
		}
		for _, step := range declaration.Steps {
			version := 2
			if strings.HasPrefix(step.Route.Path, "/api/v1/") {
				version = 1
			}
			if err := docs[version].check(step.Route); err != nil {
				t.Errorf("%s %s: %v", declaration.Tool, step.Name, err)
			}
		}
	}
	steps := searchToolDeclaration().Steps
	index := slices.IndexFunc(steps, func(step tools.Step) bool { return step.Name == "search-result" })
	if index == -1 {
		t.Fatal("search-result step missing")
	}
	for _, tc := range []struct {
		name   string
		change func(*tools.Route)
	}{
		{"wrong method", func(r *tools.Route) { r.Method = http.MethodDelete }},
		{"wrong path", func(r *tools.Route) { r.Path += "/wrong" }},
		{"wrong query key", func(r *tools.Route) { r.QueryKeys = append(slices.Clone(r.QueryKeys), "wrong") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := steps[index].Route
			tc.change(&route)
			if err := docs[2].check(route); err == nil {
				t.Fatalf("accepted a route with %s: %+v", tc.name, route)
			}
		})
	}
}

func readToolDeclaration() tools.Declaration    { return tools.Declaration{Tool: "dispatch_read"} }
func searchToolDeclaration() tools.Declaration  { return tools.Declaration{Tool: "dispatch_search"} }
func relatedToolDeclaration() tools.Declaration { return tools.Declaration{Tool: "dispatch_related"} }
