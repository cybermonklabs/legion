package goingrun

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const frameEnd = "end"
const framePlan = "plan"
const frameRow = "row"

var workerFrames = []string{"reply", "text", "call", "block", "replace"}

var serverFrames = []string{framePlan, frameRow, frameEnd}

// WorkerFrame is true where name is one of the event names a worker may write.
func WorkerFrame(name string) bool {
	return slices.Contains(workerFrames, name)
}

// KnownFrame is true where name is one of the event names Dispatch keeps for a run.
func KnownFrame(name string) bool {
	return WorkerFrame(name) || slices.Contains(serverFrames, name)
}

// Frame is an event and its stored sequence. Writers supply Name and Data; the store assigns Sequence.
type Frame struct {
	Sequence int64
	Name     string
	Data     []byte
}

// WordsThroughout says whether the frame holds nothing but what Dispatch said, as a reply or the label of
// a read does. A plan, row or end frame holds numbers and states beside its words.
func (f Frame) WordsThroughout() bool {
	return f.Name != framePlan && f.Name != frameRow && f.Name != frameEnd
}

// Withheld is what is left of the frame for a reader who may not see something that its words name. A
// plan, row or end frame keeps its numbers and states and loses its reason. Of a frame that is words
// throughout nothing is left, and ok is false.
func (f Frame) Withheld() (left Frame, ok bool, err error) {
	if f.WordsThroughout() {
		return Frame{}, false, nil
	}
	var held map[string]json.RawMessage
	if err := json.Unmarshal(f.Data, &held); err != nil {
		return Frame{}, false, fmt.Errorf("read %s frame %d: %w", f.Name, f.Sequence, err)
	}
	delete(held, "reason")
	if f.Data, err = json.Marshal(held); err != nil {
		return Frame{}, false, fmt.Errorf("encode %s frame %d: %w", f.Name, f.Sequence, err)
	}
	return f, true, nil
}

// Frames reads the run's state, up to FrameBatch frames after the cursor and whether its caller sees every row
// (access.SeesEveryRow), in one snapshot. A terminal state cannot be observed before the frames of the transaction that
// ended it.
func Frames(ctx context.Context, pool *store.Pool, id string, caller model.Actor, after int64) (string, []Frame, bool, error) {
	args, err := readBy(id, caller, after, FrameBatch)
	if err != nil {
		return "", nil, false, err
	}
	rows, err := pool.Query(ctx, `
		select r.state, `+access.ViewerFlag("seeing.viewer", "open")+` and not `+access.ViewerFlag("seeing.viewer", "private")+`,
			e.sequence, e.name, e.data
		from going_runs r
		cross join lateral (select `+access.ResolveArgumentSQL("$4")+` as viewer) seeing
		left join lateral (
			select sequence, name, data from going_run_events
			where run_id = r.id and sequence > $7 order by sequence limit $8
		) e on true
		where `+visibleRun+` order by e.sequence
	`, args...)
	if err != nil {
		return "", nil, false, err
	}
	defer rows.Close()
	var state string
	var everyRow bool
	var frames []Frame
	for rows.Next() {
		var sequence *int64
		var name *string
		var data []byte
		if err := rows.Scan(&state, &everyRow, &sequence, &name, &data); err != nil {
			return "", nil, false, err
		}
		if sequence != nil {
			frames = append(frames, Frame{Sequence: *sequence, Name: *name, Data: data})
		}
	}
	if err := rows.Err(); err != nil {
		return "", nil, false, err
	}
	if state == "" {
		return "", nil, false, pgx.ErrNoRows
	}
	return state, frames, everyRow, nil
}

func validateWorkerFrames(frames []Frame) error {
	for _, frame := range frames {
		if slices.Contains(serverFrames, frame.Name) && frame.Name != "plan" {
			return fmt.Errorf("worker frame %q is reserved for what the server stores", frame.Name)
		}
		if !WorkerFrame(frame.Name) || !json.Valid(frame.Data) {
			return fmt.Errorf("invalid worker frame %q: it must have a name Dispatch knows and JSON data", frame.Name)
		}
	}
	return nil
}

// appendFrames assigns sequences under the caller's run row lock and announces the commit.
func appendFrames(ctx context.Context, tx pgx.Tx, id string, frames []Frame) (int64, error) {
	var sequence int64
	if len(frames) == 0 {
		err := tx.QueryRow(ctx, `select coalesce(max(sequence), 0) from going_run_events where run_id = $1::uuid`, id).Scan(&sequence)
		return sequence, err
	}
	names, data := make([]string, 0, len(frames)), make([]string, 0, len(frames))
	for _, frame := range frames {
		names, data = append(names, frame.Name), append(data, string(frame.Data))
	}
	err := tx.QueryRow(ctx, `
		with appended as (
			insert into going_run_events (run_id, sequence, name, data, created_at)
			select $1::uuid, base.last + f.n, f.name, f.data::jsonb, statement_timestamp()
			from (select coalesce(max(sequence), 0) as last from going_run_events where run_id = $1::uuid) base,
			     unnest($2::text[], $3::text[]) with ordinality as f(name, data, n)
			returning sequence, name, data, created_at
		), first_text as (
			select min(created_at) as at from appended
			where name in ('reply', 'text') and jsonb_typeof(data->'text') = 'string' and data->>'text' <> ''
		), stamped as (
			update going_runs r set first_text_at = first_text.at from first_text
			where r.id = $1::uuid and r.first_text_at is null and first_text.at is not null
		)
		select max(sequence), pg_notify($4, $1::uuid::text) from appended
	`, id, names, data, EventsChannel).Scan(&sequence, nil)
	return sequence, err
}
