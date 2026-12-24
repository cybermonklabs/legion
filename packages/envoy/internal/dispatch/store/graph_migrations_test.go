package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/graphmigrationtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const graphProtocolFoundation = 20261224201607
const graphProtocolFoundationFile = "20261224201607_graph_transaction_protocol.up.sql"
const graphProtocolArrivalsFile = "20261224201635_graph_transaction_arrivals.up.sql"

// These test-only versions sort after both protocol migrations on a fresh database.
const (
	graphDirectFixture       = "99990101000000_direct.up.sql"
	graphZeroFixture         = "99990101000001_zero.up.sql"
	graphDocumentFreeFixture = "99990101000002_document_free.up.sql"
)

// Pinned historical writers: the sixteen at main db3dc1a40c24cf7cae401d611683e515de2ca8ad, and the
// four main added below the foundation since, each pinned by name and checksum:
// 20261210181500_graph_supertags_plan_task_size_skills_docs (c45f34c8894d6a032bc1ceb82ce8cdf506eeb754),
// 20261211210457_graph_supertags_plan_task_issue (d32f68c975525d044be20acb3deb455818487cab),
// 20261211221433_graph_supertags_check_branches (aa8dc2d493a6bf87db13eeed418ff02ef512e217) and
// 20261212000635_graph_supertags_plan_task_size_creatable_19 (b8d5819464c5977c9f4d0c0fa59c2c2935afe957).
// No version range admits a legacy writer: a timestamp below the foundation puts no migration on
// this list.
var legacyGraphMigrations = []string{
	"20261109051232_graph_supertags.up.sql",
	"20261113230000_graph_supertags_check_ci_check.up.sql",
	"20261115130000_graph_supertags_element_versions.up.sql",
	"20261122230406_interaction_source.up.sql",
	"20261123080000_graph_supertags_plan_task_steps.up.sql",
	"20261123174710_lens_catalogue.up.sql",
	"20261123174720_lens_catalogue_further_kinds.up.sql",
	"20261125125701_graph_supertags_check_subject.up.sql",
	"20261127114415_graph_supertags_plan_task_parent.up.sql",
	"20261128205540_graph_supertags_plan_task_owner.up.sql",
	"20261129030553_graph_supertags_plan_task_merges.up.sql",
	"20261129151022_graph_supertags_decision_reading.up.sql",
	"20261201075933_graph_supertags_plan_role.up.sql",
	"20261201081635_graph_supertags_check_ci_repo.up.sql",
	"20261201193844_graph_supertags_version_15.up.sql",
	"20261203111020_graph_supertags_ask_waits_on_person.up.sql",
	"20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql",
	"20261211210457_graph_supertags_plan_task_issue.up.sql",
	"20261211221433_graph_supertags_check_branches.up.sql",
	"20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql",
}

// Byte receipts from the approved source, not hashes learned from this checkout.
var legacyGraphMigrationHashes = map[string]string{
	"20261109051232_graph_supertags.up.sql":                             "343caf256b3771cbcbb09056f16a9011692fd7d08a5c24ba903d150d487ca151",
	"20261113230000_graph_supertags_check_ci_check.up.sql":              "6671853856fd5aef73e593402824c31f14884add4b2ce82897b32511e4c346f8",
	"20261115130000_graph_supertags_element_versions.up.sql":            "0b8b9e934ca74b080752f3fddf394dc47dfd6452bc7dc8b8e1e00fa234757040",
	"20261122230406_interaction_source.up.sql":                          "ccb3ab5af3ddbd414af7a146801339acddb64aaf4f96749879c8f9533c834a35",
	"20261123080000_graph_supertags_plan_task_steps.up.sql":             "0d8ff9fd4cc541ce7f525c3a6f6e94dc4a566341d9f2e2b242f48333730c1a93",
	"20261123174710_lens_catalogue.up.sql":                              "b340206898ead9d2e42041761c5f9e5d0090f845ed1ae58437c50910eb4d6d9e",
	"20261123174720_lens_catalogue_further_kinds.up.sql":                "e1474b1a257eb008600549e7f2b28377285edc978eb7594d38986418a5e4e11e",
	"20261125125701_graph_supertags_check_subject.up.sql":               "62571a5dda3b5be584c7ffc092a1403686b5d8a0cd047c34f1aa2dff80547c2d",
	"20261127114415_graph_supertags_plan_task_parent.up.sql":            "4e32b759bbe38e842c42b27c39682a58688d9c9d5362069bd3a388a018fad21c",
	"20261128205540_graph_supertags_plan_task_owner.up.sql":             "632763163a4558f5cf7649f4ad2ccf1ac2697c07f4f3ac98d74159c325b3514a",
	"20261129030553_graph_supertags_plan_task_merges.up.sql":            "0c196ced25490536ee5e2c851d847ad93cbe3d2aba7555deb19c352f552c6ddc",
	"20261129151022_graph_supertags_decision_reading.up.sql":            "430c6e3479ad9e8a9a649187d37b63f230780feb729343642d10bf4bc59cdf3a",
	"20261201075933_graph_supertags_plan_role.up.sql":                   "de1fcf5c1e8dd0b683c085cf48a98a88396baadceba41fb4b4d94f35ff9dcc3a",
	"20261201081635_graph_supertags_check_ci_repo.up.sql":               "f9999474e1e1a60aee9eba8f5bff652ae61110bdd3ce704ffad1b4e27fff9e57",
	"20261201193844_graph_supertags_version_15.up.sql":                  "7d0862fd0d3d22c5e20560430470f404a6035a05ab7d84313a1b78a65e7a5723",
	"20261203111020_graph_supertags_ask_waits_on_person.up.sql":         "3d8bda40777c8adcc12a6c28a1c3943539d3fc3d0a7477d4a127eca2ae050c84",
	"20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql":  "3e7e7c2151e244b64be95c58f3f2f98280efb4dfd82b3c020df516f26fc1d7fd",
	"20261211210457_graph_supertags_plan_task_issue.up.sql":             "be0045070e748f708182a7e94879828616bb138e8977f22787b418c18e9f47f7",
	"20261211221433_graph_supertags_check_branches.up.sql":              "9dbe3bfb7a88392934c171e457f9c9b94cfced0453e2b871ab7ab4ea8d754a56",
	"20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql": "bbefe58672739b4af71f220954a64f12a569068c81b99b2864420754f87530d5",
}

