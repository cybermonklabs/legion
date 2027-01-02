package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

func serverWorkloadRoutes(method string) []dispatchapi.MountedRoute {
	var out []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if isWorkload(route) && route.Method == method {
			out = append(out, route)
		}
	}
	return out
}

func serverWrites() []dispatchapi.MountedRoute {
	var out []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if isWorkload(route) && route.Method != "" && route.Method != http.MethodGet {
			out = append(out, route)
		}
	}
	return out
}

type openAPIDocument struct {
	location string
	document map[string]any
	compiler *jsonschema.Compiler
}

var serverOpenAPI = sync.OnceValues(func() ([]*openAPIDocument, error) {
	files, err := dispatchapi.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	var out []*openAPIDocument
	for _, file := range files {
		read, err := jsonschema.UnmarshalJSON(bytes.NewReader(file.Bytes))
		if err != nil {
			return nil, fmt.Errorf("read the /api/v%d document: %w", file.Version, err)
		}
		document, ok := read.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the /api/v%d document is no JSON object", file.Version)
		}
		location := fmt.Sprintf("file:///dispatch-openapi-v%d.json", file.Version)
		compiler := jsonschema.NewCompiler()
		compiler.DefaultDraft(jsonschema.Draft2020)
		if err := compiler.AddResource(location, document); err != nil {
			return nil, fmt.Errorf("load the /api/v%d document: %w", file.Version, err)
		}
		out = append(out, &openAPIDocument{location: location, document: document, compiler: compiler})
	}
	return out, nil
})

func openAPIOperation(t *testing.T, method, pattern string) (map[string]any, *openAPIDocument) {
	t.Helper()
	docs, err := serverOpenAPI()
	if err != nil {
		t.Fatalf("render the server's OpenAPI documents: %v", err)
	}
	for _, doc := range docs {
		paths, _ := doc.document["paths"].(map[string]any)
		item, _ := paths[pattern].(map[string]any)
		if op, ok := item[strings.ToLower(method)].(map[string]any); ok {
			return op, doc
		}
	}
	return nil, nil
}

func (doc *openAPIDocument) resolved(node map[string]any) map[string]any {
	for range 8 {
		ref, ok := node["$ref"].(string)
		if !ok {
			return node
		}
		next := any(doc.document)
		for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
			object, _ := next.(map[string]any)
			next = object[token]
		}
		node, _ = next.(map[string]any)
	}
	return node
}

func declaredQuery(t *testing.T, method, pattern string) map[string]bool {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	out := map[string]bool{}
	if op == nil {
		return out
	}
	params, _ := op["parameters"].([]any)
	for _, raw := range params {
		param, _ := raw.(map[string]any)
		param = doc.resolved(param)
		name, _ := param["name"].(string)
		if param["in"] != "query" || name == "session" {
			continue
		}
		required, _ := param["required"].(bool)
		out[name] = required
	}
	return out
}

