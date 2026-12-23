// Package lonecrinventory holds the identifier inventory, testdata/identifier-inventory.json of the
// Dispatch server's package api (internal/dispatch/api), to the routes the server mounts: the one
// list of every route, method, version, field and branch that reads an exact lookup identifier,
// which the api tests and the process tests read too.
//
// The rule reads the routes the server mounts with its test hooks in, at both versions, as package
// routes reads them from api's route table, and walks from each route's handler through the
// functions of api's non-test files that it can run. A call is followed to the function the type
// checker says it names, an interface method call to the method of each type of api's non-test
// files that implements it, a call through a package-level variable to each function those files
// store in it, and each function a call is handed; each function literal a walked body holds is
// walked too, from where it is created rather than from a call through a field, since a field such
// as askTransition.Apply holds every route's closure. The walk carries the string constants,
// composite literals and nils a call passes to a parameter that its callee tests in an if
// condition or names a warned field by, and prunes the branches those values decide, so a shared
// helper is judged by what each route hands it. It stops at the edge of package api, where no
// boundary of the inventory is.
//
// What the walk finds on a route is held to the route's entries: a reach of bearerSessionActor
// (body actor.id, row 1, unless notInventoried names the route, with no field or actor.id, and
// every outer call of a body-actor entry point hands it nil or an actor the walk proves the server
// built), of actingPerson or of actingPersonWithCredential, which reads ?session for it and which a
// route may call itself, or of settingsWriter, which reads ?session for a writer without the person
// scope (?session, row 2, with its HEAD entry beside a GET's), of
// actSessionFromBody (body act actor.id, row 2), a read of the label filter (row 6, with its HEAD
// entry), each call of warnOfALoneCR or of a loneCR<Field>Refusal helper outside the boundaries
// (unless notInventoried names the route and the field the helper's first argument names, and the
// walk proves every value the route hands that helper nil), and each arm of a state or kind union
// whose type carries an actor (row 1 or 2 naming the arm). A proof reads a value through the
// variables of the walked bodies and the arguments of the calls on the route that run them; a
// value a request body or query decodes, or any call's result but a conversion and one path value,
// proves nothing, so a decoded actor, or a literal with a field copied from one, is reported. That
// path value is the parameter the route's project check resolves, and it proves an actor only
// where the route is a routeRow whose Scope is scopeProject and whose ProjectOf reads that
// parameter, the mount is a write, which register wraps in the project check, and every way to the
// outer call passes a guard (guardFunctions) that refuses a caller whose credential names no
// project: the check resolves the path's project, and refuses a key that names none, only for a
// caller whose credential names one (withinProjectScope), so it alone does not make the value an
// existing project's.
// Each entry and side list is held to the source in turn: no duplicate id or key, a mounted route
// at the entry's version, keyed and test-hook marks, the class a method allows, a boundary its
// route reaches, a HEAD entry for each GET entry and the reverse; each refuses entry's route
// reaches its field's refusal helper (refusalHelpers); and each notInventoried item that names a
// field still reaches it, with a value the walk proves. An entry of class unread-at-base records a
// field the base build no longer reads on its route: it is held to its route's mount and marks
// alone, never to a boundary or a helper, and it lists no read of the route, so a route that still
// reaches the field is reported as one the inventory misses. The rule cannot pass by seeing
// nothing: the shared boundaries are declared, each mounted route resolves to a handler, and the
// walk reaches each boundary, a label read and a field site on some route. A route declaration
// whose method, pattern, handler, test-hook mark, versions, INFRA-979 mark, request-key mark or
// body the route reader cannot read is reported too.
//
// A finding about a route is reported at its declaration, and a finding about an entry or a side
// list item at its line in the inventory. go vet gives an analyzer no data file, so the rule reads
// the inventory from api's directory on disk, and a vet result's cache key holds only the files the
// build compiles, so a warm GOCACHE hides a change to the inventory: go vet reuses the package's
// result, and the rule does not read the changed file. A local run therefore uses an empty GOCACHE,
// as the Bazel test //packages/envoy:code_rules_vet does.
package lonecrinventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in the pass of package api, each route that reads an identifier the inventory
// does not list, each inventory entry or side list item the mounted source disagrees with, each
// refuses entry whose route does not reach its refusal helper, and a walk that sees nothing.
var Analyzer = newAnalyzer(InventoryFile)

// InventoryFile is the inventory's path from api's directory.
const InventoryFile = "testdata/identifier-inventory.json"

// newAnalyzer is the rule over the inventory at inventory, a path from api's directory: the
// module's own (InventoryFile), or a test's.
func newAnalyzer(inventory string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "lonecrinventory",
		Doc:      "reports a route of package internal/dispatch/api that reads an exact lookup identifier testdata/identifier-inventory.json does not list, an entry or side list item of the inventory the mounted source disagrees with, and a refuses entry whose route does not reach its loneCR<Field>Refusal helper",
		Requires: []*analysis.Analyzer{routes.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, inventory) },
	}
}

const (
	identifierWarning = "api.warnOfALoneCR"
	unboundBodyActor  = "api.bearerSessionActor"
	actSessionQuery   = "api.server.actingPerson"
	actSessionReader  = "api.server.actingPersonWithCredential"
	settingsSession   = "api.server.settingsWriter"
	actSessionBody    = "api.actSessionFromBody"
	actSessionWarning = "api.warnLoneCRActSession"
)

var refusalHelperPattern = regexp.MustCompile(`^api\.loneCR[A-Z][A-Za-z0-9]*Refusal$`)

// refusalHelpers is the refusal helper of each inventory row's field. The rule finds a field's
// refusal on a write path by this name, so the runtime declares each helper under it.
var refusalHelpers = map[int]string{
	1:  "api.loneCRActorIDRefusal",
	2:  "api.loneCRActSessionRefusal",
	3:  "api.loneCRFollowerRefusal",
	4:  "api.loneCRLabelsRefusal",
	5:  "api.loneCRLabelsRefusal",
	7:  "api.loneCRExternalLinkRefusal",
	8:  "api.loneCRFixCheckRefusal",
	9:  "api.loneCRArtifactNameRefusal",
	10: "api.loneCRArtifactNameRefusal",
	11: "api.loneCRSessionGroupNameRefusal",
	12: "api.loneCRSessionGroupSessionsRefusal",
	13: "api.loneCRDeployRefusal",
	14: "api.loneCRDeliverySettingsRefusal",
	15: "api.loneCRBroadcastSessionsRefusal",
	16: "api.loneCRDismissedRefusal",
	17: "api.loneCRPinnedItemsRefusal",
	18: "api.loneCRInterruptTurnIDRefusal",
	19: "api.loneCRDesignGateArtifactRefusal",
	20: "api.loneCRProjectControllerSessionRefusal",
	21: "api.loneCRResultScreenshotsRefusal",
	22: "api.loneCRNewIssueSettingsRefusal",
}

// bodyActorEntrySymbols are the shared entry points into bearerSessionActor's unbound branch. The
// actor settingsWriter builds from ?session is no body's: its own refusal is the ?session row's,
// so only the actor a route hands it is a body actor.
var bodyActorEntrySymbols = map[string]bool{
	"api.server.requireActor":        true,
	"api.server.actorFrom":           true,
	"api.recordedActor":              true,
	"api.server.requestWriter":       true,
	"api.server.requireIssueDaemon":  true,
	"api.server.correctionActor":     true,
	"api.server.subscriptionRemover": true,
	"api.server.askFollowerActor":    true,
	settingsSession:                  true,
	unboundBodyActor:                 true,
}

var boundaryFunctions = map[string]bool{
	unboundBodyActor:  true,
	actSessionQuery:   true,
	actSessionReader:  true,
	settingsSession:   true,
	actSessionBody:    true,
	actSessionWarning: true,
}

var httpMethods = map[string]bool{
	http.MethodGet:    true,
	http.MethodHead:   true,
	http.MethodPost:   true,
	http.MethodPut:    true,
	http.MethodPatch:  true,
	http.MethodDelete: true,
}

// unionKinds are the body kinds whose request is each of the union's arms, by the prefix an
// entry's branch names an arm with.
var unionKinds = map[string]string{"bodyStateUnion": "state:", "bodyKindUnion": "kind:"}

// unreadFields are the fields of a route declaration the rule reads a route's mount, version,
// keyed and test-hook marks, handler and union arms from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979, routes.FieldNoRequestKey, routes.FieldBody}

const modelPath = report.ModulePath + "/internal/dispatch/model"

// classUnreadAtBase is the class of an entry whose field the base build reads on no branch of its
// route.
const classUnreadAtBase = "unread-at-base"

func run(pass *analysis.Pass, inventory string) error {
	c, ok := prepare(pass, inventory)
	if !ok {
		return nil
	}
	for _, found := range c.missing() {
		c.report(found, "reached identifier route/field/branch missing from %s: %s", c.inventoryPath, found.message)
	}
	for _, found := range c.unreached() {
		c.report(found, "inventory entry or side list disagrees with mounted source: %s", found.message)
	}
	for _, found := range c.unrefused() {
		c.report(found, "refuses entry whose write path does not reach its loneCR<Field>Refusal helper: %s", found.message)
	}
	return nil
}

// check is what the rule judges a pass of package api by: the inventory, the routes the server
// mounts and what the walk reaches from each.
type check struct {
	pass *analysis.Pass
	// inventoryPath is the inventory's path from the module directory, which a finding about an
	// entry names.
	inventoryPath string
	inventory     inventory
	graph         *graph
	mounted       map[string]routeFacts
	reaches       map[string]reach
}

// prepare reads the inventory and the route table of the pass and walks every mounted route,
// reporting what stops the rule from judging; ok is false where the pass is not api's or the rule
// cannot judge it.
func prepare(pass *analysis.Pass, inventoryFile string) (c *check, ok bool) {
	if pass.Pkg.Path() != routes.APIPackage {
		return nil, false
	}
	read := pass.ResultOf[routes.Analyzer].(*routes.Result)
	for unknown := range read.Table.Unread(unreadFields...) {
		report.Absence(pass, unknown.Pos(), "a route declaration whose mount, handler or body the rule cannot read: %s", unknown.Why)
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return nil, false
	}
	dirSite, _ := report.SiteOf(pass, files[0].Package)
	c = &check{pass: pass, inventoryPath: filepath.ToSlash(filepath.Join(filepath.Dir(dirSite.Path), inventoryFile))}
	file := filepath.Join(filepath.Dir(pass.Fset.File(files[0].Pos()).Name()), filepath.FromSlash(inventoryFile))
	raw, err := readStaged(file)
	if err != nil {
		report.Absence(pass, token.NoPos, "read %s: %v", c.inventoryPath, err)
		return nil, false
	}
	if c.inventory, err = readInventory(raw, c.inventoryPath); err != nil {
		report.Absence(pass, token.NoPos, "parse %s: %v", c.inventoryPath, err)
		return nil, false
	}
	if len(c.inventory.entries) == 0 {
		report.Absence(pass, token.NoPos, "%s holds no entries", c.inventoryPath)
		return nil, false
	}

	c.graph = newGraph(pass, files)
	gone := false
	for _, symbol := range []string{unboundBodyActor, actSessionQuery, actSessionBody} {
		if c.graph.named[symbol] == nil {
			gone = true
			report.Absence(pass, token.NoPos, "%s, a shared identifier boundary this guard walks to, is gone: point the guard at its replacement", symbol)
		}
	}
	if gone {
		return nil, false
	}

	declared := map[*routes.Declaration]*routes.Declared{}
	for index := range read.Declared {
		declared[read.Declared[index].Declaration] = &read.Declared[index]
	}
	c.mounted = map[string]routeFacts{}
	for _, route := range read.Table.Routes() {
		name := route.Name()
		if _, twice := c.mounted[name]; twice {
			continue
		}
		c.mounted[name] = newRouteFacts(route, declared[route.Declaration])
	}
	walk := newWalk(c.graph)
	params := c.graph.projectParams()
	c.reaches = make(map[string]reach, len(c.mounted))
	for _, name := range slices.Sorted(maps.Keys(c.mounted)) {
		facts := c.mounted[name]
		var handler *function
		if facts.declared != nil && facts.declared.Handler != nil {
			handler = c.graph.declared[facts.declared.Handler.Origin()]
		}
		if handler == nil {
			report.Reportf(pass, facts.at(), "the guard cannot resolve a handler for mounted route %s", name)
		}
		c.reaches[name] = walk.reach(handler, c.graph.scopedProjectParam(facts, params))
	}

	var sawBodyActor, sawActQuery, sawActBody, sawLabel, sawFieldSite bool
	for _, reach := range c.reaches {
		sawBodyActor = sawBodyActor || reach.functions[unboundBodyActor]
		sawActQuery = sawActQuery || reach.actSessionQueryReached() != ""
		sawActBody = sawActBody || reach.functions[actSessionBody]
		sawLabel = sawLabel || reach.readsLabel
		sawFieldSite = sawFieldSite || len(reach.sites) > 0
	}
	if !sawBodyActor || !sawActQuery || !sawActBody || !sawLabel || !sawFieldSite {
		report.Absence(pass, token.NoPos, "the walk went blind (bodyActor=%t actQuery=%t actBody=%t label=%t fieldSite=%t)",
			sawBodyActor, sawActQuery, sawActBody, sawLabel, sawFieldSite)
		return nil, false
	}
	return c, true
}