// landedBeforeProtocolGraphMigrations holds separately receipted graph writers that predate
// the foundation but are not in the frozen historical inventory. Each writes graph_nodes or
// graph_tuples directly (the empty-database baseline restores their seed rows), so only its
// name and receipt admit it.
var landedBeforeProtocolGraphMigrations = map[string]struct{ sha256, reason, pullRequest string }{
	"20261220103500_graph_supertags_version_19.up.sql": {
		sha256:      "1b3715c16daace56c609f45c40737ebbba7731d1e95ecea5377d549a29568c8a",
		reason:      "landed before the protocol",
		pullRequest: "cybermonklabs/legion#9919",
	},
	"20261222135642_graph_supertags_plan_task_pull_request.up.sql": {
		sha256:      "89cdda5797b18750a247feaf4e86c791c301b2944c4c820c8c8a57640e8e162d",
		reason:      "landed before the protocol",
		pullRequest: "cybermonklabs/legion#11524",
	},
	"20261222135742_graph_supertags_plan_task_needs.up.sql": {
		sha256:      "e83b28c547ed15aefc3118f7d5260f0c457335f517efd373d0cccc554da98e79",
		reason:      "landed before the protocol",
		pullRequest: "cybermonklabs/legion#11564",
	},
	"20261222142100_graph_supertags_plan_task_workspace.up.sql": {
		sha256:      "589920a9f3f77d40c05285e1fe00d0e31435e910122d339fc9018f5a360f4b8a",
		reason:      "landed before the protocol",
		pullRequest: "cybermonklabs/legion#11713",
	},
	"20261222175100_baseline.up.sql": {
		sha256:      "0b69195e8efda0ff56e49ef0c2642b1fea42126e7820044de38bad4f79340f13",
		reason:      "landed empty-database baseline restores pre-protocol seed rows",
		pullRequest: "cybermonklabs/legion#11002",
	},
	"20261224021908_graph_supertags_change_request.up.sql": {
		sha256:      "61cdbbad0dcc01b392cb985273af54c1f8b175bbcf6fae51067b458d3ef2d47b",
		reason:      "landed change-request block schema writes graph nodes and tuples",
		pullRequest: "cybermonklabs/legion#6399",
	},
}

// These two landed files add rowless triggers whose functions are in an earlier file.
// Their historical receipts admit that schema, not graph writes.
var landedGraphSchemaReceipts = map[string]string{
	"20261221015408_backlink_counts_graph_nodes_triggers.up.sql":  "02e84ed8094a94d2ad8eb791efa269ae775c5fac1e86b8ef77bd2158681fc33f",
	"20261221015409_backlink_counts_graph_tuples_triggers.up.sql": "de6fcad6253c2110c2ba2bf81ebc526430d0aa481d6fce2f37af4fcd991e4f1b",
}

// pinnedGraphWriter reports whether m is a graph writer the reader admits without the protocol:
// one of the twenty historical writers below the foundation, whose receipt GraphMigrationRefusals
// checks, or a writer landed before the protocol whose bytes its pin admits.
func pinnedGraphWriter(m pgmigrate.Migration) bool {
	if slices.Contains(legacyGraphMigrations, m.Name) {
		return true
	}
	pin, landed := landedBeforeProtocolGraphMigrations[m.Name]
	return landed && graphmigrationtest.ReceiptAdmits(m, pin.sha256)
}

//go:embed testdata/graph_migration/* testdata/graph_migration_census/*
var graphMigrationFixtures embed.FS

//go:embed testdata/graph_migration_history.json
var graphMigrationHistoryJSON []byte

//go:embed testdata/graph_migration_main_cut.json
var graphMigrationMainCutJSON []byte

func graphMigrationHistory(t *testing.T) map[string]string {
	t.Helper()
	var historical map[string]string
	if err := json.Unmarshal(graphMigrationHistoryJSON, &historical); err != nil {
		t.Fatal(err)
	}
	return historical
}

// graphMigrationHistoryRefusals compares the committed receipts with every embedded forward
// migration below the foundation: a listed file its receipt no longer admits
// (graphmigrationtest.ReceiptAdmits), and a receipt with no embedded file, are refused. A file
// with no receipt is no history; GraphMigrationRefusals reads it as a file above the foundation.
func graphMigrationHistoryRefusals(migrations []pgmigrate.Migration, historical map[string]string) []string {
	var refusals []string
	found := map[string]bool{}
	for _, migration := range migrations {
		if migration.Version >= graphProtocolFoundation {
			continue
		}
		found[migration.Name] = true
		if want, listed := historical[migration.Name]; listed {
			if !graphmigrationtest.ReceiptAdmits(migration, want) {
				refusals = append(refusals, fmt.Sprintf("historical migration %s has sha256 %s; receipt requires sha256 %s", migration.Name, pgmigrate.Checksum([]byte(migration.SQL)), want))
			}
		}
	}
	for name := range historical {
		if !found[name] {
			refusals = append(refusals, "historical receipt has no pre-foundation migration: "+name)
		}
	}
	slices.Sort(refusals)
	return refusals
}

// A later file can sort below the foundation without taking on a historical receipt.
func TestEveryGraphMigrationReceiptMatchesItsEmbeddedFile(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	historical := graphMigrationHistory(t)
	if len(historical) != 637 {
		t.Fatalf("historical receipts=%d; want the 637 files at main a12aec53bb4b069c4eba36f6db7f8276fd34a2ca", len(historical))
	}
	var cut struct {
		Commit     string            `json:"commit"`
		Migrations map[string]string `json:"migrations"`
	}
	if err := json.Unmarshal(graphMigrationMainCutJSON, &cut); err != nil {
		t.Fatal(err)
	}
	if cut.Commit != "5382fe412991f4feea88e2160d2e35b46640fd0f" || len(cut.Migrations) != 178 {
		t.Fatalf("main cut %s has %d supplemental receipts; want 178 at 5382fe412991f4feea88e2160d2e35b46640fd0f", cut.Commit, len(cut.Migrations))
	}
	for name, checksum := range cut.Migrations {
		if _, exists := historical[name]; exists {
			t.Fatalf("supplemental receipt %s overlaps the frozen inventory", name)
		}
		historical[name] = checksum
	}
	if refusals := graphMigrationHistoryRefusals(migrations, historical); len(refusals) != 0 {
		t.Fatal(strings.Join(refusals, "; "))
	}
}

