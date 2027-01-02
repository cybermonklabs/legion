package graphstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	recordMaker = model.Actor{Kind: "session", ID: "maker"}
	recordTime  = time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)
)

func stepFact(id, attribute, value string) Tuple {
	return Tuple{FromKind: KindStep, FromID: id, Attribute: attribute, ToKind: KindValue, ToID: value, At: recordTime, Who: recordMaker, Asserted: true}
}

func changeNode(t *testing.T, database *store.Store, target NodeTarget, judge func(HeldNode) (NodeChange, error)) (held HeldNode, newest int64, err error) {
	t.Helper()
	err = pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		held, newest, err = ChangeNode(t.Context(), tx, target, judge)
		return err
	})
	return held, newest, err
}

func answering(change NodeChange) func(HeldNode) (NodeChange, error) {
	return func(HeldNode) (NodeChange, error) { return change, nil }
}

func nodeFacts(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind || '=' || to_id from graph_tuples where from_kind = 'step' and from_id = $1 order by seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return facts
}

func TestAChangeOfANodeWritesItsFieldsAndExactlyTheFactsItStates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	target := NodeTarget{Type: TypeStep, ID: "s1", Make: &NewNode{Project: "CORE", At: recordTime, By: recordMaker}}

	made, newest, err := changeNode(t, database, target, func(held HeldNode) (NodeChange, error) {
		if !held.Made || string(held.Attributes) != "{}" || held.State != StateLive || held.MadeBy != recordMaker || !held.MadeAt.Equal(recordTime) {
			t.Errorf("the judge of a new node reads %+v (%s)", held, held.Attributes)
		}
		return NodeChange{Attributes: []byte(`{"issue":"CORE-1","generation":2}`), Tuples: []Tuple{
			stepFact("s1", "issue", "CORE-1"), stepFact("s1", "generation", "2"),
			{FromKind: KindStep, FromID: "s1", Kind: LinkPartOf, ToKind: KindIssue, ToID: "CORE-1", At: recordTime, Who: recordMaker, Asserted: true},
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(made.Attributes); got != `{"issue": "CORE-1", "generation": 2}` {
		t.Errorf("the new node holds %s", got)
	}
	if got, want := nodeFacts(t, database, "s1"), []string{"issue=CORE-1", "generation=2", "part_of=CORE-1"}; !slices.Equal(got, want) {
		t.Errorf("the new node's facts are %v, want %v", got, want)
	}
	var project string
	var last int64
	if err := database.Pool.QueryRow(t.Context(), `select project_key, (select max(seq) from graph_tuples where from_id = 's1') from graph_nodes where kind = 'step' and id = 's1'`).Scan(&project, &last); err != nil || project != "CORE" || newest != last {
		t.Errorf("the new node is in project %q and its change answers fact %d, want CORE and %d (%v)", project, newest, last, err)
	}

	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set attributes = attributes || '{"of_a_newer_build": true}' where kind = 'step' and id = 's1'`); err != nil {
		t.Fatal(err)
	}
	later := recordTime.Add(time.Hour)
	target.Make = &NewNode{Project: "OTHER", At: later, By: model.Actor{Kind: "session", ID: "second"}}
	changed, second, err := changeNode(t, database, target, func(held HeldNode) (NodeChange, error) {
		if held.Made || held.MadeBy != recordMaker || !strings.Contains(string(held.Attributes), "of_a_newer_build") {
			t.Errorf("the judge of a held node reads %+v (%s)", held, held.Attributes)
		}
		return NodeChange{Attributes: []byte(`{"result":"passed"}`), State: StateGone, Tuples: []Tuple{
			stepFact("s1", "result", "passed"), stepFact("s1", "state", StateGone),
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(changed.Attributes); got != `{"issue": "CORE-1", "result": "passed", "generation": 2, "of_a_newer_build": true}` || changed.State != StateGone {
		t.Errorf("the changed node holds %s in state %s", got, changed.State)
	}
	if second <= newest {
		t.Errorf("the second change answers fact %d, which is not after %d", second, newest)
	}

	target.Make = nil
	same, again, err := changeNode(t, database, target, answering(NodeChange{}))
	if err != nil || again != second || string(same.Attributes) != string(changed.Attributes) {
		t.Errorf("a change of nothing answers %s and fact %d (%v), want %s and %d", same.Attributes, again, err, changed.Attributes, second)
	}
}

func TestAChangeOfANodeIsRefusedWhole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	maker := &NewNode{At: recordTime, By: recordMaker}
	one := NodeChange{Attributes: []byte(`{"issue":"CORE-1"}`), Tuples: []Tuple{stepFact("held", "issue", "CORE-1")}}
	if _, _, err := changeNode(t, database, NodeTarget{Type: TypeStep, ID: "held", Make: maker}, answering(one)); err != nil {
		t.Fatal(err)
	}
	own := errors.New("the caller's own refusal")
	withdrawn, caused := stepFact("held", "task", "t"), stepFact("held", "task", "t")
	withdrawn.Asserted, caused.SourceEvent = false, 7
	held := NodeTarget{Type: TypeStep, ID: "held"}
	for name, refused := range map[string]struct {
		target NodeTarget
		judge  func(HeldNode) (NodeChange, error)
		is     error
		says   string
	}{
		"a new node that stands":            {target: NodeTarget{Type: TypeStep, ID: "held", Make: maker, New: true}, judge: answering(one), is: ErrNodeExists},
		"a node that is not there":          {target: NodeTarget{Type: TypeStep, ID: "missing"}, judge: answering(one), is: ErrNoNode},
		"the judge's refusal":               {target: NodeTarget{Type: TypeStep, ID: "fresh", Make: maker}, judge: func(HeldNode) (NodeChange, error) { return NodeChange{}, own }, is: own},
		"a kind that Write writes":          {target: NodeTarget{Type: TypeIssue, ID: "CORE-1", Make: maker}, judge: answering(NodeChange{}), says: "Write writes every other"},
		"a field without its fact":          {target: held, judge: answering(NodeChange{Attributes: []byte(`{"task":"t"}`)}), says: "sets task and states no fact of it"},
		"a state without its fact":          {target: held, judge: answering(NodeChange{State: StateGone}), says: "sets state and states no fact of it"},
		"a state that no node has":          {target: held, judge: answering(NodeChange{State: "lost", Tuples: []Tuple{stepFact("held", "state", "lost")}}), is: ErrInvalidAttributeValue},
		"a field that its fact contradicts": {target: held, judge: answering(NodeChange{Attributes: []byte(`{"task":"t"}`), Tuples: []Tuple{stepFact("held", "task", "u")}}), says: `sets task to "t" and states the fact "u"`},
		"a field whose fact is withdrawn":   {target: held, judge: answering(NodeChange{Attributes: []byte(`{"task":"t"}`), Tuples: []Tuple{withdrawn}}), says: "sets task and states no fact of it"},
		"a state that its fact contradicts": {target: held, judge: answering(NodeChange{State: StateGone, Tuples: []Tuple{stepFact("held", "state", StateLive)}}), says: `sets state to "gone" and states the fact "live"`},
		"a fact that names an event":        {target: held, judge: answering(NodeChange{Tuples: []Tuple{caused}}), says: "names event 7"},
		"a new node without its maker":      {target: NodeTarget{Type: TypeStep, ID: "fresh", New: true}, judge: answering(NodeChange{}), says: "a new node needs what it is made with"},
		"a field that the type lacks":       {target: held, judge: answering(NodeChange{Attributes: []byte(`{"colour":"red"}`), Tuples: []Tuple{stepFact("held", "colour", "red")}}), says: "colour"},
		"a link of no declared kind":        {target: held, judge: answering(NodeChange{Tuples: []Tuple{{FromKind: KindStep, FromID: "held", ToKind: KindIssue, ToID: "CORE-1", At: recordTime, Who: recordMaker, Asserted: true}}}), says: "has no declared kind"},
		"a fact of another node":            {target: held, judge: answering(NodeChange{Tuples: []Tuple{stepFact("other", "task", "t")}}), says: "facts of its own node alone"},
		"a value of another kind of JSON":   {target: held, judge: answering(NodeChange{Attributes: []byte(`{"generation":"two"}`), Tuples: []Tuple{stepFact("held", "generation", "two")}}), says: "generation"},
	} {
		_, _, err := changeNode(t, database, refused.target, refused.judge)
		switch {
		case err == nil:
			t.Errorf("%s: the change was made", name)
		case refused.is != nil && !errors.Is(err, refused.is):
			t.Errorf("%s: %v, want %v", name, err, refused.is)
		case !strings.Contains(err.Error(), refused.says):
			t.Errorf("%s: %v does not say %q", name, err, refused.says)
		}
	}
	var nodes, facts int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes where kind = 'step'), (select count(*) from graph_tuples where from_kind = 'step')`).Scan(&nodes, &facts); err != nil || nodes != 1 || facts != 1 {
		t.Errorf("after the refusals the store holds %d steps and %d facts of steps (%v), want 1 and 1", nodes, facts, err)
	}

	if _, err := database.Pool.Exec(t.Context(), `update graph_nodes set state = 'gone' where kind = 'supertag' and id = 'step'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := changeNode(t, database, NodeTarget{Type: TypeStep, ID: "fresh", Make: maker}, answering(NodeChange{})); !errors.Is(err, ErrSupertagNotHeld) {
		t.Errorf("a step is made without the type step: %v", err)
	}
}

func TestTheSecondChangeOfANodeReadsWhatTheFirstWrote(t *testing.T) {
	t.Parallel()
	maker := &NewNode{At: recordTime, By: recordMaker}
	t.Run("a node that the first makes", func(t *testing.T) {
		t.Parallel()
		secondChangeReadsTheFirst(t, storetest.Open(t), NodeTarget{Type: TypeStep, ID: "s1", Make: maker})
	})
	t.Run("a node that stands", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		if _, _, err := changeNode(t, database, NodeTarget{Type: TypeStep, ID: "s1", Make: maker}, answering(NodeChange{})); err != nil {
			t.Fatal(err)
		}
		secondChangeReadsTheFirst(t, database, NodeTarget{Type: TypeStep, ID: "s1"})
	})
}

func secondChangeReadsTheFirst(t *testing.T, database *store.Store, target NodeTarget) {
	t.Helper()
	ctx := testwait.Context(t)
	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := ChangeNode(ctx, first, target, answering(NodeChange{Attributes: []byte(`{"issue":"CORE-1"}`), Tuples: []Tuple{stepFact("s1", "issue", "CORE-1")}})); err != nil {
		t.Fatal(err)
	}

	judged := make(chan HeldNode, 1)
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, _, err := ChangeNode(ctx, tx, target, func(held HeldNode) (NodeChange, error) {
				judged <- held
				return NodeChange{}, nil
			})
			return err
		})
	}()
	testwait.Until(t, "the second change to wait for the first", func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	if len(judged) > 0 {
		t.Error("the second change judges while the first is open")
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second change", done); err != nil {
		t.Fatal(err)
	}
	if held := <-judged; held.Made || string(held.Attributes) != `{"issue": "CORE-1"}` {
		t.Errorf("the second change reads %+v (%s), want the node that the first made", held, held.Attributes)
	}
}
