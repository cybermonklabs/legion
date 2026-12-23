package embedqueue

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const foreignRowsMainStatement = `
	select exists (
		select 1 from embeddings where kind = any($1) and embedding is not null and model is distinct from $2
	) or exists (
		select 1 from embeddings where kind = any($1) and dead and dead_model is distinct from $2
	)`

const (
	vectorModelIndex = "embeddings_vector_model"
	deadModelIndex   = "embeddings_dead_model"
)

const (
	identityBeforeConfigured = "amazon:titan-embed-text-v2"
	identityAfterEveryModel  = "zz:sorts-after-every-model"
)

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

var zeroVector = embed.Literal(make([]float32, embed.Dimension))

type foreignRowsRow struct {
	kind, id  string
	vector    bool
	model     *string
	dead      bool
	deadModel *string
}

func stageForeignRowsRow(t *testing.T, q querier, row foreignRowsRow) {
	t.Helper()
	mustExec(t, q, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding,
		                        embedded_at, dead, dead_model, confirmed_failures)
		select $1, $2, s.text, s.hash, case when $3 then case when $6 then 'the hash of an older text' else s.hash end end,
		       $4::text, case when $3 then $5::vector end, case when $3 then now() end,
		       $6, $7::text, case when $6 then 10 else 0 end
		from (select 'A text of ' || $2 as text) t,
		     lateral (select t.text, `+contentHash("t.text")+` as hash) s`,
		row.kind, row.id, row.vector, row.model, zeroVector, row.dead, row.deadModel)
}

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

func readForeignRows(t *testing.T, q querier, statement string, arguments ...any) bool {
	t.Helper()
	var foreign bool
	if err := q.QueryRow(context.Background(), statement, arguments...).Scan(&foreign); err != nil {
		t.Fatalf("read whether rows of another identity exist: %v", err)
	}
	return foreign
}

// foreignRows answers what main's statement at 6fe28d84be (foreignRowsMainStatement) answered,
// given the covered kinds and the identity as main's foreignRowsExist gave them, where foreignRows
// takes the identity alone, in every state of embeddings the check tells apart, each staged in a
// transaction of its own that is rolled back: an empty table; one holding no row of another
// identity (noForeignRows); one holding only rows waiting for their first vector; and one holding
// no row of another identity beside one row of each shape that does or does not count: a vector of
// a model that sorts before the identity, and one of a model that sorts after it; a vector with a
// null model; a row dead under an identity that sorts before it, and one dead under an identity
// that sorts after it; a dead row with a null dead_model; and a vector of another model, and a row
// dead under another identity, on an uncovered kind (a retired whole-text kind) alone. Each state
// is read for configuredIdentity, for the empty identity and for an identity that sorts after
// every model, and main's answer is held to the one each case expects too, so the comparison
// cannot pass on two wrong answers alike.
func TestForeignRowsAnswersWhatMainsStatementAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	requireForeignRowsIdentitiesSort(t, database.Pool)

	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings`).Scan(&held); err != nil {
		t.Fatalf("count the rows of a migrated database's embeddings: %v", err)
	}
	if held != 0 {
		t.Fatalf("a migrated database holds %d embeddings rows, want none for the empty table's case", held)
	}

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
		{"an empty table", nil, answers{}},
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
				mains := readForeignRows(t, tx, foreignRowsMainStatement, coverageKinds, identity.identity)
				got := readForeignRows(t, tx, foreignRows, identity.identity)
				if mains != identity.want {
					t.Errorf("%s, for %s (%q): main's statement answers %v, want %v", state.name, identity.name, identity.identity, mains, identity.want)
				}
				if got != mains {
					t.Errorf("%s, for %s (%q): foreignRows answers %v, and main's statement %v", state.name, identity.name, identity.identity, got, mains)
				}
			}
		}()
	}
}

const foreignRowsPlanRowsPerKind = 8000

