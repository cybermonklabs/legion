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
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

type routeList struct{ dir, root string }

var (
	v1Left          = routeList{dir: "../../testdata/v1-routes", root: "/api/v1"}
	v1Ended         = routeList{dir: "../../testdata/v1-ended", root: "/api/v1"}
	v2Final         = routeList{dir: "../../../routes/v2/final", root: "/api/v2"}
	v2Going         = routeList{dir: "../../../routes/v2/going", root: "/api/v2"}
	v2Ended         = routeList{dir: "../../../routes/v2/ended", root: "/api/v2"}
	v2AddressFaults = routeList{dir: "../../testdata/v2-address-faults", root: "/api/v2"}
)

var noEndedFile = map[string]string{
	"DELETE /api/v2/agent-tokens/{id}":                      "its owner ends it without a 410, as agreed",
	"GET /api/v2/agents/{session_id}/comments":              "agreed, and its file in routes/v2/going follows once it is served",
	"POST /api/v1/comments/{id}/direct-replies":             "agreed, and its file in testdata/v1-routes follows once it is served",
	"POST /api/v2/agents/{session_id}/comments":             "agreed, and its file in routes/v2/going follows once it is served",
	"POST /api/v2/comments/{id}/direct-replies":             "agreed, and its file in routes/v2/going follows once it is served",
	"PUT /api/v2/artifacts/{id}/decisions/{block_id}/state": "agreed, and its file in routes/v2/going follows once it is served",
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state":  "agreed, and its file in routes/v2/going follows once it is served",
}

const (
	ownFolder      = "packages/envoy/internal/dispatch/api/tests/routes"
	v2GoingAllowed = "../../../routes/v2/going-allowed.txt"
	commandDir     = "../../../../../cmd/dispatch"
	v2FinalAgreed  = 96
)

const aNewRoute = "A route that the design does not have needs its file in routes/v2/final: say in the pull request which routes of the design come nearest and why none of them fits, and name the route that goes for it. The reviewer decides"

// TestTheServedV2RoutesAreTheListedOnes holds the /api/v2 routes that a deployment serves to two
// folders, with one file for each route, named as the files of testdata/v1-routes/ are:
// routes/v2/final/ has the routes that the API is meant to have, served yet or not, and
// routes/v2/going/ has every other one, each with what takes its place. going-allowed.txt names the
// routes that may be there, beside each other one below /api/ that is not final. It is not edited
// when one of them goes: its file moves from routes/v2/going/ to routes/v2/ended/, and a route that
// has one there answers 410 and is not served again.
func TestTheServedV2RoutesAreTheListedOnes(t *testing.T) {
	t.Parallel()
	for _, fault := range routeListFaults(servedRoutes(t, "/api/v2"), listedRoutes(t, v2Final), goingRoutes(t), listedRoutes(t, v2Ended), goingAllowed(t), noEndedFile) {
		t.Error(fault)
	}
}

// TestTheNumberOfFinalRoutesIsAgreed holds how many files routes/v2/final/ has to v2FinalAgreed, so a
// route more stands in the diff as a higher number. It gives the list one route more and one fewer.
func TestTheNumberOfFinalRoutesIsAgreed(t *testing.T) {
	t.Parallel()
	final := listedRoutes(t, v2Final)
	if fault := finalCountFault(final, v2FinalAgreed); fault != "" {
		t.Fatal(fault)
	}
	for _, row := range []struct {
		fault, want string
		final       []string
	}{
		{fault: "one more", want: fmt.Sprintf("routes/v2/final holds %d routes, and %d are agreed. ", v2FinalAgreed+1, v2FinalAgreed), final: append(slices.Clone(final), "GET /api/v2/widgets")},
		{fault: "one fewer", want: fmt.Sprintf("A route has gone from routes/v2/final: lower v2FinalAgreed in "+ownFolder+"/v2_route_folders_test.go to %d", v2FinalAgreed-1), final: final[1:]},
	} {
		if fault := finalCountFault(row.final, v2FinalAgreed); !strings.HasPrefix(fault, row.want) {
			t.Errorf("%s: the fault is %q, want one that starts with %q", row.fault, fault, row.want)
		}
	}
}

