package api

// status_change_recovery.go is the recovery point of a keyed status change (status_change.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The members of a status change's recovery point (statusChangeRecovery), each named here once:
// every statement that writes the point or reads it names them by these constants, and each field
// of statusChangeRecovery has its member's constant as its json tag, which
// TestEachFieldOfAStatusChangesRecoveryPointIsTaggedWithItsMember holds.
const (
	// pointChanged is the entry of each step that wrote, which recoveryPointRead gathers from
	// request_key_steps.
	pointChanged = "changed"
	// pointEvents is the ids of the events the steps appended on the issue the call names.
	pointEvents = "events"
	// pointStepEvents holds cross-issue events on issues other than the named issue.
	pointStepEvents = "step_events"
	// pointPlan holds the order and sequences read by the original plan.
	pointPlan = "plan"
	// pointWithdrawn is the ids of the asks the named issue's own close withdrew.
	pointWithdrawn = "withdrawn"
	// pointMoved is what each step of an option changed, which the comment on the named issue
	// lists, and which recoveryPointRead gathers from request_key_steps.
	pointMoved = "moved"
	// pointFinished is the mark that every step of the call ran.
	pointFinished = "finished"
	// pointIssue is the answer's issue, written with the mark.
	pointIssue = "issue"
)

// statusChangeRecovery is the recovery point of a keyed status change (request_keys.go): what
// the steps that committed made, from which a repeat finishes the call. Each step that writes adds
// to it in its own transaction, right after its write phase, with a statement that builds the
// head's members in its SQL and adds its entry, and what a step of an option changed, as a row of
// request_key_steps (queueStatusChangeStep), and the call marks it finished, with the answer's
// issue, once its last step has run, in the transaction that writes the comment on the named issue
// (markStatusChangeFinished). Every reader reads it with the steps' entries under changed and
// their moves under moved (recoveryPointRead). Each field's json tag is the name of its member
// above, so every json.Unmarshal of the point (resumedStatusChange, refuseStatusChangeKey,
// replayRecovered) names each member as those statements do, and a member the point does not hold
// stays empty.
type statusChangeRecovery struct {
	// Changed is the entry of each step that wrote, in the order the steps committed, each with
	// its issue as its step's write answered it, which every answer from the point carries.
	Changed []statusChangeEntry `json:"changed"`
	// Events is the ids of every event the steps appended on the issue the call names, which the
	// fence of a resumed attempt counts as the call's own.
	Events []int64 `json:"events"`
	// StepEvents is the IDs of committed events on issues other than the step's own and the named issue.
	// A resumed attempt treats them as its own when it checks a fence.
	StepEvents []int64 `json:"step_events,omitempty"`
	// Plan is the original step order and sequences. Nil means the recovery point has no saved plan.
	Plan []statusChangePlanRead `json:"plan,omitempty"`
	// Withdrawn is the ids of the asks that the close of the issue the call names withdrew, which
	// that close's ask sweep takes.
	Withdrawn []string `json:"withdrawn"`
	// Moved is what each step of an option changed, in the order the steps committed, which the
	// comment on the issue the call names lists (statusChangeRun.namedComment).
	Moved []statusChangeMove `json:"moved"`
	// Finished is the mark that every step of the call ran.
	Finished bool `json:"finished"`
	// Issue is the answer's issue (statusChangeRun.namedIssue), written with the mark, which a
	// replay answers.
	Issue *model.Issue `json:"issue,omitempty"`
}

// holds reports whether the point holds the entry of key's step, which counts that step as made.
// A nil point holds none.
func (point *statusChangeRecovery) holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool { return entry.Key == key })
}

// closes reports whether the point holds the close of named, the issue the call names, by its own
// step: an entry of named at done, which a step writes only when it closes the issue, since the
// PATCH's gate refuses done on an issue already closed.
func (point *statusChangeRecovery) closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry statusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

// ownEventIDs is shared by every fence of the attempt. Only committed steps add to it.
func (point *statusChangeRecovery) ownEventIDs() map[int64]bool {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
		for _, id := range point.StepEvents {
			own[id] = true
		}
	}
	return own
}