// readStaged reads file, a path beside api's sources. go vet reads the package from its directory,
// where the file is. Bazel's nogo hands a pass the package's declared Go sources alone and stages
// the rule's data (its BUILD.bazel) in the runfiles of the nogo binary that runs it, under the
// main repository's directory there (_main), at the path the file has from the working directory.
func readStaged(file string) ([]byte, error) {
	raw, err := os.ReadFile(file)
	if !errors.Is(err, os.ErrNotExist) {
		return raw, err
	}
	rel := file
	if filepath.IsAbs(file) {
		wd, wdErr := os.Getwd()
		if wdErr != nil {
			return nil, fmt.Errorf("%w; the working directory, to find it in the runfiles: %w", err, wdErr)
		}
		if rel, wdErr = filepath.Rel(wd, file); wdErr != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("%w; and it is outside the working directory %s, so no runfiles path names it", err, wd)
		}
	}
	staged := filepath.Join(os.Args[0]+".runfiles", "_main", rel)
	raw, stagedErr := os.ReadFile(staged)
	if stagedErr != nil {
		return nil, fmt.Errorf("%w; nor in the runfiles: %w", err, stagedErr)
	}
	return raw, nil
}

// finding is one thing the rule reports: at a route's declaration (pos), or at an entry or side
// list item of the inventory (site).
type finding struct {
	pos     token.Pos
	site    report.Site
	message string
}

func (c *check) report(found finding, format string, args ...any) {
	if found.pos.IsValid() {
		report.Reportf(c.pass, found.pos, format, args...)
		return
	}
	if err := report.At(c.pass, found.site, format, args...); err != nil {
		report.Absence(c.pass, token.NoPos, format, args...)
	}
}

// inventory is the part of the inventory the rule reads, each entry and side list item with its
// place in the file.
type inventory struct {
	entries          []entry
	unconsumedInputs []sideRoute
	unchangedReaders []sideReader
	notInventoried   []sideRoute
}

type entry struct {
	ID       string `json:"id"`
	Row      int    `json:"row"`
	Method   string `json:"method"`
	Pattern  string `json:"pattern"`
	Version  int    `json:"version"`
	Field    string `json:"field"`
	Branch   string `json:"branch"`
	Class    string `json:"class"`
	Keyed    bool   `json:"keyed"`
	TestHook bool   `json:"testHook"`
	site     report.Site
}

type sideRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Field   string `json:"field"`
	Branch  string `json:"branch"`
	site    report.Site
}

// itemKind is what a notInventoried item says of its route, by its field.
type itemKind uint8

const (
	// itemBuiltActor, no field or actor.id: the route hands its body-actor entry points only nil or
	// an actor the walk proves the server built (prover.built), so no request names the actor.
	itemBuiltActor itemKind = iota
	// itemPathValue, path:<name>: a raw path value outside the warning-stage inventory, recorded
	// for its reader; the rule holds it to its mount alone.
	itemPathValue
	// itemHelperValue, any other field: the route hands each refusal helper whose first argument
	// names that field only values the walk proves nil (prover.valuesNil).
	itemHelperValue
)

func (r sideRoute) kind() itemKind {
	switch {
	case r.Field == "" || r.Field == "actor.id":
		return itemBuiltActor
	case strings.HasPrefix(r.Field, "path:"):
		return itemPathValue
	}
	return itemHelperValue
}

type sideReader struct {
	Kind    string `json:"kind"`
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	site    report.Site
}

func (e *entry) locate(site report.Site)      { e.site = site }
func (r *sideRoute) locate(site report.Site)  { r.site = site }
func (r *sideReader) locate(site report.Site) { r.site = site }

// readInventory decodes raw, the inventory at path (from the module directory), recording where
// each element of the lists the rule reads starts.
func readInventory(raw []byte, path string) (inventory, error) {
	var read inventory
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if opening, err := decoder.Token(); err != nil {
		return read, err
	} else if opening != json.Delim('{') {
		return read, errors.New("the inventory is no JSON object")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return read, err
		}
		switch key {
		case "entries":
			read.entries, err = elements[entry](decoder, raw, path)
		case "unconsumedInputs":
			read.unconsumedInputs, err = elements[sideRoute](decoder, raw, path)
		case "unchangedReaders":
			read.unchangedReaders, err = elements[sideReader](decoder, raw, path)
		case "notInventoried":
			read.notInventoried, err = elements[sideRoute](decoder, raw, path)
		default:
			var skipped json.RawMessage
			err = decoder.Decode(&skipped)
		}
		if err != nil {
			return read, fmt.Errorf("%v: %w", key, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return read, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return read, errors.New("the inventory holds data after its object")
	}
	return read, nil
}

// elements decodes the JSON array the decoder is at, each element at the place in raw where it
// starts; null is no element.
func elements[T any, P interface {
	*T
	locate(report.Site)
}](decoder *json.Decoder, raw []byte, path string) ([]T, error) {
	opening, err := decoder.Token()
	if err != nil || opening == nil {
		return nil, err
	}
	if opening != json.Delim('[') {
		return nil, fmt.Errorf("%v is no array", opening)
	}
	var list []T
	for decoder.More() {
		start := int(decoder.InputOffset())
		for start < len(raw) && strings.IndexByte(" \t\r\n,", raw[start]) >= 0 {
			start++
		}
		var element T
		if err := decoder.Decode(&element); err != nil {
			return nil, err
		}
		lineStart := bytes.LastIndexByte(raw[:start], '\n') + 1
		P(&element).locate(report.Site{Path: path, Line: bytes.Count(raw[:start], []byte("\n")) + 1, Column: start - lineStart + 1})
		list = append(list, element)
	}
	_, err = decoder.Token()
	return list, err
}

// routeFacts is what the rule reads of a mounted route.
type routeFacts struct {
	route    routes.Route
	declared *routes.Declared
	version  int
	keyed    bool
	testHook bool
	// actorArms are the arms of a state or kind union whose type carries an actor, sorted.
	actorArms []string
	// armPrefix is the prefix an entry's branch names a union's arm with.
	armPrefix string
}

func newRouteFacts(route routes.Route, declared *routes.Declared) routeFacts {
	facts := routeFacts{route: route, declared: declared, version: 1, keyed: route.Keyed(), testHook: route.Declaration.TestHook}
	if route.V2 {
		facts.version = 2
	}
	prefix, union := unionKinds[route.Declaration.BodyKind]
	if !union {
		return facts
	}
	facts.armPrefix = prefix
	if declared == nil {
		return facts
	}
	for index, arm := range route.Declaration.Arms {
		if index < len(declared.Arms) && carriesActor(declared.Arms[index], map[types.Type]bool{}) {
			facts.actorArms = append(facts.actorArms, arm.Value)
		}
	}
	return facts
}

// at is the route's declaration.
func (f routeFacts) at() token.Pos {
	if f.declared == nil {
		return token.NoPos
	}
	return f.declared.Call.Pos()
}

// carriesActor reports whether request, a union arm's type, carries a JSON member actor of type
// model.Actor or a pointer to one: a pointer is read through, and an embedded field that names no
// JSON member is read through, since a member it promotes is a member of the request body.
func carriesActor(request types.Type, seen map[types.Type]bool) bool {
	request = throughPointers(request)
	structure, ok := request.Underlying().(*types.Struct)
	if !ok || seen[request] {
		return false
	}
	seen[request] = true
	for index := range structure.NumFields() {
		field := structure.Field(index)
		name, _, _ := strings.Cut(reflect.StructTag(structure.Tag(index)).Get("json"), ",")
		if field.Embedded() && name == "" {
			if carriesActor(field.Type(), seen) {
				return true
			}
			continue
		}
		if name != "actor" {
			continue
		}
		if named, ok := types.Unalias(throughPointers(field.Type())).(*types.Named); ok && named.Obj().Name() == "Actor" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == modelPath {
			return true
		}
	}
	return false
}

func throughPointers(t types.Type) types.Type {
	for {
		pointer, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return t
		}
		t = pointer.Elem()
	}
}

func helperRows() map[string][]int {
	rows := map[string][]int{}
	for row, helper := range refusalHelpers {
		rows[helper] = append(rows[helper], row)
	}
	for helper := range rows {
		slices.Sort(rows[helper])
	}
	return rows
}