// TestNoV1RouteIsNew holds that /api/v1 takes no new route, also not together with its file in
// testdata/v1-routes/: going-allowed.txt names each route that may be served there or have a file.
func TestNoV1RouteIsNew(t *testing.T) {
	t.Parallel()
	for _, name := range newRoutes(servedRoutes(t, "/api/v1"), listedRoutes(t, v1Left), goingAllowed(t)) {
		t.Errorf("%s is a new route of /api/v1, since routes/v2/going-allowed.txt does not name it. "+aNewRoute, name)
	}
}

// TestNoRouteIsNewBesideTheVersions holds each address below /api/ that the server answers outside
// /api/v1, /api/v2 and /api/internal, such as /api/csp-reports, to going-allowed.txt.
func TestNoRouteIsNewBesideTheVersions(t *testing.T) {
	t.Parallel()
	for _, name := range newRoutes(servedRoutes(t, "/api"), nil, goingAllowed(t)) {
		t.Errorf("%s is a new route outside /api/v1, /api/v2 and /api/internal, since routes/v2/going-allowed.txt does not name it. "+aNewRoute, name)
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
		{fault: "none, with a filter of the successor", served: []string{leaves}, going: map[string]string{leaves: final + "?paint={id}"}},
		{fault: "none, with two successors", served: []string{leaves}, going: map[string]string{leaves: final + " and " + unserved}},
		{fault: "none, with a successor for programs", served: []string{leaves}, going: map[string]string{leaves: "for programs: GET /api/internal/paints/{id}"}},
		{fault: "none, with no successor", served: []string{leaves}, going: map[string]string{leaves: "none"}},
		{fault: "none, with an ended route", served: []string{final}, ended: []string{leaves}},
		{fault: "served and in no list", want: added + " is served and is not in routes/v2/final", served: []string{final, added}},
		{fault: "going and not allowed there", want: added + " is in routes/v2/going and not in routes/v2/going-allowed.txt: a new route has its file in routes/v2/final", served: []string{added}, going: map[string]string{added: final}},
		{fault: "in both lists", want: final + " is in routes/v2/final and in routes/v2/going", served: []string{final}, going: map[string]string{final: "none"}},
		{fault: "a successor that is not final", want: leaves + ` names "GET /api/v2/colours"`, served: []string{leaves}, going: map[string]string{leaves: final + " and GET /api/v2/colours"}},
		{fault: "served and ended", want: leaves + " is served and has a file in " + v2Ended.folder(), served: []string{leaves}, going: map[string]string{leaves: "none"}, ended: []string{leaves}},
		{fault: "no line", want: leaves + ` names ""`, served: []string{leaves}, going: map[string]string{leaves: ""}},
		{fault: "no route for programs", want: leaves + ` names "for programs: later"`, served: []string{leaves}, going: map[string]string{leaves: "for programs: later"}},
		{fault: "a route for programs outside /api/internal", want: leaves + ` names "for programs: GET /paints"`, served: []string{leaves}, going: map[string]string{leaves: "for programs: GET /paints"}},
	} {
		faults := routeListFaults(row.served, []string{final, unserved}, row.going, row.ended, []string{final, leaves}, map[string]string{leaves: "made up"})
		if row.want == "" && len(faults) > 0 || row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], row.want)) {
			t.Errorf("%s: the faults are %q, want one that starts with %q", row.fault, faults, row.want)
		}
	}
}

// TestARouteThatWentKeepsItsFile gives one allowed route of each version every state of its file,
// since a route that went and left no file could come back with nobody asked.
func TestARouteThatWentKeepsItsFile(t *testing.T) {
	t.Parallel()
	for _, folders := range [][2]routeList{{v2Going, v2Ended}, {v1Left, v1Ended}} {
		name, from, to := "GET "+folders[0].root+"/widgets/{id}/paint", folders[0].folder(), folders[1].folder()
		file := url.PathEscape(name)
		moves := name + " went: its file moves from " + from + " to " + to + ", as it is: mkdir -p " + to + " && mv " + from + "/" + file + " " + to + "/. If you have deleted the file, bring it back from main first"
		for _, row := range []struct {
			fault, want              string
			served, left, ended, not bool
		}{
			{fault: "none, as it is served", served: true, left: true},
			{fault: "none, as it has ended", ended: true},
			{fault: "none, as it needs no file", not: true},
			{fault: "none, as it is served and needs no file", served: true, not: true},
			{fault: "served and its file is gone", want: name + " is served and has no file in " + from + ": give it back the file " + from + "/" + file, served: true},
			{fault: "gone and its file stayed", want: moves, left: true},
			{fault: "gone and its file too", want: moves},
			{fault: "back again with its file", want: name + " is served and has a file in " + to, served: true, left: true, ended: true},
			{fault: "gone with both files", want: moves, left: true, ended: true},
			{fault: "gone, needs no file, and its file stayed", want: moves, left: true, not: true},
		} {
			only := func(has bool) []string {
				if has {
					return []string{name}
				}
				return nil
			}
			without := map[string]string{}
			if row.not {
				without[name] = "made up"
			}
			faults := movedFaults(folders[0], folders[1], only(row.served), only(row.left), only(row.ended), []string{name}, without)
			if row.want == "" && len(faults) > 0 || row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], row.want)) {
				t.Errorf("%s %s: the faults are %q, want one that starts with %q", folders[0].root, row.fault, faults, row.want)
			}
		}
	}
}

