package statementprepare

import (
	"bytes"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqllint"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

func fixtureSite(name, kind, sql string, line int) sqlsites.StatementSite {
	return sqlsites.StatementSite{
		Module: "issues", Position: token.Position{Filename: "packages/envoy/issuestore/read.go", Offset: line * 20, Line: line, Column: 1},
		Holder: tables.Holder{Kind: "func", Name: name}, Name: name, SQL: sql, Kind: kind, Status: "static",
	}
}

func TestManifestPreservesEveryOwnedSiteAndEmptyModule(t *testing.T) {
	set, err := tables.ReadModules(fstest.MapFS{
		".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\n")},
		".dispatch/architecture/dispatch-issues.md": {Data: []byte("---\ntitle: Issues\nparent: dispatch-server\npaths: [packages/envoy/issuestore]\n---\n")},
		".dispatch/architecture/dispatch-empty.md":  {Data: []byte("---\ntitle: Empty\nparent: dispatch-server\npaths: [packages/envoy/empty]\n---\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	declaration := fixtureSite("IssueTitle", "declaration", "select title from issues", 3)
	inline := fixtureSite("InlineRead", "inline", declaration.SQL, 7)
	unresolved := fixtureSite("DynamicRead", "execution", "", 11)
	unresolved.Status, unresolved.Detail = "unresolved", "SQL argument is not a compile-time string constant"
	unsupported := fixtureSite("CopyRows", "execution", "", 15)
	unsupported.Status, unsupported.Detail = "unsupported", "CopyFrom has an identifier rather than complete SQL"
	census := &sqllint.Census{
		Set: set, Files: []string{declaration.Position.Filename},
		Inventory: []sqlsites.StatementSite{inline, unsupported, declaration, unresolved},
	}
	manifest, err := ManifestOf(census)
	if err != nil {
		t.Fatal(err)
	}
	var encoded bytes.Buffer
	if err := manifest.Encode(&encoded); err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(decoded.Modules, []string{"empty", "issues"}) {
		t.Fatalf("modules = %v; want empty and issues", decoded.Modules)
	}
	if !reflect.DeepEqual(decoded.Sites, []sqlsites.StatementSite{declaration, inline, unresolved, unsupported}) {
		t.Fatalf("round-tripped sites = %+v", decoded.Sites)
	}
	if got := decoded.Counts(); !reflect.DeepEqual(got, []ModuleCount{
		{Module: "empty"}, {Module: "issues", Static: 2, Unresolved: 1, Unsupported: 1},
	}) {
		t.Fatalf("counts = %+v", got)
	}
	census.Inventory[0].Module = "empty"
	if _, err := ManifestOf(census); err == nil || !strings.Contains(err.Error(), "owned by issues") {
		t.Fatalf("wrong ownership error = %v", err)
	}
}

func TestModulePartitionsCoverEverySiteExactlyOnce(t *testing.T) {
	manifest := &Manifest{Version: 1, Modules: []string{"empty", "issues", "posts"}, Files: []string{"packages/envoy/issuestore/read.go", "packages/envoy/poststore/read.go"}}
	for i, module := range []string{"issues", "posts", "issues"} {
		site := fixtureSite("Read", "inline", "select 1", i+1)
		site.Module = module
		if module == "posts" {
			site.Position.Filename = "packages/envoy/poststore/read.go"
		}
		manifest.Sites = append(manifest.Sites, site)
	}
	modules, sites := map[string]int{}, map[sqlsites.StatementSite]int{}
	for index := range 5 {
		part, err := manifest.Select(Partition{Index: index, Count: 5})
		if err != nil {
			t.Fatal(err)
		}
		for _, module := range part.Modules {
			modules[module]++
		}
		for _, site := range part.Sites {
			sites[site]++
			if !slices.Contains(part.Modules, site.Module) {
				t.Fatalf("site %s is in a partition without its module", SiteID(site))
			}
		}
	}
	for _, module := range manifest.Modules {
		if modules[module] != 1 {
			t.Errorf("module %s occurs in %d partitions", module, modules[module])
		}
	}
	for _, site := range manifest.Sites {
		if sites[site] != 1 {
			t.Errorf("site %s occurs in %d partitions", SiteID(site), sites[site])
		}
	}
	for _, text := range []string{"", "-1/2", "2/2", "0/0", "0/2/3", "issues"} {
		if _, err := ParsePartition(text); err == nil {
			t.Errorf("partition %q was accepted", text)
		}
	}
	if _, err := manifest.Select(Partition{Count: 0}); err == nil {
		t.Fatal("a zero-sized partition was accepted")
	}
}

func TestInventoryComparisonRefusesMissingExtraAndChangedSites(t *testing.T) {
	first := fixtureSite("PackageRead", "declaration", "select title from issues", 3)
	second := fixtureSite("InlineRead", "inline", first.SQL, 7)
	changed := first
	changed.SQL = "select key from issues"
	for _, test := range []struct {
		name               string
		expected, prepared []sqlsites.StatementSite
		want               string
	}{
		{"omitted known site", []sqlsites.StatementSite{first, second}, []sqlsites.StatementSite{first}, "InlineRead"},
		{"unexpected prepared site", []sqlsites.StatementSite{first}, []sqlsites.StatementSite{first, second}, "unexpected prepared site"},
		{"different SQL", []sqlsites.StatementSite{first}, []sqlsites.StatementSite{changed}, "metadata differs"},
		{"duplicate preparation", []sqlsites.StatementSite{first}, []sqlsites.StatementSite{first, first}, "duplicate prepared site"},
		{"duplicate expectation", []sqlsites.StatementSite{first, first}, []sqlsites.StatementSite{first}, "duplicate expected site"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := Compare(test.expected, test.prepared)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("comparison = %v; want %s", err, test.want)
			}
		})
	}
	if err := Compare([]sqlsites.StatementSite{first, second}, []sqlsites.StatementSite{second, first}); err != nil {
		t.Fatal(err)
	}
}

func TestManifestRefusesUnreportedAndUnknownSites(t *testing.T) {
	for _, test := range []struct{ name, encoded, want string }{
		{"format version", `{"version":2,"modules":["issues"],"files":[],"sites":[]}`, "version"},
		{"unknown module", `{"version":1,"modules":["posts"],"files":["packages/envoy/issuestore/read.go"],"sites":[{"Module":"issues","Position":{"Filename":"packages/envoy/issuestore/read.go","Line":1,"Column":1},"Kind":"inline","Status":"static","SQL":"select 1"}]}`, "unknown module"},
		{"missing file", `{"version":1,"modules":["issues"],"files":[],"sites":[{"Module":"issues","Position":{"Filename":"packages/envoy/issuestore/read.go","Line":1,"Column":1},"Kind":"inline","Status":"static","SQL":"select 1"}]}`, "not in the checked file inventory"},
		{"unknown status", `{"version":1,"modules":["issues"],"files":["packages/envoy/issuestore/read.go"],"sites":[{"Module":"issues","Position":{"Filename":"packages/envoy/issuestore/read.go","Line":1,"Column":1},"Kind":"inline","Status":"ignored","SQL":"select 1"}]}`, "unknown status"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(test.encoded)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("decode = %v; want %s", err, test.want)
			}
		})
	}
}
