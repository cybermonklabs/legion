package store

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store/graphmigrationtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// These are literal source-derived expectations, not a reader of the migration under test.
// testdata/graph_observer's receipt names the frozen source, complete input list, extraction
// provenance and output digest; each file of testdata/graph_matrix is one later migration's row.
//
//go:embed testdata/graph_observer testdata/graph_matrix
var graphObserverMatrixFiles embed.FS

type graphMigrationExpectation struct {
	Name              string   `json:"name"`
	Basis             string   `json:"basis"`
	Mode              string   `json:"mode"`
	Allowed           []string `json:"allowed"`
	Required          []string `json:"required"`
	First             []string `json:"first"`
	Target            string   `json:"target"`
	SourceSHA256      string   `json:"source_sha256"`
	Unresolved        string   `json:"unresolved"`
	Operations        []string `json:"operations"`
	DeclaredDocuments int      `json:"declared_documents"`
}

// Independent operation rows from the protocol contract, not installed function bodies.
// ACCESS SHARE reads of identity/held rows and counters are not part of the touch comparison.
var graphOperationTables = map[string][]string{
	"open":   {"graph_transactions", "graph_node_heads"},
	"gates":  {"graph_document_gates"},
	"lock":   {"graph_node_heads"},
	"append": {"graph_tuples"},
	"seal":   {},
	"close":  {"graph_commit_positions", "graph_tuple_transactions", "graph_relation_heads", "graph_value_heads", "graph_node_heads"},
	"nodes":  {"graph_nodes"},
}

var graphFixtureExpectations = map[string]struct {
	operations        []string
	declaredDocuments int
}{
	graphDirectFixture:       {operations: []string{"open", "gates", "lock", "nodes", "append", "seal", "close"}, declaredDocuments: 1},
	graphZeroFixture:         {operations: []string{"open", "gates", "nodes", "seal", "close"}, declaredDocuments: 1},
	graphDocumentFreeFixture: {operations: []string{"open", "nodes", "append", "seal", "close"}, declaredDocuments: 0},
}

const graphMatrixDir = "testdata/graph_matrix"

// graphMatrixRows reads each later migration's row from its own file, testdata/graph_matrix/
// <version>_<name>.json: the file's name names the migration, and the row holds a basis, the
// statements of the file's SQL it rests on. README.md, "A later migration's matrix row", says how
// to fill each field.
func graphMatrixRows(files fs.FS) (map[string]graphMigrationExpectation, error) {
	entries, err := fs.ReadDir(files, graphMatrixDir)
	if err != nil {
		return nil, err
	}
	rows := map[string]graphMigrationExpectation{}
	for _, entry := range entries {
		file := entry.Name()
		if path.Ext(file) != ".json" {
			return nil, fmt.Errorf("%s/%s is not a matrix row: a row is <version>_<name>.json", graphMatrixDir, file)
		}
		text, err := fs.ReadFile(files, graphMatrixDir+"/"+file)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(text))
		decoder.DisallowUnknownFields()
		var row graphMigrationExpectation
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("decode %s/%s: %w", graphMatrixDir, file, err)
		}
		if row.Name != "" || row.SourceSHA256 != "" || row.Unresolved != "" {
			return nil, fmt.Errorf("%s/%s names name, source_sha256 or unresolved, which only the frozen extraction holds: the file's own name names its migration", graphMatrixDir, file)
		}
		if strings.TrimSpace(row.Basis) == "" {
			return nil, fmt.Errorf("%s/%s has no basis: name the statements of the file's SQL the row rests on", graphMatrixDir, file)
		}
		row.Name = strings.TrimSuffix(file, ".json") + ".up.sql"
		rows[row.Name] = row
	}
	return rows, nil
}

func graphMigrationExpectations() (map[string]graphMigrationExpectation, error) {
	text, err := graphObserverMatrixFiles.ReadFile("testdata/graph_observer/historical.jsonl")
	if err != nil {
		return nil, err
	}
	matrix := map[string]graphMigrationExpectation{}
	scanner := bufio.NewScanner(bytes.NewReader(text))
	for scanner.Scan() {
		var row graphMigrationExpectation
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			return nil, fmt.Errorf("decode independent migration matrix: %w", err)
		}
		if _, duplicate := matrix[row.Name]; duplicate || row.Name == "" {
			return nil, fmt.Errorf("duplicate or unnamed independent migration matrix row %q", row.Name)
		}
		matrix[row.Name] = row
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	rows, err := graphMatrixRows(graphObserverMatrixFiles)
	if err != nil {
		return nil, err
	}
	for name, row := range rows {
		if _, duplicate := matrix[name]; duplicate {
			return nil, fmt.Errorf("%s has a frozen row and a row in %s", name, graphMatrixDir)
		}
		matrix[name] = row
	}
	for file, fixture := range graphFixtureExpectations {
		matrix[file] = graphMigrationExpectation{
			Name:              file,
			Mode:              "transactional",
			Operations:        fixture.operations,
			DeclaredDocuments: fixture.declaredDocuments,
		}
	}
	return matrix, nil
}

