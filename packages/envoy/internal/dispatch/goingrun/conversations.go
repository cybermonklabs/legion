package goingrun

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ConversationTurns is the most runs one read of a conversation answers: its newest ones.
const ConversationTurns = 50

const lastSavedTurn = `max(greatest(c.created_at, c.finished_at))`

// Conversation is the owner's summary of one conversation that is still kept: the words and
// context of its first run, its newest run with that run's end offers and latest plan, how many
// runs it holds, when its last turn was saved, and until when it is kept, seven days after that.
type Conversation struct {
	ID        string
	Words     string
	Context   *Context
	At        time.Time
	KeptUntil time.Time
	Turns     int
	Latest    Run
	Offers    []string
	Plan      *PlanCount
}

// PlanCount is the latest plan of a run as a count of its changes, the waiting ones among them.
type PlanCount struct {
	Run     string `json:"run"`
	Plan    int    `json:"plan"`
	State   string `json:"state" enum:"waiting,approved,done,rejected"`
	Changes int    `json:"changes"`
	Waiting int    `json:"waiting"`
}

// WaitingPlansOf is a statement over $1, a person's canonical login, and $2, the seconds a
// conversation is kept (KeptSeconds). It answers each kept run of theirs that waits for them on its
// newest plan, in these columns: the run, its conversation, the person's words, the page they asked
// on, the plan's number and version, how many changes the plan holds, how many of them wait, how
// many issues they name, and when the plan was proposed.
const WaitingPlansOf = `
	select r.id::text as run_id, coalesce(r.conversation_id, r.id)::text as conversation, r.words, r.context,
	       p.plan, p.version,
	       (select count(*)::int from going_plan_rows n where n.run_id = p.run_id and n.plan = p.plan) as changes,
	       (select count(*)::int from going_plan_rows n where n.run_id = p.run_id and n.plan = p.plan and n.state = 'waiting') as waiting,
	       (select count(distinct n.shown->>'issue')::int from going_plan_rows n where n.run_id = p.run_id and n.plan = p.plan) as issues,
	       coalesce((select max(e.created_at) from going_run_events e
	         where e.run_id = r.id and e.name = '` + framePlan + `' and (e.data->>'plan')::int = p.plan), r.created_at) as at
	from going_runs r
	cross join lateral (
		select n.run_id, n.plan, n.version from going_plans n where n.run_id = r.id order by n.plan desc limit 1
	) p
	where r.author_login = $1 and r.state = 'waiting'
	  and ` + keptRun + `$2)`

// KeptSeconds is how long a conversation is kept after its last saved turn, in seconds.
func KeptSeconds() float64 { return kept.Seconds() }

// Turn is one run of a conversation with what it saved: its context, the notes of its steps and
// the frames it sent its person.
type Turn struct {
	Run
	Context *Context
	Steps   []TurnStep
	Frames  []Frame
}

// TurnStep is the person-facing record of one step of a run, without the step's body.
type TurnStep struct {
	Number int       `json:"step"`
	Kind   string    `json:"kind"`
	Note   string    `json:"note"`
	At     time.Time `json:"at"`
}

const conversationColumns = runColumns + `, m.id::text, f.words, f.context, m.at, m.turns,
	coalesce((select e.data->'offers' from going_run_events e where e.run_id = r.id and e.name = '` + frameEnd + `'
	  order by e.sequence desc limit 1), '[]'::jsonb),
	(select jsonb_build_object('run', p.run_id::text, 'plan', p.plan, 'state', p.state,
	   'changes', (select count(*) from going_plan_rows n where n.run_id = p.run_id and n.plan = p.plan),
	   'waiting', (select count(*) from going_plan_rows n where n.run_id = p.run_id and n.plan = p.plan and n.state = 'waiting'))
	 from going_plans p where p.run_id = r.id order by p.plan desc limit 1)`

const conversationsOf = `
	select coalesce(c.conversation_id, c.id) as id, count(*)::int as turns, ` + lastSavedTurn + ` as at
	from going_runs c
	where c.author_login = $1 and c.state is not null
	group by 1
	having ` + lastSavedTurn + ` > now() - make_interval(secs => $2)`

func conversationNewest(login string) string {
	return `
	join going_runs f on f.id = m.id
	cross join lateral (
		select n.id from going_runs n where coalesce(n.conversation_id, n.id) = m.id and n.author_login = ` + login + `
		order by n.created_at desc, n.id desc limit 1
	) newest
	join going_runs r on r.id = newest.id`
}

// ConversationsOf answers the person's kept conversations, the one whose last turn was saved
// most recently first, at most limit of them after offset, with how many they hold in all.
func ConversationsOf(ctx context.Context, q store.Queryer, login string, limit, offset int) ([]Conversation, int, error) {
	var total int
	if err := q.QueryRow(ctx, `select count(*) from (`+conversationsOf+`) m`, login, kept.Seconds()).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count the person's conversations: %w", err)
	}
	rows, err := q.Query(ctx, `
		with m as (`+conversationsOf+`)
		select `+conversationColumns+`
		from m `+conversationNewest("$1")+`
		order by m.at desc, m.id desc
		limit $3 offset $4
	`, login, kept.Seconds(), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("read the person's conversations: %w", err)
	}
	conversations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Conversation, error) {
		return scanConversation(row)
	})
	return conversations, total, err
}

