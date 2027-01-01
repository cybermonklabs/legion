//go:build testhooks

package routes_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type routeList struct {
	dir, root  string
	mayBeEmpty bool
}

var (
	v1Left          = routeList{dir: "../../testdata/v1-routes", root: "/api/v1"}
	v2Final         = routeList{dir: "../../../routes/v2/final", root: "/api/v2", mayBeEmpty: true}
	v2Going         = routeList{dir: "../../../routes/v2/going", root: "/api/v2"}
	v2Ended         = routeList{dir: "../../../routes/v2/ended", root: "/api/v2", mayBeEmpty: true}
	v2AddressFaults = routeList{dir: "../../testdata/v2-address-faults", root: "/api/v2", mayBeEmpty: true}
)

const (
	v2GoingAllowed = "../../../routes/v2/going-allowed.txt"
	commandDir     = "../../../../../cmd/dispatch"
)

// TestTheServedV2RoutesAreTheListedOnes holds the /api/v2 routes that a deployment serves to two
// folders, with one file for each route, named as the files of testdata/v1-routes/ are:
// routes/v2/final/ has the routes that the API is meant to have, served yet or not, and
// routes/v2/going/ has every other one, each with what takes its place. going-allowed.txt names the
// routes that may be there, beside each other one below /api/ that is not final. It is not edited
// when one of them goes, so a name in it may be of a route that is gone. A route that has a file in
// routes/v2/ended/ answers 410, so it is not served again.
func TestTheServedV2RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	for _, fault := range routeListFaults(servedRoutes(t, "/api/v2"), listedRoutes(t, v2Final), goingRoutes(t), listedRoutes(t, v2Ended), goingAllowed(t)) {
		t.Error(fault)
	}
}

// TestNoV1RouteIsNew holds that /api/v1 takes no new route, also not together with its file in
// testdata/v1-routes/: going-allowed.txt names each route that may be served there or have a file.
func TestNoV1RouteIsNew(t *testing.T) {
	t.Parallel()
	for _, name := range newRoutes(servedRoutes(t, "/api/v1"), listedRoutes(t, v1Left), goingAllowed(t)) {
		t.Errorf("%s is a new route of /api/v1, since routes/v2/going-allowed.txt does not name it: a new route needs the yes of the code owner, and belongs in routes/v2/final", name)
	}
}

// TestNoRouteIsNewBesideTheVersions holds each address below /api/ that the server answers outside
// /api/v1, /api/v2 and /api/internal, such as /api/csp-reports, to going-allowed.txt.
func TestNoRouteIsNewBesideTheVersions(t *testing.T) {
	t.Parallel()
	for _, name := range newRoutes(servedRoutes(t, "/api"), nil, goingAllowed(t)) {
		t.Errorf("%s is a new route outside /api/v1, /api/v2 and /api/internal, since routes/v2/going-allowed.txt does not name it: a new route needs the yes of the code owner, and belongs in routes/v2/final", name)
	}
}

// TestEachNewV1RouteIsRefused gives /api/v1 made-up routes, where widgets and paints are allowed.
func TestEachNewV1RouteIsRefused(t *testing.T) {
	t.Parallel()
	const left, gone, added = "GET /api/v1/widgets", "GET /api/v1/paints", "GET /api/v1/probes"
	for _, row := range []struct {
		fault                string
		served, listed, want []string
	}{
		{fault: "none, with an allowed route that is gone", served: []string{left}, listed: []string{left}},
		{fault: "a new route with its file", served: []string{left, added}, listed: []string{left, added}, want: []string{added}},
		{fault: "a new route without a file", served: []string{left, added}, listed: []string{left}, want: []string{added}},
		{fault: "a new file without its route", served: []string{left}, listed: []string{left, added}, want: []string{added}},
	} {
		if names := newRoutes(row.served, row.listed, []string{left, gone}); !slices.Equal(names, row.want) {
			t.Errorf("%s: the new routes are %q, want %q", row.fault, names, row.want)
		}
	}
}

