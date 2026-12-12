package store

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// These are literal source-derived expectations, not a reader of the migration under test.
// The receipt names the frozen source, complete input list, extraction provenance and output digest.
//
//go:embed testdata/graph_observer
var graphObserverMatrixFiles embed.FS

type graphMigrationExpectation struct {
	Name              string   `json:"name"`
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
	"20261211190000_direct.up.sql":        {operations: []string{"open", "gates", "lock", "nodes", "append", "seal", "close"}, declaredDocuments: 1},
	"20261211190001_zero.up.sql":          {operations: []string{"open", "gates", "nodes", "seal", "close"}, declaredDocuments: 1},
	"20261211190002_document_free.up.sql": {operations: []string{"open", "nodes", "append", "seal", "close"}, declaredDocuments: 0},
}

// graphLaterMigrationRows holds the literal row of every embedded migration after the frozen
// historical.jsonl, each read from its file's SQL, never from what the observer saw. README.md,
// "A later migration's matrix row", says how to fill each field of the next one.
var graphLaterMigrationRows = []graphMigrationExpectation{
	// The foundation creates only new side objects: none of these tables exists before it.
	{
		Name:     graphProtocolFoundationFile,
		Mode:     "transactional",
		Allowed:  []string{"graph_head_state", "graph_relation_heads", "graph_transaction_events", "graph_transactions"},
		Required: []string{"graph_head_state", "graph_relation_heads", "graph_transaction_events", "graph_transactions"},
		First:    []string{"graph_relation_heads", "graph_transaction_events", "graph_transactions"},
	},
	// alter table … add column and create trigger … on each table: touches the first lock takes.
	{
		Name:     graphProtocolArrivalsFile,
		Mode:     "transactional",
		Allowed:  []string{"dashboard_builds", "server_processes"},
		Required: []string{"dashboard_builds", "server_processes"},
		First:    []string{"dashboard_builds", "server_processes"},
	},
	// Its first line is the non-transactional marker, and its one statement is create index
	// concurrently … on check_results: the build's table is its target, and no first lock is taken.
	{
		Name:     "20261210232943_check_results_id_text.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"check_results"},
		Required: []string{"check_results"},
		Target:   "check_results",
	},
	// create table refs_result_forms_owed, then create index … on refs_result_forms_owed: the
	// index's table is the one touch, a table this file creates.
	{
		Name:     "20261211023000_refs_result_forms_owed.up.sql",
		Mode:     "transactional",
		Allowed:  []string{"refs_result_forms_owed"},
		Required: []string{"refs_result_forms_owed"},
		First:    []string{"refs_result_forms_owed"},
	},
	// create trigger refs_forms_owed_result_relay after delete on refs_forms_owed. The insert into
	// refs_result_forms_owed is in the body of the function it creates, which this file never runs.
	{
		Name:     "20261211023100_refs_forms_result_relay_trigger.up.sql",
		Mode:     "transactional",
		Allowed:  []string{"refs_forms_owed"},
		Required: []string{"refs_forms_owed"},
		First:    []string{"refs_forms_owed"},
	},
	// create extension if not exists pg_textsearch, in the runner's transaction, as
	// 20261125125703_btree_gin.up.sql creates btree_gin: it locks and touches no table.
	{
		Name: "20261208053027_pg_textsearch.up.sql",
		Mode: "transactional",
	},
	// insert into graph_nodes, insert into graph_tuples and update graph_nodes … where kind = …
	// and id = …: rows written to graph_nodes and graph_tuples, which the first lock leaves out. The
	// updated graph_nodes rows are reached by the foreign keys of document_blocks, block_refs and
	// comments (20261109022248_graph_projections.up.sql) and of asks and ask_followers
	// (20261125163550_asks_node.up.sql), as in the row of
	// 20261203111020_graph_supertags_ask_waits_on_person.up.sql. A pinned legacy writer, it calls no
	// protocol operation.
	{
		Name:     "20261210181500_graph_supertags_plan_task_size_skills_docs.up.sql",
		Mode:     "transactional",
		Allowed:  []string{"ask_followers", "asks", "block_refs", "comments", "document_blocks", "graph_nodes", "graph_tuples"},
		Required: []string{"graph_nodes", "graph_tuples"},
	},
	// alter table agent_tokens drop constraint …, add constraint … check (…) not valid: one touch,
	// which the first lock takes, as in the row of 20261126005333_agent_token_scopes_p0.up.sql.
	{
		Name:     "20261211035406_agent_token_scopes_issue_create.up.sql",
		Mode:     "transactional",
		Allowed:  []string{"agent_tokens"},
		Required: []string{"agent_tokens"},
		First:    []string{"agent_tokens"},
	},
	// The four files below each have the non-transactional marker as their first line and one
	// statement, create index concurrently … on <table>: that table is the build's target, and no
	// first lock is taken, as in the row of 20261210232943_check_results_id_text.up.sql.
	{
		Name:     "20261211052323_events_issue_created_by_session.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"events"},
		Required: []string{"events"},
		Target:   "events",
	},
	{
		Name:     "20261211052420_events_session_issue_created.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"events"},
		Required: []string{"events"},
		Target:   "events",
	},
	{
		Name:     "20261211052443_issue_sessions_session.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"issue_sessions"},
		Required: []string{"issue_sessions"},
		Target:   "issue_sessions",
	},
	{
		Name:     "20261211100639_delivery_run_jobs_failing.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"delivery_run_jobs"},
		Required: []string{"delivery_run_jobs"},
		Target:   "delivery_run_jobs",
	},
	// The non-transactional marker, then drop index concurrently … delivery_run_jobs_failed, the
	// index 20261126203311_delivery_run_jobs_failed.up.sql built on delivery_run_jobs: the drop takes
	// SHARE UPDATE EXCLUSIVE on that table, its target, as in the frozen row of
	// 20261207080201_drop_issues_in_flight.up.sql.
	{
		Name:     "20261211125128_drop_delivery_run_jobs_failed.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"delivery_run_jobs"},
		Required: []string{"delivery_run_jobs"},
		Target:   "delivery_run_jobs",
	},
	// The marker, graph_tx_open with no document, create table if not exists stores_moved_seqs, a
	// table the file creates, two insert into graph_nodes … on conflict do nothing of literal rows,
	// one graph_tx_append_tuples for each node, graph_tx_seal() and set constraints
	// graph_transactions_close immediate: the open, nodes, append, seal and close operations with
	// no declared document. The one touch is graph_nodes, which the file only inserts into, so no
	// first lock is taken.
	{
		Name:              "20261212100000_stores_moved.up.sql",
		Mode:              "transactional",
		Allowed:           []string{"graph_nodes"},
		Required:          []string{"graph_nodes"},
		Operations:        []string{"open", "nodes", "append", "seal", "close"},
		DeclaredDocuments: 0,
	},
	// The non-transactional marker, then create index concurrently … on graph_tuples: that table
	// is the build's target, and no first lock is taken, as in the row of
	// 20261210232943_check_results_id_text.up.sql.
	{
		Name:     "20261212100001_graph_tuples_workflow_inbound_index.up.sql",
		Mode:     "nontransactional",
		Allowed:  []string{"graph_tuples"},
		Required: []string{"graph_tuples"},
		Target:   "graph_tuples",
	},
	// create statistics … from graph_tuples, which takes SHARE UPDATE EXCLUSIVE on that table and
	// which pgmigrate.TouchedTables counts as a touch the first lock takes, then alter statistics
	// … set statistics, which takes no table lock.
	{
		Name:     "20261212100002_graph_tuples_kinds_statistics.up.sql",
		Mode:     "transactional",
		Allowed:  []string{"graph_tuples"},
		Required: []string{"graph_tuples"},
		First:    []string{"graph_tuples"},
	},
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
	// Adopt only the source-only checksum replacement recorded in testdata/graph_observer/derivation.txt.
	const dashboardBuildsLastLiveFile = "20261130115613_dashboard_builds_last_live.up.sql"
	row := matrix[dashboardBuildsLastLiveFile]
	if row.SourceSHA256 != "d80fabf7c2ed0b06bb96e73abf0ec764cd7733d0c37f100aba4a46ad579df934" {
		return nil, fmt.Errorf("%s has an unexpected frozen source checksum %q", dashboardBuildsLastLiveFile, row.SourceSHA256)
	}
	row.SourceSHA256 = "ac3a60ae36fcd6f122e3ffad619b8fd5b63d2b6d8586e32a80f68398d03c66c7"
	matrix[dashboardBuildsLastLiveFile] = row

	for _, row := range graphLaterMigrationRows {
		if _, duplicate := matrix[row.Name]; duplicate || row.Name == "" {
			return nil, fmt.Errorf("duplicate or unnamed independent migration matrix row %q", row.Name)
		}
		matrix[row.Name] = row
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
			return fmt.Errorf("migrations/%s has no independent matrix row: add one to graphLaterMigrationRows in internal/dispatch/store/graph_migration_matrix_test.go, "+
				"read from the file's SQL, of the form {Name: %q, Mode: \"transactional\" or \"nontransactional\", Allowed: []string{…}, Required: []string{…}, First: []string{…}, Target: \"<index table of a non-transactional file>\"}; "+
				"internal/dispatch/store/README.md, \"A later migration's matrix row\", says how to fill each field", entry.Name(), entry.Name())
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
	if len(matrix) != len(migrations) {
		t.Fatalf("independent matrix has %d rows for %d embedded and runner fixture files", len(matrix), len(migrations))
	}
	for _, migration := range migrations {
		row := matrix[migration.Name]
		if (row.Mode == "nontransactional") != migration.NonTransactional {
			t.Errorf("%s matrix mode=%s runner nontransactional=%v", migration.Name, row.Mode, migration.NonTransactional)
		}
		if row.SourceSHA256 != "" && row.SourceSHA256 != migration.Checksum {
			t.Errorf("%s changed from the frozen expectation source; review and replace its literal row", migration.Name)
		}
	}
	// The refusal tells the next author what to write: the file that holds the rows, a row's
	// form with this migration's name, and the README section that says how to fill it.
	delete(matrix, "20261211190001_zero.up.sql")
	err = graphMatrixInventory(set, matrix)
	if err == nil || !strings.Contains(err.Error(), "20261211190001_zero.up.sql has no independent matrix row") {
		t.Fatalf("missing-matrix control=%v", err)
	}
	for _, want := range []string{"internal/dispatch/store/graph_migration_matrix_test.go", `{Name: "20261211190001_zero.up.sql", Mode:`, `"A later migration's matrix row"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing-matrix refusal %q does not name %s", err, want)
		}
	}
}
