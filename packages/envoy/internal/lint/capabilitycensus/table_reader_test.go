package capabilitycensus

import (
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func memoryRead(files map[string]string) func(string) ([]byte, error) {
	return func(path string) ([]byte, error) {
		text, ok := files[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(text), nil
	}
}

func minimalStopsSource(overrides map[string]string, extra string) string {
	var body strings.Builder
	body.WriteString("//go:build ignore\n\npackage api\n\nvar Stops = Census{\n")
	for index := range reflect.TypeFor[Census]().NumField() {
		field := reflect.TypeFor[Census]().Field(index).Name
		if !reflect.ValueOf(lowerTables).Field(index).IsZero() {
			continue
		}
		value, ok := overrides[field]
		if !ok {
			switch field {
			case "Held":
				value = `""`
			case "Admission":
				value = "Admission{}"
			default:
				value = "nil"
			}
		}
		if value == "" {
			continue
		}
		body.WriteString("\t" + field + ": " + value + ",\n")
	}
	body.WriteString("}\n")
	if extra != "" {
		body.WriteString("\n" + extra + "\n")
	}
	return body.String()
}

func TestTableReaderRefusesMalformedDeclarations(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name:  "missing root declaration",
			files: map[string]string{"capability_census.go": "//go:build ignore\n\npackage api\n"},
			want:  "declares Stops",
		},
		{
			name:  "unknown declaration",
			files: map[string]string{"capability_census.go": minimalStopsSource(nil, "func helper() {}")},
			want:  "declares constants and variables alone",
		},
		{
			name:  "import declaration",
			files: map[string]string{"capability_census.go": "//go:build ignore\n\npackage api\n\nimport \"maps\"\n"},
			want:  "declares constants and variables alone",
		},
		{
			name:  "typed variable",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "held"}, `var held string = ""`)},
			want:  "gives one name its value, and no type",
		},
		{
			name:  "reserved nil",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "nil"}, `const nil = "shadow"`)},
			want:  "reserved",
		},
		{
			name:  "reserved true",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "true"}, `const true = "shadow"`)},
			want:  "reserved",
		},
		{
			name:  "reserved false",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "false"}, `const false = "shadow"`)},
			want:  "reserved",
		},
		{
			name:  "reserved Drops",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "Drops"}, `const Drops = "shadow"`)},
			want:  "reserved",
		},
		{
			name:  "reserved Holds",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "Holds"}, `const Holds = "shadow"`)},
			want:  "reserved",
		},
		{
			name:  "bare nil declaration",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Origins": "held"}, "var held = (nil)")},
			want:  "bare nil",
		},
		{
			name:  "octal count",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Sites": `map[string]map[string]SiteStop{"api.f": {"NOT_FOUND": {Count: 011, Reason: "one row"}}}`}, "")},
			want:  "an integer in a census table is plain decimal",
		},
		{
			name:  "hexadecimal count",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Sites": `map[string]map[string]SiteStop{"api.f": {"NOT_FOUND": {Count: 0x10, Reason: "one row"}}}`}, "")},
			want:  "an integer in a census table is plain decimal",
		},
		{
			name:  "function call",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"CheckLayers": `append([]string{}, "a")`}, "")},
			want:  "calls nothing",
		},
		{
			name:  "unknown type",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Admission": "Unknown{}"}, "")},
			want:  "this is no Admission",
		},
		{
			name:  "wrong composite type",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Routes": `map[string]map[string]RouteStop{"r": {"f": {Kind: Holds, Facts: WalkStop{}}}}`}, "")},
			want:  "this is no Facts",
		},
		{
			name:  "wrong primitive type",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "1"}, "")},
			want:  "this is no string",
		},
		{
			name:  "invalid kind",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Walk": `map[string]WalkStop{"f": {Kind: 1}}`}, "")},
			want:  "this is no Kind",
		},
		{
			name:  "unresolved name",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "noSuchName"}, "")},
			want:  "declares noSuchName",
		},
		{
			name:  "cyclic name",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "first"}, "var first = second\nvar second = first")},
			want:  "named in its own value",
		},
		{
			name:  "duplicate declaration",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Held": "same"}, "const same = \"a\"\nconst same = \"b\"")},
			want:  "declared twice",
		},
		{
			name:  "duplicate struct field",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Walk": `map[string]WalkStop{"f": {Kind: Holds, Reason: "a", Reason: "b"}}`}, "")},
			want:  "sets Reason twice",
		},
		{
			name:  "unkeyed struct literal",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Walk": `map[string]WalkStop{"f": {"a", Holds, nil}}`}, "")},
			want:  "names no field",
		},
		{
			name:  "duplicate map key",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Origins": `map[string]string{"k": "a", "k": "b"}`}, "")},
			want:  "holds the key k twice",
		},
		{
			name:  "keyed slice element",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"CheckLayers": `[]string{0: "a"}`}, "")},
			want:  "has a key",
		},
		{
			name:  "misplaced Deleters in Facts",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Routes": `map[string]map[string]RouteStop{"r": {"f": {Kind: Holds, Facts: Facts{Deleters: map[string][]string{}}}}}`}, "")},
			want:  "Facts has no field Deleters",
		},
		{
			name:  "misplaced Inserters in Facts",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Routes": `map[string]map[string]RouteStop{"r": {"f": {Kind: Holds, Facts: Facts{Inserters: map[string][]string{}}}}}`}, "")},
			want:  "Facts has no field Inserters",
		},
		{
			name:  "misplaced Callers in Facts",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Routes": `map[string]map[string]RouteStop{"r": {"f": {Kind: Holds, Facts: Facts{Callers: map[string][]string{}}}}}`}, "")},
			want:  "Facts has no field Callers",
		},
		{
			name:  "compiled field in Stops",
			files: map[string]string{"capability_census.go": strings.Replace(minimalStopsSource(nil, ""), "var Stops = Census{\n", "var Stops = Census{\n\tUndeleted: nil,\n", 1)},
			want:  "Census.Undeleted is kept in",
		},
		{
			name:  "route facts field in Stops",
			files: map[string]string{"capability_census.go": strings.Replace(minimalStopsSource(nil, ""), "var Stops = Census{\n", "var Stops = Census{\n\tRouteFacts: nil,\n", 1)},
			want:  "Census.RouteFacts is kept in",
		},
		{
			name:  "omitted API field in Stops",
			files: map[string]string{"capability_census.go": minimalStopsSource(map[string]string{"Walk": ""}, "")},
			want:  "Stops leaves out Census.Walk",
		},
		{
			name:  "unused declaration",
			files: map[string]string{"capability_census.go": minimalStopsSource(nil, `const unused = "never referenced"`)},
			want:  "nothing Stops holds names unused",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			paths := make([]string, 0, len(row.files))
			for path := range row.files {
				paths = append(paths, path)
			}
			slices.Sort(paths)
			_, err := readStops(paths, memoryRead(row.files))
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("readStops error = %v, want %q", err, row.want)
			}
		})
	}
}