// TestTheV2ListsRefuseEachFault gives the two lists made-up routes, each with one fault.
func TestTheV2ListsRefuseEachFault(t *testing.T) {
	t.Parallel()
	const final, unserved = "GET /api/v2/widgets", "GET /api/v2/paints"
	const leaves, added = "GET /api/v2/widgets/{id}/paint", "GET /api/v2/widgets/{id}/shade"
	for _, row := range []struct {
		fault, want string
		served      []string
		going       map[string]string
		ended       []string
	}{
		{fault: "none", served: []string{final}},
		{fault: "none, with a successor that is not served yet", served: []string{final, leaves}, going: map[string]string{leaves: unserved}},
		{fault: "none, with two successors", served: []string{leaves}, going: map[string]string{leaves: final + " and " + unserved}},
		{fault: "none, with a successor for programs", served: []string{leaves}, going: map[string]string{leaves: "for programs: GET /paints/{id}"}},
		{fault: "none, with no successor", served: []string{leaves}, going: map[string]string{leaves: "none"}},
		{fault: "none, with an ended route", served: []string{final}, ended: []string{leaves}},
		{fault: "served and in no list", want: leaves + " is served and is not in routes/v2/final", served: []string{final, leaves}},
		{fault: "going and not allowed there", want: added + " is in routes/v2/going and not in routes/v2/going-allowed.txt: a new route needs the yes of the code owner", served: []string{added}, going: map[string]string{added: final}},
		{fault: "going and not served", want: leaves + " is in routes/v2/going and not served: delete routes/v2/going/GET%20%2Fapi%2Fv2%2Fwidgets%2F%7Bid%7D%2Fpaint", going: map[string]string{leaves: "none"}},
		{fault: "in both lists", want: final + " is in routes/v2/final and in routes/v2/going", served: []string{final}, going: map[string]string{final: "none"}},
		{fault: "a successor that is not final", want: leaves + ` names "GET /api/v2/colours"`, served: []string{leaves}, going: map[string]string{leaves: final + " and GET /api/v2/colours"}},
		{fault: "served and ended", want: leaves + " is served and has a file in routes/v2/ended", served: []string{leaves}, going: map[string]string{leaves: "none"}, ended: []string{leaves}},
		{fault: "no line", want: leaves + ` names ""`, served: []string{leaves}, going: map[string]string{leaves: ""}},
	} {
		faults := routeListFaults(row.served, []string{final, unserved}, row.going, row.ended, []string{final, leaves})
		if row.want == "" && len(faults) > 0 || row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], row.want)) {
			t.Errorf("%s: the faults are %q, want one that starts with %q", row.fault, faults, row.want)
		}
	}
}

// TestAFolderThatGitDroppedIsEmptyOnlyWhereItMayBe holds that a list that may be empty needs no
// folder, since Git keeps no empty one, and that each other list has to be there.
func TestAFolderThatGitDroppedIsEmptyOnlyWhereItMayBe(t *testing.T) {
	t.Parallel()
	for _, mayBeEmpty := range []bool{true, false} {
		names, _, err := routeList{dir: "../../testdata/no-such-folder", root: "/api/v2", mayBeEmpty: mayBeEmpty}.read()
		if len(names) > 0 || (err == nil) != mayBeEmpty {
			t.Errorf("a list that is gone, where mayBeEmpty is %t, has the routes %q and the error %v", mayBeEmpty, names, err)
		}
	}
}

// TestAWrongFileNameIsToldARightOne holds that the example for a wrong name has the file's own method
// and the list's own version, and is the file's own route where the name tells it.
func TestAWrongFileNameIsToldARightOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ file, want string }{
		{file: "GET%20%2Fapi%2Fv2%2Fwidgets%2F%7Bid%7D"},
		{file: "PUT%20%2Fapi%2Fv2%2Fwidgets%2F{id}", want: "PUT%20%2Fapi%2Fv2%2Fwidgets%2F%7Bid%7D"},
		{file: "DELETE%20%2Fapi%2Fv2%2Fwidgets%2", want: "DELETE%20%2Fapi%2Fv2%2Fissues"},
		{file: "POST%20%2Fapi%2Fv1%2Fwidgets", want: "POST%20%2Fapi%2Fv2%2Fissues"},
		{file: "README.md", want: "GET%20%2Fapi%2Fv2%2Fissues"},
	} {
		if _, example := v2Final.route(row.file); example != row.want {
			t.Errorf("the example for the file %s is %q, want %q", row.file, example, row.want)
		}
	}
}

// TestEachAddressBelongsToOneRoot gives addresses inside and outside /api/, where a name in braces
// stands for any part, so it can be api.
func TestEachAddressBelongsToOneRoot(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"GET /api/v1":                   "/api/v1",
		"/api/v2/widgets/{id}":          "/api/v2",
		"POST /api/internal/widgets":    "/api/internal",
		"GET /api/widgets":              "/api",
		"GET /api/v10/widgets":          "/api",
		"GET /api/{version}/widgets":    "/api",
		"GET /{any}/widgets":            "/api",
		"GET api.example/api/v1/things": "/api/v1",
		"/api/":                         "/api",
		"/":                             "",
		"GET /{$}":                      "",
		"GET /ws/live":                  "",
	} {
		if root := apiRoot(name); root != want {
			t.Errorf("%s belongs to %q, want %q", name, root, want)
		}
	}
}