func (c *check) missing() []finding {
	byRoute := map[string][]entry{}
	for _, entry := range c.inventory.entries {
		if entry.Class == classUnreadAtBase {
			continue
		}
		name := entry.Method + " " + entry.Pattern
		byRoute[name] = append(byRoute[name], entry)
	}
	builtActorItems := map[string]bool{}
	siteItems := map[string]map[string]bool{}
	for _, item := range c.inventory.notInventoried {
		name := item.Method + " " + item.Pattern
		switch item.kind() {
		case itemBuiltActor:
			builtActorItems[name] = true
		case itemHelperValue:
			if siteItems[name] == nil {
				siteItems[name] = map[string]bool{}
			}
			siteItems[name][item.Field] = true
		}
	}
	helpers := helperRows()

	var missing []finding
	for _, name := range slices.Sorted(maps.Keys(c.mounted)) {
		facts := c.mounted[name]
		reach := c.reaches[name]
		routeEntries := byRoute[name]
		add := func(format string, args ...any) {
			missing = append(missing, finding{pos: facts.at(), message: fmt.Sprintf(format, args...)})
		}

		if reach.functions[unboundBodyActor] && !hasRow(routeEntries, 1) {
			if !(builtActorItems[name] && reach.allOuterActorsBuilt()) {
				add("%s: reaches %s (body actor.id) with no row-1 inventory entry", name, unboundBodyActor)
			}
		}

		if reached := reach.actSessionQueryReached(); reached != "" {
			if facts.route.Method == http.MethodGet {
				if !hasRowField(routeEntries, 2, "?session") {
					add("%s: reaches %s (?session) with no row-2 GET entry", name, reached)
				}
				headName := http.MethodHead + " " + facts.route.Pattern
				if !hasRowField(byRoute[headName], 2, "?session") {
					add("%s: GET mount reaches %s (?session) with no row-2 HEAD entry", headName, reached)
				}
			} else if !hasRowField(routeEntries, 2, "?session") {
				add("%s: reaches %s (?session) with no row-2 entry", name, reached)
			}
		}

		if reach.functions[actSessionBody] && !hasBodyActEntry(routeEntries) {
			add("%s: reaches %s (body act actor.id) with no row-2 body-actor entry", name, actSessionBody)
		}

		if reach.readsLabel {
			if !hasRow(routeEntries, 6) {
				add("%s: reads label filter with no row-6 entry", name)
			}
			if facts.route.Method == http.MethodGet {
				headName := http.MethodHead + " " + facts.route.Pattern
				if !hasRow(byRoute[headName], 6) {
					add("%s: GET mount reads label filter with no row-6 HEAD entry", headName)
				}
			}
		}

		for _, reached := range reach.sortedSites() {
			if siteCovered(reached, routeEntries, helpers) {
				continue
			}
			if siteItems[name][reached.named] && reached.helper != "" && reach.siteNil[reached] {
				continue
			}
			add("%s: reaches %s at %s with no matching inventory entry", name, reached.describe(), reached.where)
		}

		if len(facts.actorArms) > 0 && (reach.functions[unboundBodyActor] || reach.functions[actSessionBody]) {
			for _, arm := range facts.actorArms {
				if !hasActorArmEntry(routeEntries, facts.armPrefix+arm) {
					add("%s: union arm %s%s carries an actor with no row-1 or row-2 actor entry", name, facts.armPrefix, arm)
				}
			}
		}
	}
	return missing
}

func (c *check) unreached() []finding {
	helpers := helperRows()
	getEntries := map[string]report.Site{}
	headEntries := map[string]report.Site{}
	var getKeys, headKeys []string
	seenIDs := map[string]bool{}
	seenKeys := map[string]bool{}

	var issues []finding
	for _, entry := range c.inventory.entries {
		add := func(format string, args ...any) {
			issues = append(issues, finding{site: entry.site, message: fmt.Sprintf(format, args...)})
		}
		if seenIDs[entry.ID] {
			add("duplicate inventory id %s", entry.ID)
		}
		seenIDs[entry.ID] = true
		key := entry.Method + " " + entry.Pattern + "|" + entry.Field + "|" + entry.Branch
		if seenKeys[key] {
			add("duplicate inventory key %s (%s)", key, entry.ID)
		}
		seenKeys[key] = true

		mountName := entry.Method + " " + entry.Pattern
		pairKey := entry.Pattern + "|" + entry.Field + "|" + entry.Branch + "|" + strconv.Itoa(entry.Row)
		if entry.Method == http.MethodHead {
			mountName = http.MethodGet + " " + entry.Pattern
			if _, seen := headEntries[pairKey]; !seen {
				headEntries[pairKey] = entry.site
				headKeys = append(headKeys, pairKey)
			}
		} else if entry.Method == http.MethodGet {
			if _, seen := getEntries[pairKey]; !seen {
				getEntries[pairKey] = entry.site
				getKeys = append(getKeys, pairKey)
			}
		}

		facts, served := c.mounted[mountName]
		if !served {
			add("%s (%s %s): route is not mounted", entry.ID, entry.Method, entry.Pattern)
			continue
		}
		if entry.Version != facts.version {
			add("%s: version=%d, mounted version is %d", entry.ID, entry.Version, facts.version)
		}
		wantKeyed := entry.Method != http.MethodHead && facts.keyed
		if entry.Keyed != wantKeyed {
			add("%s: keyed=%t, keyedMethod=%t", entry.ID, entry.Keyed, wantKeyed)
		}
		if entry.TestHook != facts.testHook {
			add("%s: testHook=%t, mounted testHook=%t", entry.ID, entry.TestHook, facts.testHook)
		}
		if (entry.Method == http.MethodGet || entry.Method == http.MethodHead) && entry.Class != "reads" {
			add("%s: %s entry has class %q, want reads", entry.ID, entry.Method, entry.Class)
		}
		if entry.Method != http.MethodGet && entry.Method != http.MethodHead && entry.Class == "reads" {
			add("%s: %s entry has class reads", entry.ID, entry.Method)
		}
		if entry.Class != classUnreadAtBase && !entryReachedInSource(entry, c.reaches[mountName], helpers) {
			add("%s (%s %s field=%s row=%d): handler does not reach this boundary in source",
				entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Row)
		}
	}

	for _, key := range getKeys {
		if _, paired := headEntries[key]; !paired {
			issues = append(issues, finding{site: getEntries[key], message: fmt.Sprintf("GET entry %s has no matching HEAD entry", key)})
		}
	}
	for _, key := range headKeys {
		if _, paired := getEntries[key]; !paired {
			issues = append(issues, finding{site: headEntries[key], message: fmt.Sprintf("HEAD entry %s has no matching GET entry", key)})
		}
	}

	for _, reader := range c.inventory.unchangedReaders {
		if !httpMethods[reader.Method] {
			continue
		}
		mountName := reader.Method + " " + reader.Pattern
		if reader.Method == http.MethodHead {
			mountName = http.MethodGet + " " + reader.Pattern
		}
		if _, served := c.mounted[mountName]; !served {
			issues = append(issues, finding{site: reader.site, message: fmt.Sprintf("unchangedReaders: %s %s is not mounted", reader.Method, reader.Pattern)})
			continue
		}
		reach := c.reaches[mountName]
		if reader.Kind == "boundary-removed" &&
			(reach.actSessionQueryReached() != "" || reach.functions[actSessionBody] || reach.functions[unboundBodyActor]) {
			issues = append(issues, finding{site: reader.site, message: fmt.Sprintf("unchangedReaders: %s %s is listed as boundary-removed but still reaches an actor/act-session boundary", reader.Method, reader.Pattern)})
		}
	}

	for _, item := range c.inventory.unconsumedInputs {
		if !httpMethods[item.Method] {
			continue
		}
		if _, served := c.mounted[item.Method+" "+item.Pattern]; !served {
			issues = append(issues, finding{site: item.site, message: fmt.Sprintf("unconsumedInputs: %s %s (%s) is not mounted", item.Method, item.Pattern, item.Branch)})
		}
	}

	for _, item := range c.inventory.notInventoried {
		if !httpMethods[item.Method] {
			continue
		}
		name := item.Method + " " + item.Pattern
		if _, served := c.mounted[name]; !served {
			issues = append(issues, finding{site: item.site, message: fmt.Sprintf("notInventoried: %s is not mounted", name)})
			continue
		}
		reach := c.reaches[name]
		add := func(format string, args ...any) {
			issues = append(issues, finding{site: item.site, message: fmt.Sprintf(format, args...)})
		}
		switch item.kind() {
		case itemBuiltActor:
			if item.Field != "" && !reach.functions[unboundBodyActor] {
				add("notInventoried: %s no longer reaches %s", name, unboundBodyActor)
			}
			if reach.functions[unboundBodyActor] && !reach.allOuterActorsBuilt() {
				add("notInventoried: %s hands %s an actor the walk does not prove nil or built by the server, at %s",
					name, unboundBodyActor, strings.Join(reach.unproven, ", "))
			}
		case itemHelperValue:
			named := false
			for _, reached := range reach.sortedSites() {
				if reached.helper == "" || reached.named != item.Field {
					continue
				}
				named = true
				if !reach.siteNil[reached] {
					add("notInventoried: %s hands %s at %s a value of %s the walk does not prove nil", name, reached.helper, reached.where, item.Field)
				}
			}
			if !named {
				add("notInventoried: %s no longer reaches a refusal helper of %s", name, item.Field)
			}
		}
	}
	return issues
}

func (c *check) unrefused() []finding {
	var unrefused []finding
	for _, entry := range c.inventory.entries {
		if entry.Class != "refuses" {
			continue
		}
		helper, known := refusalHelpers[entry.Row]
		if !known {
			unrefused = append(unrefused, finding{site: entry.site, message: fmt.Sprintf("%s (%s %s row=%d): no refusal helper mapped for row", entry.ID, entry.Method, entry.Pattern, entry.Row)})
			continue
		}
		if !c.reaches[entry.Method+" "+entry.Pattern].helpers[helper] {
			reason := "write path does not call " + helper
			if c.graph.named[helper] == nil {
				reason = helper + " is not declared yet"
			}
			unrefused = append(unrefused, finding{site: entry.site, message: fmt.Sprintf("%s (%s %s field=%s branch=%s): %s",
				entry.ID, entry.Method, entry.Pattern, entry.Field, entry.Branch, reason)})
		}
	}
	return unrefused
}

func entryReachedInSource(entry entry, reach reach, helpers map[string][]int) bool {
	switch entry.Row {
	case 1:
		return reach.functions[unboundBodyActor]
	case 2:
		if strings.HasSuffix(entry.Field, "actor.id") {
			return reach.functions[actSessionBody] || reach.functions[actSessionWarning]
		}
		return reach.actSessionQueryReached() != ""
	case 6:
		return reach.readsLabel
	default:
		return slices.ContainsFunc(reach.sites, func(reached site) bool { return siteMatchesEntry(reached, entry, helpers) })
	}
}

func hasRow(entries []entry, row int) bool {
	return slices.ContainsFunc(entries, func(entry entry) bool { return entry.Row == row })
}

func hasRowField(entries []entry, row int, field string) bool {
	return slices.ContainsFunc(entries, func(entry entry) bool { return entry.Row == row && entry.Field == field })
}

func hasBodyActEntry(entries []entry) bool {
	return slices.ContainsFunc(entries, func(entry entry) bool { return entry.Row == 2 && strings.HasSuffix(entry.Field, "actor.id") })
}

func hasActorArmEntry(entries []entry, arm string) bool {
	return slices.ContainsFunc(entries, func(entry entry) bool {
		return (entry.Row == 1 || (entry.Row == 2 && strings.HasSuffix(entry.Field, "actor.id"))) &&
			slices.Contains(strings.Split(entry.Branch, "/"), arm)
	})
}

func normalizeInventoryField(field string) string {
	field = strings.TrimPrefix(field, "?")
	field = strings.TrimPrefix(field, "form:")
	field = strings.TrimPrefix(field, "path:")
	return strings.ReplaceAll(field, "[]", "")
}

func fieldMatches(inventoryField, siteField string) bool {
	norm := normalizeInventoryField(inventoryField)
	return norm == siteField || strings.HasSuffix(norm, "."+siteField)
}

func siteCovered(site site, entries []entry, helpers map[string][]int) bool {
	return slices.ContainsFunc(entries, func(entry entry) bool { return siteMatchesEntry(site, entry, helpers) })
}

func siteMatchesEntry(site site, entry entry, helpers map[string][]int) bool {
	if entry.Row <= 2 {
		return false
	}
	if site.helper != "" {
		return slices.Contains(helpers[site.helper], entry.Row)
	}
	if site.field == "" {
		return true
	}
	return fieldMatches(entry.Field, site.field)
}

// function is one function body of api's non-test files: a declared function or method, or a
// function literal.
type function struct {
	name string
	body *ast.BlockStmt
	// object is a declared function's; literal is a function literal's.
	object  *types.Func
	literal *ast.FuncLit
}