func multipartFields(t *testing.T, method, pattern string) []string {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	if op == nil {
		return nil
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := doc.resolved(body)["content"].(map[string]any)
	media, ok := content["multipart/form-data"].(map[string]any)
	if !ok {
		return nil
	}
	node, _ := media["schema"].(map[string]any)
	properties, _ := doc.resolved(node)["properties"].(map[string]any)
	return sortedKeys(properties)
}

func requestBody(t *testing.T, method, pattern string) (*jsonschema.Schema, []string) {
	t.Helper()
	op, doc := openAPIOperation(t, method, pattern)
	if op == nil {
		return nil, nil
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := doc.resolved(body)["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	node, ok := media["schema"].(map[string]any)
	if !ok {
		return nil, nil
	}
	var pointer strings.Builder
	for _, token := range []string{"paths", pattern, strings.ToLower(method), "requestBody", "content", "application/json", "schema"} {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	schema, err := doc.compiler.Compile(doc.location + "#" + pointer.String())
	if err != nil {
		t.Fatalf("compile the body schema of %s %s: %v", method, pattern, err)
	}
	properties, _ := doc.resolved(node)["properties"].(map[string]any)
	return schema, sortedKeys(properties)
}

// Every read the server mounts whose declared query holds a field the server reads as no page,
// order or cut of the read (serverQueryModifiers) is classed in mixReadQueries, its Subject names
// each field the server requires, and a replay of every such read either leaves it out by name or
// sends it with only fields it declares, naming what it reads where its query names that. The
// fields come from the server's own route rows (the OpenAPI documents it renders), and the page,
// order and cut keys from its decoder's types, so a read the server adds, or a field it adds to
// one, fails here by name until it is classed. A row for a read that the server does not mount
// stays only where mixAddresses moves that read to a route the server declares.
func TestEveryReadOfTheServerSendsTheQueryItDeclares(t *testing.T) {
	t.Parallel()
	modifiers := serverQueryModifiers(t)
	t.Logf("the server's page, order and cut keys: %v", modifiers)
	var reads []dispatchapi.MountedRoute
	declared := map[string]map[string]bool{}
	for _, route := range serverWorkloadRoutes(http.MethodGet) {
		mount := route.Method + " " + route.Pattern
		fields := declaredQuery(t, route.Method, route.Pattern)
		declared[mount] = fields
		q, classed := mixReadQueries[mount]
		var named []string
		for _, field := range sortedKeys(fields) {
			if _, modifies := modifiers[field]; !modifies {
				named = append(named, field)
			}
		}
		if len(named) > 0 && !classed {
			t.Errorf("%s declares the query fields %v, and mixReadQueries does not class it", mount, named)
		}
		for _, field := range sortedKeys(fields) {
			if fields[field] && !slices.Contains(q.Subject, field) {
				t.Errorf("%s requires the query field %s, which its Subject in mixReadQueries does not name", mount, field)
			}
		}
		for _, field := range q.Subject {
			if _, ok := fields[field]; !ok {
				t.Errorf("mixReadQueries names %s's field %s as what it reads, and the route declares no such field", mount, field)
			}
		}
		if family := classifyRoute(route.Method, route.Pattern).Family; family != familyWebsockets {
			reads = append(reads, route)
		}
	}
	declarations, mounts := serverDeclarations(t), declaredMounts()
	for mount := range mixReadQueries {
		if _, ok := declared[mount]; !ok && !movedTo(declarations, mount, func(to string) bool { return mounts[mountPattern(mountOf(to))] }) {
			t.Errorf("mixReadQueries holds %s, which is no workload read the server mounts, and mixAddresses moves it to no route of the server", mount)
		}
	}
	if len(reads) < 200 {
		t.Fatalf("UNKNOWN: the server mounts %d workload reads", len(reads))
	}

	mix := serverRoutesMix(reads, mixRefuseAbove)
	mix.Sessions.Day.AnswersPollsPerSecond = mixRefuseAbove / mixDay.Seconds()
	s := planServerMix(t, mix)
	sent := map[string]int{}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(11, 13))
	for range 40 * len(s.entries) {
		req, _ := d.draw(r)
		e := req.entry
		mount := e.Method + " " + e.Route
		sent[mount]++
		_, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatalf("%s sent a query that does not parse, %q: %v", mount, rawQuery, err)
		}
		for field, values := range query {
			if _, ok := declared[mount][field]; !ok {
				t.Errorf("%s sent the query field %s, which it does not declare: %s", mount, field, req.path)
			}
			for _, value := range values {
				if strings.ContainsAny(value, "{}") {
					t.Errorf("%s sent a draw unfilled: %s", mount, req.path)
				}
			}
		}
		if subject := mixReadQueries[mount].Subject; len(subject) > 0 && !slices.ContainsFunc(subject, func(field string) bool { return query.Get(field) != "" }) {
			t.Errorf("%s went out with none of %v, which name what it reads: %s", mount, subject, req.path)
		}
	}
	for _, route := range reads {
		name := mixEntryName(route.Method, route.Pattern, "")
		if sent[route.Method+" "+route.Pattern] == 0 && leftOutWhy(s, name) == "" {
			t.Errorf("the replay neither sent %s nor left it out by name", name)
		}
	}
}

// Every id hole ({id}, {room}, {block_id}) of a workload route the server mounts names a row in
// mixUUIDTables, by the segment before it: a table the copy rules name, or a reason the copy holds
// no such row. Where a route of the server states the kind its {id} is, the table is that kind's,
// and where an item row of /api/v2 ends in the hole, its Resource is the segment. Every other id
// hole of a route the replay sends names a table the route's own statements name when a server
// at the head serves it (checkIDHoleReads), and held takes an id as one of its replicas exactly
// where the copy remaps it (checkHeldIsTheCopysRemap).
func TestEveryIDHoleOfTheServerNamesATable(t *testing.T) {
	t.Parallel()
	kindTables := map[string]string{"artifact": "artifacts", "ask": "asks", "comment": "comments", "message": "messages"}
	declarations := serverDeclarations(t)
	var buf bytes.Buffer
	if err := app.WriteRouteIndex(&buf, 2); err != nil {
		t.Fatal(err)
	}
	var index struct {
		Items []struct{ Method, Path, Resource, Kind, Key string } `json:"items"`
	}
	if err := json.Unmarshal(buf.Bytes(), &index); err != nil {
		t.Fatal(err)
	}
	resources := map[string]string{}
	for _, item := range index.Items {
		if item.Kind == "item" && item.Key != "" && strings.HasSuffix(item.Path, "/"+item.Key) {
			resources[strings.TrimPrefix(item.Path, "/api/v2")] = item.Resource
		}
	}
	holes := 0
	var reads []idHoleRead
	for _, route := range dispatchapi.DeclaredRoutes() {
		if !isWorkload(route) {
			continue
		}
		name := mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})
		segments := strings.Split(strings.TrimPrefix(route.Pattern, "/"), "/")
		for i, segment := range segments {
			hole := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
			if hole != "id" && hole != "room" && hole != "block_id" || i == 0 {
				continue
			}
			holes++
			prev := segments[i-1]
			table, classed := mixUUIDTables[prev]
			switch {
			case !classed:
				t.Errorf("%s's {%s} follows %q, which mixUUIDTables names no table for", name, hole, prev)
				continue
			case table.Table == "" && table.Why == "":
				t.Errorf("mixUUIDTables[%q] names neither a table nor why the copy holds no such row (%s)", prev, name)
			case table.Table != "":
				if _, ruled := copyRules[table.Table]; !ruled {
					t.Errorf("mixUUIDTables[%q] names %s, which no copy rule names (%s)", prev, table.Table, name)
				}
			}
			kindTable, stated := kindTables[declarations[name].idKind]
			if hole == "id" && stated && table.Table != kindTable {
				t.Errorf("%s states its {id} is an %s, which is a row of %s, and mixUUIDTables[%q] names %q", name, declarations[name].idKind, kindTable, prev, table.Table)
			}
			correlated := mixCorrelationOf(route.Pattern, mixReadQueries[name]).fills(hole)
			if table.Table != "" && hole != "room" && (hole != "id" || !stated) && !correlated {
				if s := planServerMix(t, serverRoutesMix([]dispatchapi.MountedRoute{route}, 1)); s.entry(name) != nil {
					reads = append(reads, idHoleRead{route: route, hole: hole, table: table, kindTable: kindTable})
				}
			}
			prefix := "/" + strings.Join(segments[:i+1], "/")
			_, rest, _ := strings.Cut(strings.TrimPrefix(prefix, "/api/"), "/")
			if resource, ok := resources["/"+rest]; ok && strings.HasPrefix(prefix, "/api/") && resource != prev && !strings.HasPrefix(prev, "{") {
				t.Errorf("%s's {%s} names an item of %s by the server's route rows, and mixUUIDTables keys it by %q", name, hole, resource, prev)
			}
		}
	}
	if holes < 100 {
		t.Fatalf("UNKNOWN: the server's workload routes hold %d id holes", holes)
	}
	for segment, table := range mixUUIDTables {
		if table.Table != "" && table.Why != "" {
			t.Errorf("mixUUIDTables[%q] names %s and also why the copy holds no row", segment, table.Table)
		}
	}
	if len(reads) == 0 {
		t.Fatal("UNKNOWN: the replay sends no route of an id hole the server states no kind of")
	}
	checkIDHoleReads(t, reads)
	checkHeldIsTheCopysRemap(t)
}