// TestTheCommandsMountsAreRead gives a made-up command each way to mount a route, and one address
// that only the running command knows. listenerHub takes the channels of the database and no address.
func TestTheCommandsMountsAreRead(t *testing.T) {
	t.Parallel()
	names, faults := mountsIn(map[string]string{"cmd/dispatch/paths.go": `package main

const prefix = "/api/"

var widgetsPath = routing.Mount(module, routing.ProcessMux, http.MethodGet, prefix+"widgets", "Lists.")

func mount(mux routing.Mux, address string) {
	widgetsPath.Handle(mux, widgets)
	mux.Handle("/api/paints", paints)
	mux.HandleFunc("POST "+prefix+"shades", shade)
	listenerHub.Handle(channel, wake)
	mux.HandleFunc(address, hidden)
}
`})
	if want := []string{"GET /api/widgets", "/api/paints", "POST /api/shades"}; !slices.Equal(names, want) {
		t.Errorf("the mounts are %q, want %q", names, want)
	}
	if len(faults) != 1 || !strings.HasPrefix(faults[0], "cmd/dispatch/paths.go:12:2 mounts a route") {
		t.Errorf("the faults are %q, want one for line 12", faults)
	}
}

func routeListFaults(served, final []string, going map[string]string, ended, allowed []string) []string {
	var faults []string
	for _, name := range served {
		if _, goes := going[name]; !goes && !slices.Contains(final, name) {
			faults = append(faults, fmt.Sprintf("%s is served and is not in routes/v2/final, which names every route that /api/v2 is meant to have. Give one of those a filter, a field or a parameter instead, or serve what only a program of this repository calls under /api/internal. A new file in routes/v2/final needs the yes of the code owner", name))
		}
		if slices.Contains(ended, name) {
			faults = append(faults, fmt.Sprintf("%s is served and has a file in routes/v2/ended: a route that has ended answers 410 and is not served again", name))
		}
	}
	names := slices.Sorted(maps.Keys(going))
	faults = append(faults, v2Going.without(names, served, "served")...)
	for _, name := range names {
		if slices.Contains(final, name) {
			faults = append(faults, fmt.Sprintf("%s is in routes/v2/final and in routes/v2/going: delete one of its two files", name))
		}
		if !slices.Contains(allowed, name) {
			faults = append(faults, fmt.Sprintf("%s is in routes/v2/going and not in routes/v2/going-allowed.txt: a new route needs the yes of the code owner, and has its file in routes/v2/final", name))
		}
		if going[name] == "none" || strings.HasPrefix(going[name], "for programs: ") {
			continue
		}
		for successor := range strings.SplitSeq(going[name], " and ") {
			if !slices.Contains(final, successor) {
				faults = append(faults, fmt.Sprintf("%s names %q as what takes its place, which has no file in routes/v2/final: write one or more of those routes, joined by \" and \", or none, or for programs: and the route", name, successor))
			}
		}
	}
	return faults
}

func newRoutes(served, listed, allowed []string) []string {
	names := slices.Concat(served, listed)
	slices.Sort(names)
	return slices.DeleteFunc(slices.Compact(names), func(name string) bool { return slices.Contains(allowed, name) })
}

func goingRoutes(t *testing.T) map[string]string {
	t.Helper()
	going := map[string]string{}
	for _, name := range listedRoutes(t, v2Going) {
		line, err := os.ReadFile(path.Join(v2Going.dir, url.PathEscape(name)))
		if err != nil {
			t.Fatal(err)
		}
		going[name] = strings.TrimSuffix(string(line), "\n")
	}
	return going
}

func goingAllowed(t *testing.T) []string {
	t.Helper()
	allowed, err := os.ReadFile(v2GoingAllowed)
	if err != nil {
		t.Fatalf("routes/v2/going-allowed.txt, the list of the routes that may stay until they go, has to be there: %v", err)
	}
	return strings.Split(string(allowed), "\n")
}

func listedRoutes(t *testing.T, list routeList) []string {
	t.Helper()
	names, faults, err := list.read()
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
	return names
}

func (list routeList) read() (names, faults []string, err error) {
	files, err := os.ReadDir(list.dir)
	if err != nil && !(list.mayBeEmpty && errors.Is(err, fs.ErrNotExist)) {
		return nil, nil, fmt.Errorf("%s, a list that may not be empty, has to be there: %w", list.folder(), err)
	}
	for _, file := range files {
		name, example := list.route(file.Name())
		if example != "" {
			faults = append(faults, fmt.Sprintf("%s/%s is not the escaped name of a route of %s, such as %s", list.folder(), file.Name(), list.root, example))
			continue
		}
		names = append(names, name)
	}
	return names, faults, nil
}

func (list routeList) route(file string) (name, example string) {
	name, err := url.PathUnescape(file)
	_, pattern, _ := strings.Cut(name, "/")
	if err != nil || "/"+pattern != list.root && !strings.HasPrefix("/"+pattern, list.root+"/") {
		method := http.MethodGet
		for _, other := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if strings.HasPrefix(file, other) {
				method = other
			}
		}
		return "", url.PathEscape(method + " " + list.root + "/issues")
	}
	if escaped := url.PathEscape(name); escaped != file {
		return "", escaped
	}
	return name, ""
}

