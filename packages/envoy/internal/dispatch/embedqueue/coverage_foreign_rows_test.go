package embedqueue

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// foreignRowsOracle is main's foreignRows at 6fe28d84be, frozen verbatim but for its dead arm,
// which reads embedding_queue, where this build keeps a dead item (dead, dead_model): the
// statement this build's foreignRows was before its probes, the oracle for foreignRows' answers
// and the control its plan check must reject. It takes the covered kinds ($1, coverageKinds, as
// that foreignRowsExist passed them) and the identity ($2).
const foreignRowsOracle = `
	select exists (
		select 1 from embeddings where kind = any($1) and embedding is not null and model is distinct from $2
	) or exists (
		select 1 from embedding_queue where kind = any($1) and dead and dead_model is distinct from $2
	)`

// The two indexes foreignRows' probes read: the vector arm's on embeddings (migration
// 20261204071104) and the dead arm's on embedding_queue (migration 20261202065012).
const (
	vectorModelIndex = "embeddings_vector_model"
	deadModelIndex   = "embedding_queue_dead_model"
)

// probedIndexes is the index each arm's probes read, by the table the arm reads.
var probedIndexes = map[string]string{"embeddings": vectorModelIndex, "embedding_queue": deadModelIndex}

// The identities the foreign rows tests compare beside configuredIdentity: one that sorts before
// it, one that sorts after it (foreignIdentity), and one that sorts after every model the tests
// write. requireForeignRowsIdentitiesSort holds the database to that order.
const (
	identityBeforeConfigured = "amazon:titan-embed-text-v2"
	identityAfterEveryModel  = "zz:sorts-after-every-model"
)

// requireForeignRowsIdentitiesSort fails the test unless the database sorts
// identityBeforeConfigured before configuredIdentity, configuredIdentity before foreignIdentity,
// and foreignIdentity before identityAfterEveryModel, under the collation the probes compare
// model by, so each case below reaches the probe it is written for.
func requireForeignRowsIdentitiesSort(t *testing.T, q querier) {
	t.Helper()
	var sorted bool
	if err := q.QueryRow(context.Background(), `
		select $1::text < $2::text and $2::text < $3::text and $3::text < $4::text`,
		identityBeforeConfigured, configuredIdentity, foreignIdentity, identityAfterEveryModel).Scan(&sorted); err != nil {
		t.Fatalf("compare the identities: %v", err)
	}
	if !sorted {
		t.Fatalf("the database does not sort %q < %q < %q < %q", identityBeforeConfigured, configuredIdentity, foreignIdentity, identityAfterEveryModel)
	}
}

// zeroVector is a vector of embed.Dimension zeros, as the vector column takes it. foreignRows and
// the oracle read only whether a row holds a vector, and a column stored EXTENDED compresses this
// one to under 100 bytes (coverage_corpus.sql's "Disk").
var zeroVector = embed.Literal(make([]float32, embed.Dimension))

// foreignRowsRow is one item as the foreign rows tests stage it: its kind and id, whether it holds
// a vector and the identity that made it (nil for a null model), and whether it is dead and the
// identity it died under (nil for a null dead_model).
type foreignRowsRow struct {
	kind, id  string
	vector    bool
	model     *string
	dead      bool
	deadModel *string
}