// Every socket route the server mounts is in the websockets family, the one family mix-fetch
// describes the sockets of, and a replay of a mix holding it either holds sockets of it or leaves
// it out by name; so does a socket route the replay knows nothing of.
func TestEverySocketRouteOfTheServerIsHeldOrLeftOut(t *testing.T) {
	t.Parallel()
	var sockets []dispatchapi.MountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		if !isWorkload(route) {
			continue
		}
		name := mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})
		family := classifyRoute(route.Method, route.Pattern).Family
		if strings.HasPrefix(route.Pattern, "/ws/") != (family == familyWebsockets) {
			t.Errorf("%s is of family %s, and the server mounts it %s /ws/", name, family, map[bool]string{true: "under", false: "outside"}[strings.HasPrefix(route.Pattern, "/ws/")])
		}
		if family == familyWebsockets {
			sockets = append(sockets, route)
		}
	}
	if len(sockets) == 0 {
		t.Fatal("UNKNOWN: the server mounts no socket route")
	}
	var described []string
	for _, key := range mixSocketRoutes() {
		described = append(described, key.method+" "+key.route)
	}
	for _, route := range sockets {
		if name := route.Method + " " + route.Pattern; !slices.Contains(described, name) {
			t.Errorf("mix-fetch describes no sockets of %s", name)
		}
	}
	unknown := dispatchapi.MountedRoute{Method: http.MethodGet, Pattern: "/ws/unknown/{room}"}
	for _, route := range append(slices.Clone(sockets), unknown) {
		doc := serverRoutesMix([]dispatchapi.MountedRoute{route}, mixRefuseAbove)
		doc.Routes[0].Family, doc.Routes[0].Kind = familyWebsockets, kindRead
		doc.Sockets = []mixSocket{{Route: route.Pattern, EndedPerDay: mixRefuseAbove, MeanConcurrent: 10}}
		s := planServerMix(t, doc)
		name := mixEntryName(route.Method, route.Pattern, "")
		held := slices.ContainsFunc(s.sockets, func(p mixSocketPlan) bool { return p.Route == route.Pattern && p.Sockets > 0 }) ||
			s.liveOpens != nil && s.liveOpens.Route == route.Pattern && s.liveSockets > 0
		if !held && leftOutWhy(s, name) == "" {
			t.Errorf("the replay neither holds sockets of %s nor leaves it out by name", name)
		}
		if held && route == unknown {
			t.Errorf("the replay holds sockets of %s, a route it opens none of", name)
		}
	}
	held := 0
	for _, route := range sockets {
		if _, ok := (&mixSetup{}).heldSockets(route.Pattern); !ok {
			continue
		}
		held++
		name := mixEntryName(route.Method, route.Pattern, "")
		for _, perDay := range []float64{mixRefuseAbove, 20 * mixRefuseAbove} {
			doc := serverRoutesMix([]dispatchapi.MountedRoute{route}, perDay)
			doc.Routes[0].Family, doc.Routes[0].Kind = familyWebsockets, kindRead
			doc.Sockets = []mixSocket{{Route: route.Pattern, EndedPerDay: perDay, MeanConcurrent: 0.2}}
			s := planServerMix(t, doc)
			if slices.ContainsFunc(s.sockets, func(p mixSocketPlan) bool { return p.Route == route.Pattern }) || leftOutWhy(s, name) == "" {
				t.Errorf("a mix of %s at %.0f a day whose sockets round to none plans sockets %+v and leaves it out for %q, want it left out by name", name, perDay, s.sockets, leftOutWhy(s, name))
			}
		}
	}
	if held == 0 {
		t.Fatal("UNKNOWN: the replay holds sockets of no socket route the server mounts")
	}
}