func (list routeList) without(listed, present []string, state string) []string {
	var faults []string
	for _, name := range listed {
		if !slices.Contains(present, name) {
			faults = append(faults, fmt.Sprintf("%s is in %s and not %s: delete %[2]s/%[4]s", name, list.folder(), state, url.PathEscape(name)))
		}
	}
	return faults
}

func (list routeList) folder() string { return strings.TrimLeft(list.dir, "./") }

func servedRoutes(t *testing.T, root string) []string {
	t.Helper()
	names := slices.DeleteFunc(append(commandRoutes(t), mountedRoutes(t)...), func(name string) bool { return apiRoot(name) != root })
	slices.Sort(names)
	return slices.Compact(names)
}

func apiRoot(name string) string {
	_, address, _ := strings.Cut(name, "/")
	first, rest, _ := strings.Cut(address, "/")
	second, _, _ := strings.Cut(rest, "/")
	switch {
	case first == "api" && slices.Contains([]string{"v1", "v2", "internal"}, second):
		return "/api/" + second
	case first == "api" || strings.HasPrefix(first, "{") && first != "{$}":
		return "/api"
	}
	return ""
}

func commandRoutes(t *testing.T) []string {
	t.Helper()
	sources := map[string]string{}
	if err := filepath.WalkDir(commandDir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return err
		}
		source, err := os.ReadFile(file)
		sources[strings.TrimLeft(file, "./")] = string(source)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	names, faults := mountsIn(sources)
	for _, fault := range faults {
		t.Error(fault)
	}
	if len(names) == 0 {
		t.Fatal("cmd/dispatch mounts nothing that this test can read, not even its health")
	}
	return names
}

func mountsIn(sources map[string]string) (names, faults []string) {
	positions, values, files := token.NewFileSet(), map[string]ast.Expr{}, []*ast.File{}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		file, err := parser.ParseFile(positions, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			faults = append(faults, err.Error())
			continue
		}
		files = append(files, file)
		for _, declaration := range file.Decls {
			general, _ := declaration.(*ast.GenDecl)
			if general == nil {
				continue
			}
			for _, spec := range general.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok && len(value.Names) == len(value.Values) {
					for index, name := range value.Names {
						values[name.Name] = value.Values[index]
					}
				}
			}
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			address := mountedAddress(node, values)
			if address == nil {
				return true
			}
			var parts []string
			for _, part := range address {
				text, known := constantText(part, values)
				if !known {
					faults = append(faults, fmt.Sprintf("%s mounts a route at an address that this test cannot read: write it there as one string", positions.Position(node.Pos())))
					return true
				}
				parts = append(parts, text)
			}
			names = append(names, strings.TrimSpace(strings.Join(parts, " ")))
			return true
		})
	}
	return names, faults
}

func mountedAddress(node ast.Node, values map[string]ast.Expr) []ast.Expr {
	call, _ := node.(*ast.CallExpr)
	if call == nil {
		return nil
	}
	method, _ := call.Fun.(*ast.SelectorExpr)
	switch {
	case method == nil:
		return nil
	case method.Sel.Name == "Mount" && len(call.Args) == 5:
		return call.Args[2:4]
	case (method.Sel.Name == "Handle" || method.Sel.Name == "HandleFunc") && len(call.Args) == 2:
		if receiver, ok := method.X.(*ast.Ident); ok && (receiver.Name == "listenerHub" || mountedAddress(values[receiver.Name], nil) != nil) {
			return nil
		}
		return call.Args[:1]
	}
	return nil
}

func constantText(expression ast.Expr, values map[string]ast.Expr) (string, bool) {
	switch expression := expression.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(expression.Value)
		return text, err == nil
	case *ast.BinaryExpr:
		left, leftKnown := constantText(expression.X, values)
		right, rightKnown := constantText(expression.Y, values)
		return left + right, leftKnown && rightKnown
	case *ast.SelectorExpr:
		method, known := strings.CutPrefix(expression.Sel.Name, "Method")
		return strings.ToUpper(method), known
	case *ast.Ident:
		return constantText(values[expression.Name], values)
	}
	return "", false
}

func mountedRoutes(t *testing.T) []string {
	t.Helper()
	server := apptest.New(t, apptest.WithoutTestHooks())
	var names []string
	for _, mount := range server.Mux.Mounts {
		names = append(names, mount.Pattern)
	}
	for _, route := range server.Composed {
		names = append(names, route.Key())
	}
	for _, row := range routing.All() {
		names = append(names, strings.TrimSpace(row.Method+" "+row.Pattern))
	}
	return names
}