// stageForeignRowsRow writes row through q as this build keeps an item, with a text of its own: a
// vector in a row of embeddings, at that text or, where the item is dead, at an older one; a dead
// item in a row of embedding_queue, with the confirmed failures seedRowsCorpus gives one; and an
// item with neither, waiting for its first vector, in a row of embedding_queue that is not dead.
func stageForeignRowsRow(t *testing.T, q querier, row foreignRowsRow) {
	t.Helper()
	text := `
			from (select 'A text of ' || $2 as text) t,
			     lateral (select t.text, ` + contentHash("t.text") + ` as hash) s`
	if row.vector {
		mustExec(t, q, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
			select $1, $2, s.text, s.hash, case when $4 then 'the hash of an older text' else s.hash end,
			       $3::text, $5::vector, now()`+text,
			row.kind, row.id, row.model, row.dead, zeroVector)
	}
	if row.dead || !row.vector {
		mustExec(t, q, `
			insert into embedding_queue (kind, id, text_snapshot, content_hash, dead, dead_model, confirmed_failures)
			select $1, $2, s.text, s.hash, $3, $4::text, case when $3 then 10 else 0 end`+text,
			row.kind, row.id, row.dead, row.deadModel)
	}
}

// noForeignRows is, for each covered kind, a row in every state that holds no identity other than
// configuredIdentity: two embedded by it, one waiting for its first vector with no model, one
// dead under it with no vector, and one dead under it that keeps the vector it made of an older
// text.
func noForeignRows() []foreignRowsRow {
	var rows []foreignRowsRow
	for _, kind := range coverageKinds {
		rows = append(rows,
			foreignRowsRow{kind: kind, id: kind + "-embedded-1", vector: true, model: new(configuredIdentity)},
			foreignRowsRow{kind: kind, id: kind + "-embedded-2", vector: true, model: new(configuredIdentity)},
			foreignRowsRow{kind: kind, id: kind + "-waiting"},
			foreignRowsRow{kind: kind, id: kind + "-dead", dead: true, deadModel: new(configuredIdentity)},
			foreignRowsRow{kind: kind, id: kind + "-dead-with-vector", vector: true, model: new(configuredIdentity),
				dead: true, deadModel: new(configuredIdentity)},
		)
	}
	return rows
}

// readForeignRows answers statement, foreignRows or the oracle, with arguments, through q.
func readForeignRows(t *testing.T, q querier, statement string, arguments ...any) bool {
	t.Helper()
	var foreign bool
	if err := q.QueryRow(context.Background(), statement, arguments...).Scan(&foreign); err != nil {
		t.Fatalf("read whether rows of another identity exist: %v", err)
	}
	return foreign
}

// foreignRows answers what main's statement at 6fe28d84be, its dead arm on embedding_queue
// (foreignRowsOracle), answers, given the covered kinds and the identity as that statement's
// foreignRowsExist gave them, where foreignRows takes the identity alone, in every state of
// embeddings and embedding_queue the check tells apart, each staged in a transaction of its own
// that is rolled back: empty tables; ones holding no row of another identity (noForeignRows); ones
// holding only items waiting for their first vector; and ones holding no row of another identity
// beside one row of each shape that does or does not count: a vector of a model that sorts before
// the identity, and one of a model that sorts after it; a vector with a null model; an item dead
// under an identity that sorts before it, and one dead under an identity that sorts after it; a
// dead item with a null dead_model; and a vector of another model, and an item dead under another
// identity, on an uncovered kind (a retired whole-text kind) alone. Each state is read for
// configuredIdentity, for the empty identity and for an identity that sorts after every model,
// and the oracle's answer is held to the one each case expects too, so the comparison cannot pass
// on two wrong answers alike.
func TestForeignRowsAnswersWhatMainsStatementAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	requireForeignRowsIdentitiesSort(t, database.Pool)

	var held int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from embeddings) + (select count(*) from embedding_queue)`).Scan(&held); err != nil {
		t.Fatalf("count the rows of a migrated database's embeddings and embedding_queue: %v", err)
	}
	if held != 0 {
		t.Fatalf("a migrated database holds %d rows of embeddings and embedding_queue, want none for the empty tables' case", held)
	}

	// anyRow is the answers of a state holding a vector or a dead row of a covered kind, given its
	// answer for the configured identity: no stored model or dead_model is the empty identity or
	// sorts after every model, so both of those answer true there.
	type answers struct{ configured, empty, afterEvery bool }
	anyRow := func(configured bool) answers { return answers{configured: configured, empty: true, afterEvery: true} }
	with := func(row foreignRowsRow) []foreignRowsRow { return append(noForeignRows(), row) }
	var waiting []foreignRowsRow
	for _, kind := range coverageKinds {
		waiting = append(waiting, foreignRowsRow{kind: kind, id: kind + "-waiting"})
	}
	states := []struct {
		name string
		rows []foreignRowsRow
		want answers
	}{
		{"empty tables", nil, answers{}},
		{"no row of another identity", noForeignRows(), anyRow(false)},
		{"only rows waiting for their first vector", waiting, answers{}},
		{"a vector of a model sorting before the identity",
			with(foreignRowsRow{kind: "document_block", id: "document_block-before", vector: true, model: new(identityBeforeConfigured)}), anyRow(true)},
		{"a vector of a model sorting after the identity",
			with(foreignRowsRow{kind: "comment_block", id: "comment_block-after", vector: true, model: new(foreignIdentity)}), anyRow(true)},
		{"a vector with a null model",
			with(foreignRowsRow{kind: "message_block", id: "message_block-no-model", vector: true}), anyRow(true)},
		{"a row dead under an identity sorting before the identity",
			with(foreignRowsRow{kind: "ask_part", id: "ask_part-dead-before", dead: true, deadModel: new(identityBeforeConfigured)}), anyRow(true)},
		{"a row dead under an identity sorting after the identity",
			with(foreignRowsRow{kind: issueKind, id: "issue-dead-after", dead: true, deadModel: new(foreignIdentity)}), anyRow(true)},
		{"a dead row with a null dead_model",
			with(foreignRowsRow{kind: "document_block", id: "document_block-dead-no-model", dead: true}), anyRow(true)},
		{"a vector of another model on an uncovered kind alone",
			with(foreignRowsRow{kind: "comment", id: "comment-after", vector: true, model: new(foreignIdentity)}), anyRow(false)},
		{"a row dead under another identity on an uncovered kind alone",
			with(foreignRowsRow{kind: "message", id: "message-dead-before", dead: true, deadModel: new(identityBeforeConfigured)}), anyRow(false)},
	}
	for _, state := range states {
		func() {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("%s: begin the state's transaction: %v", state.name, err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, row := range state.rows {
				stageForeignRowsRow(t, tx, row)
			}
			for _, identity := range []struct {
				name, identity string
				want           bool
			}{
				{"the configured identity", configuredIdentity, state.want.configured},
				{"the empty identity", "", state.want.empty},
				{"an identity sorting after every model", identityAfterEveryModel, state.want.afterEvery},
			} {
				oracle := readForeignRows(t, tx, foreignRowsOracle, coverageKinds, identity.identity)
				got := readForeignRows(t, tx, foreignRows, identity.identity)
				if oracle != identity.want {
					t.Errorf("%s, for %s (%q): the oracle answers %v, want %v", state.name, identity.name, identity.identity, oracle, identity.want)
				}
				if got != oracle {
					t.Errorf("%s, for %s (%q): foreignRows answers %v, and the oracle %v", state.name, identity.name, identity.identity, got, oracle)
				}
			}
		}()
	}
}

// foreignRowsPlanRowsPerKind is how many items of each covered kind the plan test's fixture holds:
// enough that the oracle reads embeddings by a Seq Scan under both plans, which the test holds its
// fixture to, and few enough to keep the table under 20 MB.
const foreignRowsPlanRowsPerKind = 8000

// TestForeignRowsReadsEmbeddingsThroughTheModelIndexes pins foreignRows' plan on an analyzed
// fixture holding no row of another identity, the state the coverage pass finds on every run but
// those after an embedder change: 8,000 items of each covered kind, of every hundred 98 embedded
// by configuredIdentity in embeddings, and one waiting for its first vector and one dead under
// configuredIdentity in embedding_queue. The statement is explained with its value under the
// planner's own settings and under the generic plan pgx's cached statement settles on, and each
// plan is held to reading embeddings and embedding_queue by no Seq Scan and by no scan without an
// index condition, and only by ordered reads of embeddings_vector_model and
// embedding_queue_dead_model under a condition on each index's key, three of each, each of which
// ran and answered at most one row (requireForeignRowsProbed). The oracle, main's statement at
// 6fe28d84be with its dead arm on embedding_queue, is explained without the two indexes, in a
// transaction that drops them and is rolled back: there it reads embeddings by a Seq Scan under
// both plans, as the test holds its fixture to, and it must fail the same check under each. With
// the two indexes in place the planner may read the oracle's vector arm by a whole scan of
// embeddings_vector_model instead, which reads as many rows and is no plan main ever ran. Both
// statements' plans are logged with the shared buffers they touched.
//
// The vector column is stored EXTENDED in this test's database, as coverage_corpus.sql stores it,
// so each row's zero vector compresses to under 100 bytes rather than 6 KB out of line: nothing
// foreignRows reads looks at a vector, and the table's heap stays near 2,100 pages, under 20 MB,
// which the oracle reads by one Seq Scan, reading embedding_queue for its dead arm.
func TestForeignRowsReadsEmbeddingsThroughTheModelIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	mustExec(t, database.Pool, `alter table embeddings alter column embedding set storage extended`)
	items := `
		from unnest($1::text[]) k(kind), generate_series(1, $3::int) g,
		     lateral (select 'A text of the plan fixture ' || k.kind || ' ' || g as text) t,
		     lateral (select t.text, ` + contentHash("t.text") + ` as hash) s`
	// The seed is a fixture of a size no statement of production's writes, so it runs with the
	// statement_timeout off (storetest.WithoutStatementTimeout); the reads under test keep the
	// role's default.
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select k.kind, k.kind || '-' || g, s.text, s.hash, s.hash, $2::text, $4::vector, now()`+items+`
		where g % 100 >= 2`,
			coverageKinds, configuredIdentity, foreignRowsPlanRowsPerKind, zeroVector); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
		insert into embedding_queue (kind, id, text_snapshot, content_hash, dead, dead_model, confirmed_failures)
		select k.kind, k.kind || '-' || g, s.text, s.hash,
		       g % 100 = 1, case when g % 100 = 1 then $2::text end, case when g % 100 = 1 then 10 else 0 end`+items+`
		where g % 100 < 2`,
			coverageKinds, configuredIdentity, foreignRowsPlanRowsPerKind)
		return err
	}); err != nil {
		t.Fatalf("seed the plan fixture: %v", err)
	}
	// A plan is chosen on the tables' statistics, which a table just filled has none of until it
	// is analyzed; the vacuum marks their pages all-visible, as autovacuum has production's.
	mustMaintain(t, database.Pool, `vacuum analyze embeddings, embedding_queue`)

	if readForeignRows(t, database.Pool, foreignRowsOracle, coverageKinds, configuredIdentity) ||
		readForeignRows(t, database.Pool, foreignRows, configuredIdentity) {
		t.Fatalf("the plan fixture holds a row of another identity than %s, so its plans are not those of the state under test", configuredIdentity)
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	const oracle = "the oracle, main's statement at 6fe28d84be with its dead arm on embedding_queue,"
	newValued := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, foreignRows, nil, configuredIdentity)
	parameters, literals := benchtime.PreparedArguments(t, "foreignRows", configuredIdentity)
	newGeneric := explaintest.AnalyzedGenericPlan(t, ctx, connection, "foreign_rows", foreignRows, parameters, literals)
	withoutIndexes, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction the oracle is explained in: %v", err)
	}
	defer func() { _ = withoutIndexes.Rollback(ctx) }()
	mustExec(t, withoutIndexes, `drop index `+vectorModelIndex+`, `+deadModelIndex)
	oracleValued := explaintest.AnalyzedPlanUnder(t, ctx, withoutIndexes, foreignRowsOracle, nil, coverageKinds, configuredIdentity)
	oracleParameters, oracleLiterals := benchtime.PreparedArguments(t, oracle, coverageKinds, configuredIdentity)
	oracleGeneric := explaintest.AnalyzedGenericPlan(t, ctx, withoutIndexes, "foreign_rows_oracle", foreignRowsOracle,
		oracleParameters, oracleLiterals)
	if err := withoutIndexes.Rollback(ctx); err != nil {
		t.Fatalf("roll back the drop of %s and %s: %v", vectorModelIndex, deadModelIndex, err)
	}

	explaintest.LogPlan(t, "foreignRows with its value", newValued)
	explaintest.LogPlan(t, "foreignRows under the generic plan", newGeneric)
	explaintest.LogPlan(t, oracle+" with its values", oracleValued)
	explaintest.LogPlan(t, oracle+" under the generic plan", oracleGeneric)

	for _, control := range []struct {
		subject string
		plan    json.RawMessage
	}{
		{oracle + " with its values", oracleValued},
		{oracle + " under the generic plan", oracleGeneric},
	} {
		if !explaintest.SeqScansRelation(t, control.plan, "embeddings") {
			t.Errorf("%s reads embeddings by no Seq Scan, so the fixture is not the state measured:\n%s",
				control.subject, explaintest.Outline(t, control.plan))
		}
	}

	keys := explaintest.NewIndexKeys(database.Pool)
	requireForeignRowsProbed(t, keys, newValued, "foreignRows with its value")
	requireForeignRowsProbed(t, keys, newGeneric, "foreignRows under the generic plan")
	explaintest.RequireControlFails(t, oracle+" with its values", "the control",
		"a read of every covered row from ordered probes of the two model indexes", oracleValued,
		func(tb testing.TB) {
			requireForeignRowsProbed(tb, keys, oracleValued, oracle+" with its values")
		})
	explaintest.RequireControlFails(t, oracle+" under the generic plan", "the control",
		"a read of every covered row from ordered probes of the two model indexes", oracleGeneric,
		func(tb testing.TB) {
			requireForeignRowsProbed(tb, keys, oracleGeneric, oracle+" under the generic plan")
		})
}