// Every write the server mounts either has a body generator whose bodies its declared request
// body holds, each field one the route declares, or is left out by name; and every generator and
// body target is of a write the server mounts, or of an ended one whose new address takes the body as
// the replay moves it. The bodies are held to the server's own route rows (the OpenAPI documents it
// renders), not to a mix.
func TestEveryWriteOfTheServerHasABodyItsSchemaHoldsOrIsLeftOut(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	entryOf := func(method, pattern string) *mixEntry {
		return &mixEntry{Name: method + " " + pattern, Method: method, Route: pattern, Kind: kindWrite, Family: classifyRoute(method, pattern).Family,
			source: &mixRoute{Method: method, Route: pattern, AnswerBytes: mixBytes{P50: 200, P95: 4000}}}
	}
	holds := func(mount string, schema *jsonschema.Schema, fields []string, draw func(r *rand.Rand, in mixBodyIn) any) {
		r := rand.New(rand.NewPCG(17, 19))
		for i := range 20 {
			session := ""
			if i%2 == 1 {
				session = sessionID(i)
			}
			raw, err := json.Marshal(draw(r, mixBodyIn{marker: markerTag(20261130, int64(i+1)), session: session}))
			if err != nil {
				t.Fatalf("%s drew a body that does not marshal: %v", mount, err)
			}
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); err != nil {
				t.Errorf("%s's body %s is not one its declared body holds: %v", mount, raw, err)
				return
			}
			if object, ok := value.(map[string]any); ok && len(fields) > 0 {
				for _, field := range sortedKeys(object) {
					if !slices.Contains(fields, field) {
						t.Errorf("%s's body names %s, a field the route does not declare (%v)", mount, field, fields)
					}
				}
			}
		}
	}
	writes := map[string]bool{}
	for _, route := range serverWrites() {
		mount := route.Method + " " + route.Pattern
		writes[mount] = true
		e := entryOf(route.Method, route.Pattern)
		gen := mixBodyGens[mount]
		if gen == nil {
			if why := s.gap(e); why == "" {
				t.Errorf("the replay has no body for %s and does not leave it out", mount)
			}
			continue
		}
		form := multipartFields(t, route.Method, route.Pattern)
		if (form != nil) != mixUploads[mount] {
			t.Errorf("%s declares a multipart body with fields %v, and mixUploads holds it %v", mount, form, mixUploads[mount])
		}
		if mixUploads[mount] {
			body, _ := gen(s, e, rand.New(rand.NewPCG(17, 19)), mixBodyIn{marker: markerTag(20261130, 1), session: sessionID(1)})
			if up, ok := body.(mixUpload); !ok || up.Size <= 0 {
				t.Errorf("%s is an upload, and its generator draws %#v, no file of a size", mount, body)
			}
			for _, field := range []string{"name", "actor", "summary", "delete_count", "file"} {
				if !slices.Contains(form, field) {
					t.Errorf("%s's multipart form sends %s, a field the route does not declare (%v)", mount, field, form)
				}
			}
			continue
		}
		schema, fields := requestBody(t, route.Method, route.Pattern)
		if schema == nil {
			body, _ := gen(s, e, rand.New(rand.NewPCG(17, 19)), mixBodyIn{marker: markerTag(20261130, 1), session: sessionID(1)})
			if raw, ok := body.(mixRawBody); !ok || raw.contentType == "" || len(raw.payload) == 0 {
				t.Errorf("mixBodyGens writes the body %#v for %s, which declares no JSON body", body, mount)
			}
			continue
		}
		holds(mount, schema, fields, func(r *rand.Rand, in mixBodyIn) any {
			body, _ := gen(s, e, r, in)
			return body
		})
	}
	if len(writes) < 150 {
		t.Fatalf("UNKNOWN: the server mounts %d workload writes", len(writes))
	}
	served := routesOfTheServer()
	for mount, gen := range mixBodyGens {
		if writes[mount] {
			continue
		}
		at := served.request(mount, mountPath(mount), nil).sentRoute()
		if !writes[mountPattern(at)] {
			t.Errorf("mixBodyGens holds %s, and the server mounts neither it nor an address that takes its place as a workload write", mount)
			continue
		}
		schema, fields := requestBody(t, at.Method, at.Pattern)
		if schema == nil {
			t.Errorf("%s takes the place of %s and declares no JSON body", mountPattern(at), mount)
			continue
		}
		e := entryOf(mountOf(mount).Method, mountOf(mount).Pattern)
		holds(mount+" at "+mountPattern(at), schema, fields, func(r *rand.Rand, in mixBodyIn) any {
			body, _ := gen(s, e, r, in)
			return served.request(mount, mountPath(mount), body).body
		})
	}
	for mount := range mixBodyTargets {
		if mixBodyGens[mount] == nil {
			t.Errorf("mixBodyTargets holds %s, which has no body generator", mount)
		}
	}
}

