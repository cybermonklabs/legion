package graphcensus

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheBackfillRefusesToRunWithoutItsIndexes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	document := seedPreStoreDocument(t, database, "only")
	definitions := indexDefinitions(t, pool)
	written := backfillWrites(t, pool, document.artifactID)
	for _, index := range BackfillIndexes {
		if _, err := pool.Exec(ctx, "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
		_, err := Backfill(ctx, database, io.Discard)
		statements := requireRefusal(t, pool, err, index, false)
		if blocks, horizons := written(); blocks != 0 || horizons != 0 {
			t.Errorf("the refused run with %s dropped named %d block node(s) and recorded %d horizon(s), want none", index.Name, blocks, horizons)
		}
		runByHand(t, pool, statements)
		requireDefinition(t, pool, index.Name, definitions[index.Name])
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("the backfill with every index built again by hand, the control: %v", err)
	}
	if blocks, horizons := written(); blocks != 1 || horizons != 1 {
		t.Errorf("the backfill with every index built again by hand named %d block node(s) and recorded %d horizon(s), want 1 and 1", blocks, horizons)
	}
}

func TestTheBackfillRefusesToRunOverAnInvalidIndex(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	document := seedPreStoreDocument(t, database, "first", "second")
	index := BackfillIndexes[slices.IndexFunc(BackfillIndexes, func(i BackfillIndex) bool { return i.Name == "document_blocks_naming_no_node" })]
	definition := indexDefinitions(t, pool)[index.Name]
	if _, err := pool.Exec(ctx, "drop index "+index.Name); err != nil {
		t.Fatalf("drop %s: %v", index.Name, err)
	}
	if _, err := pool.Exec(ctx, "create unique index concurrently "+index.Name+" on document_blocks (artifact_id)"); err == nil {
		t.Fatalf("the unique build of %s over two blocks of one document succeeded; this test needs it to fail", index.Name)
	}
	var valid bool
	if err := pool.QueryRow(ctx, `select indisvalid from pg_index where indexrelid = to_regclass($1)`, index.Name).Scan(&valid); err != nil || valid {
		t.Fatalf("%s after the failed build: valid %t, %v; want an INVALID index of that name", index.Name, valid, err)
	}
	written := backfillWrites(t, pool, document.artifactID)
	_, err := Backfill(ctx, database, io.Discard)
	statements := requireRefusal(t, pool, err, index, true)
	if blocks, horizons := written(); blocks != 0 || horizons != 0 {
		t.Errorf("the refused run named %d block node(s) and recorded %d horizon(s), want none", blocks, horizons)
	}
	runByHand(t, pool, statements)
	requireDefinition(t, pool, index.Name, definition)
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("the backfill with the index built again by hand, the control: %v", err)
	}
	if blocks, horizons := written(); blocks != 2 || horizons != 1 {
		t.Errorf("the backfill with the index built again by hand named %d block node(s) and recorded %d horizon(s), want 2 and 1", blocks, horizons)
	}
}

func indexDefinitions(t *testing.T, pool *store.Pool) map[string]string {
	t.Helper()
	definitions := map[string]string{}
	for _, index := range BackfillIndexes {
		var definition string
		if err := pool.QueryRow(context.Background(), `select pg_get_indexdef(to_regclass($1))`, index.Name).Scan(&definition); err != nil || definition == "" {
			t.Fatalf("read the definition of %s (%q): %v", index.Name, definition, err)
		}
		definitions[index.Name] = definition
	}
	return definitions
}

func backfillWrites(t *testing.T, pool *store.Pool, artifactID string) func() (int, int) {
	return func() (blocks, horizons int) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `
			select (select count(*) from document_blocks where artifact_id = $1::uuid and node_kind is not null),
			       (select count(*) from graph_backfill_horizon)
		`, artifactID).Scan(&blocks, &horizons); err != nil {
			t.Fatalf("read what the run wrote: %v", err)
		}
		return blocks, horizons
	}
}

func requireRefusal(t *testing.T, pool *store.Pool, err error, index BackfillIndex, invalid bool) []string {
	t.Helper()
	if err == nil {
		t.Fatalf("the backfill ran with %s unusable", index.Name)
	}
	message := err.Error()
	head, tail, _ := strings.Cut(message, "\n")
	if !strings.HasPrefix(head, "refused: the index(es) "+index.Name+" are absent or invalid") {
		t.Fatalf("the backfill with %s unusable failed with %q, want a refusal naming it", index.Name, message)
	}
	for _, other := range BackfillIndexes {
		if other != index && strings.Contains(message, other.Name) {
			t.Errorf("the refusal with only %s unusable names %s too: %q", index.Name, other.Name, message)
		}
	}
	var statements []string
	for _, line := range strings.Split(tail, "\n") {
		statements = append(statements, strings.TrimSpace(line))
	}
	var schema string
	if err := pool.QueryRow(context.Background(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the store's schema: %v", err)
	}
	want := []string{"set search_path to " + pgx.Identifier{schema}.Sanitize() + ";"}
	if invalid {
		want = append(want, "drop index concurrently if exists "+pgx.Identifier{index.Name}.Sanitize()+";")
	}
	build := "create index concurrently if not exists " + index.Name + " on "
	if len(statements) != len(want)+1 || !slices.Equal(statements[:len(want)], want) ||
		!strings.HasPrefix(statements[len(want)], build) || !strings.HasSuffix(statements[len(want)], ";") {
		t.Fatalf("the refusal with %s unusable ends in the statements %q; want %q and then its migration's %s…;", index.Name, statements, want, build)
	}
	t.Logf("with %s unusable:\n%s", index.Name, message)
	return statements
}

func runByHand(t *testing.T, pool *store.Pool, statements []string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to run the printed statements: %v", err)
	}
	defer conn.Close(ctx)
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("run the printed statement %q: %v", statement, err)
		}
	}
}

func requireDefinition(t *testing.T, pool *store.Pool, name, definition string) {
	t.Helper()
	var got string
	var valid bool
	if err := pool.QueryRow(context.Background(), `
		select pg_get_indexdef(i.indexrelid), i.indisvalid from pg_index i where i.indexrelid = to_regclass($1)
	`, name).Scan(&got, &valid); err != nil {
		t.Fatalf("read %s after the printed statements ran: %v", name, err)
	}
	if got != definition || !valid {
		t.Errorf("the printed statements built %s as %q (valid %t), want %q, valid, as its migration built it", name, got, valid, definition)
	}
}
