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

	// The foundation creates only new side objects. None existed in schemaTables before it.
	matrix[graphProtocolFoundationFile] = graphMigrationExpectation{
		Name:     graphProtocolFoundationFile,
		Mode:     "transactional",
		Allowed:  []string{"graph_head_state", "graph_relation_heads", "graph_transaction_events", "graph_transactions"},
		Required: []string{"graph_head_state", "graph_relation_heads", "graph_transaction_events", "graph_transactions"},
		First:    []string{"graph_relation_heads", "graph_transaction_events", "graph_transactions"},
	}
	matrix[graphProtocolArrivalsFile] = graphMigrationExpectation{
		Name:     graphProtocolArrivalsFile,
		Mode:     "transactional",
		Allowed:  []string{"dashboard_builds", "server_processes"},
		Required: []string{"dashboard_builds", "server_processes"},
		First:    []string{"dashboard_builds", "server_processes"},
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
			return fmt.Errorf("migrations/%s has no independent matrix row", entry.Name())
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
	delete(matrix, "20261211190001_zero.up.sql")
	if err := graphMatrixInventory(set, matrix); err == nil || !strings.Contains(err.Error(), "20261211190001_zero.up.sql has no independent matrix row") {
		t.Fatalf("missing-matrix control=%v", err)
	}
}
