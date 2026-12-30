package main

import (
	"fmt"
	"go/ast"
	"os"
	"regexp"
	"strings"
)

// list says where the rows of one list stand: a variable of its name, or a function, and the
// variables that module files add to.
type list struct {
	name, folder       string
	receiver, function string
	// local is the variable that the function builds the rows in, and registry the map of the module
	// files' functions.
	local, registry string
	// field, or index in a row without names, is the route of a row.
	field string
	index int
	// adds are the closures of the function that add a row, and more the maps that module files add to.
	adds, more []string
	// pairs is the type of a map literal that a loop adds as rows.
	pairs string
	// names are those that a module's file gives to what the list's own function makes.
	names []renamed
	// typed is the type that a row can name again.
	typed string
	// resolved is a list whose rows stand partly in no literal before: the drives tool compares those,
	// and this tool says only that each stands in its module's file.
	resolved bool
	// known gives the text before of a row that the split changes by design.
	known func(r row) string
	// builder is a method that builds the rows of one version, for a list that calls it with v1.
	builder string
	// env gives the text of locals that a key names, and sent says that a key is a path, whose
	// method stands in the row.
	env  map[string]string
	sent bool
	// called reads what a slice's own test tells a row by, from the row's text; key says that it is the key.
	called *regexp.Regexp
	key    bool
	// byReason is a list whose function made it from the keys of each reason, a constant. The text of
	// its rows is the reason in words, since the constants have other names after.
	byReason bool
	// mayLack is a list that a base may have deleted.
	mayLack bool
}

var (
	formOf     = regexp.MustCompile(`\b(form : "[^"]*")`)
	namedFirst = regexp.MustCompile(`^(?:\S+ )?{ (?:settingsWrite { )?("[^"]*")`)
	namedField = regexp.MustCompile(`\bname : ("[^"]*"|fmt \. Sprintf \([^()]*\))`)
	pathRow    = regexp.MustCompile(`^((?:row|node) \( "[^"]*" , (?:http \. \w+ , "[^"]*")?)`)
	bodyRow    = regexp.MustCompile(`((?:refused|answered) \( "[^"]*" , "[^"]*" , http \. \w+ , "[^"]*"|route : "[^"]*" , field : "[^"]*".*? code : "[^"]*")`)
)

// lists are those of the folder that this run counts: two trees of every folder take too much memory at once.
var lists []list

var every = []list{
	{name: "GetWriteDrives", folder: "apitest", resolved: true},
	{name: "NoTextAtPath", folder: "apitest"},
	{name: "getWriteDriveCopies", folder: "apitest/testserver", resolved: true},
	{name: "ReadRowDrives", folder: "apitest/testserver", resolved: true},
	{name: "readDriveCopies", folder: "apitest/testserver", resolved: true},
	{name: "AsOfEqualityRows", folder: "apitest/testserver", field: "Route", key: true},
	{name: "RouteWrites", folder: "apitest/testserver", receiver: "UnreadableRowSeeds", function: "RouteWrites", local: "writes", registry: "unreadableRowWritesByModule", field: "Route", key: true},
	{name: "routesNoSeedAnswers", folder: "tests/routes", mayLack: true},
	{name: "callerUnadmitted", folder: "tests/routes"},
	{name: "routeCacheControls", folder: "tests/routes"},
	{name: "routesWithTheirOwnValidator", folder: "tests/routes"},
	{name: "postCalls", folder: "tests/routes"},
	{name: "v2CreateCalls", folder: "tests/routes"},
	{name: "tourRefusals", folder: "tests/routes"},
	{name: "callerDaemonMounts", folder: "tests/routes", key: true},
	{name: "callerIssuePlanMounts", folder: "tests/routes", key: true},
	{name: "routeProbeQueries", folder: "tests/routes", function: "routeProbeQueries", local: "queries", registry: "routeProbeQueriesByModule"},
	{name: "controllerSettingsWrites", folder: "tests/routes", function: "controllerSettingsWrites", local: "writes", registry: "controllerSettingsWritesByModule", index: 2, called: namedFirst},
	{name: "everySettingsWrite", folder: "tests/routes", function: "everySettingsWrite", registry: "everySettingsWriteByModule", index: 2, called: namedFirst, sent: true,
		env: map[string]string{"v1": `"/api/v1/projects/{key}"`, "v2": `"/api/v2/projects/{key}"`, "session": `"?session"`}},
	{name: "shotReadPaths", folder: "tests/rest", function: "shotReadPaths", registry: "shotReadPathsByModule"},
	{name: "callerWrites", folder: "tests/routes", function: "callerWrites", more: []string{"callerWriteRows"},
		adds: []string{"hook", "onDocument", "plain", "pauseOn", "pause"}},
	{name: "callerRequests", folder: "tests/routes", function: "callerRequests", more: []string{"callerRequestRows", "callerRequestChanges"},
		adds: []string{}, pairs: "map[string]callerRequest"},
	{name: "scopedReadForms", folder: "tests/documents", mayLack: true},
	{name: "scopedReadExclusions", folder: "tests/documents", mayLack: true},
	{name: "scopedPlacesWithoutText", folder: "tests/documents", function: "requireEveryListedPlaceJudged", byReason: true},
	{name: "deletedDocumentAnswers", folder: "tests/documents"},
	{name: "deletedRoutes", folder: "tests/documents"},
	{name: "deletedListings", folder: "tests/documents"},
	{name: "scopedReadInventory", folder: "tests/documents", function: "scopedReadInventory", local: "reads", registry: "scopedReadInventoryByModule", field: "route", key: true, called: formOf},
	{name: "contentWriteProbes", folder: "tests/documents", function: "TestOnlyDeclaredRoutesWriteContent", local: "probes", registry: "contentWriteProbesByModule", key: true,
		known: func(r row) string {
			if r.key != `"POST /api/v2/issues/{key}/artifacts"` {
				return ""
			}
			return strings.Replace(r.text, `"name" : notes . Slug`, `"name" : "notes.md"`, 1)
		}},
	{name: "sightBlindExempt", folder: "tests/access"},
	{name: "sightKnownLeaks", folder: "tests/access"},
	{name: "delegationOperationRows", folder: "tests/legion"},
	{name: "delegationComputationRows", folder: "tests/legion"},
	{name: "deliveryExemptions", folder: "tests/delivery", function: "TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction", local: "exempt"},
	{name: "deliveryIntentRows", folder: "tests/delivery", receiver: "inventoryRig", function: "Rows", local: "rows", registry: "deliveryIntentRowsByModule", field: "routes", builder: "versionRows", called: namedField},
	{name: "deliveryRetryRoutes", folder: "tests/delivery", key: true},
	{name: "storedTextReads", folder: "tests/issues"},
	{name: "issueKeyPathAnswers", folder: "tests/issues"},
	{name: "issueKeyPathRows", folder: "tests/issues", function: "issueKeyPathRows", local: "rows", registry: "issueKeyPathRowsByModule", field: "route", called: pathRow},
	{name: "issueKeyBodyRows", folder: "tests/issues", function: "issueKeyBodyRows", local: "rows", registry: "issueKeyBodyRowsByModule", field: "route", typed: "issueKeyRow", called: bodyRow},
}