// These files still require their existing matrix rows after the foundation moved above them.
// A new non-graph migration below the foundation is not part of this set.
var preFoundationMatrixRows = []string{
	"20261217112819_server_process_rank_lock_order.up.sql",
	"20261217112820_issues_rank_order.up.sql",
	"20261217112821_issues_project_rank_order.up.sql",
	"20261217165231_design_gate_changes.up.sql",
	"20261217165232_merge_window_events.up.sql",
	"20261217175329_check_states_sha256_heads.up.sql",
	"20261217230838_core_outage_items.up.sql",
	"20261217234431_merge_bot_failed_alone_exclusions.up.sql",
	"20261218043224_graph_edges_block_ref_probe_by_source.up.sql",
	"20261218084040_merge_bot_consumed_half_reasons.up.sql",
	"20261218084107_merge_window_repositories_branch_rules.up.sql",
	"20261218084108_merge_bot_groups_waits.up.sql",
	"20261218151056_search_condition_words.up.sql",
	"20261218172425_merge_bot_drop_queue_tables.up.sql",
	"20261218172426_merge_bot_merges.up.sql",
	"20261219115016_merge_window_code_owners.up.sql",
	"20261219225547_window_reconcile_attempts.up.sql",
	"20261220000107_graph_tuples_current_in.up.sql",
	"20261220063613_vector_0_8_7.up.sql",
	"20261220122548_window_file_failures.up.sql",
}

// graphMatrixRowRequired checks the foundation, pinned writers and pre-foundation files
// with required rows. An unrowed file is still subject to the graph safety checks.
func graphMatrixRowRequired(file string) (bool, error) {
	version, err := strconv.Atoi(strings.SplitN(file, "_", 2)[0])
	if err != nil {
		return false, fmt.Errorf("migrations/%s has no numeric version: %w", file, err)
	}
	_, landed := landedBeforeProtocolGraphMigrations[file]
	return version >= graphProtocolFoundation || slices.Contains(legacyGraphMigrations, file) || landed ||
		slices.Contains(preFoundationMatrixRows, file), nil
}

func graphMatrixInventory(set fs.FS, matrix map[string]graphMigrationExpectation) error {
	entries, err := fs.ReadDir(set, "migrations")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".up.sql") {
			continue
		}
		row, ok := matrix[entry.Name()]
		if !ok {
			required, err := graphMatrixRowRequired(entry.Name())
			if err != nil {
				return err
			}
			if !required {
				continue
			}
			return fmt.Errorf("migrations/%s has no independent matrix row: add internal/dispatch/store/%s/%s.json, "+
				"read from the file's SQL, of the form {\"basis\": \"<the statements it rests on>\", \"mode\": \"transactional\" or \"nontransactional\", \"allowed\": […], \"required\": […], \"first\": […], \"target\": \"<index table of a non-transactional file>\"}; "+
				"internal/dispatch/store/README.md, \"A later migration's matrix row\", says how to fill each field", entry.Name(), graphMatrixDir, strings.TrimSuffix(entry.Name(), ".up.sql"))
		}
		if row.Unresolved != "" {
			return fmt.Errorf("migrations/%s has unresolved independent expectations: %s", entry.Name(), row.Unresolved)
		}
		if row.Mode != "transactional" && row.Mode != "nontransactional" {
			return fmt.Errorf("migrations/%s has no explicit execution mode", entry.Name())
		}
		if row.Mode == "nontransactional" && row.Target == "" {
			return fmt.Errorf("migrations/%s has no independent nontransactional index target", entry.Name())
		}
		for _, operation := range row.Operations {
			if _, ok := graphOperationTables[operation]; !ok {
				return fmt.Errorf("migrations/%s has no independent operation row for %s", entry.Name(), operation)
			}
		}
	}
	return nil
}