// requireForeignRowsProbed holds plan, an analyzed plan of foreignRows or of the oracle over
// tables holding no row of another identity, to foreignRows' six probes: no Seq Scan of embeddings
// or embedding_queue and no scan of any relation without an index condition
// (explaintest.ScansWithoutIndexCond); every read of each arm's table an Index Scan or an Index
// Only Scan of that arm's index (probedIndexes: embeddings_vector_model for embeddings,
// embedding_queue_dead_model for embedding_queue) under a condition on that index's key, which
// ran, since no probe finds a row there to stop the statement before it, and read and answered at
// most one row; and three such reads of each index, one for each side of the identity and one for
// the nulls. A bitmap scan is no probe: it reads every entry its condition matches, and the
// statement would sort them for the first. Every failure is reported through t.Errorf, so
// explaintest.RequireControlFails can run the same check over the oracle.
func requireForeignRowsProbed(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	outline := explaintest.Outline(t, plan)
	for _, table := range []string{"embeddings", "embedding_queue"} {
		if explaintest.SeqScansRelation(t, plan, table) {
			t.Errorf("%s reads %s by a Seq Scan:\n%s", subject, table, outline)
		}
	}
	for _, scan := range explaintest.ScansWithoutIndexCond(t, plan) {
		t.Errorf("%s reads %s with no index condition:\n%s", subject, scan, outline)
	}
	probes := map[string]int{}
	for _, node := range explaintest.Nodes(t, plan) {
		index, probed := probedIndexes[node.Relation]
		if !probed {
			continue
		}
		if node.Index != index || node.Type != "Index Scan" && node.Type != "Index Only Scan" {
			t.Errorf("%s reads %s by %s, not by an ordered read of %s:\n%s",
				subject, node.Relation, node, index, outline)
			continue
		}
		probes[node.Index]++
		if node.Loops == 0 {
			t.Errorf("%s never ran %s, so its rows and buffers say nothing:\n%s", subject, node, outline)
		}
		if read := node.Loops * (node.Rows + node.RowsRemovedByFilter); read > 1 {
			t.Errorf("%s reads %.0f rows by %s, more than the one row a probe answers:\n%s", subject, read, node, outline)
		}
	}
	for _, index := range []string{vectorModelIndex, deadModelIndex} {
		keys.RequireIndexKeyed(t, plan, index, subject, explaintest.CondRequired)
		if probes[index] != 3 {
			t.Errorf("%s reads %s by %d probes, want 3: below the identity, above it and among the nulls:\n%s",
				subject, index, probes[index], outline)
		}
	}
}
