package asks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	StateOpen     = "open"
	StateAnswered = "answered"
	StateResolved = "resolved"
)

var States = []string{StateOpen, StateAnswered, StateResolved}

var ErrStateMoved = errors.New("the ask is no longer in the state this write answers from")

type Change struct {
	State          string
	Answer         *model.AskAnswer
	KeepAnswer     bool
	Resolution     *model.AskResolution
	KeepResolution bool
	From           string
	Who            model.Actor
	At             time.Time
	Event          int64
	Held           *graphstore.Uncaused
}

func Answered(answer model.AskAnswer) Change {
	return Change{State: StateAnswered, Answer: &answer, KeepResolution: true}
}

func Resolved(resolution model.AskResolution) Change {
	return Change{State: StateResolved, Resolution: &resolution, KeepAnswer: true}
}

func Reopened() Change {
	return Change{State: StateOpen}
}

func Restored(state string, answer *model.AskAnswer) Change {
	return Change{State: state, Answer: answer}
}

func Recorded(state string, answer *model.AskAnswer, resolution *model.AskResolution) Change {
	return Change{State: state, Answer: answer, Resolution: resolution}
}

func Settle(ctx context.Context, tx pgx.Tx, askID string, change Change) (model.Ask, error) {
	held, err := readHeldAnswer(ctx, tx, askID, true)
	if err != nil {
		return model.Ask{}, err
	}
	if change.From != "" && held.state != change.From {
		return model.Ask{}, fmt.Errorf("settle ask %s from %s: it is %s: %w", askID, change.From, held.state, ErrStateMoved)
	}
	settled, err := planSettle(askID, change, held)
	if err != nil {
		return model.Ask{}, err
	}
	if err := store.RunWrite(ctx, tx, settled.Queue); err != nil {
		return model.Ask{}, err
	}
	return settled.Ask, nil
}

type Settled struct {
	Ask        model.Ask
	Held       graphstore.Uncaused
	askID      string
	change     Change
	answer     any
	resolution any
	leaves     heldAnswer
}

func PlanSettle(ctx context.Context, q store.Queryer, askID string, change Change) (Settled, error) {
	held, err := readHeldAnswer(ctx, q, askID, false)
	if err != nil {
		return Settled{}, err
	}
	return planSettle(askID, change, held)
}

func PlanSettleAfter(earlier Settled, change Change) (Settled, error) {
	return planSettle(earlier.askID, change, earlier.leaves)
}

type HeldAnswerRead struct {
	askID string
	held  heldAnswer
}

func QueueHeldAnswer(b *pgx.Batch, askID string) *HeldAnswerRead {
	read := &HeldAnswerRead{askID: askID}
	b.Queue(heldAnswerStatement(false), heldAnswerArguments(askID)...).QueryRow(func(row pgx.Row) error {
		var err error
		read.held, err = scanHeldAnswer(row, askID)
		return err
	})
	return read
}

func (r *HeldAnswerRead) PlanSettle(change Change) (Settled, error) {
	return planSettle(r.askID, change, r.held)
}

func planSettle(askID string, change Change, held heldAnswer) (Settled, error) {
	settled := Settled{
		Ask:    model.Ask{ID: askID, State: change.State, Answer: change.Answer, Resolution: change.Resolution},
		askID:  askID,
		change: change,
	}
	if change.KeepAnswer {
		settled.Ask.Answer = held.answer
	}
	if change.KeepResolution {
		settled.Ask.Resolution = held.resolution
	}
	var tuples []graphstore.Tuple
	if held.marked {
		var nodes []graphstore.Node
		var err error
		if nodes, tuples, err = answerFacts(askID, change, held); err != nil {
			return Settled{}, err
		}
		for index := range tuples {
			tuples[index].Changes = true
		}
		settled.Held = graphstore.PlanUncaused(nodes, tuples)
	}
	settled.leaves = leftBy(held, settled.Ask, tuples)
	if change.Held != nil {
		*change.Held = settled.Held
	}
	var err error
	if settled.answer, err = encodeAnswer(change.Answer); err != nil {
		return Settled{}, err
	}
	if change.Resolution != nil {
		encoded, err := json.Marshal(change.Resolution)
		if err != nil {
			return Settled{}, fmt.Errorf("encode the resolution of ask %s: %w", askID, err)
		}
		settled.resolution = encoded
	}
	return settled, nil
}

