package explaintest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func TestEnvelopeRetainsSerializationWithoutAddingDescendantsOrPlanning(t *testing.T) {
	raw := []byte(`[{"Plan":{"Node Type":"Result","Shared Hit Blocks":11,"Shared Read Blocks":2,"Plans":[{"Node Type":"Seq Scan","Shared Hit Blocks":9,"Shared Read Blocks":2}]},"Planning":{"Shared Hit Blocks":100,"Shared Read Blocks":7},"Serialization":{"Format":"text","Time":0.12,"Output Volume":81,"Shared Hit Blocks":8,"Shared Read Blocks":3},"Triggers":[{"Shared Hit Blocks":4,"Shared Read Blocks":1}]}]`)
	e := ReadEnvelope(t, raw)
	if !slices.Equal(e.Raw, raw) || e.Root.SharedBlocks() != 13 || e.OutsideRoot.SharedBlocks() != 16 || e.SharedBlocks() != 29 || e.Planning.SharedBlocks() != 107 || e.SerializationFormat != "text" {
		t.Fatalf("lost or double-counted envelope: %+v", e)
	}
	var serial map[string]any
	if err := json.Unmarshal(e.Serialization, &serial); err != nil || serial["Output Volume"] != float64(81) || serial["Time"] != 0.12 {
		t.Fatalf("serialization envelope=%s: %v", e.Serialization, err)
	}
	if !slices.Equal(OnePlan(t, e.Raw), e.Plan) {
		t.Fatal("the existing OnePlan contract changed")
	}
}

func TestEnvelopeCountsOutsideRootSectionsOnce(t *testing.T) {
	e := ReadEnvelope(t, []byte(`[{"Plan":{"Node Type":"Result","Shared Hit Blocks":2,"Shared Read Blocks":0},"Shared Hit Blocks":3,"Execution":{"Shared Hit Blocks":5,"Nested":{"Shared Hit Blocks":5}},"Planning":{"Shared Hit Blocks":1000},"Serialization":{"Format":"binary","Shared Read Blocks":7}}]`))
	if e.Root.SharedBlocks() != 2 || e.OutsideRoot.SharedBlocks() != 15 || e.SharedBlocks() != 17 || e.SerializationFormat != "binary" {
		t.Fatalf("outside-root sections counted incorrectly: %+v", e)
	}
}

// ParseEnvelope reads PostgreSQL's indented answer without a test: scalar
// sections and an empty trigger list cost nothing, Serialization is charged
// outside the root, and Planning stays apart from the execution's total.
func TestParseEnvelopeChargesExecutionWithPlanningApart(t *testing.T) {
	raw := []byte(`[
  {
    "Plan": {
      "Node Type": "Seq Scan",
      "Shared Hit Blocks": 4,
      "Shared Read Blocks": 1
    },
    "Planning": {
      "Shared Hit Blocks": 30,
      "Shared Read Blocks": 0
    },
    "Planning Time": 0.2,
    "Triggers": [
    ],
    "Serialization": {
      "Time": 0.03,
      "Output Volume": 64,
      "Format": "binary",
      "Shared Hit Blocks": 6,
      "Shared Read Blocks": 2
    },
    "Execution Time": 0.5
  }
]`)
	e, err := ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("ParseEnvelope refused a complete answer: %v", err)
	}
	if !slices.Equal(e.Raw, raw) || !slices.Equal(e.Plan, OnePlan(t, raw)) || e.Root.SharedBlocks() != 5 || e.OutsideRoot.SharedBlocks() != 8 || e.SharedBlocks() != 13 || e.Planning.SharedBlocks() != 30 || e.SerializationFormat != "binary" || !bytes.Contains(e.Serialization, []byte(`"Output Volume": 64`)) {
		t.Fatalf("lost or misplaced counters: %+v", e)
	}
}