func TestTableReaderPreservesSharedValuesAndNilVsEmpty(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"capability_census.go": minimalStopsSource(map[string]string{
			"Routes":        "sharedRoutes",
			"StatusReaders": `map[string]StatusReader{"net/http.Error": {Argument: -1, Statuses: []int{403}, Reason: sharedReason}}`,
			"Sites":         `map[string]map[string]SiteStop{"api.f": {"NOT_FOUND": {Count: 1, Reason: sharedReason, Upsert: true}}}`,
			"Implementers":  `map[string][]string{"empty.Iface": {}, "nil.Iface": nil}`,
			"ServeHTTP":     `map[SiteKey]string{}`,
			"DocsReads":     "nil",
			"UnreadDeletes": `map[string]UnreadDelete{"api.dropDyn": {Reason: "reads dynamic table", Code: map[string]string{"api.dropDyn": "0000000000000000"}}}`,
		}, `const sharedPrefix = "shared "
const sharedReason = sharedPrefix + "reason"
var sharedStop = RouteStop{Kind: Drops, Reason: sharedReason}
var sharedRoutes = map[string]map[string]RouteStop{
	"POST /a": {"api.f": sharedStop},
	"POST /b": {"api.f": sharedStop},
}`),
	}
	table, err := readStops([]string{"capability_census.go"}, memoryRead(files))
	if err != nil {
		t.Fatal(err)
	}
	wantStop := RouteStop{Kind: Drops, Reason: "shared reason"}
	if got := table.Routes["POST /a"]["api.f"]; !reflect.DeepEqual(got, wantStop) {
		t.Fatalf("POST /a stop = %#v, want %#v", got, wantStop)
	}
	if got := table.Routes["POST /b"]["api.f"]; !reflect.DeepEqual(got, wantStop) {
		t.Fatalf("POST /b stop = %#v, want %#v", got, wantStop)
	}
	if got := table.StatusReaders["net/http.Error"]; got.Argument != -1 || !slices.Equal(got.Statuses, []int{403}) {
		t.Fatalf("StatusReader = %#v", got)
	}
	if got := table.Sites["api.f"]["NOT_FOUND"]; !got.Upsert || got.Count != 1 {
		t.Fatalf("SiteStop = %#v", got)
	}
	if table.Implementers["empty.Iface"] == nil || len(table.Implementers["empty.Iface"]) != 0 {
		t.Fatalf("empty slice became %#v", table.Implementers["empty.Iface"])
	}
	if table.Implementers["nil.Iface"] != nil {
		t.Fatalf("nil slice became %#v", table.Implementers["nil.Iface"])
	}
	if table.ServeHTTP == nil || len(table.ServeHTTP) != 0 {
		t.Fatalf("empty map became %#v", table.ServeHTTP)
	}
	if table.DocsReads != nil {
		t.Fatalf("nil map became %#v", table.DocsReads)
	}
	if got := table.UnreadDeletes["api.dropDyn"]; got.Reason != "reads dynamic table" || got.Code["api.dropDyn"] != "0000000000000000" {
		t.Fatalf("UnreadDeletes[api.dropDyn] = %#v", got)
	}
}

