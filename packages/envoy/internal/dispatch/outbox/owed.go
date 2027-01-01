package outbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
)

const (
	owedReadBudget  = 2 * time.Second
	owedCountBudget = 12 * time.Second
	owedCountRest   = 5 * time.Second
	owedCursor      = "outbox_owed"
)

// A sample is dated at its read's start and served until the next read ends.
const _ = uint64(oldestUnsentStale - 2*owedCountBudget - owedCountRest - 1)

// Owed is the oldest thing the outbox still owes and where it still has to go: an unsent event, a
// pending delivery or a role's expired copy. EventID is 0 for a delivery that names no event, and
// Owner the issue, document or project the event is on, empty where there is none.
type Owed struct {
	EventID      int64
	Owner        string
	Since        time.Time
	ObservedAt   time.Time
	Destinations []OwedDestination
}

// OwedDestination is one destination still owed. Kind is the kind the outbox's metrics count it by.
// Key is the session's or the role's topic, or model.OwedTopicFamily for the owner's own topics, and
// is empty where Kind is metrics.Other, whose destination nothing can name.
type OwedDestination struct {
	Kind string
	Key  string
}

// OldestOwed reads the oldest thing the outbox owes a destination, nil where it owes none, by the
// rules that send it: no destination is taken from an earlier record. It reads through Store,
// UnsentReads, TaskPlanDependents, RoleClaims and Sessions of deps, and writes nothing. RoleSender or
// RolesAtService of deps says how the publisher sends to roles, and nothing is sent. It answers
// an error, and nothing beside it, where any of its reads failed or it ran out of time.
func OldestOwed(ctx context.Context, deps Deps) (*Owed, error) {
	at := time.Now()
	var oldest *Owed
	if err := readOwed(ctx, deps, owedReadBudget, func(ctx context.Context, reader *owedReader) error {
		var err error
		oldest, err = reader.oldest(ctx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the oldest thing the outbox owes: %w", err)
	}
	if oldest != nil {
		oldest.ObservedAt = at
	}
	return oldest, nil
}

type owedReader struct {
	deps     Deps
	tx       pgx.Tx
	holders  *holderReads
	counting bool
}

func readOwed(ctx context.Context, deps Deps, budget time.Duration, read func(context.Context, *owedReader) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	tx, err := cmp.Or(deps.UnsentReads, deps.Store.Pool).BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin the snapshot: %w", err)
	}
	defer func() {
		cleanup, stop := duty.LeaseCall()
		defer stop()
		err = errors.Join(err, tx.Rollback(cleanup), ctx.Err())
	}()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(budget)); err != nil {
		return fmt.Errorf("bound the snapshot's statements: %w", err)
	}
	return read(ctx, newOwedReader(deps, tx))
}

func newOwedReader(deps Deps, tx pgx.Tx) *owedReader {
	holders := newHolderReads(deps)
	if dependents := deps.TaskPlanDependents; dependents != nil {
		deps.TaskPlanDependents = memoizedPlanDependents(dependents)
	}
	deps.snapshot, deps.lanes, deps.roleHolder = tx, nil, holders.holder
	return &owedReader{deps: deps, tx: tx, holders: holders}
}

type owedEvent struct {
	event        *batchEvent
	destinations []OwedDestination
}

func withDestination(owed []OwedDestination, kind, key string) []OwedDestination {
	if to := (OwedDestination{Kind: kind, Key: key}); !slices.Contains(owed, to) {
		return append(owed, to)
	}
	return owed
}

func (e pendingEvent) ownerName() string {
	if e.record != nil {
		return e.record.key
	}
	return strings.TrimPrefix(e.owner, controllerFeedOwnerPrefix)
}

func (d destination) kind() string {
	if d.role != "" {
		return sendRoleForward
	}
	return plainSendKind(d.subject)
}

var oldestOwedRowSQL = `
	select coalesce(o.event_id, 0), o.id, coalesce(e.issue_key, e.artifact_id::text, e.project_key, ''), o.since
	from (
		(select d.event_id, d.id::text as id, d.created_at as since from delivery_intents d
		 where d.state = 'pending' and not ` + model.LaterReleaseIntentSQL("d") + ` order by d.created_at, d.id limit 1)
		union all
		(select event_id, '', received_at from outbox_role_copy_expiries
		 where settled_at is null order by received_at, event_id limit 1)
	) o
	left join events e on e.id = o.event_id
	order by o.since, o.id desc
	limit 1
`