func TestGraphMigrationHistoryInventoryRefusesChangedAndExtraReceipts(t *testing.T) {
	t.Parallel()
	m := pgmigrate.Migration{Version: graphProtocolFoundation - 1, Name: "historical.up.sql", SQL: "select 1;"}
	checksum := pgmigrate.Checksum([]byte(m.SQL))
	changed := pgmigrate.Checksum([]byte(m.SQL + "\n-- changed\n"))
	// A comment-only edit of a landed migration names the text it replaces; the receipt of that
	// text admits it, and a replaces line naming another text or another file admits nothing.
	edited := m
	edited.Replaces = []pgmigrate.Identity{{Name: m.Name, Checksum: changed}}
	other := m
	other.Replaces = []pgmigrate.Identity{{Name: "another.up.sql", Checksum: changed}, {Name: m.Name, Checksum: checksum}}
	for _, tc := range []struct {
		name       string
		migration  pgmigrate.Migration
		historical map[string]string
		want       []string
	}{
		{"exact", m, map[string]string{m.Name: checksum}, nil},
		{"no receipt", m, nil, nil},
		{"changed", m, map[string]string{m.Name: changed}, []string{
			"historical migration historical.up.sql has sha256 " + checksum + "; receipt requires sha256 " + changed,
		}},
		{"changed under a replaces line naming the receipt", edited, map[string]string{m.Name: changed}, nil},
		{"changed under replaces lines naming another file or text", other, map[string]string{m.Name: changed}, []string{
			"historical migration historical.up.sql has sha256 " + checksum + "; receipt requires sha256 " + changed,
		}},
		{"extra", m, map[string]string{m.Name: checksum, "unembedded.up.sql": checksum}, []string{
			"historical receipt has no pre-foundation migration: unembedded.up.sql",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := graphMigrationHistoryRefusals([]pgmigrate.Migration{tc.migration}, tc.historical); !slices.Equal(got, tc.want) {
				t.Fatalf("refusals=%q; want %q", got, tc.want)
			}
		})
	}
}