// graph is the functions of api's non-test files and how a call reaches them.
type graph struct {
	pass     *analysis.Pass
	info     *types.Info
	named    map[string]*function
	declared map[*types.Func]*function
	literals map[*ast.FuncLit]*function
	// stored are the functions api stores in each variable or struct field, which a call through
	// it runs.
	stored map[*types.Var][]*function
	// concrete are api's named types that are no interface, the candidates for an interface method
	// call.
	concrete        []types.Type
	implementations map[*types.Func][]*function
}

func newGraph(pass *analysis.Pass, files []*ast.File) *graph {
	g := &graph{
		pass:            pass,
		info:            pass.TypesInfo,
		named:           map[string]*function{},
		declared:        map[*types.Func]*function{},
		literals:        map[*ast.FuncLit]*function{},
		stored:          map[*types.Var][]*function{},
		implementations: map[*types.Func][]*function{},
	}
	scope := pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() || types.IsInterface(typeName.Type()) || strings.HasSuffix(pass.Fset.File(typeName.Pos()).Name(), "_test.go") {
			continue
		}
		if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
			g.concrete = append(g.concrete, named, types.NewPointer(named))
		}
	}
	for _, file := range files {
		g.addFile(file)
	}
	for _, file := range files {
		g.addStored(file)
	}
	return g
}

// addFile registers every function, method and function literal file declares, including the
// literals in package-level declarations (var decode = func(...) {...}), which a call through the
// variable runs like any other stored function.
func (g *graph) addFile(file *ast.File) {
	pkg := file.Name.Name
	for _, declared := range file.Decls {
		switch decl := declared.(type) {
		case *ast.GenDecl:
			g.addLiterals(decl, "package "+pkg)
		case *ast.FuncDecl:
			if decl.Body == nil {
				continue
			}
			object, ok := g.info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			fn := &function{name: functionName(object), body: decl.Body, object: object}
			g.named[fn.name] = fn
			g.declared[object] = fn
			g.addLiterals(decl.Body, fn.name)
		}
	}
}

// addLiterals registers every function literal inside node, naming each after where it is.
func (g *graph) addLiterals(node ast.Node, where string) {
	ast.Inspect(node, func(node ast.Node) bool {
		if lit, ok := node.(*ast.FuncLit); ok {
			g.literals[lit] = &function{name: fmt.Sprintf("the function literal at %s in %s", g.line(lit), where), body: lit.Body, literal: lit}
		}
		return true
	})
}

// line names node by its file, from the module directory, and its line.
func (g *graph) line(node ast.Node) string {
	site, _ := report.SiteOf(g.pass, node.Pos())
	return site.Path + ":" + strconv.Itoa(site.Line)
}

// functionName is a declared function's name as the rule reports it: api.bearerSessionActor,
// api.server.actingPerson.
func functionName(fn *types.Func) string {
	name := fn.Pkg().Name() + "."
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			name += named.Obj().Name() + "."
		}
	}
	return name + fn.Name()
}

// addStored records the functions file stores in a variable or a struct field: assigned, declared
// with one, or written into a struct literal.
func (g *graph) addStored(file *ast.File) {
	store := func(target types.Object, value ast.Expr) {
		variable, ok := target.(*types.Var)
		if !ok {
			return
		}
		if functions := g.functionValue(value); len(functions) > 0 {
			variable = variable.Origin()
			g.stored[variable] = append(g.stored[variable], functions...)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				break
			}
			for index, value := range n.Rhs {
				switch target := ast.Unparen(n.Lhs[index]).(type) {
				case *ast.Ident:
					if object := g.info.Defs[target]; object != nil {
						store(object, value)
					} else {
						store(g.info.Uses[target], value)
					}
				case *ast.SelectorExpr:
					if selection, ok := g.info.Selections[target]; ok {
						store(selection.Obj(), value)
					} else {
						store(g.info.Uses[target.Sel], value)
					}
				}
			}
		case *ast.ValueSpec:
			for index, value := range n.Values {
				if index < len(n.Names) {
					store(g.info.Defs[n.Names[index]], value)
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok {
				store(g.info.Uses[key], n.Value)
			}
		}
		return true
	})
}

// functionValue is what calling value would run: a function literal, or a function or method
// named as a value.
func (g *graph) functionValue(value ast.Expr) []*function {
	switch v := ast.Unparen(value).(type) {
	case *ast.FuncLit:
		if fn, ok := g.literals[v]; ok {
			return []*function{fn}
		}
	case *ast.Ident:
		if fn, ok := g.info.Uses[v].(*types.Func); ok {
			return g.funcTargets(fn)
		}
	case *ast.SelectorExpr:
		if selection, ok := g.info.Selections[v]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() != types.FieldVal {
				return g.funcTargets(fn)
			}
		} else if fn, ok := g.info.Uses[v.Sel].(*types.Func); ok {
			return g.funcTargets(fn)
		}
	}
	return nil
}

// funcTargets is api's bodies a call of fn runs: its own, or, for an interface method, every
// method of api's types that implements it.
func (g *graph) funcTargets(fn *types.Func) []*function {
	fn = fn.Origin()
	receiver := fn.Signature().Recv()
	if receiver == nil || !types.IsInterface(receiver.Type()) {
		if body, ok := g.declared[fn]; ok {
			return []*function{body}
		}
		return nil
	}
	if implementations, ok := g.implementations[fn]; ok {
		return implementations
	}
	var implementations []*function
	iface, _ := receiver.Type().Underlying().(*types.Interface)
	for _, candidate := range g.concrete {
		if iface == nil || !types.Implements(candidate, iface) {
			continue
		}
		object, _, _ := types.LookupFieldOrMethod(candidate, true, fn.Pkg(), fn.Name())
		method, ok := object.(*types.Func)
		if !ok {
			continue
		}
		if body, ok := g.declared[method.Origin()]; ok && !slices.Contains(implementations, body) {
			implementations = append(implementations, body)
		}
	}
	g.implementations[fn] = implementations
	return implementations
}

type boundKind uint8

const (
	boundUnknown boundKind = iota
	boundText
	boundLiteral
	boundNil
)

// boundValue is what the walk knows a parameter holds: a string, a composite literal or nil.
type boundValue struct {
	kind    boundKind
	text    string
	literal *ast.CompositeLit
}

func (v boundValue) key() string {
	switch v.kind {
	case boundText:
		return "s:" + strconv.Quote(v.text)
	case boundLiteral:
		return "l:" + strconv.Itoa(int(v.literal.Pos()))
	case boundNil:
		return "nil"
	default:
		return ""
	}
}

type bindings map[*types.Var]boundValue

func (b bindings) clone() bindings {
	if len(b) == 0 {
		return nil
	}
	return maps.Clone(b)
}

func (b bindings) key() string {
	if len(b) == 0 {
		return ""
	}
	parts := make([]string, 0, len(b))
	for variable, value := range b {
		if value.kind == boundUnknown {
			continue
		}
		parts = append(parts, strconv.Itoa(int(variable.Pos()))+"="+value.key())
	}
	slices.Sort(parts)
	return strings.Join(parts, ";")
}

// node is a function the walk runs with what it knows of its parameters.
type node struct {
	fn  *function
	env bindings
}

type nodeKey struct {
	fn  *function
	env string
}

func (n node) key() nodeKey {
	return nodeKey{n.fn, n.env.key()}
}

// site is a call of warnOfALoneCR, by the field it names ("" where the walk cannot resolve it), or
// of a refusal helper, by the field its first argument names where that is a string the walk
// resolves (named), and where it is.
type site struct {
	helper string
	field  string
	named  string
	where  string
}

func (s site) describe() string {
	if s.helper != "" {
		return s.helper
	}
	if s.field == "" {
		return identifierWarning + "(<dynamic>)"
	}
	return fmt.Sprintf("%s(%q)", identifierWarning, s.field)
}

// step is what one function's own body does, with what the walk knows of its parameters: the
// functions it runs next, and each call that runs one (calls), which a proof reads a parameter's
// value through (prover).
type step struct {
	next        []node
	calls       []edge
	sites       []site
	helperCalls []helperCall
	helpers     []string
	readsLabel  bool
	actorCalls  []actorCall
}

// edge is a call of the function to runs, by call; call is nil where to runs from no call of the
// walked body: a function literal created there, or a function handed on as a value.
type edge struct {
	to   node
	call *ast.CallExpr
}

// helperCall is a call of a refusal helper outside the boundaries, and the site it is.
type helperCall struct {
	site site
	call *ast.CallExpr
}

// actorCall is a call of a body-actor entry point from outside them, an outer call, whose actor
// a route's notInventoried item holds to nil or to a value the server builds.
type actorCall struct {
	call   *ast.CallExpr
	callee *types.Func
}

// reach is what a route's handler reaches. Of its outer calls of a body-actor entry point
// (outerActors), outerNilActor hand it nil and outerBuiltActor a value the walk proves the server
// built (prover.built); unproven names where each other one is. siteNil is, for each refusal
// helper site, whether the walk proves every value its every call there hands it nil.
type reach struct {
	functions       map[string]bool
	helpers         map[string]bool
	sites           []site
	readsLabel      bool
	outerActors     int
	outerNilActor   int
	outerBuiltActor int
	unproven        []string
	siteNil         map[site]bool
}

// allOuterActorsBuilt is whether the route hands its body-actor entry points only nil or a value
// the walk proves the server built: an actor no request names.
func (r reach) allOuterActorsBuilt() bool {
	return r.outerActors > 0 && r.outerActors == r.outerNilActor+r.outerBuiltActor
}

// actSessionQueryReached names the ?session boundary the route reaches: actingPerson, or else
// actingPersonWithCredential, which reads ?session for actingPerson and which a route may call
// itself, or else settingsWriter; "" for none.
func (r reach) actSessionQueryReached() string {
	switch {
	case r.functions[actSessionQuery]:
		return actSessionQuery
	case r.functions[actSessionReader]:
		return actSessionReader
	case r.functions[settingsSession]:
		return settingsSession
	}
	return ""
}

func (r reach) sortedSites() []site {
	seen := map[site]bool{}
	var unique []site
	for _, reached := range r.sites {
		if !seen[reached] {
			seen[reached] = true
			unique = append(unique, reached)
		}
	}
	slices.SortFunc(unique, func(a, b site) int {
		if a.where != b.where {
			return strings.Compare(a.where, b.where)
		}
		if a.helper != b.helper {
			return strings.Compare(a.helper, b.helper)
		}
		return strings.Compare(a.field, b.field)
	})
	return unique
}

type walk struct {
	graph    *graph
	params   map[*function][]*types.Var
	relevant map[*function]map[*types.Var]bool
	steps    map[nodeKey]*step
	// owners and writes are a variable's function and where it is written, and guards each
	// function's calls a guard comes before, which every route's proofs read (prover).
	owners map[*types.Var]owner
	writes map[*types.Var][]write
	guards map[*function]map[ast.Node]bool
}

func newWalk(g *graph) *walk {
	return &walk{
		graph:    g,
		params:   map[*function][]*types.Var{},
		relevant: map[*function]map[*types.Var]bool{},
		steps:    map[nodeKey]*step{},
	}
}