func TestGraphMigrationExpectationInventory(t *testing.T) {
	t.Parallel()
	matrix, err := graphMigrationExpectations()
	if err != nil {
		t.Fatal(err)
	}
	set := graphMigrationSet(t, "testdata/graph_migration")
	if err := graphMatrixInventory(set, matrix); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(graphOperationTables)); !slices.Equal(got, []string{"append", "close", "gates", "lock", "nodes", "open", "seal"}) {
		t.Fatalf("independent protocol operations=%v", got)
	}
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	embedded := map[string]bool{}
	for _, migration := range migrations {
		embedded[migration.Name] = true
		row, ok := matrix[migration.Name]
		if !ok {
			continue
		}
		if (row.Mode == "nontransactional") != migration.NonTransactional {
			t.Errorf("%s matrix mode=%s runner nontransactional=%v", migration.Name, row.Mode, migration.NonTransactional)
		}
		// A frozen row's source checksum admits the file as a receipt does: byte for byte, or
		// through the file's own replaces line naming that text (graphmigrationtest.ReceiptAdmits).
		if row.SourceSHA256 != "" && !graphmigrationtest.ReceiptAdmits(migration, row.SourceSHA256) {
			t.Errorf("%s changed from the frozen expectation source; review and replace its literal row", migration.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(matrix)) {
		if !embedded[name] {
			t.Errorf("matrix row %s names no embedded migration or runner fixture", name)
		}
	}
	// The refusal tells the next author what to write: the file that holds the row, a row's
	// form, and the README section that says how to fill it.
	refused := maps.Clone(matrix)
	delete(refused, graphZeroFixture)
	err = graphMatrixInventory(set, refused)
	if err == nil || !strings.Contains(err.Error(), graphZeroFixture+" has no independent matrix row") {
		t.Fatalf("missing-matrix control=%v", err)
	}
	for _, want := range []string{"internal/dispatch/store/testdata/graph_matrix/" + strings.TrimSuffix(graphZeroFixture, ".up.sql") + ".json", `{"basis": `, `"A later migration's matrix row"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing-matrix refusal %q does not name %s", err, want)
		}
	}
	// Pinned writers and the pre-foundation concurrent index still need their rows.
	for _, name := range append([]string{
		legacyGraphMigrations[len(legacyGraphMigrations)-1],
		"20261220000107_graph_tuples_current_in.up.sql",
	}, slices.Sorted(maps.Keys(landedBeforeProtocolGraphMigrations))...) {
		pinned := maps.Clone(matrix)
		delete(pinned, name)
		if err := graphMatrixInventory(set, pinned); err == nil || !strings.Contains(err.Error(), name+" has no independent matrix row") {
			t.Fatalf("pre-foundation missing-matrix control for %s: %v", name, err)
		}
	}
	unrowed := fstest.MapFS{"migrations/20261201000000_unrowed.up.sql": &fstest.MapFile{Data: []byte("create table unrowed (id integer);")}}
	if err := graphMatrixInventory(unrowed, matrix); err != nil {
		t.Fatalf("a file below the foundation with no row was refused: %v", err)
	}
	above := fmt.Sprintf("migrations/%d_unrowed.up.sql", graphProtocolFoundation+1)
	if err := graphMatrixInventory(fstest.MapFS{above: unrowed["migrations/20261201000000_unrowed.up.sql"]}, matrix); err == nil {
		t.Fatalf("%s, above the foundation, was admitted with no row", above)
	}
}

func TestAGraphMatrixRowFileNamesItsMigrationAndItsBasis(t *testing.T) {
	t.Parallel()
	row := func(text string) fstest.MapFS {
		return fstest.MapFS{graphMatrixDir + "/20261218000000_row.json": &fstest.MapFile{Data: []byte(text)}}
	}
	rows, err := graphMatrixRows(row(`{"basis": "create table t", "mode": "transactional", "allowed": ["t"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := rows["20261218000000_row.up.sql"]; got.Mode != "transactional" || !slices.Equal(got.Allowed, []string{"t"}) {
		t.Fatalf("row=%+v; want the file's row under 20261218000000_row.up.sql", got)
	}
	for _, tc := range []struct{ text, want string }{
		{`{"mode": "transactional"}`, "has no basis"},
		{`{"basis": "x", "mode": "transactional", "name": "other.up.sql"}`, "the file's own name names its migration"},
		{`{"basis": "x", "mode": "transactional", "allowd": []}`, `unknown field "allowd"`},
	} {
		if _, err := graphMatrixRows(row(tc.text)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("row %s: err=%v; want one saying %q", tc.text, err, tc.want)
		}
	}
}

func TestTheObserverHoldsAnUnrowedMigrationToGraphSafety(t *testing.T) {
	t.Parallel()
	o := graphMigrationObservation{name: "20261201000000_unrowed.up.sql", graphSafetyOnly: true, locked: map[string][]string{
		"issues":      {"AccessExclusiveLock"},
		"graph_nodes": {"AccessShareLock"},
	}}
	if err := o.check(); err != nil {
		t.Fatalf("an unrowed migration's ordinary-table lock and graph read were refused: %v", err)
	}
	o.locked["graph_nodes"] = append(o.locked["graph_nodes"], "ShareLock")
	if err := o.check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table graph_nodes") {
		t.Fatalf("an unrowed migration's ShareLock on graph_nodes: err=%v; want a refusal naming graph_nodes", err)
	}
	// Each form's locks, the runner's first lock among them, come from graphSchemaFormLocks itself:
	// all of them are admitted in a file that holds the form, each one is refused in a file without
	// it, and each lock mode outside the form is refused beside them: a row write's ROW EXCLUSIVE in
	// every form, and in the index form the ACCESS EXCLUSIVE that drops one of the table's indexes.
	modes := []string{"RowShareLock", "RowExclusiveLock", "ShareUpdateExclusiveLock", "ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock"}
	const unrowed = `create table unrowed (id integer);`
	tested := map[graphmigrationtest.GraphSchemaKind]bool{}
	for _, tc := range []struct {
		kind       graphmigrationtest.GraphSchemaKind
		sql, table string
		refused    []string
	}{
		{graphmigrationtest.GraphSchemaRowSecurity, `alter table graph_nodes enable row level security;`, "graph_nodes", []string{"RowExclusiveLock"}},
		{graphmigrationtest.GraphSchemaPolicy, `create policy viewer on graph_tuples using (true);`, "graph_tuples", []string{"RowExclusiveLock"}},
		{graphmigrationtest.GraphSchemaColumn, `alter table graph_nodes add column owner text;`, "graph_nodes", []string{"RowExclusiveLock"}},
		{graphmigrationtest.GraphSchemaTrigger, `create function keys() returns trigger language plpgsql as $$ begin return new; end $$; create trigger keys before insert on graph_nodes for each row execute function keys();`, "graph_nodes", []string{"RowExclusiveLock"}},
		{graphmigrationtest.GraphSchemaIndex, `create index graph_nodes_owner on graph_nodes (owner);`, "graph_nodes", []string{"RowExclusiveLock", "AccessExclusiveLock"}},
		{graphmigrationtest.GraphSchemaConcurrentIndex, "-- pgmigrate:non-transactional\ncreate index concurrently if not exists graph_tuples_owner on graph_tuples (owner);", "graph_tuples", []string{"RowExclusiveLock"}},
	} {
		tested[tc.kind] = true
		observe := func(sql string, locks ...string) graphMigrationObservation {
			m := pgmigrate.Migration{Version: 20261201000000, Name: "20261201000000_unrowed.up.sql", SQL: sql}
			return graphMigrationObservation{name: m.Name, graphSafetyOnly: true, schemaLocks: graphSchemaLocks(m), locked: map[string][]string{
				tc.table: append([]string{"AccessShareLock"}, locks...),
			}}
		}
		m := pgmigrate.Migration{Version: 20261201000000, Name: "20261201000000_unrowed.up.sql", SQL: tc.sql}
		if !slices.Contains(graphmigrationtest.GraphSchemaForms(m), graphmigrationtest.GraphSchemaForm{Table: tc.table, Kind: tc.kind}) {
			t.Errorf("%s: the reader reads no %s form on %s in %q", tc.kind, tc.kind, tc.table, tc.sql)
			continue
		}
		locks := graphSchemaFormLocks[tc.kind]
		if len(locks) == 0 {
			t.Errorf("%s: graphSchemaFormLocks admits no lock for it", tc.kind)
			continue
		}
		if err := observe(tc.sql, locks...).check(); err != nil {
			t.Errorf("%s: its locks %v were refused: %v", tc.kind, locks, err)
			continue
		}
		if err := observe(unrowed).check(); err != nil {
			t.Errorf("%s: a graph read in a file without it was refused: %v", tc.kind, err)
			continue
		}
		for _, lock := range locks {
			if err := observe(unrowed, lock).check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table "+tc.table) {
				t.Errorf("%s's lock %s in a file without it: err=%v; want a refusal naming %s", tc.kind, lock, err, tc.table)
			}
		}
		outside := slices.Clone(tc.refused)
		for _, mode := range modes {
			if !slices.Contains(locks, mode) && !slices.Contains(outside, mode) {
				outside = append(outside, mode)
			}
		}
		for _, lock := range outside {
			if err := observe(tc.sql, append(slices.Clone(locks), lock)...).check(); err == nil || !strings.Contains(err.Error(), "graph/protocol table "+tc.table) {
				t.Errorf("%s beside %s, a lock outside it: err=%v; want a refusal naming %s", tc.kind, lock, err, tc.table)
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(graphSchemaFormLocks)) {
		if !tested[kind] {
			t.Errorf("form %q of graphSchemaFormLocks has no case here", kind)
		}
	}
}