func TestHeldGoFileRoundTripsBackticks(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"",
		"walk api.f\tapi.f 403 DENIED\t1\n",
		"returns api.f\tpeoplestore.Q returns row q.QueryRow(ctx, `select 1`, `a`)\t1\n",
	} {
		source := heldGoFile(want)
		var got string
		if err := readTable([]string{"capability_census_held.go"}, memoryRead(map[string]string{"capability_census_held.go": source}), "stopsHeld", &got); err != nil {
			t.Fatalf("read heldGoFile(%q): %v\n%s", want, err, source)
		}
		if got != want {
			t.Fatalf("held round-trip:\ngot:  %q\nwant: %q", got, want)
		}
	}
}

func TestServedFactRefusesAbsentAPI(t *testing.T) {
	t.Parallel()
	noImport := &analysis.Pass{Pkg: types.NewPackage(serverPath, "main")}
	if _, err := importServedTables(noImport); err == nil || !strings.Contains(err.Error(), "no census tables") {
		t.Fatalf("missing api import = %v", err)
	}
	pkg := types.NewPackage(serverPath, "main")
	pkg.SetImports([]*types.Package{types.NewPackage(apiPath, "api")})
	noFact := &analysis.Pass{Pkg: pkg, ImportPackageFact: func(*types.Package, analysis.Fact) bool { return false }}
	if _, err := importServedTables(noFact); err == nil || !strings.Contains(err.Error(), "no census tables") {
		t.Fatalf("missing api fact = %v", err)
	}
}

func TestProductionAnalyzerReadsIgnoredTablesAndTransportsServedFact(t *testing.T) {
	t.Parallel()
	dir := copiedTree(t, filepath.Join(analysistest.TestData(), "forwards"))
	tablePath := filepath.Join(dir, "src", filepath.FromSlash(apiTree), "capability_census.go")
	source := minimalStopsSource(map[string]string{
		"Implementers": `map[string][]string{"indexer.Pinger": {"served.titler"}, "served.Absent": nil}`,
		"DepsFields":   `map[string]string{"indexer.Endpoint.Token": "main sets a literal that indexes"}`,
		"MainHashes":   `map[string]string{"indexer.Endpoint.Token": "` + dialHash + `"}`,
		"DepsReads":    `map[string]map[string]string{"indexer.Endpoint.Token": {"indexer.Index": "e89b501b31db1024", "indexer.ReadTitle": "a3d97bccaf507bea", "main.dial": "879c4d531432edab"}}`,
		"ResultOnly":   `map[string]string{"strings": "pure"}`,
	}, "")
	if err := os.WriteFile(tablePath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	got := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, serverTree)
	for _, want := range []string{
		"Census.Implementers lists served.titler",
		"served.pinger implements it",
		"Census.Implementers names it, and the server's program holds no interface of that name",
	} {
		if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, want) }) {
			t.Errorf("served pass via fact missed %q; got:\n%s", want, strings.Join(got, "\n"))
		}
	}

	if err := os.Remove(tablePath); err != nil {
		t.Fatal(err)
	}
	missingAPI := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, apiTree)
	if !slices.ContainsFunc(missingAPI, func(line string) bool { return strings.Contains(line, "declares Stops") }) {
		t.Errorf("missing API table file did not fail closed; got:\n%s", strings.Join(missingAPI, "\n"))
	}
	missingFact := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, serverTree)
	if !slices.ContainsFunc(missingFact, func(line string) bool { return strings.Contains(line, "no census tables") }) {
		t.Errorf("missing API fact did not refuse cmd/dispatch; got:\n%s", strings.Join(missingFact, "\n"))
	}
}

