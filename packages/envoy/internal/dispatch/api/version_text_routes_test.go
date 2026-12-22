// The inventory of every GET route the server serves, classified by how it touches stored
// artifact_versions rows. A GET route added later fails TestEveryGETRowIsClassifiedForVersionText
// until someone reads its handler and classes it in its module file.
// TestADeltaRowReadsAsItsWholeRow ranges over the returnsVersionText entries of versionTextRoutes.

package api

import (
	"net/http"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// versionTextClass is how one GET row of the route table touches artifact_versions.
// returnsVersionText and parsesStoredVersion combine with | where one route does both;
// versionMetadata and noVersion stand alone.
type versionTextClass uint8

const (
	// returnsVersionText marks a GET row that returns stored version text, size, hash, or values
	// derived from stored version text.
	returnsVersionText versionTextClass = 1 << iota
	// parsesStoredVersion marks a GET row that reaches a parse of a stored version that can refuse it.
	parsesStoredVersion
	// versionMetadata marks a GET row that reads version metadata alone (number, size, dates,
	// authors) and returns no version text, size or hash.
	versionMetadata
	// noVersion marks a GET row that reads no artifact_versions row.
	noVersion
)

// versionTextRoute is one production GET row of the route table with its classification and the
// handler function the table dispatches it to.
type versionTextRoute struct {
	route   string
	class   versionTextClass
	handler string
}

func (r versionTextRoute) returnsText() bool {
	return r.class&returnsVersionText != 0
}

// versionTextRoutes classes every production GET row mounted by (&server{}).routes() (test hooks
// excluded, since Deps.TestHooksEnabled is false and test hooks are never served in production).
// Each module file adds the entries of the routes it claims (AddVersionTextRoutes).
var versionTextRoutes = []versionTextRoute{}

// AddVersionTextRoutes adds entries to versionTextRoutes, each from the module file of its route
// (addToSlice).
func AddVersionTextRoutes(entries []versionTextRoute) struct{} {
	return addToSlice("versionTextRoutes", &versionTextRoutes, entries, versionTextRoute.key, servedAsKeyed)
}

// key is the route an entry classes, by which the module files hold it (addToSlice).
func (r versionTextRoute) key() string { return r.route }

// handlerFuncName returns the package-local Go function name for handler (e.g. "(*server).getArtifact").
func handlerFuncName(handler any) string {
	fn := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
	if fn == nil {
		return ""
	}
	name := fn.Name()
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.TrimPrefix(name, "api.")
	return strings.TrimSuffix(name, "-fm")
}

// productionGETHandlers returns every non-hook GET row's dispatched handler name by "<method> <pattern>",
// read directly from the package's route declarations (packageRegistries, excluding TestHook
// declarations) and (&server{}).routeRows().
func productionGETHandlers() map[string]string {
	served := &server{}
	handlers := make(map[string]string)
	for _, decl := range packageRegistries().declarations() {
		if decl.TestHook || decl.Method != http.MethodGet {
			continue
		}
		handlers[decl.Method+" "+decl.Pattern] = handlerFuncName(decl.Handler)
	}
	for _, row := range served.routeRows() {
		if row.Method != http.MethodGet {
			continue
		}
		name := handlerFuncName(row.Handler)
		for _, mounted := range mountRow(row) {
			handlers[mounted.Method+" "+mounted.Pattern] = name
		}
	}
	return handlers
}

// TestEveryGETRowIsClassifiedForVersionText holds the classification table (versionTextRoutes) to
// the production route table ((&server{}).routes(), which excludes test hooks because
// Deps.TestHooksEnabled is false). A GET row added to the server fails here until someone reads
// its handler and classes it, and an entry naming a removed route fails too.
func TestEveryGETRowIsClassifiedForVersionText(t *testing.T) {
	t.Parallel()

	// (&server{}).routes() mounts every /api/v1 declaration with TestHook == false and every
	// /api/v2 routeRow (at /api/v2 and, unless onlyV2, /api/v1), leaving out test hooks.
	mounted := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet {
			continue
		}
		mounted[route.Method+" "+route.Pattern] = true
	}
	if len(mounted) == 0 {
		t.Fatal("the production route table holds no GET route, so the walk read nothing")
	}

	handlers := productionGETHandlers()
	var problems []string
	seen := make(map[string]bool, len(versionTextRoutes))
	var returnsOnly, both, parsesOnly, metadata, none int

	for _, entry := range versionTextRoutes {
		if seen[entry.route] {
			problems = append(problems, entry.route+": listed more than once in versionTextRoutes")
			continue
		}
		seen[entry.route] = true

		if !mounted[entry.route] {
			problems = append(problems, entry.route+": in versionTextRoutes, but names no production GET row of the route table")
			continue
		}

		// Validate the entry's class flags.
		validFlags := returnsVersionText | parsesStoredVersion | versionMetadata | noVersion
		switch {
		case entry.class == 0 || entry.class&^validFlags != 0:
			problems = append(problems, entry.route+": invalid versionTextClass")
		case entry.class&(versionMetadata|noVersion) != 0 && entry.class != versionMetadata && entry.class != noVersion:
			problems = append(problems, entry.route+": versionMetadata and noVersion cannot combine with another class")
		}

		wantHandler := handlers[entry.route]
		if entry.handler == "" {
			problems = append(problems, entry.route+": missing handler name")
		} else if entry.handler != wantHandler {
			problems = append(problems, entry.route+": handler "+entry.handler+", route table dispatches to "+wantHandler)
		}

		switch entry.class {
		case returnsVersionText:
			returnsOnly++
		case returnsVersionText | parsesStoredVersion:
			both++
		case parsesStoredVersion:
			parsesOnly++
		case versionMetadata:
			metadata++
		case noVersion:
			none++
		}
	}

	for name := range mounted {
		if !seen[name] {
			problems = append(problems, name+": production GET row is not classified in versionTextRoutes (dispatches to "+handlers[name]+")")
		}
	}

	slices.Sort(problems)
	t.Logf("walked %d production GET rows (test hooks excluded): %d returnsVersionText (%d alone, %d also parsesStoredVersion), %d parsesStoredVersion alone, %d versionMetadata, %d noVersion",
		len(mounted), returnsOnly+both, returnsOnly, both, parsesOnly, metadata, none)
	if len(problems) > 0 {
		t.Errorf("versionTextRoutes has %d problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}
}