func TestEveryGraphWritingMigrationOpensAndSealsItsTransaction(t *testing.T) {
	t.Parallel()
	if len(legacyGraphMigrations) != 20 || len(legacyGraphMigrationHashes) != 20 {
		t.Fatal("historical graph inventory must retain twenty names and byte receipts")
	}
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]pgmigrate.Migration{}
	for _, migration := range migrations {
		byName[migration.Name] = migration
	}
	for _, name := range legacyGraphMigrations {
		migration, ok := byName[name]
		if !ok {
			continue // reported as absent below
		}
		if !graphmigrationtest.ReceiptAdmits(migration, legacyGraphMigrationHashes[name]) {
			t.Errorf("historical graph migration %s sha256=%s, want approved bytes %s", name, migration.Checksum, legacyGraphMigrationHashes[name])
		}
	}
	historical := graphMigrationHistory(t)
	for name, receipt := range landedGraphSchemaReceipts {
		migration, ok := byName[name]
		if !ok || migration.Version >= graphProtocolFoundation || !graphmigrationtest.ReceiptAdmits(migration, receipt) {
			t.Errorf("landed graph schema %s is absent, above the foundation, or changed from %s", name, receipt)
		}
		historical[name] = receipt
	}
	for name, pin := range landedBeforeProtocolGraphMigrations {
		migration, ok := byName[name]
		if !ok {
			t.Errorf("graph migration %s, %s (%s), is absent", name, pin.reason, pin.pullRequest)
			continue
		}
		if migration.Version >= graphProtocolFoundation {
			t.Errorf("graph migration %s, %s (%s), does not predate foundation %d", name, pin.reason, pin.pullRequest, graphProtocolFoundation)
		}
		if !graphmigrationtest.ReceiptAdmits(migration, pin.sha256) {
			t.Errorf("graph migration %s, %s (%s), sha256=%s, want the landed bytes %s", name, pin.reason, pin.pullRequest, migration.Checksum, pin.sha256)
		}
		historical[name] = pin.sha256
	}
	found := map[string]bool{}
	for _, migration := range migrations {
		found[migration.Name] = true
		if migration.Name == graphProtocolFoundationFile || migration.Name == graphProtocolArrivalsFile {
			continue
		}
		if refusals := graphmigrationtest.GraphMigrationRefusals(migration, graphProtocolFoundation, pinnedGraphWriter(migration), historical); len(refusals) != 0 {
			t.Errorf("%s: %s", migration.Name, strings.Join(refusals, "; "))
		}
	}
	for _, name := range append(slices.Clone(legacyGraphMigrations), graphProtocolFoundationFile, graphProtocolArrivalsFile) {
		if !found[name] {
			t.Errorf("pinned graph migration %s is absent", name)
		}
	}
	for _, tc := range []struct {
		name      string
		statement int
	}{
		{"20261221081300_text_trees_legacy_check.up.sql", 3},
		{"20261221081302_text_trees_partitioned.up.sql", 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			landed, ok := byName[tc.name]
			if !ok {
				t.Fatalf("shipped text-tree migration %s is absent", tc.name)
			}
			const rawFormat = "PL/pgSQL EXECUTE format() puts a %s argument into its SQL as raw text"
			for _, control := range []struct {
				name, sql, file, want string
			}{
				{"changed_header_comment", "-- changed header\n" + landed.SQL, landed.Name, fmt.Sprintf("statement %d: %s", tc.statement, rawFormat)},
				{"changed_body_bytes", strings.Replace(landed.SQL, "declare h integer;", "declare h integer; -- changed", 1), landed.Name, fmt.Sprintf("statement %d: %s", tc.statement, rawFormat)},
				{"untrusted_bound", strings.Replace(landed.SQL, ", h);", ", current_setting('test.raw_bound'));", 1), landed.Name, fmt.Sprintf("statement %d: %s", tc.statement, rawFormat)},
				{"renamed_file", landed.SQL, fmt.Sprintf("%d_other.up.sql", landed.Version), fmt.Sprintf("statement %d: %s", tc.statement, rawFormat)},
				{"moved_statement", "select 1;\n" + landed.SQL, landed.Name, fmt.Sprintf("statement %d: %s", tc.statement+1, rawFormat)},
				{"unrelated_execute", landed.SQL + "\ndo $$ begin execute format('select %s', current_setting('test.raw_bound')); end $$;\n", landed.Name, fmt.Sprintf("statement %d: %s", tc.statement+1, rawFormat)},
				{"unreadable_execute", landed.SQL + "\ndo $$ begin execute 'select from where'; end $$;\n", landed.Name, fmt.Sprintf("statement %d: PL/pgSQL EXECUTE literal does not parse", tc.statement+1)},
				{"graph_write", landed.SQL + "\nupdate public.graph_nodes set state = 'gone' where kind = 'person' and id = 'control';\n", landed.Name, "writes graph_nodes outside the graph transaction protocol"},
			} {
				t.Run(control.name, func(t *testing.T) {
					if control.sql == landed.SQL && control.file == landed.Name {
						t.Fatal("control did not change the migration")
					}
					changed := landed
					changed.SQL, changed.Name = control.sql, control.file
					changed.Checksum = pgmigrate.Checksum([]byte(changed.SQL))
					if got := graphmigrationtest.GraphMigrationRefusals(changed, graphProtocolFoundation, pinnedGraphWriter(changed), historical); !strings.Contains(strings.Join(got, "; "), control.want) {
						t.Fatalf("refusals=%q; want one saying %q", got, control.want)
					}
				})
			}
		})
	}
	// A pre-foundation file without a receipt, as an open change below the foundation holds, is
	// admitted when it writes no graph or protocol table and refused by name when it does, with
	// what it writes.
	graphWriter := pgmigrate.Migration{Version: graphProtocolFoundation - 1, Name: fmt.Sprintf("%d_unlisted.up.sql", graphProtocolFoundation-1), SQL: `update graph_nodes set state='gone' where kind='person' and id='unlisted'`}
	want := []string{fmt.Sprintf("unlisted migration %s predates the graph transaction protocol and writes a graph or protocol table (statement 1 writes graph_nodes outside the graph transaction protocol); give it a version after foundation %d and the protocol", graphWriter.Name, graphProtocolFoundation)}
	if got := graphmigrationtest.GraphMigrationRefusals(graphWriter, graphProtocolFoundation, false, historical); !slices.Equal(got, want) {
		t.Fatalf("unlisted graph-writing file refusals=%q; want %q", got, want)
	}
	ordinary := pgmigrate.Migration{Version: graphWriter.Version, Name: graphWriter.Name, SQL: `create table unlisted_ordinary (id bigint primary key); create index unlisted_ordinary_id on unlisted_ordinary (id);`}
	if got := graphmigrationtest.GraphMigrationRefusals(ordinary, graphProtocolFoundation, false, historical); len(got) != 0 {
		t.Fatalf("unlisted non-graph file refusals=%q; want none", got)
	}
	// A writer landed before the protocol is admitted by its name and a receipt of its landed
	// bytes (graphmigrationtest.ReceiptAdmits). A new file above the foundation must follow the
	// protocol, and the pinned file below the foundation must still match its receipt.
	for name, pin := range landedBeforeProtocolGraphMigrations {
		landed := byName[name]
		if got := graphmigrationtest.GraphMigrationRefusals(landed, graphProtocolFoundation, false, historical); !slices.Contains(got, "historical graph-writing migration is not one of the pinned legacy graph writers") {
			t.Errorf("%s without writer approval: refusals=%q; want the historical write refused", name, got)
		}
		const newVersion = graphProtocolFoundation + 2
		same := pgmigrate.Migration{Version: newVersion, Name: fmt.Sprintf("%d_same_shape.up.sql", newVersion), SQL: landed.SQL}
		if got := graphmigrationtest.GraphMigrationRefusals(same, graphProtocolFoundation, pinnedGraphWriter(same), historical); !slices.ContainsFunc(got, func(refusal string) bool {
			return strings.Contains(refusal, "S4: raw graph/protocol DML is forbidden: graph_tuples")
		}) {
			t.Errorf("%s as a new file of the same shape: refusals=%q; want the raw graph write refused", name, got)
		}

		changed := landed
		changed.SQL += "\n-- changed bytes\n"
		changed.Checksum = pgmigrate.Checksum([]byte(changed.SQL))
		want := fmt.Sprintf("historical migration %s has sha256 %s; receipt requires sha256 %s", name, changed.Checksum, pin.sha256)
		if got := graphmigrationtest.GraphMigrationRefusals(changed, graphProtocolFoundation, pinnedGraphWriter(changed), historical); !slices.Equal(got, []string{want}) {
			t.Errorf("%s with changed bytes: refusals=%q; want %q", name, got, want)
		}
	}
	for _, dir := range []string{"testdata/graph_migration", "testdata/graph_migration_census"} {
		entries, err := fs.ReadDir(graphMigrationFixtures, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".up.sql") {
				continue
			}
			text, err := fs.ReadFile(graphMigrationFixtures, dir+"/"+entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			m := pgmigrate.Migration{Version: graphProtocolFoundation + 2, Name: entry.Name(), SQL: string(text)}
			refusals := graphmigrationtest.GraphMigrationRefusals(m, graphProtocolFoundation, false, nil)
			wantRefused := strings.Contains(entry.Name(), "refuse_")
			if (len(refusals) > 0) != wantRefused {
				t.Errorf("%s: refusals=%v; want refused=%v", entry.Name(), refusals, wantRefused)
			}
			for _, want := range requiredGraphRefusals[entry.Name()] {
				if !strings.Contains(strings.Join(refusals, "; "), want) {
					t.Errorf("%s: refusals=%v; want one saying %q", entry.Name(), refusals, want)
				}
			}
		}
	}
}

// requiredGraphRefusals are refusals a fixture must make by name, beside being refused at all:
// the conditional wrapper is refused for its definition and, separately, for the DO branch that
// calls it, though the empty database would never take that branch.
var requiredGraphRefusals = map[string][]string{
	"20261217191020_refuse_conditional_wrapper.up.sql": {"statement 1: function or procedure body hides a graph/protocol writer", "statement 2 calls hidden_graph_writer"},
}