func TestPerPackageUnreadDeletesReportsMissingAndUndeclared(t *testing.T) {
	t.Parallel()
	dir := copiedTree(t, filepath.Join(analysistest.TestData(), "forwards"))
	indexerDir := filepath.Join(dir, "src", filepath.FromSlash(dispatchPath+"/indexer"))
	factFile := filepath.Join(indexerDir, "deploys.go")
	factSource, err := os.ReadFile(factFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(factFile, []byte(strings.Replace(string(factSource), "package indexer",
		"package indexer // want package:`shared work faults`", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	wipeFile := filepath.Join(indexerDir, "wipe.go")
	if err := os.WriteFile(wipeFile, []byte("package indexer\n\nfunc wipeRuntime(table string) string {\n\treturn \"delete from \" + table\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	without := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, dispatchPath+"/indexer")
	if !slices.ContainsFunc(without, func(line string) bool {
		return strings.Contains(line, "indexer.wipeRuntime: it deletes rows of a table it names at run time")
	}) {
		t.Fatalf("missing unread-delete entry did not report runtime delete:\n%s", strings.Join(without, "\n"))
	}

	unreadPath := filepath.Join(indexerDir, "capability_census_unread_deletes.go")
	unreadSource := "//go:build ignore\n\npackage indexer\n\nvar unreadDeletes = map[string]UnreadDelete{\n\t\"indexer.noSuchFunc\": {Reason: \"undeclared\"},\n}\n"
	if err := os.WriteFile(unreadPath, []byte(unreadSource), 0o644); err != nil {
		t.Fatal(err)
	}
	withUndeclared := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, dispatchPath+"/indexer")
	if !slices.ContainsFunc(withUndeclared, func(line string) bool {
		return strings.Contains(line, "indexer.noSuchFunc: Census.UnreadDeletes lists it, and package indexer declares no function of that name")
	}) {
		t.Fatalf("undeclared unread-delete entry did not report:\n%s", strings.Join(withUndeclared, "\n"))
	}

	unreadSource = "//go:build ignore\n\npackage indexer\n\nvar unreadDeletes = map[string]UnreadDelete{\n\t\"indexer.wipeRuntime\": {},\n}\n"
	if err := os.WriteFile(unreadPath, []byte(unreadSource), 0o644); err != nil {
		t.Fatal(err)
	}
	unqualified := linttest.Reported(t, dir, Analyzer, linttest.Unmatched, dispatchPath+"/indexer")
	for _, want := range []string{"Census.UnreadDeletes gives no reason", "Census.UnreadDeletes pins no code of its own function"} {
		if !slices.ContainsFunc(unqualified, func(line string) bool {
			return strings.Contains(line, "indexer.wipeRuntime:") && strings.Contains(line, want)
		}) {
			t.Errorf("unqualified unread-delete entry did not report %q:\n%s", want, strings.Join(unqualified, "\n"))
		}
	}
}

func TestRouteFactsReportsOrphanAndEmptyEntries(t *testing.T) {
	t.Parallel()
	census := forwarded
	census.RouteFacts = map[string]map[string]RouteFacts{
		"POST /api/v2/forwards/cut": {
			"api.keep":  {},
			"api.ghost": {Deleters: map[string][]string{"kept_rows": {"api.dropKept"}}},
		},
	}
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(held(t, census, "forwards")), linttest.Unmatched, apiTree)
	for _, want := range []string{
		"api.keep: Census.RouteFacts names its stop on POST /api/v2/forwards/cut with no Deleters, Inserters or Callers",
		"api.ghost: Census.RouteFacts names its stop on POST /api/v2/forwards/cut, and Census.Routes has no matching stop",
	} {
		if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, want) }) {
			t.Errorf("RouteFacts check missed %q; got:\n%s", want, strings.Join(got, "\n"))
		}
	}
}