func leftBy(held heldAnswer, ask model.Ask, tuples []graphstore.Tuple) heldAnswer {
	left := heldAnswer{
		marked: held.marked, state: ask.State, answer: ask.Answer, resolution: ask.Resolution,
		values:    make(map[string]string, len(held.values)),
		relations: make(map[string][]string, len(held.relations)),
	}
	maps.Copy(left.values, held.values)
	for kind, ends := range held.relations {
		left.relations[kind] = slices.Clone(ends)
	}
	for _, tuple := range tuples {
		if tuple.ToKind == graphstore.KindValue {
			if tuple.Asserted {
				left.values[tuple.Kind] = tuple.ToID
			} else {
				delete(left.values, tuple.Kind)
			}
			continue
		}
		ends := slices.DeleteFunc(left.relations[tuple.Kind], func(end string) bool { return end == tuple.ToID })
		if tuple.Asserted {
			ends = append(ends, tuple.ToID)
		}
		left.relations[tuple.Kind] = ends
	}
	return left
}

func (s Settled) Queue(b *store.WriteBatch) error {
	graphstore.QueueNodes(b, s.Held)
	if s.change.Held == nil {
		graphstore.QueueCaused(b, s.Held, s.change.Event)
	}
	b.Queue("write the answer state of ask "+s.askID, `
		update asks
		set state = $2,
		    answer = case when $3 then answer else $4::jsonb end,
		    resolution = case when $5 then resolution else $6::jsonb end
		where id = $1::uuid and ($7::text = '' or state = $7::text)
	`, s.askID, s.change.State, s.change.KeepAnswer, s.answer, s.change.KeepResolution, s.resolution, s.change.From).Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() == 1 {
			return nil
		}
		if s.change.From != "" {
			return fmt.Errorf("settle ask %s from %s: %w", s.askID, s.change.From, ErrStateMoved)
		}
		return fmt.Errorf("settle ask %s: no such ask", s.askID)
	})
	return nil
}

func encodeAnswer(answer *model.AskAnswer) (any, error) {
	if answer == nil {
		return nil, nil
	}
	stored := *answer
	if stored.Selected == nil {
		stored.Selected = []string{}
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		return nil, fmt.Errorf("encode an ask's answer: %w", err)
	}
	return encoded, nil
}

type heldAnswer struct {
	marked     bool
	state      string
	answer     *model.AskAnswer
	resolution *model.AskResolution
	values     map[string]string
	relations  map[string][]string
}

func readHeldAnswer(ctx context.Context, q store.Queryer, askID string, lock bool) (heldAnswer, error) {
	return scanHeldAnswer(q.QueryRow(ctx, heldAnswerStatement(lock), heldAnswerArguments(askID)...), askID)
}