// graphMigrationSet feeds the real migrations and the named fixture migrations to Store.MigrateSet.
// With no names it includes every fixture of dir. It introduces no second migration runner.
func graphMigrationSet(t *testing.T, dir string, names ...string) fstest.MapFS {
	t.Helper()
	set := migrationsThrough(t, latestVersion)
	add := func(source fs.FS, path, name string) {
		data, err := fs.ReadFile(source, path+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	if len(names) == 0 {
		fixtures, err := fs.ReadDir(graphMigrationFixtures, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range fixtures {
			names = append(names, entry.Name())
		}
	}
	for _, name := range names {
		add(graphMigrationFixtures, dir, name)
	}
	return set
}

// The real runner (Store.MigrateSet) refuses a graph-writing migration that declares an artifact
// or block node without its derived document, empty or wrong, and a block whose document is read
// past its first '#': the open refuses it (GX006) before any gate or head, and nothing of it,
// its version row among them, is stored. The same runner applies the block whose id holds '#'
// declared with the document before its first '#', recorded with discovery noted.
func TestTheRunnerRefusesAMigrationNodeWithoutItsDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, fixture := range []string{
		"20261217191038_refuse_artifact_empty.up.sql",
		"20261217191039_refuse_block_empty.up.sql",
		"20261217191040_refuse_artifact_wrong.up.sql",
		"20261217191041_refuse_block_wrong.up.sql",
		"20261217191042_refuse_last_hash.up.sql",
	} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			err := db.MigrateSet(ctx, graphMigrationSet(t, "testdata/graph_migration_census", fixture))
			var pgErr *pgconn.PgError
			if err == nil || (!errors.As(err, &pgErr) && !strings.Contains(err.Error(), "GX006")) || (pgErr != nil && pgErr.Code != "GX006") {
				t.Fatalf("runner applied %s: %v; want the open's GX006 refusal", fixture, err)
			}
			var identities, gates, heads int
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), (select count(*) from graph_document_gates), (select count(*) from graph_node_heads), exists (select from schema_migrations where name = $1)`, fixture).Scan(&identities, &gates, &heads, &recorded); err != nil || identities+gates+heads != 0 || recorded {
				t.Fatalf("refused %s left identities=%d gates=%d heads=%d recorded=%v: %v", fixture, identities, gates, heads, recorded, err)
			}
		})
	}
	db := openTestStore(t)
	const admitted = "20261217191000_direct.up.sql"
	if err := db.MigrateSet(ctx, graphMigrationSet(t, "testdata/graph_migration_census", admitted)); err != nil {
		t.Fatalf("runner refused %s: %v", admitted, err)
	}
	var discovery, gate, head string
	if err := db.Pool.QueryRow(ctx, `select t.discovery, (select document_id from graph_document_gates), (select kind || '/' || id from graph_node_heads) from graph_transactions t where t.service = 'migration:' || $1`, admitted).Scan(&discovery, &gate, &head); err != nil || discovery != "noted" || gate != "d" || head != "block/d#x#y" {
		t.Fatalf("applied %s: discovery=%s gate=%s head=%s: %v", admitted, discovery, gate, head, err)
	}
}

// Read the actual trigger definition, installed function body and function settings. The control
// removes the seal check in this database only: an early firing then passes and the comparison
// must name the changed body.
func TestTheReviewedCloseIsTheInstalledInertBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	text, err := fs.ReadFile(migrationFiles, "migrations/"+graphProtocolFoundationFile)
	if err != nil {
		t.Fatal(err)
	}
	const opening = "create function public.graph_tx_close() returns trigger language plpgsql volatile as $$"
	start := strings.Index(string(text), opening)
	if start < 0 {
		t.Fatalf("%s defines no graph_tx_close as %q", graphProtocolFoundationFile, opening)
	}
	body, _, found := strings.Cut(string(text)[start+len(opening):], "$$")
	if !found {
		t.Fatal("graph_tx_close's body has no closing $$")
	}
	const definition = "CREATE CONSTRAINT TRIGGER graph_transactions_close AFTER INSERT ON public.graph_transactions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION graph_tx_close()"
	differences := func() []string {
		t.Helper()
		var triggers, definitions, sources []string
		var settings []string
		if err := db.Pool.QueryRow(ctx, `select
				array(select t.tgname::text from pg_trigger t where t.tgrelid = 'graph_transactions'::regclass and not t.tgisinternal and t.tgenabled <> 'D' order by 1),
				array(select pg_get_triggerdef(t.oid) from pg_trigger t where t.tgrelid = 'graph_transactions'::regclass and t.tgname = 'graph_transactions_close'),
				array(select p.prosrc from pg_proc p where p.proname = 'graph_tx_close'),
				coalesce((select p.proconfig from pg_proc p where p.proname = 'graph_tx_close' limit 1), '{}')`).Scan(&triggers, &definitions, &sources, &settings); err != nil {
			t.Fatal(err)
		}
		var differ []string
		if !slices.Equal(triggers, []string{"graph_transactions_close"}) {
			differ = append(differ, "graph_transactions holds the enabled triggers "+strings.Join(triggers, ", "))
		}
		if !slices.Equal(definitions, []string{definition}) {
			differ = append(differ, "graph_transactions_close is defined as "+strings.Join(definitions, "; "))
		}
		if !slices.Equal(sources, []string{body}) || len(settings) != 0 {
			differ = append(differ, "graph_tx_close is not the reviewed inert body")
		}
		return differ
	}
	if got := differences(); len(got) != 0 {
		t.Fatalf("the reviewed close is not the installed one: %v", got)
	}
	const sealCheck = "  if pg_catalog.current_setting('dispatch.graph_sealed', true) is distinct from new.id::text then\n    raise exception using errcode = 'P0001', message = 'graph transaction ' || new.id::text || ' was closed before its commit';\n  end if;\n"
	if !strings.Contains(body, sealCheck) {
		t.Fatal("the reviewed body holds no seal check for the control to remove")
	}
	if _, err := db.Pool.Exec(ctx, "create or replace function public.graph_tx_close() returns trigger language plpgsql volatile as $mutated$"+strings.Replace(body, sealCheck, "", 1)+"$mutated$"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select graph_tx_open('{"kind":"service","service":"mutation"}', '{}'::text[], '{}'::text[], '{person}'::text[], '{mutation}'::text[]); set constraints graph_transactions_close immediate`); err != nil {
		t.Fatalf("the close without its seal check refused an early firing: %v", err)
	}
	if got := differences(); len(got) == 0 || !strings.Contains(strings.Join(got, "; "), "graph_tx_close") {
		t.Fatalf("the comparison did not name the changed close body: %v", got)
	}
}

// TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks checks the embedded-file inventory,
// identity and recorder cleanup (I1/O1), and the executed paths against the independent lock
// matrix (O3). It records or compares F3 lock fixtures for the three runner fixtures. Categorical
// branch coverage belongs to the static migration reader.
func TestTouchedTablesOfAGraphWritingMigrationAreTheTablesItLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openEmptyTestStore(t)
	set := graphMigrationSet(t, "testdata/graph_migration")
	observed := observeGraphMigrations(t, ctx, db, set)
	if err := checkObservedVisits(set, observed); err != nil {
		t.Fatal(err)
	}
	assertEmbeddedObserverInventory(t, set, observed)
	t.Run("runner_skip_visit_control", func(t *testing.T) {
		const file = graphDocumentFreeFixture
		fresh := openTestStore(t)
		all := graphMigrationSet(t, "testdata/graph_migration", file)
		subset := fstest.MapFS{"migrations/" + file: all["migrations/"+file]}
		got, err := runObservedGraphMigrationsWith(ctx, fresh, subset, graphObserverOptions{skipVisit: file})
		if err != nil {
			t.Fatal(err)
		}
		if _, present := got[file]; present {
			t.Fatalf("skipVisit control still recorded %s", file)
		}
		if err := checkObservedVisits(subset, got); err == nil || !strings.Contains(err.Error(), file) {
			t.Fatalf("runner skipped-visit control returned %v, want %s named", err, file)
		}
	})
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(observed) != len(migrations) {
		t.Fatalf("observed %d migrations, want every one of the %d embedded and fixture migrations", len(observed), len(migrations))
	}
	for _, migration := range migrations {
		observation, ok := observed[migration.Name]
		if !ok {
			t.Errorf("migration %s was not observed", migration.Name)
			continue
		}
		t.Logf("O3 migrations/%s nontransactional=%v pid=%d application_locks=%v other_relation_locks=%+v event_time_rows=%+v",
			migration.Name, observation.nonTransactional, observation.backend, observation.locked, observation.otherLocks, observation.eventRows)
		if err := observation.check(); err != nil {
			t.Error(err)
		}
	}
	assertObserverRecorderAbsent(t, ctx, db)
	// Preserve the concurrent-index evidence distinction: builds record catalog IndexTarget at
	// ddl_command_end, whereas concurrent drops record drop-session locks at sql_drop.
	if got := observed["20261206010103_issues_in_flight.up.sql"].locked["issues"]; !slices.Equal(got, []string{"IndexTarget"}) {
		t.Errorf("concurrent build evidence on issues=%v, want [IndexTarget]", got)
	}
	if got := observed["20261207080201_drop_issues_in_flight.up.sql"].locked["issues"]; !slices.Contains(got, "ShareUpdateExclusiveLock") || slices.Contains(got, "IndexTarget") {
		t.Errorf("concurrent drop evidence on issues=%v, want drop-session ShareUpdateExclusiveLock without IndexTarget", got)
	}
	for _, fixture := range []string{
		graphDirectFixture,
		graphZeroFixture,
		graphDocumentFreeFixture,
	} {
		graphObserverCheckLockFixture(t, fixture, observed[fixture])
	}
	// Exercise both directions on the same observations, including the zero-row update.
	direct := observed[graphDirectFixture]
	delete(direct.allowed, "graph_tuples")
	if err := direct.check(); err == nil || !strings.Contains(err.Error(), "graph_tuples") {
		t.Fatalf("removed matrix table was not detected: %v", err)
	}
	zero := observed[graphZeroFixture]
	delete(zero.allowed, "graph_nodes")
	if err := zero.check(); err == nil || !strings.Contains(err.Error(), "graph_nodes") {
		t.Fatalf("zero-row update's lock was not detected: %v", err)
	}
	documentFree := observed[graphDocumentFreeFixture]
	documentFree.required["graph_document_gates"] = true
	if err := documentFree.check(); err == nil || !strings.Contains(err.Error(), "graph_document_gates") {
		t.Fatalf("unlocked expected table was not detected: %v", err)
	}
}

func TestAGraphMigrationRunsThroughPlainPoolExec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	text, err := fs.ReadFile(graphMigrationFixtures, "testdata/graph_migration/"+graphDirectFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := execGraphFixture(ctx, db.Pool, string(text)); err != nil {
		t.Fatal(err)
	}
	var discovery string
	var identities, notedTuples, positions, links int
	if err := db.Pool.QueryRow(ctx, `select discovery, (select count(*) from graph_transactions), (select count(*) from graph_tuples where from_id in ('graph-probe','graph-probe#lazy')), (select count(*) from graph_commit_positions), (select count(*) from graph_tuple_transactions) from graph_transactions where service=$1`, "migration:"+graphDirectFixture).Scan(&discovery, &identities, &notedTuples, &positions, &links); err != nil || discovery != "noted" || identities != 1 || notedTuples != 2 || positions != 0 || links != 0 {
		t.Fatalf("plain Exec: discovery=%s identities=%d tuples=%d positions=%d links=%d: %v", discovery, identities, notedTuples, positions, links, err)
	}
}

// This applier deliberately knows nothing about a marker setting. PostgreSQL executes the whole
// no-argument simple query in one implicit transaction, including the fixture's own marker.
func execGraphFixture(ctx context.Context, pool *Pool, text string) error {
	_, err := pool.Exec(ctx, text)
	return err
}

// Neither arrival function sets a bound of its own (proconfig). The registration's function only
// tries the gate, so a registration never waits for it while its transaction holds the registry
// lock, which every heartbeat takes; the publish waits within its boot's deadline.
func TestGraphArrivalFunctionBoundsMatchBoot(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		function string
		settings []string
	}{{"graph_legacy_process_arrival", nil}, {"graph_legacy_build_arrival", nil}} {
		var settings []string
		if err := db.Pool.QueryRow(ctx, `select proconfig from pg_proc where oid = $1::regprocedure`, "public."+tc.function+"()").Scan(&settings); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(settings, tc.settings) {
			t.Fatalf("%s settings=%v; want %v", tc.function, settings, tc.settings)
		}
	}
}