func TestParseEnvelopeRequiresBothRootBufferCounters(t *testing.T) {
	for _, c := range []struct{ name, plan string }{
		{"no root counters", `{"Node Type":"Result"}`},
		{"no root hit counter", `{"Node Type":"Result","Shared Read Blocks":0}`},
		{"no root read counter", `{"Node Type":"Result","Shared Hit Blocks":0}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			raw := []byte(`[{"Plan":` + c.plan + `,"Planning":{"Shared Hit Blocks":100,"Shared Read Blocks":7},"Execution":{"Shared Hit Blocks":4,"Shared Read Blocks":2}}]`)
			if !slices.Equal(OnePlan(t, raw), []byte(c.plan)) {
				t.Fatal("the existing OnePlan estimated-plan contract changed")
			}
			e, err := ParseEnvelope(raw)
			if err == nil || !reflect.DeepEqual(e, Envelope{}) {
				t.Fatalf("ParseEnvelope(%s) = %+v, %v; want an error and no envelope", raw, e, err)
			}
		})
	}
}

func TestParseEnvelopeAcceptsExplicitZeroRootCounters(t *testing.T) {
	raw := []byte(`[{"Plan":{"Node Type":"Result","Shared Hit Blocks":0,"Shared Read Blocks":0},"Planning":{"Shared Hit Blocks":100,"Shared Read Blocks":7},"Execution":{"Nested":[{"Shared Hit Blocks":4,"Shared Read Blocks":2}]}}]`)
	e, err := ParseEnvelope(raw)
	if err != nil {
		t.Fatalf("ParseEnvelope refused explicit zero counters: %v", err)
	}
	if e.Root != (Buffers{}) || e.OutsideRoot.SharedBlocks() != 6 || e.SharedBlocks() != 6 || e.Planning.SharedBlocks() != 107 {
		t.Fatalf("lost or misplaced explicit zero counters: %+v", e)
	}
}

// An answer ParseEnvelope cannot read is an error and no envelope: a missing,
// null or non-object Plan root, a malformed section or a counter that is not a
// number would otherwise read as an execution that cost nothing.
func TestParseEnvelopeRefusesAnAnswerItCannotRead(t *testing.T) {
	plan := `"Plan":{"Node Type":"Result","Shared Hit Blocks":2,"Shared Read Blocks":0}`
	for _, c := range []struct{ name, raw string }{
		{"malformed JSON", `[{` + plan},
		{"an envelope outside a list", `{` + plan + `}`},
		{"no envelope", `[]`},
		{"two envelopes", `[{` + plan + `},{` + plan + `}]`},
		{"a null envelope", `[null]`},
		{"no Plan", `[{"Planning":{"Shared Hit Blocks":1},"Execution Time":0.1}]`},
		{"a null Plan", `[{"Plan":null}]`},
		{"a list Plan", `[{"Plan":[{"Shared Hit Blocks":2}]}]`},
		{"a string Plan", `[{"Plan":"Result"}]`},
		{"a numeric Plan", `[{"Plan":2}]`},
		{"a string root counter", `[{"Plan":{"Shared Hit Blocks":"2","Shared Read Blocks":0}}]`},
		{"a null root counter", `[{"Plan":{"Shared Hit Blocks":2,"Shared Read Blocks":null}}]`},
		{"a boolean envelope counter", `[{` + plan + `,"Shared Read Blocks":true}]`},
		{"a null Planning", `[{` + plan + `,"Planning":null}]`},
		{"a string Planning counter", `[{` + plan + `,"Planning":{"Shared Hit Blocks":"1"}}]`},
		{"a list Serialization", `[{` + plan + `,"Serialization":[]}]`},
		{"a numeric Serialization format", `[{` + plan + `,"Serialization":{"Format":1,"Shared Hit Blocks":1}}]`},
		{"an object Serialization counter", `[{` + plan + `,"Serialization":{"Format":"text","Shared Hit Blocks":{}}}]`},
		{"a string trigger counter", `[{` + plan + `,"Triggers":[{"Shared Read Blocks":"1"}]}]`},
		{"a null counter in a nested section", `[{` + plan + `,"Execution":{"Nested":{"Shared Hit Blocks":null}}}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, err := ParseEnvelope([]byte(c.raw))
			if err == nil || !reflect.DeepEqual(e, Envelope{}) {
				t.Fatalf("ParseEnvelope(%s) = %+v, %v; want an error and no envelope", c.raw, e, err)
			}
		})
	}
}

// The shared server is supplied by CI; regular transactional tables, not TEMP
// tables, make the TOAST accesses shared rather than local buffer accesses.
func TestExecutedEnvelopeKeepsPreparedArgumentsAndToast(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("BROKER_TEST_DATABASE_URL must name a PostgreSQL 18 server")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var version int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("PostgreSQL 18 required: version=%d err=%v", version, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	zero := ExplainEnvelopeIn(t, ctx, tx, Statement{SQL: `select 1`}, "force_custom_plan", "text", 0)
	if zero.Root != (Buffers{}) || zero.OutsideRoot != (Buffers{}) || zero.SharedBlocks() != 0 || Nodes(t, zero.Plan)[0].Rows != 1 {
		t.Fatalf("constant SELECT did not preserve its zero-buffer execution: %+v", zero)
	}
	t.Logf("constant SELECT root=%.0f outside=%.0f planning=%.0f total=%.0f raw=%s", zero.Root.SharedBlocks(), zero.OutsideRoot.SharedBlocks(), zero.Planning.SharedBlocks(), zero.SharedBlocks(), zero.Raw)
	schema := pgx.Identifier{fmt.Sprintf("envelope_%d", preparedPlans.Add(1))}.Sanitize()
	if _, err := tx.Exec(ctx, `create schema `+schema+`; set local search_path=`+schema+`; create table payload(id int primary key, body text); alter table payload alter column body set storage external; insert into payload select 1,string_agg(md5(i::text),'') from generate_series(1,2000) i; analyze payload`); err != nil {
		t.Fatal(err)
	}
	statement := Statement{SQL: `select body from payload where id=$1 and $2::text='' and $3::text is null and cardinality($4::text[])=0`, Args: []any{1, "", (*string)(nil), []string{}}}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan", "auto"} {
		for _, warmups := range []int{0, 5} {
			for _, format := range []string{"text", "binary"} {
				e := ExplainEnvelopeIn(t, ctx, tx, statement, mode, format, warmups)
				if rows := Nodes(t, e.Plan)[0].Rows; rows != 1 {
					t.Fatalf("%s warmups=%d %s returned %.0f rows; bound empty and NULL arguments changed", mode, warmups, format, rows)
				}
				if e.OutsideRoot.SharedBlocks() <= 0 || e.SharedBlocks() <= e.Root.SharedBlocks() || e.Mode != mode || e.Warmups != warmups {
					t.Fatalf("lost TOAST serialization accesses: %+v", e)
				}
				if e.PreparedPlanUse == nil || e.PreparedPlanUse.GenericPlans+e.PreparedPlanUse.CustomPlans != int64(warmups+1) {
					t.Fatalf("lost same-name prepared execution history: warmups=%d plan_use=%+v", warmups, e.PreparedPlanUse)
				}
				none := ExplainEnvelopeIn(t, ctx, tx, statement, mode, "none", warmups)
				if none.SerializationFormat != "" || none.SharedBlocks() >= e.SharedBlocks() {
					t.Fatalf("SERIALIZE NONE control not caught: none=%.0f %s=%.0f", none.SharedBlocks(), format, e.SharedBlocks())
				}
				t.Logf("mode=%s prepared_warmups=%d serialize=%s root=%.0f outside=%.0f planning=%.0f total=%.0f none=%.0f raw=%s", mode, warmups, format, e.Root.SharedBlocks(), e.OutsideRoot.SharedBlocks(), e.Planning.SharedBlocks(), e.SharedBlocks(), none.SharedBlocks(), e.Raw)
			}
		}
	}
	// A nullable pgtype value follows the same pgx encoding path as pointers.
	statement.Args[2] = pgtype.Text{}
	e := ExplainEnvelopeIn(t, ctx, tx, statement, "force_generic_plan", "text", 0)
	if Nodes(t, e.Plan)[0].Rows != 1 {
		t.Fatal("an invalid pgtype.Text was not encoded as SQL NULL")
	}
}

func TestPreparedEnvelopeWarmupsRestoreWritesAndAllowReadOnlySnapshots(t *testing.T) {
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("BROKER_TEST_DATABASE_URL must name a PostgreSQL 18 server")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var version int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("PostgreSQL 18 required: version=%d err=%v", version, err)
	}
	t.Run("conditional_update_sixth_execution", func(t *testing.T) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		schema := pgx.Identifier{fmt.Sprintf("envelope_%d", preparedPlans.Add(1))}.Sanitize()
		if _, err := tx.Exec(ctx, `create schema `+schema+`; set local search_path=`+schema+`; create table live_grant(id int primary key, revoked bool not null); insert into live_grant values(1,false)`); err != nil {
			t.Fatal(err)
		}
		e := ExplainEnvelopeIn(t, ctx, tx, Statement{
			SQL:  `update live_grant set revoked=true where id=$1 and not revoked returning id`,
			Args: []any{1},
		}, "auto", "text", 5)
		if rows := Nodes(t, e.Plan)[0].Rows; rows != 1 {
			t.Fatalf("sixth prepared execution returned %.0f rows, want the original live row; envelope=%s", rows, e.Raw)
		}
		if e.PreparedPlanUse == nil || e.PreparedPlanUse.GenericPlans+e.PreparedPlanUse.CustomPlans != 6 {
			t.Fatalf("warmup savepoint rollback lost prepared UPDATE history: %+v", e.PreparedPlanUse)
		}
		var revoked bool
		if err := tx.QueryRow(ctx, `select revoked from live_grant where id=1`).Scan(&revoked); err != nil || !revoked {
			t.Fatalf("measured UPDATE did not execute: revoked=%v err=%v", revoked, err)
		}
		t.Logf("sixth prepared UPDATE matched one row: envelope=%s", e.Raw)
	})
	t.Run("read_only_repeatable_read", func(t *testing.T) {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		e := ExplainEnvelopeIn(t, ctx, tx, Statement{SQL: `select $1::text`, Args: []any{"snapshot"}}, "auto", "text", 5)
		if rows := Nodes(t, e.Plan)[0].Rows; rows != 1 {
			t.Fatalf("read-only sixth execution returned %.0f rows, want one; envelope=%s", rows, e.Raw)
		}
		if e.PreparedPlanUse == nil || *e.PreparedPlanUse != (PreparedPlanUse{GenericPlans: 1, CustomPlans: 5}) {
			t.Fatalf("read-only sixth execution lost same-name plan use: %+v", e.PreparedPlanUse)
		}
		var isolation, access string
		if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'),current_setting('transaction_read_only')`).Scan(&isolation, &access); err != nil || isolation != "repeatable read" || access != "on" {
			t.Fatalf("snapshot changed: isolation=%q read_only=%q err=%v", isolation, access, err)
		}
	})
}