func heldAnswerStatement(lock bool) string {
	locking := ""
	if lock {
		locking = "for no key update of k"
	}
	return `
		select k.node_kind is not null, k.state, k.answer, k.resolution,
		       coalesce((select jsonb_object_agg(v.kind, v.to_id) from (
		           select distinct on (t.kind) t.kind, t.to_id, t.asserted
		           from graph_tuples t
		           where t.from_kind = $2 and t.from_id = $1::uuid::text and t.to_kind = $3 and t.kind = any($4)
		           order by t.kind, t.seq desc) v
		         where v.asserted), '{}'),
		       coalesce((select jsonb_agg(jsonb_build_array(r.kind, r.to_id)) from (
		           ` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_id, t.asserted`,
		`t.from_kind = $2 and t.from_id = $1::uuid::text and t.to_kind <> $3 and t.kind = any($5)`) + `) r
		         where r.asserted), '[]')
		from asks k
		where k.id = $1::uuid
		` + locking + `
	`
}

func heldAnswerArguments(askID string) []any {
	return []any{askID, graphstore.KindAsk, graphstore.KindValue, answerValueKinds[:], answerRelationKinds[:]}
}

func scanHeldAnswer(row pgx.Row, askID string) (heldAnswer, error) {
	held := heldAnswer{values: map[string]string{}, relations: map[string][]string{}}
	var values, relations, storedAnswer, storedResolution []byte
	err := row.Scan(&held.marked, &held.state, &storedAnswer, &storedResolution, &values, &relations)
	if errors.Is(err, pgx.ErrNoRows) {
		return heldAnswer{}, fmt.Errorf("settle ask %s: no such ask", askID)
	}
	if err != nil {
		return heldAnswer{}, fmt.Errorf("read what ask %s holds of its answer: %w", askID, err)
	}
	if len(storedAnswer) > 0 {
		held.answer = &model.AskAnswer{}
		if err := json.Unmarshal(storedAnswer, held.answer); err != nil {
			return heldAnswer{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
	}
	if len(storedResolution) > 0 {
		held.resolution = &model.AskResolution{}
		if err := json.Unmarshal(storedResolution, held.resolution); err != nil {
			return heldAnswer{}, fmt.Errorf("decode the resolution of ask %s: %w", askID, err)
		}
	}
	if err := json.Unmarshal(values, &held.values); err != nil {
		return heldAnswer{}, fmt.Errorf("read the answer values of ask %s: %w", askID, err)
	}
	var pairs [][2]string
	if err := json.Unmarshal(relations, &pairs); err != nil {
		return heldAnswer{}, fmt.Errorf("read the answer relations of ask %s: %w", askID, err)
	}
	for _, pair := range pairs {
		held.relations[pair[0]] = append(held.relations[pair[0]], pair[1])
	}
	return held, nil
}

var (
	answerValueKinds = [...]string{
		graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected,
		graphstore.TupleAnsweredAt, graphstore.TupleResolution,
	}
	answerRelationKinds = [...]string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy}
)

func AnswerFacts(askID, state string, answer *model.AskAnswer, resolution *model.AskResolution, who model.Actor, at time.Time, event int64) ([]graphstore.Node, []graphstore.Tuple, error) {
	change := Recorded(state, answer, resolution)
	change.Who, change.At, change.Event = who, at, event
	return answerFacts(askID, change, heldAnswer{})
}

func answerFacts(askID string, change Change, held heldAnswer) ([]graphstore.Node, []graphstore.Tuple, error) {
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	tuple := func(kind, toKind, toID string, asserted bool) {
		tuples = append(tuples, graphstore.Tuple{
			FromKind: graphstore.KindAsk, FromID: askID, Kind: kind,
			ToKind: toKind, ToID: toID,
			At: change.At, Who: change.Who, SourceEvent: change.Event, Asserted: asserted,
		})
	}
	value := func(kind, to string) { tuple(kind, graphstore.KindValue, to, true) }
	retract := func(kind string) {
		if current, holds := held.values[kind]; holds {
			tuple(kind, graphstore.KindValue, current, false)
		}
	}
	relate := func(kind, login string) {
		for _, current := range held.relations[kind] {
			if current != login {
				tuple(kind, graphstore.KindPerson, current, false)
			}
		}
		if login != "" {
			tuple(kind, graphstore.KindPerson, login, true)
		}
	}
	value(graphstore.TupleAnswerState, change.State)
	if !change.KeepAnswer {
		if answer := change.Answer; answer != nil {
			if answer.Text != nil {
				value(graphstore.TupleAnswer, *answer.Text)
			} else {
				retract(graphstore.TupleAnswer)
			}
			value(graphstore.TupleSelected, SelectedValue(answer.Selected))
			value(graphstore.TupleAnsweredAt, AnsweredAtValue(answer.At))
			login := AnswererOf(*answer)
			if login != "" {
				nodes = append(nodes, graphstore.PersonNode(login, change.Who, change.At, change.Event))
			}
			relate(graphstore.TupleAnsweredBy, login)
			relate(graphstore.TupleDecidedBy, login)
		} else {
			retract(graphstore.TupleAnswer)
			retract(graphstore.TupleSelected)
			retract(graphstore.TupleAnsweredAt)
			relate(graphstore.TupleAnsweredBy, "")
			relate(graphstore.TupleDecidedBy, "")
		}
	}
	if !change.KeepResolution {
		if change.Resolution != nil {
			resolution, err := ResolutionValue(*change.Resolution)
			if err != nil {
				return nil, nil, err
			}
			value(graphstore.TupleResolution, resolution)
		} else {
			retract(graphstore.TupleResolution)
		}
	}
	return nodes, tuples, nil
}

func SelectedValue(selected []string) string {
	if selected == nil {
		selected = []string{}
	}
	encoded, _ := json.Marshal(selected)
	return string(encoded)
}

func AnsweredAtValue(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

func ResolutionValue(resolution model.AskResolution) (string, error) {
	encoded, err := json.Marshal(resolution)
	if err != nil {
		return "", fmt.Errorf("encode an ask's resolution: %w", err)
	}
	return string(encoded), nil
}

func AnswererOf(answer model.AskAnswer) string {
	login := model.CanonicalLogin(answer.User)
	if !graphstore.AddressFits(login) {
		return ""
	}
	return login
}

func AnswerKinds() []string {
	kinds := append(slices.Clone(answerValueKinds[:]), answerRelationKinds[:]...)
	slices.Sort(kinds)
	return kinds
}

func NodeAnswerTuples(id string) string {
	return NodeAnswerTuplesIn(`graph_tuples`, id)
}

// NodeAnswerTuplesIn reads the current answer facts of the ask node that the SQL expression id
// names. The read takes id as a subquery's value: under row security PostgreSQL 18.7 keeps a
// comparison off the index while a cast of an outer column, which is not leakproof, stands in it.
func NodeAnswerTuplesIn(table, id string) string {
	return graphstore.CurrentTupleReadIn(table,
		`t.kind, t.to_kind, case when t.to_kind = '`+graphstore.KindValue+`' then '' else t.to_id end`,
		`t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = `+probeKey(id)+` and t.kind in (`+answerKindsList+`)`)
}

func probeKey(id string) string {
	return `(select ` + id + ` offset 0)`
}

var answerKindsList = `'` + strings.Join(AnswerKinds(), `', '`) + `'`

type NodeAnswer struct {
	Named      bool
	State      string
	Answer     *string
	Selected   []string
	AnsweredAt *time.Time
	AnsweredBy string
	Resolution *model.AskResolution
}

func (n *NodeAnswer) Read(kind, value string) error {
	switch kind {
	case graphstore.TupleAnswerState:
		if !slices.Contains(States, value) {
			return fmt.Errorf("%w: answer_state holds %q, which is none of open, answered and resolved", ErrNodeAnswerUnreadable, value)
		}
		n.State = value
	case graphstore.TupleAnswer:
		n.Answer = &value
	case graphstore.TupleSelected:
		selected := []string{}
		if err := json.Unmarshal([]byte(value), &selected); err != nil {
			return fmt.Errorf("%w: selected holds %q, which is no list of labels: %w", ErrNodeAnswerUnreadable, value, err)
		}
		n.Selected = selected
	case graphstore.TupleAnsweredAt:
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return fmt.Errorf("%w: answered_at holds %q, which is no time: %w", ErrNodeAnswerUnreadable, value, err)
		}
		n.AnsweredAt = &at
	case graphstore.TupleAnsweredBy:
		n.AnsweredBy = value
	case graphstore.TupleResolution:
		var resolution model.AskResolution
		if err := json.Unmarshal([]byte(value), &resolution); err != nil {
			return fmt.Errorf("%w: resolution holds %q, which is no resolution: %w", ErrNodeAnswerUnreadable, value, err)
		}
		n.Resolution = &resolution
	}
	return nil
}

func (n NodeAnswer) ApplyTo(ask *model.Ask) {
	if !n.Named {
		return
	}
	row := ask.Answer
	ask.State, ask.Answer, ask.Resolution = StateOpen, nil, nil
	if n.State != "" {
		ask.State = n.State
	}
	switch ask.State {
	case StateAnswered:
		answer := &model.AskAnswer{Selected: append([]string{}, n.Selected...), Text: n.Answer, User: n.AnsweredBy}
		if n.AnsweredAt != nil {
			answer.At = *n.AnsweredAt
		}
		if row != nil && n.Gave(*row) {
			answer.Act = row.Act
		}
		ask.Answer = answer
	case StateResolved:
		ask.Resolution = n.Resolution
	}
}

func (n NodeAnswer) Gave(answer model.AskAnswer) bool {
	return n.AnsweredAt != nil && n.AnsweredAt.Equal(answer.At) && n.AnsweredBy == AnswererOf(answer)
}