// TestAFolderThatGitDroppedIsAnEmptyList holds that whoever deletes the last route of a list changes
// no test.
func TestAFolderThatGitDroppedIsAnEmptyList(t *testing.T) {
	t.Parallel()
	if names, faults, err := (routeList{dir: "../../testdata/no-such-folder", root: "/api/v2"}).read(); len(names)+len(faults) > 0 || err != nil {
		t.Errorf("a list that is gone has the routes %q, the faults %q and the error %v, want none", names, faults, err)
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
		{file: "notes.txt", want: "GET%20%2Fapi%2Fv2%2Fissues"},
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

// TestTheCommandsMountsAreRead gives a made-up command each way to mount a route, and addresses that
// are no plain string. listenerHub takes the channels of the database and no address.
func TestTheCommandsMountsAreRead(t *testing.T) {
	t.Parallel()
	names, faults := mountsIn(map[string]string{"cmd/dispatch/paths.go": `package main

const probes = "/debug/probes"

var widgetsPath = routing.Mount(module, routing.ProcessMux, http.MethodGet, "/api/widgets", "Lists.")
var routerPath = routing.Mount(module, routing.ProcessMux, "", "/", "Sends.")

func mount(mux routing.Mux, address string) {
	widgetsPath.Handle(mux, widgets)
	mux.Handle("/api/paints", paints)
	mux.HandleFunc("POST /api/shades", shade)
	listenerHub.Handle(channel, wake)
	probes := "/api/v2/probes"
	mux.HandleFunc(probes, probe)
	mux.HandleFunc("GET "+address, hidden)
	routing.Mount(module, routing.ProcessMux, method, "/api/tints", "Lists.")
}
`})
	if want := []string{"GET /api/widgets", "/", "/api/paints", "POST /api/shades"}; !slices.Equal(names, want) {
		t.Errorf("the mounts are %q, want %q", names, want)
	}
	lines := make([]string, len(faults))
	for index, fault := range faults {
		lines[index], _, _ = strings.Cut(fault, " mounts a route")
	}
	if want := []string{"cmd/dispatch/paths.go:14:2", "cmd/dispatch/paths.go:15:2", "cmd/dispatch/paths.go:16:2"}; !slices.Equal(lines, want) {
		t.Errorf("the faults are %q, want one for each of %q", faults, want)
	}
}

func routeListFaults(served, final []string, going map[string]string, ended, allowed []string, without map[string]string) []string {
	var faults []string
	for _, name := range served {
		if _, goes := going[name]; !goes && !slices.Contains(final, name) && !slices.Contains(allowed, name) {
			faults = append(faults, fmt.Sprintf("%s is served and is not in routes/v2/final, which names every route that /api/v2 is meant to have. Give one of those a filter, a field or a parameter instead, or serve what only a program of this repository calls under /api/internal. "+aNewRoute, name))
		}
	}
	names := slices.Sorted(maps.Keys(going))
	leaves := slices.DeleteFunc(slices.Clone(allowed), func(name string) bool { return slices.Contains(final, name) })
	faults = append(faults, movedFaults(v2Going, v2Ended, served, names, ended, leaves, without)...)
	for _, name := range names {
		if slices.Contains(final, name) {
			faults = append(faults, fmt.Sprintf("%s is in routes/v2/final and in routes/v2/going: delete one of its two files", name))
		}
		if !slices.Contains(allowed, name) {
			faults = append(faults, fmt.Sprintf("%s is in routes/v2/going and not in routes/v2/going-allowed.txt: a new route has its file in routes/v2/final. "+aNewRoute, name))
		}
		address, forPrograms := strings.CutPrefix(going[name], routes.ForPrograms)
		if going[name] == routes.NoSuccessor || forPrograms && programsAddress.MatchString(address) {
			continue
		}
		for successor := range strings.SplitSeq(going[name], routes.SuccessorJoin) {
			if route, _, _ := strings.Cut(successor, "?"); !slices.Contains(final, route) {
				faults = append(faults, fmt.Sprintf("%s names %q as what takes its place, which has no file in routes/v2/final: write one or more of those routes, each with the query that it needs, joined by \" and \", or none, or for programs: with a method and an address below /api/internal", name, successor))
			}
		}
	}
	return faults
}

func finalCountFault(final []string, agreed int) string {
	const number = "v2FinalAgreed in " + ownFolder + "/v2_route_folders_test.go"
	switch held := len(final); {
	case held > agreed:
		return fmt.Sprintf("routes/v2/final holds %d routes, and %d are agreed. Try first a filter, a field or a part of a route that is there. %s. If no route goes for it yet, raise %s to %[1]d, the number of files that are there", held, agreed, aNewRoute, number)
	case held < agreed:
		return fmt.Sprintf("A route has gone from routes/v2/final: lower %s to %d, the number of files that are there", number, held)
	}
	return ""
}

func movedFaults(from, to routeList, served, left, ended, allowed []string, without map[string]string) []string {
	var faults []string
	for _, name := range served {
		if slices.Contains(ended, name) {
			faults = append(faults, fmt.Sprintf("%s is served and has a file in %s: a route that has ended answers 410 and is not served again", name, to.folder()))
		}
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(left, allowed)))) {
		if apiRoot(name) != from.root {
			continue
		}
		serves, stays := slices.Contains(served, name), slices.Contains(left, name)
		_, needsNone := without[name]
		switch file := url.PathEscape(name); {
		case !serves && (stays || !needsNone && !slices.Contains(ended, name)):
			faults = append(faults, fmt.Sprintf("%s went: its file moves from %[2]s to %[3]s, as it is: mkdir -p %[3]s && mv %[2]s/%[4]s %[3]s/. If you have deleted the file, bring it back from main first", name, from.folder(), to.folder(), file))
		case serves && !stays && !needsNone:
			faults = append(faults, fmt.Sprintf("%s is served and has no file in %[2]s: give it back the file %[2]s/%[3]s, as main has it. It is a name of routes/v2/going-allowed.txt, so it is no new route", name, from.folder(), file))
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
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	for _, file := range files {
		if file.Name() == "README.md" {
			continue
		}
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

func (list routeList) folder() string { return path.Join(ownFolder, list.dir) }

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
	files, err := filepath.Glob(commandDir + "/*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		sources[strings.TrimLeft(file, "./")] = string(source)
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
	positions := token.NewFileSet()
	var files []*ast.File
	declared := map[string]bool{"listenerHub": true}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		file, err := parser.ParseFile(positions, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			faults = append(faults, err.Error())
			continue
		}
		files = append(files, file)
		ast.Inspect(file, func(node ast.Node) bool {
			if value, _ := node.(*ast.ValueSpec); value != nil && len(value.Names) == 1 && len(value.Values) == 1 && mountCall(value.Values[0], nil) != nil {
				declared[value.Names[0].Name] = true
			}
			return true
		})
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			address := mountCall(node, declared)
			if address == nil {
				return true
			}
			name := ""
			for _, part := range address {
				text, known := plainText(part)
				if !known {
					faults = append(faults, fmt.Sprintf("%s mounts a route at an address that this test cannot read: write it there as one string", positions.Position(node.Pos())))
					return true
				}
				name = strings.TrimSpace(name + " " + text)
			}
			names = append(names, name)
			return true
		})
	}
	return names, faults
}

func mountCall(node ast.Node, declared map[string]bool) []ast.Expr {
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
		if receiver, _ := method.X.(*ast.Ident); receiver == nil || !declared[receiver.Name] {
			return call.Args[:1]
		}
	}
	return nil
}

func plainText(expression ast.Expr) (string, bool) {
	switch expression := expression.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(expression.Value)
		return text, err == nil
	case *ast.SelectorExpr:
		method, known := strings.CutPrefix(expression.Sel.Name, "Method")
		return strings.ToUpper(method), known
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