// reach walks from handler, nil where the route resolves to none, and then judges each outer
// call of a body-actor entry point and each refusal helper call it ran by what the route hands it
// (prover). scoped is the path parameter the route's project check resolves for a caller whose
// credential names a project (scopedProjectParam), "" for none.
func (w *walk) reach(handler *function, scoped string) reach {
	reach := reach{
		functions: map[string]bool{},
		helpers:   map[string]bool{},
		siteNil:   map[site]bool{},
	}
	if handler == nil {
		return reach
	}
	visited := map[nodeKey]bool{}
	callers := map[nodeKey][]caller{}
	var order []node
	queue := []node{{fn: handler}}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		key := current.key()
		if visited[key] {
			continue
		}
		visited[key] = true
		order = append(order, current)
		reach.functions[current.fn.name] = true
		if refusalHelperPattern.MatchString(current.fn.name) {
			reach.helpers[current.fn.name] = true
		}

		step := w.step(current)
		reach.sites = append(reach.sites, step.sites...)
		for _, helper := range step.helpers {
			reach.helpers[helper] = true
		}
		reach.readsLabel = reach.readsLabel || step.readsLabel
		for _, called := range step.calls {
			callers[called.to.key()] = append(callers[called.to.key()], caller{from: current, call: called.call})
		}
		queue = append(queue, step.next...)
	}

	proof := &prover{walk: w, callers: callers, seen: map[proofKey]bool{}, scoped: scoped}
	for _, current := range order {
		step := w.steps[current.key()]
		for _, called := range step.actorCalls {
			reach.outerActors++
			switch {
			case passesNilActor(w.graph.info, called.callee, called.call):
				reach.outerNilActor++
			case proof.actorBuilt(current, called):
				reach.outerBuiltActor++
			default:
				reach.unproven = append(reach.unproven, w.graph.line(called.call))
			}
		}
		for _, called := range step.helperCalls {
			proven := proof.valuesNil(current, called.call)
			if held, seen := reach.siteNil[called.site]; seen {
				proven = proven && held
			}
			reach.siteNil[called.site] = proven
		}
	}
	slices.Sort(reach.unproven)
	reach.unproven = slices.Compact(reach.unproven)
	return reach
}

func (w *walk) step(current node) *step {
	key := current.key()
	if cached, ok := w.steps[key]; ok {
		return cached
	}
	step := &step{}
	w.steps[key] = step
	walker := &stepWalker{
		walk:        w,
		fn:          current.fn,
		env:         current.env.clone(),
		rangeSource: map[*types.Var]*ast.CompositeLit{},
		step:        step,
		seenNext:    map[nodeKey]bool{},
	}
	walker.walkStmts(current.fn.body.List)
	return step
}

type stepWalker struct {
	walk        *walk
	fn          *function
	env         bindings
	rangeSource map[*types.Var]*ast.CompositeLit
	step        *step
	seenNext    map[nodeKey]bool
}

// addNext walks fn next with env, run by call (nil where no call of this body runs it), and keeps
// the edge however many calls run the same node.
func (s *stepWalker) addNext(fn *function, env bindings, call *ast.CallExpr) {
	if fn == nil {
		return
	}
	next := node{fn: fn, env: env}
	s.step.calls = append(s.step.calls, edge{to: next, call: call})
	key := next.key()
	if s.seenNext[key] {
		return
	}
	s.seenNext[key] = true
	s.step.next = append(s.step.next, next)
}

func (s *stepWalker) walkStmts(list []ast.Stmt) bool {
	for _, stmt := range list {
		if s.walkStmt(stmt) {
			return true
		}
	}
	return false
}

// walkStmt walks stmt and reports whether it ends the function.
func (s *stepWalker) walkStmt(stmt ast.Stmt) bool {
	if stmt == nil {
		return false
	}
	switch node := stmt.(type) {
	case *ast.ReturnStmt:
		for _, result := range node.Results {
			s.inspect(result)
		}
		return true
	case *ast.BlockStmt:
		return s.walkStmts(node.List)
	case *ast.IfStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.inspect(node.Cond)
		if verdict, known := s.truth(node.Cond); known {
			if verdict {
				return s.walkStmts(node.Body.List)
			}
			return s.walkStmt(node.Else)
		}
		// Each arm starts from the bindings before the if, so one arm's writes cannot prune the other.
		saved := s.env.clone()
		thenEnded := s.walkStmts(node.Body.List)
		afterThen := s.env
		s.env = saved.clone()
		elseEnded := s.walkStmt(node.Else)
		afterElse := s.env
		s.env = joinBindings(afterThen, thenEnded, afterElse, elseEnded)
		return thenEnded && elseEnded
	case *ast.RangeStmt:
		s.inspect(node.X)
		s.recordRange(node)
		s.forgetWrittenIn(node.Body)
		s.walkStmts(node.Body.List)
		return false
	case *ast.ForStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.forgetWrittenIn(node.Body)
		if node.Post != nil {
			s.forgetWrittenIn(node.Post)
		}
		s.inspect(node.Cond)
		s.walkStmts(node.Body.List)
		if node.Post != nil {
			s.walkStmt(node.Post)
		}
		return false
	case *ast.SwitchStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.inspect(node.Tag)
		s.walkClauses(node.Body)
		return false
	case *ast.TypeSwitchStmt:
		if node.Init != nil {
			s.walkStmt(node.Init)
		}
		s.walkStmt(node.Assign)
		s.walkClauses(node.Body)
		return false
	case *ast.SelectStmt:
		s.walkClauses(node.Body)
		return false
	case *ast.LabeledStmt:
		return s.walkStmt(node.Stmt)
	case *ast.AssignStmt:
		for _, rhs := range node.Rhs {
			s.inspect(rhs)
		}
		for _, lhs := range node.Lhs {
			s.forgetRoot(lhs)
			s.inspect(lhs)
		}
		return false
	case *ast.IncDecStmt:
		s.forgetRoot(node.X)
		s.inspect(node.X)
		return false
	default:
		s.inspect(stmt)
		return false
	}
}

func joinBindings(a bindings, aEnded bool, b bindings, bEnded bool) bindings {
	switch {
	case aEnded && bEnded:
		return nil
	case aEnded:
		return b
	case bEnded:
		return a
	}
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	joined := bindings{}
	for variable, av := range a {
		if bv, ok := b[variable]; ok && av.key() == bv.key() {
			joined[variable] = av
		}
	}
	return joined
}

func (s *stepWalker) walkClauses(body *ast.BlockStmt) {
	if body == nil {
		return
	}
	saved := s.env.clone()
	for _, stmt := range body.List {
		s.env = saved.clone()
		switch clause := stmt.(type) {
		case *ast.CaseClause:
			for _, expr := range clause.List {
				s.inspect(expr)
			}
			s.walkStmts(clause.Body)
		case *ast.CommClause:
			s.walkStmt(clause.Comm)
			s.walkStmts(clause.Body)
		}
	}
	s.env = saved
	s.forgetWrittenIn(body)
}

func (s *stepWalker) forgetWrittenIn(node ast.Node) {
	if len(s.env) == 0 || node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				s.forgetRoot(lhs)
			}
		case *ast.IncDecStmt:
			s.forgetRoot(x.X)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				s.forgetRoot(x.X)
			}
		case *ast.CallExpr:
			if fun, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if selection, ok := s.walk.graph.info.Selections[fun]; ok && selection.Kind() == types.MethodVal {
					s.forgetRoot(fun.X)
				}
			}
		}
		return true
	})
}

func (s *stepWalker) inspect(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			// Every closure created inside a walked body may run as a callback or stored step.
			if lit := s.walk.graph.literals[x]; lit != nil {
				s.addNext(lit, nil, nil)
			}
			return false
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				s.forgetRoot(x.X)
			}
		case *ast.IndexExpr:
			if s.isLabelQueryIndex(x) {
				s.step.readsLabel = true
			}
		case *ast.SelectorExpr:
			if s.isLabelFilterSelection(x) {
				s.step.readsLabel = true
			}
		case *ast.CallExpr:
			s.onCall(x)
		}
		return true
	})
}

func (s *stepWalker) forgetRoot(expr ast.Expr) {
	if len(s.env) == 0 {
		return
	}
	for {
		expr = ast.Unparen(expr)
		switch x := expr.(type) {
		case *ast.SelectorExpr:
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.StarExpr:
			expr = x.X
		case *ast.Ident:
			if variable, ok := s.walk.graph.info.Uses[x].(*types.Var); ok {
				delete(s.env, variable)
			}
			return
		default:
			return
		}
	}
}

func (s *stepWalker) onCall(call *ast.CallExpr) {
	g := s.walk.graph
	callee := calledFunc(g.info, call)
	name := functionNameOf(callee)

	if name == identifierWarning && !boundaryFunctions[s.fn.name] && len(call.Args) >= 2 {
		where := g.line(call)
		fields := s.resolvedFields(call.Args[1])
		if len(fields) == 0 {
			s.step.sites = append(s.step.sites, site{where: where})
		} else {
			for _, field := range fields {
				s.step.sites = append(s.step.sites, site{field: field, where: where})
			}
		}
	}

	if refusalHelperPattern.MatchString(name) {
		s.step.helpers = append(s.step.helpers, name)
		if !boundaryFunctions[s.fn.name] {
			found := site{helper: name, where: g.line(call)}
			if len(call.Args) > 0 {
				if named := s.evalValue(call.Args[0]); named.kind == boundText {
					found.named = named.text
				}
			}
			s.step.sites = append(s.step.sites, found)
			s.step.helperCalls = append(s.step.helperCalls, helperCall{site: found, call: call})
		}
	}

	if callee != nil && bodyActorEntrySymbols[name] && !bodyActorEntrySymbols[s.fn.name] {
		s.step.actorCalls = append(s.step.actorCalls, actorCall{call: call, callee: callee})
	}

	if fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := g.info.Selections[fun]; ok && selection.Kind() == types.MethodVal {
			s.forgetRoot(fun.X)
		}
	}

	// Closures are followed from where they are created (inspect), not from a call through a
	// struct field: a field such as askTransition.Apply holds every route's closure, and following
	// it would hand one route the boundaries of all the others.
	switch {
	case callee != nil:
		for _, target := range g.funcTargets(callee) {
			s.addNext(target, s.bind(target, callee, call), call)
		}
	default:
		if lit, ok := ast.Unparen(call.Fun).(*ast.FuncLit); ok {
			if target := g.literals[lit]; target != nil {
				s.addNext(target, s.bind(target, nil, call), call)
			}
		} else if variable := packageVariable(g.info, call.Fun); variable != nil {
			for _, target := range g.stored[variable.Origin()] {
				s.addNext(target, nil, call)
			}
		}
	}
	for _, arg := range call.Args {
		for _, passed := range g.functionValue(arg) {
			s.addNext(passed, nil, nil)
		}
	}
}

func (s *stepWalker) bind(target *function, callee *types.Func, call *ast.CallExpr) bindings {
	relevant := s.walk.relevantParams(target)
	if len(relevant) == 0 {
		return nil
	}
	params := s.walk.paramsOf(target)
	offset := 0
	if callee != nil && callee.Signature().Recv() != nil {
		// A method expression ((*server).foo(s, arg)) passes the receiver as Args[0].
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			if selection, ok := s.walk.graph.info.Selections[sel]; ok && selection.Kind() == types.MethodExpr {
				offset = 1
			}
		}
	}
	bound := bindings{}
	for index, variable := range params {
		if variable == nil || !relevant[variable] {
			continue
		}
		argIndex := index + offset
		if argIndex >= len(call.Args) {
			break
		}
		if val := s.evalValue(call.Args[argIndex]); val.kind != boundUnknown {
			bound[variable] = val
		}
	}
	if len(bound) == 0 {
		return nil
	}
	return bound
}