func TestTheResultsAndDeployFamiliesAreTheServersRoutesByHandler(t *testing.T) {
	t.Parallel()
	declarations := serverDeclarations(t)
	calls := serverAPISource(t).calls
	workload := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		workload[route.Method+" "+route.Pattern] = isWorkload(route)
	}
	for _, family := range []struct {
		name, reads string
		read        bool
		listed      []struct{ method, pattern string }
	}{
		{"resultsRoutes", "api/core/checkkit.Server.ReadIssueChecksView", true, resultsRoutes},
		{"deployRoutes", "api/delivery.Server.recordDeploy", false, deployRoutes},
	} {
		callers := map[string]bool{family.reads: true}
		pending := []string{family.reads}
		for len(pending) > 0 {
			callee := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			for caller, called := range calls {
				if called[callee] && !callers[caller] {
					callers[caller] = true
					pending = append(pending, caller)
				}
			}
		}
		want := map[string]bool{}
		for _, name := range sortedKeys(declarations) {
			if workload[name] && strings.HasPrefix(name, http.MethodGet+" ") == family.read && callers[name] {
				want[name] = true
			}
		}
		if len(want) == 0 {
			t.Fatalf("UNKNOWN: no workload route calls %s through its handler", family.reads)
		}
		got := map[string]bool{}
		for _, r := range family.listed {
			got[r.method+" "+r.pattern] = true
		}
		for name := range want {
			if !got[name] {
				t.Errorf("%s calls %s through its handler, and %s does not list it", name, family.reads, family.name)
			}
		}
		for name := range got {
			if !want[name] && !movedTo(declarations, name, func(to string) bool { return want[to] && got[to] }) {
				t.Errorf("%s lists %s, whose handler does not call %s through its helpers as a matching read or write", family.name, name, family.reads)
			}
		}
	}
}