var owedRowsOfSQL = `
	select '` + sendIntent + `' as kind, d.target, d.addressee from delivery_intents d
	where d.state = 'pending' and (d.event_id = $1 or d.id::text = $2) and not ` + model.LaterReleaseIntentSQL("d") + `
	union
	select '` + sendRoleKept + `', 'role:' || role, '' from outbox_role_copy_expiries
	where settled_at is null and event_id = $1
	order by 1, 2, 3
`

func (r *owedReader) oldest(ctx context.Context) (*Owed, error) {
	var oldest *Owed
	if err := r.each(ctx, batchSize, func(owed owedEvent) bool {
		if len(owed.destinations) == 0 {
			return true
		}
		oldest = &Owed{EventID: owed.event.event.ID, Owner: owed.event.ownerName(), Since: owed.event.event.CreatedAt, Destinations: owed.destinations}
		return false
	}); err != nil {
		return nil, err
	}
	var row Owed
	var intent string
	switch err := r.tx.QueryRow(ctx, oldestOwedRowSQL).Scan(&row.EventID, &intent, &row.Owner, &row.Since); {
	case errors.Is(err, pgx.ErrNoRows):
		return oldest, nil
	case err != nil:
		return nil, fmt.Errorf("read the oldest pending delivery or expired role copy: %w", err)
	}
	if oldest == nil || row.Since.Before(oldest.Since) {
		oldest = &row
	} else {
		intent = ""
	}
	rows, err := r.tx.Query(ctx, owedRowsOfSQL, oldest.EventID, intent)
	if err != nil {
		return nil, fmt.Errorf("read the pending deliveries and expired role copies of event %d: %w", oldest.EventID, err)
	}
	var kind string
	var to model.DeliveryIntent
	if _, err := pgx.ForEachRow(rows, []any{&kind, &to.Target, &to.Addressee}, func() error {
		oldest.Destinations = withDestination(oldest.Destinations, kind, intentKey(to, ""))
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the pending deliveries and expired role copies of event %d: %w", oldest.EventID, err)
	}
	return oldest, nil
}

func owedRowsBy(order string) string {
	return `(
		select id, created_at, true as due, next_attempt_at, array[id] as candidates, 1 as window_size
		from event_delivery_outstanding
		order by ` + order + `
	)`
}

var owedEventsSQL = eventRowsSQL(owedRowsBy("created_at, id"), "$1", protectionUnread) + `	order by r.created_at, r.id
`

const owedCountColumns = "*, payload #> '{}'::text[] as count_payload"

const owedCountPayload = `case when jsonb_typeof(e.count_payload) = 'object'
	and jsonb_typeof(e.count_payload -> 'body') = 'string' then e.count_payload - 'body' else e.count_payload end`

const owedCountRecordKey = `case when e.issue_key is null and e.artifact_id is null and e.project_key is null
	then e.count_payload ->> 'issue' end`

var owedCountSQL = eventRowsWithPayloadSQL(owedRowsBy("id"), "$1", owedCountColumns, owedCountPayload, owedCountRecordKey, protectionUnread) + `	order by r.id
`

func (r *owedReader) open(ctx context.Context) error {
	query := owedEventsSQL
	if r.counting {
		if _, err := r.tx.Exec(ctx, "set local cursor_tuple_fraction = 1"); err != nil {
			return err
		}
		query = owedCountSQL
	}
	_, err := r.tx.Exec(ctx, "declare "+owedCursor+" no scroll cursor for "+query, model.RecordEventTypes)
	return err
}

func (r *owedReader) each(ctx context.Context, page int, yield func(owedEvent) bool) error {
	if err := r.open(ctx); err != nil {
		return fmt.Errorf("open the read of the unsent events: %w", err)
	}
	for {
		events, err := r.fetch(ctx, page)
		if err != nil {
			return fmt.Errorf("read the unsent events: %w", err)
		}
		owed, err := r.resolve(ctx, events)
		if err != nil {
			return err
		}
		for _, one := range owed {
			if !yield(one) {
				return nil
			}
		}
		if len(events) < page {
			return nil
		}
	}
}

func (r *owedReader) fetch(ctx context.Context, page int) ([]*batchEvent, error) {
	rows, err := r.tx.Query(ctx, fmt.Sprintf("fetch forward %d from %s", page, owedCursor), pgx.QueryExecModeExec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]*batchEvent, 0, page)
	for rows.Next() {
		item, scanned := scanEvent(rows)
		if !scanned {
			return nil, fmt.Errorf("event %d: %w", item.event.ID, item.failure)
		}
		events = append(events, newBatchEvent(item, r.deps.SessionCopyForm))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if r.counting {
		if err := r.restoreCountPayloads(ctx, events); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (r *owedReader) restoreCountPayloads(ctx context.Context, events []*batchEvent) error {
	needed := map[int64]*batchEvent{}
	for _, event := range events {
		if event.failure == nil && countSummary(event.event, event.slug, event.record) == "" {
			needed[event.event.ID] = event
		}
	}
	if len(needed) == 0 {
		return nil
	}
	rows, err := r.tx.Query(ctx, `select id, payload from events where id = any($1::bigint[])`, slices.Sorted(maps.Keys(needed)))
	if err != nil {
		return fmt.Errorf("read original count-validation payloads: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		event := needed[id]
		event.event.Payload, event.undecoded = decodeStoredPayload(event.event.Type, raw)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, event := range needed {
		event.fullCountPayload = true
	}
	return nil
}

func (r *owedReader) resolve(ctx context.Context, events []*batchEvent) ([]owedEvent, error) {
	deps := r.deps
	deps.counting = r.counting
	if err := resolveDestinations(ctx, deps, events); err != nil {
		return nil, fmt.Errorf("resolve the unsent events' destinations: %w", err)
	}
	comments := map[string]struct{}{}
	var lostIntents []string
	for _, event := range events {
		if event.unread {
			return nil, fmt.Errorf("resolve the destinations of event %d: %w", event.event.ID, event.resolveErr)
		}
		for _, dest := range event.destinationsOf {
			if dest.unjudged != nil {
				return nil, fmt.Errorf("resolve the destinations of event %d: %w", event.event.ID, dest.unjudged)
			}
			if dest.postIntentComment != "" {
				comments[dest.postIntentComment] = struct{}{}
				lostIntents = append(lostIntents, dest.postIntentLost...)
			}
		}
	}
	r.holders.resolveCopies(ctx, deps, events)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("resolve the unsent events' role holders: %w", err)
	}
	attempts, err := loadMentionAttempts(ctx, r.tx, deps.atService(), slices.Sorted(maps.Keys(comments)), lostIntents)
	if err != nil {
		return nil, err
	}
	deps.mentionAttempts = attempts
	owed := make([]owedEvent, 0, len(events))
	for _, event := range events {
		one, err := r.owedBy(ctx, deps, event)
		if err != nil {
			return nil, err
		}
		owed = append(owed, one)
	}
	return owed, nil
}

func (r *owedReader) owedBy(ctx context.Context, deps Deps, event *batchEvent) (owedEvent, error) {
	owed := owedEvent{event: event}
	if event.failure != nil {
		owed.destinations = withDestination(owed.destinations, metrics.Other, "")
		return owed, nil
	}
	for _, dest := range event.destinationsOf {
		if dest.intent != nil || !event.owes(dest, nil, nil) {
			continue
		}
		owes, err := r.owesCopy(ctx, deps, event, dest)
		if err != nil {
			return owedEvent{}, fmt.Errorf("decide a copy of event %d: %w", event.event.ID, err)
		}
		if owes {
			owed.destinations = withDestination(owed.destinations, dest.kind(), dest.owedKey())
		}
	}
	if event.resolveErr != nil {
		owed.destinations = withDestination(owed.destinations, metrics.Other, "")
	}
	return owed, nil
}

func (r *owedReader) owesCopy(ctx context.Context, deps Deps, event *batchEvent, dest destination) (bool, error) {
	if dest.forward != nil && dest.forward.heldState == heldStateUnresolved && event.holderDecides(dest) {
		if errors.Is(dest.forward.err, errSendRefused) {
			return true, nil
		}
		return false, dest.forward.err
	}
	if dest.postIntentComment == "" {
		return true, nil
	}
	// A copy that waits after a holder could not be read may be owed or not, so that read fails the count.
	var unread error
	deps.roleHolder = func(ctx context.Context, role string) (roles.Resolution, error) {
		resolution, err := r.holders.holder(ctx, role)
		if err != nil && !errors.Is(err, errSendRefused) {
			unread = fmt.Errorf("resolve the holder of role:%s: %w", role, err)
		}
		return resolution, err
	}
	state, err := decideIntentCopy(ctx, deps, &chainSend{event: event, dest: dest})
	if err != nil {
		return false, err
	}
	if state != waiting {
		return state != skipped, nil
	}
	for _, one := range event.intents {
		if one.laterRelease || one.intent.State != model.IntentPending {
			continue
		}
		holder := ""
		if role := intentRole(one.intent); role != "" {
			resolution, _ := deps.roleHolder(ctx, role)
			holder = resolution.Holder
		}
		if intentKey(one.intent, holder) == dest.key() || intentKey(one.intent, "") == dest.owedKey() {
			return false, nil
		}
	}
	return unread == nil, unread
}