// ConversationOf answers the person's kept conversation id, the ID of its first run, with its
// newest runs (at most ConversationTurns of them), the oldest first. Another person's, a removed
// and a missing conversation, and the ID of a later run, all return pgx.ErrNoRows.
func ConversationOf(ctx context.Context, q store.Queryer, id, login string) (Conversation, []Turn, error) {
	conversation, err := scanConversation(q.QueryRow(ctx, `
		with m as (
			select r.id, (select count(*)::int from going_runs c where coalesce(c.conversation_id, c.id) = r.id and c.author_login = $2) as turns,
			  (select `+lastSavedTurn+` from going_runs c where coalesce(c.conversation_id, c.id) = r.id) as at
			from going_runs r where `+visibleRun+` and coalesce(r.conversation_id, r.id) = r.id
		)
		select `+conversationColumns+`
		from m `+conversationNewest("$2")+`
	`, id, login, kept.Seconds()))
	if err != nil {
		return Conversation{}, nil, err
	}
	rows, err := q.Query(ctx, `
		select * from (
			select `+runColumns+`, r.context
			from going_runs r where coalesce(r.conversation_id, r.id) = $1::uuid and r.author_login = $2 and r.state is not null
			order by r.created_at desc, r.id desc limit $3
		) r order by r.created_at, r.id
	`, id, login, ConversationTurns)
	if err != nil {
		return Conversation{}, nil, fmt.Errorf("read the turns of conversation %s: %w", id, err)
	}
	turns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Turn, error) {
		var turn Turn
		var chip []byte
		run, err := scanRun(row, &chip)
		if err != nil {
			return Turn{}, err
		}
		turn.Run, turn.Steps, turn.Frames = run, []TurnStep{}, []Frame{}
		turn.Context, err = DecodeContext(chip)
		return turn, err
	})
	if err != nil {
		return Conversation{}, nil, fmt.Errorf("read the turns of conversation %s: %w", id, err)
	}
	ids := make([]string, len(turns))
	at := make(map[string]int, len(turns))
	for index, turn := range turns {
		ids[index], at[turn.ID] = turn.ID, index
	}
	rows, err = q.Query(ctx, `
		select run_id::text, step, kind, note, created_at from going_run_steps
		where run_id = any($1::uuid[]) order by run_id, step
	`, ids)
	if err != nil {
		return Conversation{}, nil, fmt.Errorf("read the steps of conversation %s: %w", id, err)
	}
	var run string
	var step TurnStep
	if _, err := pgx.ForEachRow(rows, []any{&run, &step.Number, &step.Kind, &step.Note, &step.At}, func() error {
		turns[at[run]].Steps = append(turns[at[run]].Steps, step)
		return nil
	}); err != nil {
		return Conversation{}, nil, fmt.Errorf("read the steps of conversation %s: %w", id, err)
	}
	rows, err = q.Query(ctx, `
		select run_id::text, sequence, name, data from going_run_events
		where run_id = any($1::uuid[]) order by run_id, sequence
	`, ids)
	if err != nil {
		return Conversation{}, nil, fmt.Errorf("read the frames of conversation %s: %w", id, err)
	}
	var frame Frame
	if _, err := pgx.ForEachRow(rows, []any{&run, &frame.Sequence, &frame.Name, &frame.Data}, func() error {
		turns[at[run]].Frames = append(turns[at[run]].Frames, Frame{Sequence: frame.Sequence, Name: frame.Name, Data: frame.Data})
		return nil
	}); err != nil {
		return Conversation{}, nil, fmt.Errorf("read the frames of conversation %s: %w", id, err)
	}
	return conversation, turns, nil
}

func scanConversation(row pgx.Row) (Conversation, error) {
	var c Conversation
	var chip, offers, plan []byte
	run, err := scanRun(row, &c.ID, &c.Words, &chip, &c.At, &c.Turns, &offers, &plan)
	if err != nil {
		return Conversation{}, err
	}
	c.Latest, c.KeptUntil = run, c.At.Add(kept)
	if c.Context, err = DecodeContext(chip); err != nil {
		return Conversation{}, err
	}
	if err := json.Unmarshal(offers, &c.Offers); err != nil {
		return Conversation{}, fmt.Errorf("decode the offers of conversation %s: %w", c.ID, err)
	}
	if c.Offers == nil {
		c.Offers = []string{}
	}
	if plan != nil {
		c.Plan = &PlanCount{}
		if err := json.Unmarshal(plan, c.Plan); err != nil {
			return Conversation{}, fmt.Errorf("decode the plan of conversation %s: %w", c.ID, err)
		}
	}
	return c, nil
}

// DecodeContext reads a run's stored context, nil where the run has none.
func DecodeContext(chip []byte) (*Context, error) {
	if chip == nil {
		return nil, nil
	}
	var hints *Context
	if err := json.Unmarshal(chip, &hints); err != nil {
		return nil, fmt.Errorf("decode run context: %w", err)
	}
	return hints, nil
}