// TestForeignRowsReadsEmbeddingsThroughTheModelIndexes pins foreignRows' plan on an analyzed
// fixture holding no row of another identity, the state the coverage pass finds on every run but
// those after an embedder change: 8,000 rows of each covered kind, of every hundred 98 embedded by
// configuredIdentity, one waiting for its first vector and one dead under configuredIdentity. The
// statement is explained with its value under the planner's own settings and under the generic
// plan pgx's cached statement settles on, and each plan is held to reading embeddings by no Seq
// Scan and by no scan without an index condition, and only by ordered reads of
// embeddings_vector_model and embeddings_dead_model under a condition on each index's key, three
// of each, each of which ran and answered at most one row (requireForeignRowsProbed). Main's
// statement at 6fe28d84be is explained on main's schema, in a transaction that drops the two
// indexes and is rolled back: there it reads embeddings by a Seq Scan under both plans, as the
// test holds its fixture to, and it must fail the same check under each. With the two indexes in
// place the planner may read main's vector arm by a whole scan of embeddings_vector_model
// instead, which reads as many rows and is no plan main ever ran. Both statements' plans are logged
// with the shared buffers they touched.
//
// The vector column is stored EXTENDED in this test's database, as coverage_corpus.sql stores it,
// so each row's zero vector compresses to under 100 bytes rather than 6 KB out of line: nothing
// foreignRows reads looks at a vector, and the table's heap stays near 2,100 pages, under 20 MB
// (half the blocks main's statement logs, since it reads the table by two Seq Scans).
func TestForeignRowsReadsEmbeddingsThroughTheModelIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	mustExec(t, database.Pool, `alter table embeddings alter column embedding set storage extended`)
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		mustExec(t, q, `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding,
			                        embedded_at, dead, dead_model, confirmed_failures)
			select k.kind, k.kind || '-' || g, s.text, s.hash,
			       case when g % 100 >= 2 then s.hash end, case when g % 100 >= 2 then $2::text end,
			       case when g % 100 >= 2 then $3::vector end, case when g % 100 >= 2 then now() end,
			       g % 100 = 1, case when g % 100 = 1 then $2::text end, case when g % 100 = 1 then 10 else 0 end
			from unnest($1::text[]) k(kind), generate_series(1, $4::int) g,
			     lateral (select 'A text of the plan fixture ' || k.kind || ' ' || g as text) t,
			     lateral (select t.text, `+contentHash("t.text")+` as hash) s`,
			coverageKinds, configuredIdentity, zeroVector, foreignRowsPlanRowsPerKind)
	})
	mustExec(t, database.Pool, `vacuum analyze embeddings`)

	if readForeignRows(t, database.Pool, foreignRowsMainStatement, coverageKinds, configuredIdentity) ||
		readForeignRows(t, database.Pool, foreignRows, configuredIdentity) {
		t.Fatalf("the plan fixture holds a row of another identity than %s, so its plans are not those of the state under test", configuredIdentity)
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	newValued := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, foreignRows, nil, configuredIdentity)
	parameters, literals := benchtime.PreparedArguments(t, "foreignRows", configuredIdentity)
	newGeneric := explaintest.AnalyzedGenericPlan(t, ctx, connection, "foreign_rows", foreignRows, parameters, literals)
	mainSchema, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction main's statement is explained in: %v", err)
	}
	defer func() { _ = mainSchema.Rollback(ctx) }()
	mustExec(t, mainSchema, `drop index `+vectorModelIndex+`, `+deadModelIndex)
	mainValued := explaintest.AnalyzedPlanUnder(t, ctx, mainSchema, foreignRowsMainStatement, nil, coverageKinds, configuredIdentity)
	mainParameters, mainLiterals := benchtime.PreparedArguments(t, "main's statement at 6fe28d84be", coverageKinds, configuredIdentity)
	mainGeneric := explaintest.AnalyzedGenericPlan(t, ctx, mainSchema, "foreign_rows_main", foreignRowsMainStatement,
		mainParameters, mainLiterals)
	if err := mainSchema.Rollback(ctx); err != nil {
		t.Fatalf("roll back the drop of %s and %s: %v", vectorModelIndex, deadModelIndex, err)
	}

	explaintest.LogPlan(t, "foreignRows with its value", newValued)
	explaintest.LogPlan(t, "foreignRows under the generic plan", newGeneric)
	explaintest.LogPlan(t, "main's statement at 6fe28d84be with its values", mainValued)
	explaintest.LogPlan(t, "main's statement at 6fe28d84be under the generic plan", mainGeneric)

	for _, control := range []struct {
		subject string
		plan    json.RawMessage
	}{
		{"main's statement at 6fe28d84be with its values", mainValued},
		{"main's statement at 6fe28d84be under the generic plan", mainGeneric},
	} {
		if !explaintest.SeqScansRelation(t, control.plan, "embeddings") {
			t.Errorf("%s reads embeddings by no Seq Scan, so the fixture is not the state measured:\n%s",
				control.subject, explaintest.Outline(t, control.plan))
		}
	}

	keys := explaintest.NewIndexKeys(database.Pool)
	requireForeignRowsProbed(t, keys, newValued, "foreignRows with its value")
	requireForeignRowsProbed(t, keys, newGeneric, "foreignRows under the generic plan")
	explaintest.RequireControlFails(t, "main's statement at 6fe28d84be with its values", "the control",
		"a read of every covered row from ordered probes of the two model indexes", mainValued,
		func(tb testing.TB) {
			requireForeignRowsProbed(tb, keys, mainValued, "main's statement at 6fe28d84be with its values")
		})
	explaintest.RequireControlFails(t, "main's statement at 6fe28d84be under the generic plan", "the control",
		"a read of every covered row from ordered probes of the two model indexes", mainGeneric,
		func(tb testing.TB) {
			requireForeignRowsProbed(tb, keys, mainGeneric, "main's statement at 6fe28d84be under the generic plan")
		})
}

func requireForeignRowsProbed(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) {
	t.Helper()
	outline := explaintest.Outline(t, plan)
	if explaintest.SeqScansRelation(t, plan, "embeddings") {
		t.Errorf("%s reads embeddings by a Seq Scan:\n%s", subject, outline)
	}
	for _, scan := range explaintest.ScansWithoutIndexCond(t, plan) {
		t.Errorf("%s reads %s with no index condition:\n%s", subject, scan, outline)
	}
	probes := map[string]int{}
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "embeddings" {
			continue
		}
		if node.Index != vectorModelIndex && node.Index != deadModelIndex ||
			node.Type != "Index Scan" && node.Type != "Index Only Scan" {
			t.Errorf("%s reads embeddings by %s, not by an ordered read of %s or %s:\n%s",
				subject, node, vectorModelIndex, deadModelIndex, outline)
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
