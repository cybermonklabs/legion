package tooldecl_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

type document struct {
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components map[string]map[string]json.RawMessage `json:"components"`
}

type operation struct {
	Parameters  []json.RawMessage `json:"parameters"`
	RequestBody json.RawMessage   `json:"requestBody"`
}

type parameter struct {
	Ref  string `json:"$ref"`
	Name string `json:"name"`
	In   string `json:"in"`
}

type schema struct {
	Ref        string                     `json:"$ref"`
	Properties map[string]json.RawMessage `json:"properties"`
	AllOf      []json.RawMessage          `json:"allOf"`
	OneOf      []json.RawMessage          `json:"oneOf"`
	AnyOf      []json.RawMessage          `json:"anyOf"`
}

type requestBody struct {
	Ref     string `json:"$ref"`
	Content map[string]struct {
		Schema json.RawMessage `json:"schema"`
	} `json:"content"`
}

func renderedDocuments(t *testing.T) map[tools.Document]*document {
	t.Helper()
	files, err := app.RenderOpenAPI()
	if err != nil {
		t.Fatalf("render the OpenAPI documents of a server of this tree: %v", err)
	}
	paths := map[string]tools.Document{
		api.OpenAPIV2DocumentPath:       tools.Public,
		api.OpenAPIInternalDocumentPath: tools.Internal,
		api.OpenAPIDocumentPath:         tools.Unlisted,
	}
	docs := map[tools.Document]*document{}
	for _, file := range files {
		kind, ok := paths[file.Path]
		if !ok {
			continue
		}
		var doc document
		if err := json.Unmarshal(file.Bytes, &doc); err != nil {
			t.Fatalf("read the rendered document %s: %v", file.Path, err)
		}
		docs[kind] = &doc
	}
	for _, kind := range []tools.Document{tools.Public, tools.Internal, tools.Unlisted} {
		if docs[kind] == nil || len(docs[kind].Paths) == 0 {
			t.Fatalf("UNKNOWN: the server of this tree rendered no routes for the document %s", kind)
		}
	}
	return docs
}