// statusChangePlanRead is all a takeover needs to run one planned step. The request body
// supplies its target status, and writeIssue reads the current issue under lock as usual.
type statusChangePlanRead struct {
	// Key identifies the issue the step writes.
	Key string `json:"key"`
	// Option identifies the step's option, or is empty for the named issue.
	Option string `json:"option,omitempty"`
	// LastSeq is the issue's sequence as the original plan read it.
	LastSeq int `json:"last_seq"`
}

// hasPlan reports whether the original request saved a plan before writing its steps.
func (point *statusChangeRecovery) hasPlan() bool {
	return point != nil && point.Plan != nil
}

// encodeStatusChangePlan encodes the order, options, and sequence fences for takeover.
func encodeStatusChangePlan(steps []statusChangeStep) (json.RawMessage, error) {
	plan := make([]statusChangePlanRead, 0, len(steps))
	for _, step := range steps {
		plan = append(plan, statusChangePlanRead{Key: step.key, Option: step.option, LastSeq: step.lastSeq})
	}
	return json.Marshal(map[string][]statusChangePlanRead{pointPlan: plan})
}

// remainingSteps uses the original plan, rather than resetting its fences to the issues' new
// sequences. It rechecks which issues the caller can see. A visible issue no longer in the
// cascade is refused when its step comes up, instead of being written or silently skipped.
func (point *statusChangeRecovery) remainingSteps(
	ctx context.Context, tx pgx.Tx, read statusChangeRead, change statusChange, credential access.Credential, callerProject string,
) ([]statusChangeStep, error) {
	done := make(map[string]bool, len(point.Changed))
	for _, entry := range point.Changed {
		done[entry.Key] = true
	}
	walked := read.walked()
	inCascade := make(map[string]bool, len(walked))
	for _, key := range walked {
		inCascade[key] = true
	}
	var hidden func(string) bool
	var leftOut map[string]bool
	if callerProject != "" {
		for _, saved := range point.Plan {
			if !inCascade[saved.Key] && !done[saved.Key] {
				walked = append(walked, saved.Key)
			}
		}
		rows, err := readIssueWriteRows(ctx, tx, walked)
		if err != nil {
			return nil, err
		}
		hidden = func(key string) bool {
			row := rows[key]
			return !access.CredentialCovers(credential, row.project, row.private)
		}
		leftOut = read.leftOut(hidden)
	}
	steps := make([]statusChangeStep, 0, len(point.Plan))
	for _, saved := range point.Plan {
		if done[saved.Key] || leftOut[saved.Key] || (hidden != nil && hidden(saved.Key)) {
			continue
		}
		step := makeStatusChangeStep(saved.Key, saved.Option, "", nil, &change.status)
		step.lastSeq = saved.LastSeq
		step.disconnected = !inCascade[saved.Key]
		steps = append(steps, step)
	}
	return steps, nil
}

// otherStatusChangeEventIDs records only events that can affect a later fence. Each issue
// has one step, and the named issue's events have their own existing recovery member.
func otherStatusChangeEventIDs(named, key string, appended []*model.Event) []int64 {
	var ids []int64
	for _, event := range appended {
		if event.IssueKey != nil && *event.IssueKey != named && *event.IssueKey != key {
			ids = append(ids, event.ID)
		}
	}
	return ids
}