func TestPreparedEnvelopeReportsObservedPlanUse(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("BROKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("BROKER_TEST_DATABASE_URL must name a PostgreSQL 18 server")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var version int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("PostgreSQL 18 required: version=%d err=%v", version, err)
	}
	for _, c := range []struct {
		name          string
		mode          string
		warmups       int
		parameterless bool
		want          PreparedPlanUse
	}{
		{name: "parameterized_custom", mode: "force_custom_plan", want: PreparedPlanUse{CustomPlans: 1}},
		{name: "parameterized_generic", mode: "force_generic_plan", want: PreparedPlanUse{GenericPlans: 1}},
		{name: "parameterized_auto_fresh", mode: "auto", want: PreparedPlanUse{CustomPlans: 1}},
		{name: "parameterized_custom_warmed", mode: "force_custom_plan", warmups: 5, want: PreparedPlanUse{CustomPlans: 6}},
		{name: "parameterized_generic_warmed", mode: "force_generic_plan", warmups: 5, want: PreparedPlanUse{GenericPlans: 6}},
		{name: "parameterized_auto_sixth", mode: "auto", warmups: 5, want: PreparedPlanUse{GenericPlans: 1, CustomPlans: 5}},
		// With no parameters PostgreSQL chooses a generic plan even when a
		// custom plan was requested. Inferring counters from mode is wrong.
		{name: "parameterless_custom_requested", mode: "force_custom_plan", parameterless: true, want: PreparedPlanUse{GenericPlans: 1}},
		{name: "parameterless_custom_requested_warmed", mode: "force_custom_plan", warmups: 5, parameterless: true, want: PreparedPlanUse{GenericPlans: 6}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			statement := Statement{SQL: `select $1::integer`, Args: []any{42}}
			if c.parameterless {
				statement = Statement{SQL: `select 42`}
			}
			e := ExplainEnvelopeIn(t, ctx, tx, statement, c.mode, "text", c.warmups)
			if e.PreparedPlanUse == nil || *e.PreparedPlanUse != c.want {
				t.Fatalf("requested_mode=%s warmups=%d observed=%+v want=%+v; envelope=%s", c.mode, c.warmups, e.PreparedPlanUse, c.want, e.Raw)
			}
			if rows := Nodes(t, e.Plan)[0].Rows; rows != 1 {
				t.Fatalf("measured prepared execution returned %.0f rows, want one", rows)
			}
			if parsed := ReadEnvelope(t, e.Raw); parsed.PreparedPlanUse != nil {
				t.Fatalf("raw EXPLAIN alone claimed observed prepared-plan use: %+v", parsed.PreparedPlanUse)
			}
			t.Logf("requested_mode=%s warmups=%d execution_ordinal=%d generic_plans=%d custom_plans=%d",
				e.Mode, e.Warmups, e.Warmups+1, e.PreparedPlanUse.GenericPlans, e.PreparedPlanUse.CustomPlans)
		})
	}
}
