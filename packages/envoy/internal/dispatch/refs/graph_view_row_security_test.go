package refs

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var updateGraphViewRowSecurity = flag.Bool("update-graph-view-row-security", false, "Write fixed graph view row-security migration SQL")

func TestGraphViewRowSecurityMigrationMatchesCanonicalRenderer(t *testing.T) {
	t.Parallel()
	const source = "migrations/20261222162113_component_depends_kind.up.sql"
	const target = "migrations/20261225204501_graph_view_row_security.up.sql"
	definition, err := fs.ReadFile(store.Migrations(), source)
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(definition), "create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind) as")
	if !found {
		t.Fatal("the graph view source migration has no graph_edges definition")
	}
	rendered := GraphEdgesVisibilitySQL(body)
	var held []byte
	if *updateGraphViewRowSecurity {
		if err := os.WriteFile(filepath.Join("..", "store", target), []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		held, err = os.ReadFile(filepath.Join("..", "store", target))
	} else {
		held, err = fs.ReadFile(store.Migrations(), target)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Fatal("the fixed graph view row-security migration differs from the canonical renderer; render it with -update-graph-view-row-security")
	}
}