func (w *walk) paramsOf(fn *function) []*types.Var {
	if cached, ok := w.params[fn]; ok {
		return cached
	}
	var out []*types.Var
	if fn.object != nil {
		tuple := fn.object.Signature().Params()
		for index := range tuple.Len() {
			out = append(out, tuple.At(index))
		}
	} else if fn.literal != nil && fn.literal.Type.Params != nil {
		for _, field := range fn.literal.Type.Params.List {
			if len(field.Names) == 0 {
				out = append(out, nil)
				continue
			}
			for _, name := range field.Names {
				variable, _ := w.graph.info.Defs[name].(*types.Var)
				out = append(out, variable)
			}
		}
	}
	w.params[fn] = out
	return out
}

// relevantParams limits environment propagation to parameters that a callee actually tests in an if
// condition or passes as warnOfALoneCR's field name, so arbitrary string messages passed into
// shared helpers never multiply step keys.
func (w *walk) relevantParams(fn *function) map[*types.Var]bool {
	if cached, ok := w.relevant[fn]; ok {
		return cached
	}
	paramSet := map[*types.Var]bool{}
	for _, variable := range w.paramsOf(fn) {
		if variable != nil {
			paramSet[variable] = true
		}
	}
	relevant := map[*types.Var]bool{}
	markRoots := func(expr ast.Expr) {
		ast.Inspect(expr, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok {
				if variable, ok := w.graph.info.Uses[ident].(*types.Var); ok && paramSet[variable] {
					relevant[variable] = true
				}
			}
			return true
		})
	}
	ast.Inspect(fn.body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			markRoots(x.Cond)
		case *ast.CallExpr:
			if calledFunctionName(w.graph.info, x) == identifierWarning && len(x.Args) >= 2 {
				markRoots(x.Args[1])
			}
		}
		return true
	})
	w.relevant[fn] = relevant
	return relevant
}

func (s *stepWalker) evalValue(expr ast.Expr) boundValue {
	expr = ast.Unparen(expr)
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if text, err := strconv.Unquote(x.Value); err == nil {
				return boundValue{kind: boundText, text: text}
			}
		}
	case *ast.CompositeLit:
		return boundValue{kind: boundLiteral, literal: x}
	case *ast.Ident:
		switch obj := s.walk.graph.info.Uses[x].(type) {
		case *types.Nil:
			return boundValue{kind: boundNil}
		case *types.Const:
			if obj.Val().Kind() == constant.String {
				return boundValue{kind: boundText, text: constant.StringVal(obj.Val())}
			}
		case *types.Var:
			if val, ok := s.env[obj]; ok {
				return val
			}
		}
	case *ast.SelectorExpr:
		if obj, ok := s.walk.graph.info.Uses[x.Sel].(*types.Const); ok && obj.Val().Kind() == constant.String {
			return boundValue{kind: boundText, text: constant.StringVal(obj.Val())}
		}
	}
	return boundValue{}
}

// truth is what the walk knows of expr: its value, and whether it knows it.
func (s *stepWalker) truth(expr ast.Expr) (bool, bool) {
	expr = ast.Unparen(expr)
	switch x := expr.(type) {
	case *ast.UnaryExpr:
		if x.Op == token.NOT {
			v, ok := s.truth(x.X)
			return !v, ok
		}
	case *ast.BinaryExpr:
		switch x.Op {
		case token.LAND:
			lv, lok := s.truth(x.X)
			if lok && !lv {
				return false, true
			}
			rv, rok := s.truth(x.Y)
			if rok && !rv {
				return false, true
			}
			if lok && rok {
				return true, true
			}
		case token.LOR:
			lv, lok := s.truth(x.X)
			if lok && lv {
				return true, true
			}
			rv, rok := s.truth(x.Y)
			if rok && rv {
				return true, true
			}
			if lok && rok {
				return false, true
			}
		case token.EQL, token.NEQ:
			eq, ok := s.equal(x.X, x.Y)
			if ok {
				if x.Op == token.NEQ {
					return !eq, true
				}
				return eq, true
			}
		}
	}
	return false, false
}

func (s *stepWalker) equal(left, right ast.Expr) (bool, bool) {
	lv, rv := s.evalValue(left), s.evalValue(right)
	if lv.kind == boundText && rv.kind == boundText {
		return lv.text == rv.text, true
	}
	if rv.kind == boundNil {
		return s.isNilExpr(left)
	}
	if lv.kind == boundNil {
		return s.isNilExpr(right)
	}
	return false, false
}

func (s *stepWalker) isNilExpr(expr ast.Expr) (bool, bool) {
	expr = ast.Unparen(expr)
	if val := s.evalValue(expr); val.kind == boundNil {
		return true, true
	}
	var path []string
	cur := expr
	for {
		sel, ok := ast.Unparen(cur).(*ast.SelectorExpr)
		if !ok {
			break
		}
		selection, ok := s.walk.graph.info.Selections[sel]
		if !ok || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
			return false, false
		}
		path = append(path, sel.Sel.Name)
		cur = sel.X
	}
	if len(path) == 0 {
		return false, false
	}
	slices.Reverse(path)
	base := s.evalValue(cur)
	if base.kind != boundLiteral {
		return false, false
	}
	lit := base.literal
	for index, member := range path {
		valExpr, present, keyed := literalMember(lit, member)
		if !keyed {
			return false, false
		}
		if !present {
			// An omitted field of a struct composite literal takes its zero value, which is nil for
			// pointers, slices and maps (and for any further field beneath an omitted value struct).
			return true, true
		}
		valExpr = ast.Unparen(valExpr)
		if index == len(path)-1 {
			if ident, ok := valExpr.(*ast.Ident); ok {
				if _, isNil := s.walk.graph.info.Uses[ident].(*types.Nil); isNil {
					return true, true
				}
			}
			if _, ok := valExpr.(*ast.CompositeLit); ok {
				return false, true
			}
			if unary, ok := valExpr.(*ast.UnaryExpr); ok && unary.Op == token.AND {
				return false, true
			}
			return false, false
		}
		nextLit, ok := valExpr.(*ast.CompositeLit)
		if !ok {
			return false, false
		}
		lit = nextLit
	}
	return false, false
}

func literalMember(lit *ast.CompositeLit, name string) (expr ast.Expr, present, keyed bool) {
	if len(lit.Elts) == 0 {
		return nil, false, true
	}
	for _, element := range lit.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return nil, false, false
		}
		ident, ok := pair.Key.(*ast.Ident)
		if !ok {
			return nil, false, false
		}
		if ident.Name == name {
			return pair.Value, true, true
		}
	}
	return nil, false, true
}

func (s *stepWalker) recordRange(node *ast.RangeStmt) {
	ident, ok := node.Value.(*ast.Ident)
	if !ok || ident.Name == "_" {
		return
	}
	variable, _ := s.walk.graph.info.Defs[ident].(*types.Var)
	if variable == nil {
		variable, _ = s.walk.graph.info.Uses[ident].(*types.Var)
	}
	if variable == nil {
		return
	}
	if lit, ok := ast.Unparen(node.X).(*ast.CompositeLit); ok {
		s.rangeSource[variable] = lit
	}
}

func (s *stepWalker) resolvedFields(expr ast.Expr) []string {
	if val := s.evalValue(expr); val.kind == boundText {
		return []string{val.text}
	}
	// Resolve struct-slice range expressions such as warnDeliverySettingsLoneCR's text.name and list.name.
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	ident, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, ok := s.walk.graph.info.Uses[ident].(*types.Var)
	if !ok {
		return nil
	}
	sliceLit := s.rangeSource[variable]
	if sliceLit == nil {
		return nil
	}
	var fields []string
	for _, element := range sliceLit.Elts {
		elemLit, ok := element.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		fieldExpr := structElementField(elemLit, variable.Type(), sel.Sel.Name)
		if fieldExpr == nil {
			return nil
		}
		val := s.evalValue(fieldExpr)
		if val.kind != boundText {
			return nil
		}
		fields = append(fields, val.text)
	}
	return fields
}

func structElementField(lit *ast.CompositeLit, elemType types.Type, name string) ast.Expr {
	if val, present, keyed := literalMember(lit, name); keyed {
		if present {
			return val
		}
		return nil
	}
	st, ok := elemType.Underlying().(*types.Struct)
	if !ok {
		return nil
	}
	for index := range st.NumFields() {
		if st.Field(index).Name() == name && index < len(lit.Elts) {
			return lit.Elts[index]
		}
	}
	return nil
}

func (s *stepWalker) isLabelQueryIndex(index *ast.IndexExpr) bool {
	if val := s.evalValue(index.Index); val.kind != boundText || val.text != "label" {
		return false
	}
	ident, ok := ast.Unparen(index.X).(*ast.Ident)
	if !ok {
		return false
	}
	variable, ok := s.walk.graph.info.Uses[ident].(*types.Var)
	if !ok {
		return false
	}
	named, ok := variable.Type().(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/url" && named.Obj().Name() == "Values"
}

func (s *stepWalker) isLabelFilterSelection(sel *ast.SelectorExpr) bool {
	selection, ok := s.walk.graph.info.Selections[sel]
	if !ok || selection.Kind() != types.FieldVal {
		return false
	}
	cur := selection.Recv()
	indices := selection.Index()
	for pos, idx := range indices {
		for {
			ptr, ok := cur.Underlying().(*types.Pointer)
			if !ok {
				break
			}
			cur = ptr.Elem()
		}
		st, ok := cur.Underlying().(*types.Struct)
		if !ok || idx >= st.NumFields() {
			return false
		}
		if pos == len(indices)-1 {
			tag := reflect.StructTag(st.Tag(idx)).Get("query")
			name, _, _ := strings.Cut(tag, ",")
			return name == "label"
		}
		cur = st.Field(idx).Type()
	}
	return false
}

// packageVariable is the package-level variable a call goes through (var decode = func...), whose
// stored functions every caller runs; a local or field variable is nil.
func packageVariable(info *types.Info, fun ast.Expr) *types.Var {
	var ident *ast.Ident
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		ident = f
	case *ast.SelectorExpr:
		if _, selected := info.Selections[f]; selected {
			return nil
		}
		ident = f.Sel
	default:
		return nil
	}
	variable, ok := info.Uses[ident].(*types.Var)
	if !ok || variable.IsField() || variable.Pkg() == nil || variable.Parent() != variable.Pkg().Scope() {
		return nil
	}
	return variable
}

// calledFunc is the function or method call names, through a generic function's instantiation;
// nil for a call through a value, a conversion or anything else the type information does not
// resolve to a function.
func calledFunc(info *types.Info, call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = generic.X
	case *ast.IndexListExpr:
		fun = generic.X
	}
	var object types.Object
	switch f := fun.(type) {
	case *ast.Ident:
		object = info.Uses[f]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[f]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[f.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

// calledFunctionName is the name of the function or method call names (functionName), with no
// generic instantiation read through; empty for a call through a value, a conversion or anything
// else the type information does not resolve to a function.
func calledFunctionName(info *types.Info, call *ast.CallExpr) string {
	var object types.Object
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		object = info.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[fun.Sel]
		}
	}
	fn, ok := object.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	return functionName(fn)
}

func functionNameOf(fn *types.Func) string {
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	return functionName(fn)
}

// passesNilActor reports whether call hands callee the literal nil for its first *model.Actor
// parameter.
func passesNilActor(info *types.Info, callee *types.Func, call *ast.CallExpr) bool {
	argument, ok := actorArgument(info, callee, call)
	if !ok {
		return false
	}
	ident, ok := ast.Unparen(argument).(*ast.Ident)
	if !ok {
		return false
	}
	_, isNil := info.Uses[ident].(*types.Nil)
	return isNil
}