// Read the enabled BEFORE INSERT row triggers in their real firing order on both tables,
// identifying the arrival functions by OID rather than trusting a trigger's name. The first
// graph arrival must follow the owner arrival, including if another trigger calls the same graph
// arrival function under an earlier name. The control renames both graph triggers, in this database
// only, so that each sorts before its owner trigger; the same assertion must then name both
// reversed orders.
func TestGraphArrivalTriggersFireAfterTheOwnerArrival(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	differences := func() []string {
		t.Helper()
		var found []string
		for _, tc := range []struct {
			table, owner, graph string
		}{
			{"dashboard_builds", "public.owner_lock_legacy_arrival()", "public.graph_legacy_build_arrival()"},
			{"server_processes", "public.owner_lock_legacy_registration()", "public.graph_legacy_process_arrival()"},
		} {
			rows, err := s.Pool.Query(ctx, `
				select t.tgname::text, t.tgfoid = $2::regprocedure, t.tgfoid = $3::regprocedure
				from pg_trigger t
				where t.tgrelid = $1::regclass and not t.tgisinternal
				  and t.tgenabled in ('O', 'A') and (t.tgtype::integer & 7) = 7
				order by t.tgname`, "public."+tc.table, tc.owner, tc.graph)
			if err != nil {
				t.Fatalf("read %s's arrival fire order: %v", tc.table, err)
			}
			var names []string
			ownerAt, graphAt, owners, graphs := -1, -1, 0, 0
			for rows.Next() {
				var name string
				var owner, graph bool
				if err := rows.Scan(&name, &owner, &graph); err != nil {
					rows.Close()
					t.Fatalf("read %s's arrival trigger: %v", tc.table, err)
				}
				if owner {
					ownerAt, owners = len(names), owners+1
				}
				if graph {
					if graphs == 0 {
						graphAt = len(names)
					}
					graphs++
				}
				names = append(names, name)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("read %s's arrival fire order: %v", tc.table, err)
			}
			switch {
			case owners != 1 || graphs == 0:
				found = append(found, tc.table+": must hold one owner arrival and a graph arrival: "+strings.Join(names, ", "))
			case graphAt <= ownerAt:
				found = append(found, tc.table+": graph arrival fires before its owner arrival: "+strings.Join(names, ", "))
			case graphs != 1:
				found = append(found, tc.table+": must hold only one graph arrival: "+strings.Join(names, ", "))
			}
		}
		return found
	}
	if found := differences(); len(found) != 0 {
		t.Fatalf("arrival fire order: %v", found)
	}
	if _, err := s.Pool.Exec(ctx, `
		alter trigger dashboard_builds_z_graph_legacy_arrival on dashboard_builds rename to dashboard_builds_graph_legacy_arrival;
		alter trigger server_processes_z_graph_legacy_arrival on server_processes rename to server_processes_graph_legacy_arrival`); err != nil {
		t.Fatalf("control: restore the former arrival trigger names: %v", err)
	}
	if found := differences(); len(found) != 2 ||
		!strings.HasPrefix(found[0], "dashboard_builds: graph arrival fires before its owner arrival: ") ||
		!strings.HasPrefix(found[1], "server_processes: graph arrival fires before its owner arrival: ") {
		t.Fatalf("control: former trigger names produced %q, want both graph arrivals named before their owner arrivals", found)
	}
}

// earlierBuildArrival is the publish or registration SQL an earlier build runs in its transaction.
type earlierBuildArrival struct {
	name   string
	arrive func(ctx context.Context, tx pgx.Tx, key string) error
}

// lockTimeoutPastTheGiveUp rounds the shared wait's remaining time up to a whole millisecond.
// Zero would turn the PostgreSQL bound off; cap the value at PostgreSQL's largest lock_timeout.
func lockTimeoutPastTheGiveUp(t *testing.T) time.Duration {
	t.Helper()
	const largest = math.MaxInt32 * time.Millisecond
	giveUp, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return largest
	}
	return min(max(time.Until(giveUp).Truncate(time.Millisecond)+time.Millisecond, time.Millisecond), largest)
}

// setFleetLockTimeout leaves the wait unbounded under -timeout 0. Otherwise the lock wait
// starts after this call and cannot time out before the shared wait names what it was waiting for.
func setFleetLockTimeout(ctx context.Context, t *testing.T, tx pgx.Tx) error {
	if _, bounded := testwait.GiveUpAt(t); !bounded {
		return nil
	}
	_, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", lockTimeoutPastTheGiveUp(t).Milliseconds()))
	return err
}