func (d *document) resolve(raw json.RawMessage, ref string) (json.RawMessage, error) {
	for seen := 0; ref != ""; seen++ {
		if seen > 32 || !strings.HasPrefix(ref, "#/components/") {
			return nil, fmt.Errorf("the reference %q does not resolve", ref)
		}
		parts := strings.SplitN(strings.TrimPrefix(ref, "#/components/"), "/", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("the reference %q does not resolve", ref)
		}
		name := strings.NewReplacer("~1", "/", "~0", "~").Replace(parts[1])
		next, ok := d.Components[parts[0]][name]
		if !ok {
			return nil, fmt.Errorf("the reference %q names no component", ref)
		}
		raw = next
		var probe struct {
			Ref string `json:"$ref"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			return nil, err
		}
		ref = probe.Ref
	}
	return raw, nil
}

func (d *document) queryKeys(pathItem map[string]json.RawMessage, op operation) (map[string]bool, error) {
	var all []json.RawMessage
	if shared, ok := pathItem["parameters"]; ok {
		if err := json.Unmarshal(shared, &all); err != nil {
			return nil, err
		}
	}
	all = append(all, op.Parameters...)
	keys := map[string]bool{}
	for _, raw := range all {
		var p parameter
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Ref != "" {
			resolved, err := d.resolve(raw, p.Ref)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(resolved, &p); err != nil {
				return nil, err
			}
		}
		if p.In == "query" {
			keys[p.Name] = true
		}
	}
	return keys, nil
}

func (d *document) headers(pathItem map[string]json.RawMessage, op operation) (map[string]bool, error) {
	var all []json.RawMessage
	if shared, ok := pathItem["parameters"]; ok {
		if err := json.Unmarshal(shared, &all); err != nil {
			return nil, err
		}
	}
	all = append(all, op.Parameters...)
	names := map[string]bool{}
	for _, raw := range all {
		var p parameter
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p.Ref != "" {
			resolved, err := d.resolve(raw, p.Ref)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(resolved, &p); err != nil {
				return nil, err
			}
		}
		if p.In == "header" {
			names[strings.ToLower(p.Name)] = true
		}
	}
	return names, nil
}

func (d *document) members(raw json.RawMessage, into map[string]bool, depth int) error {
	if depth > 32 {
		return fmt.Errorf("the request body schema nests too deep")
	}
	var s schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s.Ref != "" {
		resolved, err := d.resolve(raw, s.Ref)
		if err != nil {
			return err
		}
		return d.members(resolved, into, depth+1)
	}
	for name := range s.Properties {
		into[name] = true
	}
	for _, part := range slices.Concat(s.AllOf, s.OneOf, s.AnyOf) {
		if err := d.members(part, into, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (d *document) bodyMembers(op operation) (map[string]bool, error) {
	members := map[string]bool{}
	if len(op.RequestBody) == 0 {
		return members, nil
	}
	raw := op.RequestBody
	var body requestBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if body.Ref != "" {
		resolved, err := d.resolve(raw, body.Ref)
		if err != nil {
			return nil, err
		}
		body = requestBody{}
		if err := json.Unmarshal(resolved, &body); err != nil {
			return nil, err
		}
	}
	for _, content := range body.Content {
		if err := d.members(content.Schema, members, 0); err != nil {
			return nil, err
		}
	}
	return members, nil
}

func checkRoutes(decls []tools.Declaration, docs map[tools.Document]*document) (int, []error) {
	if len(decls) == 0 {
		return 0, []error{fmt.Errorf("UNKNOWN: the catalogue holds zero declarations, so no step was checked")}
	}
	var errs []error
	var checked int
	for _, decl := range decls {
		for _, step := range decl.Steps {
			where := fmt.Sprintf("%s step %q: %s %s", decl.Tool, step.Name, step.Route.Method, step.Route.Path)
			doc := docs[step.Route.Document]
			if doc == nil {
				errs = append(errs, fmt.Errorf("%s: no document %q", where, step.Route.Document))
				continue
			}
			pathItem, ok := doc.Paths[step.Route.Path]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: the document %s lists no path %s", where, step.Route.Document, step.Route.Path))
				continue
			}
			rawOp, ok := pathItem[strings.ToLower(step.Route.Method)]
			if !ok || step.Route.Method != strings.ToUpper(step.Route.Method) {
				errs = append(errs, fmt.Errorf("%s: the document %s lists no method %s on %s", where, step.Route.Document, step.Route.Method, step.Route.Path))
				continue
			}
			var op operation
			if err := json.Unmarshal(rawOp, &op); err != nil {
				errs = append(errs, fmt.Errorf("%s: read the operation: %v", where, err))
				continue
			}
			keys, err := doc.queryKeys(pathItem, op)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: read the query parameters: %v", where, err))
				continue
			}
			for _, key := range step.Route.QueryKeys {
				if !keys[key] {
					errs = append(errs, fmt.Errorf("%s: the document %s declares no query key %q", where, step.Route.Document, key))
				}
			}
			members, err := doc.bodyMembers(op)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: read the request body: %v", where, err))
				continue
			}
			for _, member := range step.Route.BodyMembers {
				if !members[member] {
					errs = append(errs, fmt.Errorf("%s: the document %s declares no body member %q", where, step.Route.Document, member))
				}
			}
			headers, err := doc.headers(pathItem, op)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: read the headers: %v", where, err))
				continue
			}
			if step.Writes && step.Keyless == headers["idempotency-key"] {
				errs = append(errs, fmt.Errorf("%s: keyless is %t, and Idempotency-Key in the document %s is %t", where, step.Keyless, step.Route.Document, headers["idempotency-key"]))
			}
			checked++
		}
	}
	if checked == 0 && len(errs) == 0 {
		errs = append(errs, fmt.Errorf("UNKNOWN: the catalogue declares no step, so no route was checked"))
	}
	return checked, errs
}

func TestEachDeclaredStepIsARouteOfTheDocumentOfAServerOfThisTree(t *testing.T) {
	t.Parallel()
	decls := tools.All()
	checked, errs := checkRoutes(decls, renderedDocuments(t))
	for _, err := range errs {
		t.Error(err)
	}
	t.Logf("found %d steps of %d declarations in the documents of a server of this tree", checked, len(decls))
}

func firstStep(t *testing.T, decls []tools.Declaration, match func(tools.Step) bool) (int, int) {
	t.Helper()
	for i, decl := range decls {
		for j, step := range decl.Steps {
			if match(step) {
				return i, j
			}
		}
	}
	t.Fatal("UNKNOWN: no declared step fits the planted fault")
	return 0, 0
}

func TestTheRouteCheckNamesEachFaultPlantedInTheCatalogue(t *testing.T) {
	t.Parallel()
	docs := renderedDocuments(t)
	cases := []struct {
		name  string
		plant func(t *testing.T, decls []tools.Declaration) []tools.Declaration
		want  string
	}{
		{"zero declarations", func(*testing.T, []tools.Declaration) []tools.Declaration { return nil }, "zero declarations"},
		{"wrong method", func(t *testing.T, decls []tools.Declaration) []tools.Declaration {
			i, j := firstStep(t, decls, func(s tools.Step) bool { return s.Route.Method == "GET" })
			decls[i].Steps[j].Route.Method = "PURGE"
			return decls
		}, "no method PURGE"},
		{"wrong path", func(t *testing.T, decls []tools.Declaration) []tools.Declaration {
			i, j := firstStep(t, decls, func(tools.Step) bool { return true })
			decls[i].Steps[j].Route.Path += "/no-such-segment"
			return decls
		}, "no-such-segment"},
		{"wrong query key", func(t *testing.T, decls []tools.Declaration) []tools.Declaration {
			i, j := firstStep(t, decls, func(s tools.Step) bool { return len(s.Route.QueryKeys) > 0 })
			decls[i].Steps[j].Route.QueryKeys = append(decls[i].Steps[j].Route.QueryKeys, "no_such_key")
			return decls
		}, `query key "no_such_key"`},
		{"wrong body member", func(t *testing.T, decls []tools.Declaration) []tools.Declaration {
			i, j := firstStep(t, decls, func(s tools.Step) bool { return len(s.Route.BodyMembers) > 0 })
			decls[i].Steps[j].Route.BodyMembers = append(decls[i].Steps[j].Route.BodyMembers, "no_such_member")
			return decls
		}, `body member "no_such_member"`},
		{"keyless mark of a keyed write", func(t *testing.T, decls []tools.Declaration) []tools.Declaration {
			i, j := firstStep(t, decls, func(s tools.Step) bool { return s.Writes && !s.Keyless && s.Route.Document == tools.Public })
			decls[i].Steps[j].Keyless = true
			return decls
		}, "keyless is true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := checkRoutes(tc.plant(t, tools.All()), docs)
			var text []string
			for _, err := range errs {
				text = append(text, err.Error())
			}
			if joined := strings.Join(text, "\n"); !strings.Contains(joined, tc.want) {
				t.Fatalf("the route check missed the planted fault %q (want %q):\n%s", tc.name, tc.want, joined)
			}
		})
	}
}