// resumedStatusChange is the recovery point that an earlier attempt of the keyed request ctx
// carries left, when this attempt took that request's key over (claimRequestKey), with the steps'
// entries (recoveryPointRead): the call this attempt finishes. It is nil for every other request:
// one with no key, a first attempt, and an attempt that took over a key with no point, which runs
// the call as a first attempt does.
func (s *server) resumedStatusChange(ctx context.Context) (*statusChangeRecovery, error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || claim.attempt == 1 {
		return nil, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	var recovery json.RawMessage
	err = pool.QueryRow(ctx, `
		select `+recoveryPointRead+` from request_keys where login = $1 and idempotency_key = $2 and attempt = $3
	`, claim.login, claim.key, claim.attempt).Scan(&recovery)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	if recovery == nil {
		return nil, nil
	}
	var point statusChangeRecovery
	if err := json.Unmarshal(recovery, &point); err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	return &point, nil
}

// markStatusChangeFinished writes in tx, the transaction that finishes the call
// (statusChangeRun.finish), into the recovery point of the keyed status change ctx carries the mark
// that every step of the call ran, with issue, the answer's issue, once the last step has run and
// before the call answers. A repeat that finds the mark is answered from the point, with that
// issue, and never takes the key over. Where tx writes the mark alone, its only write is to
// request_keys, which the commit step does not count (markRequestKeyCommitted); where it writes
// the comment on the named issue too, that step marks the key committed with it. The statement is
// scoped to the request's own claim, so an attempt whose key another attempt took over is refused
// (errRequestKeyTakenOver), and tx then rolls back with the comment. A request with no key marks
// nothing.
func markStatusChangeFinished(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		update request_keys set recovery = recovery || jsonb_build_object('`+pointFinished+`', true, '`+pointIssue+`', $4::jsonb)
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
	`, claim.login, claim.key, claim.attempt, encoded)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

// queueStatusChangeStep queues on b, the batch that runs right after the write phase of one step
// of a keyed status change (docs.Ledger.AfterWrites), the statement that writes the step into the
// call's recovery point, under the request key's claim the step carries (step.claim). It adds to
// the head the key holds, which is the call's point so far, since only the attempt that holds the
// key writes it: the ids of the events on the issue the call names (step.named) after
// namedLastSeq, its last_seq as the step read it under that issue's owner lock, when the step holds
// that lock (holdsNamed), and withdrawn, the ids of the asks that the named issue's own close
// withdrew. It adds a row of request_key_steps that holds entry, the step's entry with its issue as
// the step's write answered it, and moved, what a step of an option changed (null for the named
// issue's own step), so no step rewrites the moves of the steps before it. The event ids exist, and
// the issue's last_seq and a close's closed_at are known, only once the batch has run, so the
// statement derives the ids in its own SQL, after the step's last event insert, and its callback
// reads them into events, the step's own events on the named issue (issueWriteResult.namedEvents).
// The statement is scoped to the request's own claim, so a step whose key another attempt took over
// rolls back (errRequestKeyTakenOver).
func queueStatusChangeStep(
	b *store.WriteBatch, step *issueWriteCallStep, entry statusChangeEntry, moved *statusChangeMove, namedLastSeq int,
	holdsNamed bool, withdrawn []string, otherEvents []int64, events *[]int64,
) error {
	encoded, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	var encodedMove any
	if moved != nil {
		if encodedMove, err = json.Marshal(*moved); err != nil {
			return err
		}
	}
	claim := step.claim
	b.Queue("write the recovery point of a status change", `
		with named as (
			select coalesce(array_agg(id order by id), '{}') as ids from events
			where $4 and issue_key = $5 and seq > $6
		), head as (
			update request_keys set recovery = coalesce(recovery, '{}') || jsonb_build_object(
				'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids),
				'`+pointStepEvents+`', coalesce(recovery -> '`+pointStepEvents+`', '[]') || coalesce(to_jsonb($10::bigint[]), '[]'),
				'`+pointWithdrawn+`', coalesce(recovery -> '`+pointWithdrawn+`', '[]') || coalesce(to_jsonb($8::text[]), '[]'))
				|| coalesce($11::jsonb, '{}')
			from named
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
			returning named.ids
		), step as (
			insert into request_key_steps (login, idempotency_key, entry, moved) select $1, $2, $7::jsonb, $9::jsonb from head
		)
		select ids from head
	`, claim.login, claim.key, claim.attempt, holdsNamed, step.named, namedLastSeq, encoded, withdrawn, encodedMove, otherEvents, step.savedPlan,
	).QueryRow(func(row pgx.Row) error {
		err := row.Scan(events)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRequestKeyTakenOver
		}
		return err
	})
	return nil
}

// replayStatusChange answers a repeat of a keyed status change from its recovery point: a call
// whose point carries the mark, or one that answered a success beside its point. It answers the
// 200 of the call with what the point stores, the entries as their steps answered them and the
// answer's issue the mark was written with, and reads nothing. No step and no fence runs again, so
// a later write of an issue the call changed, its close's ask sweep among them, changes no answer
// of a call that finished. A point with no answer's issue is a fault of the server's own, since
// every finished point this build writes holds one, and is answered 500.
func (s *server) replayStatusChange(w http.ResponseWriter, r *http.Request, point statusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.writeStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	WriteJSON(w, http.StatusOK, statusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
