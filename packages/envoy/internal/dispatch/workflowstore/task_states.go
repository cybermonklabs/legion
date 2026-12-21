package workflowstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskStatesChannel wakes live issue views without asking the metrics feed
// to recompute facts based on plans and runs.
const TaskStatesChannel = "dispatch_workflow_task_states"

type TaskState string

func (s TaskState) Valid() bool {
	switch s {
	case "waiting", "running", "held", "passed", "done", "stopped", "left":
		return true
	}
	return false
}

type TaskStateEntry struct {
	ID    string    `json:"task_id" required:"true"`
	State TaskState `json:"state" required:"true" enum:"waiting,running,held,passed,done,stopped,left"`
}

type TaskStatesWrite struct {
	Generation int64            `json:"plan_generation" required:"true"`
	Seq        int64            `json:"seq" required:"true"`
	Tasks      []TaskStateEntry `json:"tasks" required:"true" nullable:"false"`
}

type TaskStatesAck struct {
	Generation int64 `json:"plan_generation"`
	Seq        int64 `json:"seq"`
	Superseded bool  `json:"superseded"`
}

var ErrTaskStatesInput = errors.New("invalid task state snapshot")

// PutTaskStates accepts a newer generation or sequence. Only a change to the
// generation or states advances the revision and wakes readers after commit.
func PutTaskStates(ctx context.Context, tx pgx.Tx, issue string, write TaskStatesWrite) (TaskStatesAck, error) {
	if write.Generation < 1 || write.Seq < 1 || write.Tasks == nil {
		return TaskStatesAck{}, fmt.Errorf("%w: plan_generation and seq must be positive and tasks must be an array", ErrTaskStatesInput)
	}
	states := make(map[string]TaskState, len(write.Tasks))
	for _, task := range write.Tasks {
		if !taskForm.MatchString(task.ID) || !task.State.Valid() {
			return TaskStatesAck{}, fmt.Errorf("%w: invalid task_id %q or state %q", ErrTaskStatesInput, task.ID, task.State)
		}
		if _, duplicate := states[task.ID]; duplicate {
			return TaskStatesAck{}, fmt.Errorf("%w: task_id %q is repeated", ErrTaskStatesInput, task.ID)
		}
		states[task.ID] = task.State
	}
	// ON CONFLICT locks the existing row even if its WHERE condition is false.
	// That lock makes the sequence-only advance safe after a skipped update.
	tag, err := tx.Exec(ctx, `insert into legion_task_states (issue_key, plan_generation, seq, states)
		values ($1, $2, $3, $4)
		on conflict (issue_key) do update set plan_generation = excluded.plan_generation, seq = excluded.seq,
			states = excluded.states, revision = legion_task_states.revision + 1
		where (legion_task_states.plan_generation, legion_task_states.seq) < (excluded.plan_generation, excluded.seq)
			and (legion_task_states.plan_generation, legion_task_states.states) is distinct from
				(excluded.plan_generation, excluded.states)`, issue, write.Generation, write.Seq, states)
	if err != nil {
		return TaskStatesAck{}, err
	}
	if tag.RowsAffected() != 0 {
		_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, TaskStatesChannel, issue)
		return TaskStatesAck{Generation: write.Generation, Seq: write.Seq}, err
	}
	tag, err = tx.Exec(ctx, `update legion_task_states set seq = $3
		where issue_key = $1 and plan_generation = $2 and seq < $3`, issue, write.Generation, write.Seq)
	if err != nil {
		return TaskStatesAck{}, err
	}
	if tag.RowsAffected() != 0 {
		return TaskStatesAck{Generation: write.Generation, Seq: write.Seq}, nil
	}
	var ack TaskStatesAck
	if err := tx.QueryRow(ctx, `select plan_generation, seq from legion_task_states where issue_key = $1`, issue).
		Scan(&ack.Generation, &ack.Seq); err != nil {
		return TaskStatesAck{}, err
	}
	ack.Superseded = ack.Generation != write.Generation || ack.Seq != write.Seq
	return ack, nil
}

// IssueTaskStates reads only the selected generation's states: a snapshot can
// arrive before its plan, and a late write must not decorate a different run.
func IssueTaskStates(ctx context.Context, q store.Queryer, issue string, generation int64) (map[string]TaskState, int64, error) {
	var states map[string]TaskState
	var revision int64
	err := q.QueryRow(ctx, `select states, revision from legion_task_states where issue_key = $1 and plan_generation = $2`,
		issue, generation).Scan(&states, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, nil
	}
	return states, revision, err
}

func IssueTaskStateRevision(ctx context.Context, q store.Queryer, issue string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `select coalesce((select revision from legion_task_states where issue_key = $1), 0)`, issue).Scan(&revision)
	return revision, err
}