// lifted holds a claim that a local of a function is now a package function, and notes the name.
func (s *side) lifted(before *side, folder, function, local, call string) int {
	value, inlined := strings.CutPrefix(call, "=")
	name, args, isCall := strings.Cut(call, "(")
	if inlined {
		name = function
	}
	var f *file
	var fn *ast.FuncDecl
	for _, receiver := range []string{"", "UnreadableRowSeeds", "inventoryRig"} {
		if f, fn = before.function(folder, receiver, function); fn != nil {
			break
		}
	}
	in, now := s.function(folder, "", name)
	if inlined {
		in, now = f, fn
	}
	if fn == nil || now == nil {
		fmt.Fprintf(os.Stderr, "lifted: %s has no function %s or %s\n", folder, function, name)
		return 1
	}
	if !inlined {
		s.names[folder] = append(s.names[folder], renamed{after: scan(call), before: []string{local}})
	}
	values := map[string]string{}
	for _, stmt := range fn.Body.List {
		if assign, ok := stmt.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
			for i, left := range assign.Lhs {
				if _, held := values[f.text(left)]; !held {
					values[f.text(left)] = f.text(assign.Rhs[i])
				}
			}
		}
	}
	later := func(was, is string) int {
		claims = append(claims, claim{s, before, folder, name, was, is})
		return 0
	}
	if inlined {
		for i := range lists {
			if lists[i].folder == folder && lists[i].function == function {
				lists[i].names = append(lists[i].names, renamed{after: scan(value), before: []string{local}})
			}
		}
		return later(values[local], value)
	}
	if !isCall {
		return later(values[local], "func"+in.text(now.Type.Params)+results(in, now)+in.text(now.Body))
	}
	_ = args
	last := now.Body.List[len(now.Body.List)-1].(*ast.ReturnStmt)
	for _, stmt := range now.Body.List[:len(now.Body.List)-1] {
		assign := stmt.(*ast.AssignStmt)
		later(values[in.text(assign.Lhs[0])], in.text(assign.Rhs[0]))
	}
	return later(values[local], in.text(last.Results[0]))
}

func results(f *file, fn *ast.FuncDecl) string {
	if fn.Type.Results == nil {
		return ""
	}
	return " " + f.text(fn.Type.Results)
}

type claim struct {
	after, before         *side
	folder, name, was, is string
}

var claims []claim

// fixture is the names under which the module files read what the content write test makes.
func (s *side) fixture() []renamed {
	names := []renamed{{after: []string{"f", ".", "issueKey"}, before: []string{"issue", ".", "Key"}}}
	for _, f := range s.folders["tests/documents"] {
		for _, d := range f.ast.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range g.Specs {
				typ, ok := spec.(*ast.TypeSpec)
				if !ok || typ.Name.Name != "contentProbeFixture" {
					continue
				}
				for _, field := range typ.Type.(*ast.StructType).Fields.List {
					for _, id := range field.Names {
						if id.Name != "issueKey" {
							names = append(names, renamed{after: []string{"f", ".", id.Name}, before: []string{id.Name}})
						}
					}
				}
			}
		}
	}
	return names
}