func TestTheReplaySendsEachFormThatARequestLineNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ route, form, query string }{
		{"/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}", "download=true", "download=true"},
		{"/api/v1/artifacts/{id}/text", "blocks=true", "blocks=true"},
		{"/api/v1/artifacts/{id}/versions/{number}", "blocks=true;task-identities=true", "blocks=true&task-identities=true"},
		{"/api/v1/issues/{key}", "plain", ""},
		{"/api/v1/issues/{key}", "referenced_by_count=none", "referenced_by_count=none"},
		{"/api/v1/issues/{key}", "artifacts=documents;referenced_by_count=none;versions=latest", "artifacts=documents&referenced_by_count=none&versions=latest"},
		{"/api/v1/issues/{key}", "as_of=set;referenced_by_count=none", ""},
		{"/api/v1/issues/{key}/artifacts", "include_deleted=true;versions=latest", "include_deleted=true&versions=latest"},
		{"/api/v1/issues/{key}/artifacts/{slug}/text", "blocks=true", "blocks=true"},
		{"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "blocks=true", "blocks=true"},
		{"/api/v1/issues/{key}/references", "counts=only;versions=latest", "counts=only&versions=latest"},
		{"/api/v1/issues/{key}/references", "direction=in;limit=50;offset=0", "direction=in&limit=50&offset=0"},
		{"/api/v1/projects/{key}/artifacts", "include_deleted=true;unlinked=set", "include_deleted=true&unlinked=true"},
		{"/api/v1/projects/{key}/artifacts/{slug}/text", "blocks=true", "blocks=true"},
		{"/api/v1/projects/{key}/artifacts/{slug}/versions/{number}", "download=true", "download=true"},
		{"/api/v1/references", "view=node", "view=node"},
		{"/api/v2/agents/{session_id}/artifacts", "limit=20", "limit=20"},
		{"/api/v2/agents/{session_id}/artifacts", "limit=20;slug=set", ""},
		{"/api/v2/artifacts/{id}", "include=blocks,text", "include=blocks%2Ctext"},
		{"/api/v2/artifacts/{id}/versions/{number}", "download=true;include=blocks;task-identities=true", "download=true&include=blocks&task-identities=true"},
		{"/api/v2/issues/{key}", "exclude=artifacts;include=children,progress", "exclude=artifacts&include=children%2Cprogress"},
		{"/api/v2/issues/{key}/artifacts", "include=text;include_deleted=true;limit=50", "include=text&include_deleted=true&limit=50"},
		{"/api/v2/issues/{key}/artifacts", "limit=50;slug=set", ""},
		{"/api/v2/issues/{key}/references", "limit=50;offset=100;relation=links", "limit=50&offset=100&relation=links"},
		{"/api/v2/issues/{key}/steps", "limit=50", "limit=50"},
		{"/api/v2/me/inbox", "shape=counts", "shape=counts"},
		{"/api/v2/projects/{key}/artifacts", "include=blocks;limit=50", "include=blocks&limit=50"},
		{"/api/v2/projects/{key}/artifacts", "issue=set;limit=50", ""},
		{"/api/v2/projects/{key}/artifacts", "limit=50;reference=set", ""},
	} {
		b, err := json.Marshal(serverRoutesMix([]dispatchapi.MountedRoute{{Method: http.MethodGet, Pattern: c.route}}, mixRefuseAbove))
		if err != nil {
			t.Fatal(err)
		}
		forms, err := json.Marshal(map[string]any{"span": "hour", "lines": 100, "forms": []map[string]any{{"form": c.form, "share": 1}}})
		if err != nil {
			t.Fatal(err)
		}
		var doc mixDocument
		if err := json.Unmarshal(bytes.Replace(b, []byte(`"route":`), []byte(`"read_forms":`+string(forms)+`,"route":`), 1), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Routes) != 1 || doc.Routes[0].Route != c.route {
			t.Fatalf("the mix of %s holds the routes %+v", c.route, doc.Routes)
		}
		s := planServerMix(t, doc)
		if len(s.entries) == 0 {
			t.Errorf("the replay leaves out %s: %s", c.route, leftOutWhy(s, mixEntryName(http.MethodGet, c.route, "")))
			continue
		}
		d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
		r := rand.New(rand.NewPCG(17, 19))
		declared := declaredQuery(t, http.MethodGet, c.route)
		sent := 0
		for range 20 {
			req, held := d.draw(r)
			if !held {
				continue
			}
			sent++
			_, rawQuery, _ := strings.Cut(req.path, "?")
			query, err := url.ParseQuery(rawQuery)
			if err != nil {
				t.Fatalf("%s sent a query that does not parse, %q: %v", c.route, rawQuery, err)
			}
			for field := range query {
				if _, ok := declared[field]; !ok {
					t.Errorf("%s in the form %s sent the query field %s, which it does not declare", c.route, c.form, field)
				}
			}
			if c.route == "/api/v1/references" {
				query.Del("to")
				query.Del("from")
			}
			if got := query.Encode(); got != c.query {
				t.Fatalf("%s in the form %s went out with the query %q, want %q", c.route, c.form, got, c.query)
			}
		}
		if sent == 0 {
			t.Errorf("the replay sent no %s", c.route)
		}
	}
}