// arriveOn runs and commits the arrival on a specific backend so the observer can identify its locks.
func arriveOn(ctx context.Context, t *testing.T, conn *pgxpool.Conn, arrival earlierBuildArrival, key string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := setFleetLockTimeout(ctx, t, tx); err != nil {
		return err
	}
	if err := arrival.arrive(ctx, tx, key); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// arrive runs an arrival on a connection of the pool's (arriveOn).
func arrive(ctx context.Context, t *testing.T, s *Store, arrival earlierBuildArrival, key string) error {
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return arriveOn(ctx, t, conn, arrival, key)
}

// Both legacy graph arrival triggers must take the published two-key advisory gate exclusively.
// Only the graph protocol column is omitted: naming this build's owner lock protocol keeps the
// owner-lock arrival triggers out of the schedule. The holder holds the gate shared, so an
// acquisition of another key, or a shared one, neither queues nor is refused. The publish's wait is
// read from pg_locks by the Go constants, with pg_blocking_pids naming the holder. The registration
// must be refused at once with GX012 from graph_legacy_process_arrival, never seen waiting for the
// gate, although its transaction's own lock_timeout (arriveOn) would let a blocking acquisition
// wait until the shared wait gives up; the publish meanwhile stays queued. Releasing the holder
// then admits both arrivals.
func TestBothArrivalTriggersTakeTheGraphArrivalGate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := openTestStore(t)
	publish := earlierBuildArrival{"a dashboard publish without the graph protocol", func(ctx context.Context, tx pgx.Tx, build string) error {
		_, err := tx.Exec(ctx, `
			insert into dashboard_builds (build, entry, commit, owner_lock_protocol) values ($1, '/assets/index.js', '', $2)
			on conflict (build) do update set last_started_at = now()`, build, OwnerLockProtocol)
		return err
	}}
	registration := earlierBuildArrival{"a registration without the graph protocol", func(ctx context.Context, tx pgx.Tx, instance string) error {
		_, err := tx.Exec(ctx, `
			insert into server_processes (instance, signing_keys, owner_lock_protocol) values ($1::uuid, '{fingerprint}', $2)
			on conflict (instance) do update set heartbeat_at = now()`, instance, OwnerLockProtocol)
		return err
	}}

	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		workers.Wait()
	}()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock_shared($1, $2)`, GraphArrivalGateNamespace, GraphArrivalGateKey); err != nil {
		t.Fatalf("hold the graph arrival gate shared: %v", err)
	}
	holderPID := holder.Conn().PgConn().PID()
	type gateState struct {
		Mode    string
		Granted bool
		Blocked bool
	}
	// Read this database's exact two-key lock, not a wait event or a lock count.
	gateOf := func(pid uint32) gateState {
		t.Helper()
		var gate gateState
		err := s.Pool.QueryRow(ctx, `
			select mode, granted, $4::integer = any(pg_blocking_pids(pid)) from pg_locks
			where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			  and classid::bigint = $1 and objid::bigint = $2 and objsubid = 2 and pid = $3`,
			GraphArrivalGateNamespace, GraphArrivalGateKey, pid, holderPID).Scan(&gate.Mode, &gate.Granted, &gate.Blocked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the graph arrival gate of backend %d: %v", pid, err)
		}
		return gate
	}
	// Check whether pid's arrival ended before it was seen waiting for the gate
	// exclusively. The publish must be seen waiting; the registration must end without waiting.
	waitForGate := func(pid uint32, done <-chan error, what string) (bool, error) {
		t.Helper()
		type outcome struct {
			Gate  gateState
			Ended bool
			Err   error
		}
		got := testwait.Until(t, what+" to wait for the graph arrival gate exclusively or to end", func() (outcome, bool) {
			gate := gateOf(pid)
			if gate.Mode == "ExclusiveLock" && !gate.Granted && gate.Blocked {
				return outcome{Gate: gate}, true
			}
			select {
			case err := <-done:
				return outcome{Gate: gate, Ended: true, Err: err}, true
			default:
				return outcome{Gate: gate}, false
			}
		})
		return got.Ended, got.Err
	}
	if gate := gateOf(holderPID); gate.Mode != "ShareLock" || !gate.Granted {
		t.Fatalf("the graph arrival gate holder has %+v, want it held shared", gate)
	}

	publishConn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	build := uuid.NewString()
	publishPID := publishConn.Conn().PgConn().PID()
	published := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer publishConn.Release()
		published <- arriveOn(ctx, t, publishConn, publish, build)
	}()
	if ended, err := waitForGate(publishPID, published, publish.name); ended {
		t.Fatalf("%s ended (%v) while a transaction held the graph arrival gate shared, want it to wait for that gate exclusively", publish.name, err)
	}

	registrationConn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refused := uuid.NewString()
	registrationPID := registrationConn.Conn().PgConn().PID()
	registered := make(chan error, 1)
	workers.Add(1)
	go func() {
		defer workers.Done()
		defer registrationConn.Release()
		registered <- arriveOn(ctx, t, registrationConn, registration, refused)
	}()
	ended, err := waitForGate(registrationPID, registered, registration.name)
	if !ended {
		t.Fatalf("%s waited for the graph arrival gate behind its holder; want it refused at once, without waiting", registration.name)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "GX012" || !strings.Contains(pgErr.Message, "graph arrival gate") || !strings.Contains(pgErr.Where, "graph_legacy_process_arrival") {
		t.Fatalf("%s behind the graph arrival gate ended with %v, want GX012 naming the graph arrival gate inside graph_legacy_process_arrival", registration.name, err)
	}
	if gate := gateOf(holderPID); gate.Mode != "ShareLock" || !gate.Granted {
		t.Fatalf("when the registration was refused, the graph arrival gate holder has %+v, want it still held shared", gate)
	}
	// Read the publish's end after its gate, so a timeout between the two reads fails as well.
	gate := gateOf(publishPID)
	select {
	case err := <-published:
		t.Fatalf("%s ended (%v) by the time the registration was refused, while the holder still held the graph arrival gate", publish.name, err)
	default:
	}
	if gate.Mode != "ExclusiveLock" || gate.Granted || !gate.Blocked {
		t.Fatalf("the publish has %+v after the registration's refusal, want it still queued behind the graph arrival gate holder", gate)
	}

	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, publish.name+" to end once the holder committed", published); err != nil {
		t.Fatalf("%s after the holder committed: %v", publish.name, err)
	}
	admitted := uuid.NewString()
	if err := arrive(ctx, t, s, registration, admitted); err != nil {
		t.Fatalf("%s with the graph arrival gate free: %v", registration.name, err)
	}
	var builds, refusals, admissions int
	if err := s.Pool.QueryRow(ctx, `
		select count(*) filter (where kind = 'build' and id = $1),
		       count(*) filter (where kind = 'process' and id = $2),
		       count(*) filter (where kind = 'process' and id = $3)
		from graph_legacy_arrivals`, build, refused, admitted).Scan(&builds, &refusals, &admissions); err != nil {
		t.Fatalf("read the arrivals: %v", err)
	}
	if builds != 1 || refusals != 0 || admissions != 1 {
		t.Fatalf("arrivals recorded: publish=%d refused registration=%d admitted registration=%d; want 1, 0, 1", builds, refusals, admissions)
	}
}

func TestTheRunnerRefusesAMissingOrMismatchedMigrationMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, file := range []string{
		"20261217191001_refuse_missing_marker.up.sql",
		"20261217191002_refuse_wrong_marker.up.sql",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			db := openTestStore(t)
			err := db.MigrateSet(ctx, graphMigrationSet(t, "testdata/graph_migration_census", file))
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "GX005" {
				t.Fatalf("runner marker refusal=%v; want GX005", err)
			}
			var identities int
			var recorded bool
			if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), exists (select from schema_migrations where name = $1)`, file).Scan(&identities, &recorded); err != nil || identities != 0 || recorded {
				t.Fatalf("refused marker left identities=%d recorded=%v: %v", identities, recorded, err)
			}
		})
	}
}