// actorArgument is what call hands callee's first *model.Actor parameter.
func actorArgument(info *types.Info, callee *types.Func, call *ast.CallExpr) (ast.Expr, bool) {
	tuple := callee.Signature().Params()
	for index := range tuple.Len() {
		if !isModelActorPointer(tuple.At(index).Type()) {
			continue
		}
		index += methodExpressionOffset(info, call)
		if index >= len(call.Args) {
			return nil, false
		}
		return call.Args[index], true
	}
	return nil, false
}

// methodExpressionOffset is 1 for a call of a method expression ((*server).foo(s, arg)), which
// passes the receiver as its first argument, and 0 for any other call.
func methodExpressionOffset(info *types.Info, call *ast.CallExpr) int {
	if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection, ok := info.Selections[sel]; ok && selection.Kind() == types.MethodExpr {
			return 1
		}
	}
	return 0
}

func isModelActorPointer(t types.Type) bool {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types.Named)
	return ok && named.Obj().Name() == "Actor" && named.Obj().Pkg() != nil &&
		strings.HasSuffix(named.Obj().Pkg().Path(), "/internal/dispatch/model")
}

// caller is a call that runs a node on one route's walk, from the node whose body holds it; call
// is nil where from runs the node by no call (edge).
type caller struct {
	from node
	call *ast.CallExpr
}

// owner is the function a variable belongs to: param is its index among the function's
// parameters, or -1 for a variable the function's body declares.
type owner struct {
	fn    *function
	param int
}

// write is one place the owner of a variable writes it or a member of it: the members path names
// ("*" for an element or a pointee), the value written, and whether a function literal inside the
// owner's body writes it. value is nil where the walk cannot read what is written: through a
// pointer handed on, by a call of a method with a pointer receiver, by a range, by an increment, or
// as one of several results of one call.
type write struct {
	path      []string
	value     ast.Expr
	inLiteral bool
}

type proofKey struct {
	variable *types.Var
	path     string
	at       nodeKey
	nilProof bool
}

// prover proves what one route hands a boundary, from the route's walk alone: an actor the server
// built (built) or a value that is nil (valuesNil). A value is followed through the variables of
// the walked bodies: a variable's every write that sets the members read, and a parameter's value
// at every call on the route that runs its function (callers). Anything the walk cannot read, a
// call's result among it but a conversion and the one path value scoped names, proves nothing.
// A value that reaches itself through a cycle of calls adds no source, so it holds while it is
// proved (seen).
type prover struct {
	walk    *walk
	callers map[nodeKey][]caller
	seen    map[proofKey]bool
	// scoped is the path parameter the route's project check resolves (scopedProjectParam); a
	// proof that took its value sets fromPath, and holds only where a guard comes before the call
	// it proves for (guardedCall).
	scoped   string
	fromPath bool
}

// actorBuilt is whether the actor called hands its entry point is one the server built. One built
// from the path parameter the project check resolves is, only where every way to the call passes a
// guard that refuses a caller whose credential names no project: the project check resolves the
// path's project for such a caller alone (withinProjectScope), so only past the guard does that
// value name a project that exists.
func (p *prover) actorBuilt(at node, called actorCall) bool {
	argument, ok := actorArgument(p.walk.graph.info, called.callee, called.call)
	if !ok {
		return false
	}
	p.fromPath = false
	if !p.built(argument, at) {
		return false
	}
	return !p.fromPath || p.guardedCall(at, called.call)
}

// valuesNil is whether every argument of call, a refusal helper's, that is no constant is nil.
func (p *prover) valuesNil(at node, call *ast.CallExpr) bool {
	for _, argument := range call.Args {
		if value, ok := p.walk.graph.info.Types[argument]; ok && value.Value != nil {
			continue
		}
		if !p.isNil(argument, at) {
			return false
		}
	}
	return true
}

// built is whether expr, evaluated in at, holds only values the server built: constants,
// literals, nil, composite literals and expressions of such values, the path value the route's
// project check resolves (scoped), and variables whose every reaching write and argument holds
// such values. No value a request body or query decodes is one.
func (p *prover) built(expr ast.Expr, at node) bool {
	info := p.walk.graph.info
	expr = ast.Unparen(expr)
	if value, ok := info.Types[expr]; ok && value.Value != nil {
		return true
	}
	switch x := expr.(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		switch object := info.Uses[x].(type) {
		case *types.Nil:
			return true
		case *types.Var:
			return p.resolve(object, nil, at, false)
		}
	case *ast.SelectorExpr:
		if root, path, ok := p.memberPath(x); ok {
			return p.resolve(root, path, at, false)
		}
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if !p.built(element, at) {
				return false
			}
		}
		return true
	case *ast.UnaryExpr:
		return p.built(x.X, at)
	case *ast.BinaryExpr:
		return p.built(x.X, at) && p.built(x.Y, at)
	case *ast.CallExpr:
		if conversion, ok := info.Types[x.Fun]; ok && conversion.IsType() && len(x.Args) == 1 {
			return p.built(x.Args[0], at)
		}
		if p.scoped != "" && isPathValue(info, x) && len(x.Args) == 1 && constantString(info, x.Args[0]) == p.scoped {
			p.fromPath = true
			return true
		}
	}
	return false
}

// isNil is whether expr, evaluated in at, is nil: the literal nil, or a variable or a member of
// one that every reaching write and argument leaves nil.
func (p *prover) isNil(expr ast.Expr, at node) bool {
	expr = ast.Unparen(expr)
	switch x := expr.(type) {
	case *ast.Ident:
		switch object := p.walk.graph.info.Uses[x].(type) {
		case *types.Nil:
			return true
		case *types.Var:
			return p.resolve(object, nil, at, true)
		}
	case *ast.SelectorExpr:
		if root, path, ok := p.memberPath(x); ok {
			return p.resolve(root, path, at, true)
		}
	}
	return false
}

// member is whether the member path of expr, evaluated in at, holds what the proof asks: built,
// or nil where nilProof is set. A member a composite literal leaves out holds its zero value,
// which is both.
func (p *prover) member(expr ast.Expr, path []string, at node, nilProof bool) bool {
	expr = ast.Unparen(expr)
	if len(path) == 0 {
		if nilProof {
			return p.isNil(expr, at)
		}
		return p.built(expr, at)
	}
	switch x := expr.(type) {
	case *ast.CompositeLit:
		value, present, keyed := literalMember(x, path[0])
		if !keyed {
			return false
		}
		if !present {
			return true
		}
		return p.member(value, path[1:], at, nilProof)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return p.member(x.X, path, at, nilProof)
		}
	case *ast.Ident:
		if variable, ok := p.walk.graph.info.Uses[x].(*types.Var); ok {
			return p.resolve(variable, path, at, nilProof)
		}
	case *ast.SelectorExpr:
		if root, prefix, ok := p.memberPath(x); ok {
			return p.resolve(root, append(slices.Clone(prefix), path...), at, nilProof)
		}
	}
	return false
}

// resolve is whether member path of variable, read in at, holds what the proof asks: each write
// of its owner that sets that member does, and for a parameter so does the argument of every call
// on the route that runs the owner. A declared variable no write sets holds its zero value.
func (p *prover) resolve(variable *types.Var, path []string, at node, nilProof bool) bool {
	own, ok := p.walk.ownerOf(variable)
	if !ok {
		return false
	}
	home, ok := p.nodeOf(own.fn, at)
	if !ok {
		return false
	}
	key := proofKey{variable: variable, path: strings.Join(path, "."), at: home.key(), nilProof: nilProof}
	if held, seen := p.seen[key]; seen {
		return held
	}
	// Held while it is proved, so a cycle back to it adds no source; a proof that held may have
	// leaned on another still open, so only a failed one is kept.
	p.seen[key] = true
	held := p.resolveIn(variable, own, path, home, nilProof)
	if held {
		delete(p.seen, key)
	} else {
		p.seen[key] = false
	}
	return held
}

func (p *prover) resolveIn(variable *types.Var, own owner, path []string, home node, nilProof bool) bool {
	for _, written := range p.walk.writesOf(variable) {
		if !pathsOverlap(written.path, path) {
			continue
		}
		if written.inLiteral || written.value == nil || len(written.path) > len(path) {
			return false
		}
		if !p.member(written.value, path[len(written.path):], home, nilProof) {
			return false
		}
	}
	if own.param < 0 {
		return true
	}
	callers := p.callers[home.key()]
	if len(callers) == 0 {
		return false
	}
	for _, called := range callers {
		argument, ok := p.argumentFor(called.call, own)
		if !ok || !p.member(argument, path, called.from, nilProof) {
			return false
		}
	}
	return true
}

// argumentFor is what call hands own's parameter; false for no call, and for a parameter a
// variadic function gathers.
func (p *prover) argumentFor(call *ast.CallExpr, own owner) (ast.Expr, bool) {
	if call == nil {
		return nil, false
	}
	params := p.walk.paramsOf(own.fn)
	if own.fn.variadic(p.walk.graph.info) && own.param == len(params)-1 {
		return nil, false
	}
	index := own.param + methodExpressionOffset(p.walk.graph.info, call)
	if index >= len(call.Args) || call.Ellipsis.IsValid() && index == len(call.Args)-1 {
		return nil, false
	}
	return call.Args[index], true
}

// nodeOf is the node of fn that at runs in: at itself, or, for a function literal, the node of the
// function whose body creates it, whose variables it reads.
func (p *prover) nodeOf(fn *function, at node) (node, bool) {
	visited := map[nodeKey]bool{}
	queue := []node{at}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.fn == fn {
			return current, true
		}
		if visited[current.key()] || current.fn.literal == nil {
			continue
		}
		visited[current.key()] = true
		for _, called := range p.callers[current.key()] {
			queue = append(queue, called.from)
		}
	}
	return node{}, false
}

// memberPath is the variable a chain of field selections starts at, and the fields it selects;
// false for any other selector.
func (p *prover) memberPath(sel *ast.SelectorExpr) (*types.Var, []string, bool) {
	info := p.walk.graph.info
	var path []string
	var expr ast.Expr = sel
	for {
		switch x := ast.Unparen(expr).(type) {
		case *ast.SelectorExpr:
			selection, ok := info.Selections[x]
			if !ok || selection.Kind() != types.FieldVal || len(selection.Index()) != 1 {
				return nil, nil, false
			}
			path = append(path, x.Sel.Name)
			expr = x.X
		case *ast.Ident:
			variable, ok := info.Uses[x].(*types.Var)
			if !ok {
				return nil, nil, false
			}
			slices.Reverse(path)
			return variable, path, true
		default:
			return nil, nil, false
		}
	}
}

// pathsOverlap is whether a write of member written can change member read: one is the other or
// holds it, "*" matching any member.
func pathsOverlap(written, read []string) bool {
	for index := range min(len(written), len(read)) {
		if written[index] != read[index] && written[index] != "*" && read[index] != "*" {
			return false
		}
	}
	return true
}

// isPathValue is whether call is http.Request.PathValue, a value of the path the router matched.
func isPathValue(info *types.Info, call *ast.CallExpr) bool {
	fn := calledFunc(info, call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" || fn.Name() != "PathValue" {
		return false
	}
	receiver := fn.Signature().Recv()
	return receiver != nil && types.TypeString(receiver.Type(), nil) == "*net/http.Request"
}

// variadic is whether fn gathers its last parameter.
func (fn *function) variadic(info *types.Info) bool {
	if fn.object != nil {
		return fn.object.Signature().Variadic()
	}
	signature, ok := info.Types[fn.literal].Type.(*types.Signature)
	return ok && signature.Variadic()
}

