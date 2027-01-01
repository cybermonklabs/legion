package embedqueue

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const foreignRowsOracle = `
	select exists (
		select 1 from embeddings where kind = any($1) and embedding is not null and model is distinct from $2
	) or exists (
		select 1 from embedding_queue where kind = any($1) and dead and dead_model is distinct from $2
	)`

const (
	vectorModelIndex = "embeddings_vector_model"
	deadModelIndex   = "embedding_queue_dead_model"
)

var probedIndexes = map[string]string{"embeddings": vectorModelIndex, "embedding_queue": deadModelIndex}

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

const foreignRowsPlanRowsPerKind = 8000

func TestForeignRowsReadsEmbeddingsThroughTheModelIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	mustExec(t, database.Pool, `alter table embeddings alter column embedding set storage extended`)
	items := `
		from unnest($1::text[]) k(kind), generate_series(1, $3::int) g,
		     lateral (select 'A text of the plan fixture ' || k.kind || ' ' || g as text) t,
		     lateral (select t.text, ` + contentHash("t.text") + ` as hash) s`
	withTablesTriggersOff(t, database, []string{"embeddings", "embedding_queue"}, func(q querier) {
		if err := storetest.WithoutStatementTimeout(ctx, q.(pgx.Tx), func(tx pgx.Tx) error {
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
	})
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
