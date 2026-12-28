package asks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type sentQuery struct {
	store.Queryer
	sql  string
	args []any
}

func (q *sentQuery) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.sql, q.args = sql, args
	return q.Queryer.Query(ctx, sql, args...)
}

func TestTheRequestRoleProbesAnAsksNodeByItsID(t *testing.T) {
	t.Parallel()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	tx, err := storetest.Request(t, storetest.Open(t)).Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the request: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan"} {
		if _, err := tx.Exec(ctx, "set local "+setting+" = off"); err != nil {
			t.Fatalf("turn off %s: %v", setting, err)
		}
	}

	readability := &sentQuery{Queryer: tx}
	if _, err := PlanInvalidReasons(ctx, readability, map[string]string{"00000000-0000-4000-8000-000000000007": "unread"}, nil, model.Actor{}, time.Time{}); err != nil {
		t.Fatalf("read the readability of an ask: %v", err)
	}
	probes := func(sql string, args []any) []string {
		t.Helper()
		var plan []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+sql, args...).Scan(&plan); err != nil {
			t.Fatalf("explain the statement: %v\n%s", err, sql)
		}
		rows, err := tx.Query(ctx, `
			select coalesce(node->>'Index Cond', node->>'Node Type')
			from jsonb_path_query($1::jsonb, 'strict $.** ? (@."Relation Name" == "graph_tuples")') node`, plan)
		if err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		if len(found) == 0 {
			t.Fatalf("the statement reads no graph_tuples:\n%s", sql)
		}
		return found
	}
	withoutID := func(cond string) bool { return !strings.Contains(cond, "(from_id = ") }

	for _, read := range []struct {
		name, sql, id string
		args          []any
	}{
		{name: "the answer state", sql: `select ` + NodeStateOf("a") + ` from asks a`, id: "a.id::text"},
		{name: "the answerer", sql: `select ` + NodeRelationOf("a", graphstore.TupleAnsweredBy) + ` from asks a`, id: "a.id::text"},
		{name: "the answer column", sql: `select ` + NodeAnswerColumn("a") + ` from asks a`, id: "a.id::text"},
		{name: "the answer facts beside the ask", sql: `select f.kind, f.to_id from asks a left join lateral (` + NodeAnswerTuples("a.id::text") + `) f on f.asserted`, id: "a.id::text"},
		{name: "the readability", sql: readability.sql, args: readability.args, id: "k.id::text"},
	} {
		if found := probes(read.sql, read.args); slices.ContainsFunc(found, withoutID) {
			t.Errorf("%s reads graph_tuples by %q, want every read keyed by the ask's id", read.name, found)
		}
		control := strings.NewReplacer(
			probeKey(read.id), read.id,
			probeKey("address.id"), "address.id",
			nodeAddress("a"), strings.Replace(nodeAddress("a"), " offset 0", "", 1),
		).Replace(read.sql)
		if found := probes(control, read.args); !slices.ContainsFunc(found, withoutID) {
			t.Errorf("%s, the control, casts the id in the comparison and still reads graph_tuples by %q, so this check cannot tell a lost key", read.name, found)
		}
	}
}

func TestReadRefusesEachValueOfTheNodeThatDoesNotParse(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kind, value string }{
		{graphstore.TupleAnswerState, "half-answered"},
		{graphstore.TupleAnswerState, ""},
		{graphstore.TupleSelected, "Yes, No"},
		{graphstore.TupleAnsweredAt, "next Tuesday"},
		{graphstore.TupleResolution, "declined"},
	} {
		var node NodeAnswer
		err := node.Read(test.kind, test.value)
		if !IsAnswerKind(test.kind) || !errors.Is(err, ErrNodeAnswerUnreadable) {
			t.Errorf("Read(%s, %q) = %v (an answer kind %t), want the kind an answer kind and ErrNodeAnswerUnreadable", test.kind, test.value, err, IsAnswerKind(test.kind))
		}
	}
	var node NodeAnswer
	if err := node.Read(graphstore.TupleDecidedBy, "alice"); IsAnswerKind(graphstore.TupleDecidedBy) || err != nil || node.AnsweredBy != "" || node.State != "" {
		t.Errorf("Read(decided_by) = %v, leaving %+v (an answer kind %t), want a kind it leaves to its caller", err, node, IsAnswerKind(graphstore.TupleDecidedBy))
	}
}

func TestReadNodeAnswerDecodesTheColumnAndApplyToLaysItOverTheRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 0, 0, 123456000, time.UTC)
	node, err := ReadNodeAnswer(nil)
	if err != nil || node.Named {
		t.Fatalf("ReadNodeAnswer(null) = %+v, %v, want an answer that names no node", node, err)
	}
	row := model.Ask{State: StateAnswered, Answer: &model.AskAnswer{User: "bob", At: at}}
	node.ApplyTo(&row)
	if row.State != StateAnswered || row.Answer == nil || row.Answer.User != "bob" {
		t.Errorf("a row that names no node reads %+v, want it as it was", row)
	}

	node, err = ReadNodeAnswer([]byte(`[
		{"kind": "answer_state", "to_kind": "value", "to_id": "answered"},
		{"kind": "answer", "to_kind": "value", "to_id": "Ship it."},
		{"kind": "selected", "to_kind": "value", "to_id": "[\"Yes\"]"},
		{"kind": "answered_at", "to_kind": "value", "to_id": "` + AnsweredAtValue(at) + `"},
		{"kind": "answered_by", "to_kind": "person", "to_id": "alice"}]`))
	if err != nil || !node.Named {
		t.Fatalf("ReadNodeAnswer(facts) = %+v, %v, want an answer that names its node", node, err)
	}
	row = model.Ask{State: StateOpen}
	node.ApplyTo(&row)
	if row.State != StateAnswered || row.Answer == nil || row.Answer.User != "alice" || !row.Answer.At.Equal(at) ||
		row.Answer.Text == nil || *row.Answer.Text != "Ship it." || len(row.Answer.Selected) != 1 || row.Answer.Selected[0] != "Yes" {
		t.Errorf("the row reads %+v with the answer %+v, want alice's answer as the node holds it", row, row.Answer)
	}

	if _, err := ReadNodeAnswer([]byte(`[{"kind": "answer_state", "to_kind": "value", "to_id": "half-answered"}]`)); !errors.Is(err, ErrNodeAnswerUnreadable) {
		t.Errorf("ReadNodeAnswer(an answer state outside the three) = %v, want ErrNodeAnswerUnreadable", err)
	}
}