// ownerOf is the function variable belongs to, of api's non-test files; false for a package
// variable, a receiver, a named result and a field.
func (w *walk) ownerOf(variable *types.Var) (owner, bool) {
	if w.owners == nil {
		w.owners = map[*types.Var]owner{}
		functions := slices.Collect(maps.Values(w.graph.declared))
		functions = append(functions, slices.Collect(maps.Values(w.graph.literals))...)
		for _, fn := range functions {
			for index, param := range w.paramsOf(fn) {
				if param != nil {
					w.owners[param] = owner{fn: fn, param: index}
				}
			}
			ast.Inspect(fn.body, func(n ast.Node) bool {
				if _, nested := n.(*ast.FuncLit); nested {
					return false
				}
				if ident, ok := n.(*ast.Ident); ok {
					if declared, ok := w.graph.info.Defs[ident].(*types.Var); ok && !declared.IsField() {
						w.owners[declared] = owner{fn: fn, param: -1}
					}
				}
				return true
			})
		}
	}
	own, ok := w.owners[variable]
	return own, ok
}

// writesOf is every write of variable in its owner's body, a function literal's inside it among
// them. Taking its address is a write the walk cannot read, unless the address is an element of a
// composite literal, whose readers the proof follows.
func (w *walk) writesOf(variable *types.Var) []write {
	if cached, ok := w.writes[variable]; ok {
		return cached
	}
	if w.writes == nil {
		w.writes = map[*types.Var][]write{}
	}
	own, ok := w.ownerOf(variable)
	if !ok {
		w.writes[variable] = nil
		return nil
	}
	info := w.graph.info
	rooted := func(expr ast.Expr) ([]string, bool) {
		var path []string
		for {
			switch x := ast.Unparen(expr).(type) {
			case *ast.SelectorExpr:
				selection, ok := info.Selections[x]
				if !ok || selection.Kind() != types.FieldVal {
					return nil, false
				}
				name := x.Sel.Name
				if len(selection.Index()) != 1 {
					name = "*"
				}
				path = append(path, name)
				expr = x.X
			case *ast.IndexExpr:
				path = append(path, "*")
				expr = x.X
			case *ast.StarExpr:
				path = append(path, "*")
				expr = x.X
			case *ast.Ident:
				object := info.Defs[x]
				if object == nil {
					object = info.Uses[x]
				}
				if object != variable {
					return nil, false
				}
				slices.Reverse(path)
				return path, true
			default:
				return nil, false
			}
		}
	}
	var found []write
	var stack []ast.Node
	ast.Inspect(own.fn.body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		inLiteral := slices.ContainsFunc(stack, func(outer ast.Node) bool {
			_, literal := outer.(*ast.FuncLit)
			return literal
		})
		switch x := n.(type) {
		case *ast.AssignStmt:
			for index, lhs := range x.Lhs {
				path, ok := rooted(lhs)
				if !ok {
					continue
				}
				var value ast.Expr
				if len(x.Lhs) == len(x.Rhs) && !slices.Contains(path, "*") {
					value = x.Rhs[index]
				}
				found = append(found, write{path: path, value: value, inLiteral: inLiteral})
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable || len(x.Values) == 0 {
					continue
				}
				var value ast.Expr
				if len(x.Values) == len(x.Names) {
					value = x.Values[index]
				}
				found = append(found, write{value: value, inLiteral: inLiteral})
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{x.Key, x.Value} {
				if target == nil {
					continue
				}
				if path, ok := rooted(target); ok {
					found = append(found, write{path: path, inLiteral: inLiteral})
				}
			}
		case *ast.IncDecStmt:
			if path, ok := rooted(x.X); ok {
				found = append(found, write{path: path, inLiteral: inLiteral})
			}
		case *ast.UnaryExpr:
			if path, ok := rooted(x.X); ok && x.Op == token.AND && !literalElement(stack, x) {
				found = append(found, write{path: path, inLiteral: inLiteral})
			}
		case *ast.CallExpr:
			if fun, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
				if selection, ok := info.Selections[fun]; ok && selection.Kind() == types.MethodVal {
					if _, pointer := selection.Obj().(*types.Func).Signature().Recv().Type().(*types.Pointer); pointer {
						if path, ok := rooted(fun.X); ok {
							found = append(found, write{path: path, inLiteral: inLiteral})
						}
					}
				}
			}
		}
		stack = append(stack, n)
		return true
	})
	w.writes[variable] = found
	return found
}

// literalElement is whether address, the innermost node of stack's parents, is an element of a
// composite literal: its value, or the value of one of its keys.
func literalElement(stack []ast.Node, address *ast.UnaryExpr) bool {
	if len(stack) == 0 {
		return false
	}
	switch parent := stack[len(stack)-1].(type) {
	case *ast.CompositeLit:
		return true
	case *ast.KeyValueExpr:
		if parent.Value != address || len(stack) < 2 {
			return false
		}
		_, literal := stack[len(stack)-2].(*ast.CompositeLit)
		return literal
	}
	return false
}

// guardFunctions are the calls whose false answer refuses a caller whose credential names no
// project, or names another, which a guard returns on (guarded): callerIsProjectDaemon and
// issueWriter.provesProjectDaemon each prove the credential names the path's project
// (legion_outage.go, project_controller.go).
var guardFunctions = map[string]bool{"api.server.callerIsProjectDaemon": true, "api.issueWriter.provesProjectDaemon": true}

// guardedCall is whether every way the route runs call, in at's body, passes a guard first: one
// earlier in at's body, or one before every call on the route that runs at.
func (p *prover) guardedCall(at node, call *ast.CallExpr) bool {
	return p.walk.guarded(at.fn)[call] || p.nodeGuarded(at, map[nodeKey]bool{})
}

// nodeGuarded is whether a guard comes before every call on the route that runs n: in the
// caller's body, or before every call that runs the caller. A function literal runs after the
// body that creates it does. A node the route's handler is, which no call runs, is not guarded; a
// cycle back to a node being judged (visiting) adds no way in.
func (p *prover) nodeGuarded(n node, visiting map[nodeKey]bool) bool {
	key := n.key()
	if visiting[key] {
		return true
	}
	callers := p.callers[key]
	if len(callers) == 0 {
		return false
	}
	visiting[key] = true
	defer delete(visiting, key)
	for _, called := range callers {
		var site ast.Node = called.call
		if called.call == nil {
			if n.fn.literal == nil {
				return false
			}
			site = n.fn.literal
		}
		if !p.walk.guarded(called.from.fn)[site] && !p.nodeGuarded(called.from, visiting) {
			return false
		}
	}
	return true
}

// guarded is each call and function literal of fn's body, outside the function literals it
// creates, that a guard comes before: a statement `if !guard(...) { ...; return }` (guardFunctions)
// earlier in the same block or in a block that holds it.
func (w *walk) guarded(fn *function) map[ast.Node]bool {
	if marks, ok := w.guards[fn]; ok {
		return marks
	}
	if w.guards == nil {
		w.guards = map[*function]map[ast.Node]bool{}
	}
	marks := map[ast.Node]bool{}
	mark := func(node ast.Node, guarded bool) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				marks[x] = guarded
				return false
			case *ast.CallExpr:
				marks[x] = guarded
			}
			return true
		})
	}
	var block func(list []ast.Stmt, guarded bool)
	block = func(list []ast.Stmt, guarded bool) {
		for _, stmt := range list {
			if nested, ok := stmt.(*ast.BlockStmt); ok {
				block(nested.List, guarded)
				continue
			}
			mark(stmt, guarded)
			guarded = guarded || w.refusesUnguarded(stmt)
		}
	}
	block(fn.body.List, false)
	w.guards[fn] = marks
	return marks
}

// refusesUnguarded is whether stmt is a guard: `if !guard(...) { ...; return }`, with no init and
// no else, whose call is one of guardFunctions.
func (w *walk) refusesUnguarded(stmt ast.Stmt) bool {
	branch, ok := stmt.(*ast.IfStmt)
	if !ok || branch.Init != nil || branch.Else != nil || len(branch.Body.List) == 0 {
		return false
	}
	if _, returns := branch.Body.List[len(branch.Body.List)-1].(*ast.ReturnStmt); !returns {
		return false
	}
	negation, ok := ast.Unparen(branch.Cond).(*ast.UnaryExpr)
	if !ok || negation.Op != token.NOT {
		return false
	}
	call, ok := ast.Unparen(negation.X).(*ast.CallExpr)
	return ok && guardFunctions[functionNameOf(calledFunc(w.graph.info, call))]
}

// projectParams maps each projectPath constant the server's resolverOf answers a resolver for to
// the one path parameter that resolver reads: projectPathProject to key, which projectOfProject
// reads. A resolver that reads no path parameter, or several, maps to none.
func (g *graph) projectParams() map[types.Object]string {
	params := map[types.Object]string{}
	resolverOf := g.named["api.server.resolverOf"]
	if resolverOf == nil {
		return params
	}
	ast.Inspect(resolverOf.body, func(n ast.Node) bool {
		clause, ok := n.(*ast.CaseClause)
		if !ok || len(clause.Body) == 0 {
			return true
		}
		answer, ok := clause.Body[0].(*ast.ReturnStmt)
		if !ok || len(answer.Results) == 0 {
			return true
		}
		named, ok := ast.Unparen(answer.Results[0]).(*ast.SelectorExpr)
		if !ok {
			return true
		}
		selection, ok := g.info.Selections[named]
		if !ok {
			return true
		}
		method, ok := selection.Obj().(*types.Func)
		if !ok || g.declared[method.Origin()] == nil {
			return true
		}
		param, ok := g.onePathValue(g.declared[method.Origin()])
		if !ok {
			return true
		}
		for _, value := range clause.List {
			if object := g.objectOf(value); object != nil {
				params[object] = param
			}
		}
		return true
	})
	return params
}

// onePathValue is the one path parameter fn's body reads by a constant name; false for none, for
// several, and for a name no constant gives.
func (g *graph) onePathValue(fn *function) (string, bool) {
	var names []string
	ast.Inspect(fn.body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && isPathValue(g.info, call) {
			name := ""
			if len(call.Args) == 1 {
				name = constantString(g.info, call.Args[0])
			}
			names = append(names, name)
		}
		return true
	})
	if len(names) != 1 || names[0] == "" {
		return "", false
	}
	return names[0], true
}

// scopedProjectParam is the path parameter whose value the route's project check resolves for a
// caller whose credential names a project: the route is a routeRow whose Scope is scopeProject and
// whose ProjectOf answers a resolver that reads that one parameter (projectParams), and the mount
// is a write, which register wraps in the project check (server.go, withinProjectScope); "" for
// every other route.
func (g *graph) scopedProjectParam(facts routeFacts, params map[types.Object]string) string {
	if facts.declared == nil || facts.route.Method == http.MethodGet || facts.route.Method == http.MethodHead {
		return ""
	}
	scope, ok := g.objectOf(facts.declared.Fields["Scope"]).(*types.Const)
	if !ok || scope.Name() != "scopeProject" {
		return ""
	}
	of := g.objectOf(facts.declared.Fields["ProjectOf"])
	if of == nil {
		return ""
	}
	return params[of]
}

// objectOf is the object an identifier or a qualified identifier names; nil for any other
// expression.
func (g *graph) objectOf(expr ast.Expr) types.Object {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return g.info.Uses[x]
	case *ast.SelectorExpr:
		return g.info.Uses[x.Sel]
	}
	return nil
}

// constantString is the string constant expr is; "" for any other expression.
func constantString(info *types.Info, expr ast.Expr) string {
	if value, ok := info.Types[expr]; ok && value.Value != nil && value.Value.Kind() == constant.String {
		return constant.StringVal(value.Value)
	}
	return ""
}
