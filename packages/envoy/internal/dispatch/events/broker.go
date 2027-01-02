package events

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Broker struct {
	stream    *Stream[model.Event]
	committed atomic.Pointer[committedCount]
	delivery  atomic.Pointer[LiveDelivery]
	// A nil logger means slog.Default at the time of each warning.
	logger *slog.Logger
	// recordsRecipients has each append write its event's static recipients and mark.
	recordsRecipients bool
}

const brokerBuffer = 64

// NewBroker returns a broker whose appends write each event's static recipients and its mark, unless
// LeaveRecipients says otherwise. The two go together: a row of an event with no mark would list the
// event for a session that the outbox's lookups may not choose.
func NewBroker() *Broker {
	return &Broker{stream: NewStream[model.Event](), recordsRecipients: true}
}

// LeaveRecipients has b's appends write no static recipient and no mark, so that the outbox looks
// the recipients up when it sends the event. Call it before b's first append. It returns b.
func (b *Broker) LeaveRecipients() *Broker {
	b.recordsRecipients = false
	return b
}

func (b *Broker) log() *slog.Logger {
	if b.logger == nil {
		return slog.Default()
	}
	return b.logger
}

func (b *Broker) LockOwners(ctx context.Context, tx pgx.Tx, owners ...model.Event) error {
	if b == nil {
		return fmt.Errorf("event broker required")
	}
	locks, err := eventOwnerLocks(owners)
	if err != nil {
		return err
	}
	return store.LockOwners(ctx, tx, locks...)
}

// QueueLockOwners validates every event owner before queuing the primary locks.
// what prefixes identified lock execution errors, as store.QueueLockOwners describes.
func (b *Broker) QueueLockOwners(batch *store.WriteBatch, what string, owners ...model.Event) error {
	if b == nil {
		return fmt.Errorf("event broker required")
	}
	locks, err := eventOwnerLocks(owners)
	if err != nil {
		return err
	}
	store.QueueLockOwners(batch, what, locks...)
	return nil
}

func eventOwnerLocks(owners []model.Event) ([]store.Owner, error) {
	locks := make([]store.Owner, 0, len(owners))
	for _, owner := range owners {
		if _, err := eventOwnerKey(owner); err != nil {
			return nil, err
		}
		if lock, ok := eventOwnerLock(owner); ok {
			locks = append(locks, lock)
		}
	}
	return locks, nil
}

func IssueEligibilityNotices(ctx context.Context, db store.Queryer, blockers []string, actor model.Actor) ([]model.Event, error) {
	if len(blockers) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
		select distinct l.issue_key from issue_links l join issues dependent on dependent.key = l.issue_key
		where l.kind = 'blocked_by' and l.target_key = any($1) and dependent.status <> 'done'
		order by l.issue_key`, blockers)
	if err != nil {
		return nil, fmt.Errorf("read the issues blocked by %v: %w", blockers, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		var key string
		if err := row.Scan(&key); err != nil {
			return model.Event{}, err
		}
		return model.IssueEligibilityChanged.New(model.Event{IssueKey: &key}, actor,
			model.IssueEligibilityChangedEventPayload{Key: key}), nil
	})
}

func (b *Broker) Append(ctx context.Context, tx pgx.Tx, e model.Event) (model.Event, error) {
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return b.QueueAppend(batch, e, func(written model.Event) { appended = written })
	}); err != nil {
		return model.Event{}, err
	}
	return appended, nil
}

const nextOwnerSeq = `coalesce(
				(select last_seq from issues where key = $1) + 1,
				(select last_seq from artifacts where id = $2) + 1,
				(select last_seq from projects where key = $3) + 1,
				0)`

type ownerLastSeqPayload interface {
	WithOwnerLastSeq(seq int) any
}

// stopSourceSeqPayload is a payload whose source sequence the insert fills from the stopped
// issue's own row, the way ownerLastSeqPayload fills the owner's. The two differ in whose
// sequence they name: this one names an issue that is not the event's owner and, where the stop
// crosses projects, not even of the event owner's project.
type stopSourceSeqPayload interface {
	StopSourceIssue() string
}

type ownerRankRevisionPayload interface {
	WithRankRevision(revision *int64) any
}

type ownRankRevisionPayload interface {
	OwnRankRevision() *int64
}

type ownerClosedAtPayload interface {
	WithOwnerClosedAt(closedAt *time.Time) any
}

type optionalOwnerClosedAtPayload interface {
	TakesOwnerClosedAt() bool
}

type ownerEligibilityPayload interface {
	WithEligibility(unmet []string) any
}

const ownerClosedAtJSON = `coalesce((
				select to_jsonb(to_char(c.at, 'YYYY-MM-DD"T"HH24:MI:SS') || rtrim(rtrim(to_char(c.at, '.US'), '0'), '.') || 'Z')
				from (select closed_at at time zone 'UTC' as at from issues where key = $1) c),
				'null'::jsonb)`

var issueRowNewestEvent = store.IssueNewestEventID("issue.key")

// moveEventOwner is the CTEs that write on e's owner the event that the CTE newest holds.
func moveEventOwner(e model.Event, newest string) string {
	switch {
	case e.IssueKey != nil:
		return `, issue as (
			update issues set last_seq = newest.seq, last_event_at = newest.created_at, last_event_at_seq = newest.seq,
				updated_at = greatest(issues.updated_at, newest.created_at)
			from ` + newest + ` newest where issues.key = $1
			returning issues.key, issues.project_key, newest.id
		), issue_last as (
			insert into issue_last_event as stored (key, project_key, last_event_id)
			select issue.key, issue.project_key, greatest(coalesce(
				(select s.last_event_id from issue_last_event s where s.key = issue.key), ` + issueRowNewestEvent + `), issue.id)
			from issue
			` + store.IssueLastEventOnConflict + `
		)`
	case e.ArtifactID != nil:
		return `, artifact as (
			update artifacts set last_seq = newest.seq from ` + newest + ` newest where artifacts.id = $2
		)`
	case e.ProjectKey != nil:
		return `, project as (
			update projects set last_seq = newest.seq from ` + newest + ` newest where projects.key = $3
		)`
	}
	return ""
}

func (b *Broker) QueueAppend(batch *store.WriteBatch, e model.Event, appended func(model.Event)) error {
	return b.QueueAppendWithLogins(batch, e, nil, appended)
}

func (b *Broker) QueueAppendWithLogins(batch *store.WriteBatch, e model.Event, logins *Logins, appended func(model.Event)) error {
	return b.queueAppend(batch, e, logins, appended, nil)
}

func (b *Broker) queueAppend(batch *store.WriteBatch, e model.Event, logins *Logins, appended func(model.Event), locked *map[store.Owner]*string) error {
	if b == nil {
		return fmt.Errorf("event broker required")
	}
	if _, err := eventOwnerKey(e); err != nil {
		return err
	}
	actor, payload, err := encodeEvent(e)
	if err != nil {
		return err
	}
	if logins != nil {
		if _, err := withThreadLogins(e.Payload, nil); err != nil {
			return err
		}
	}
	e.Notify = b.Notify(e)
	var opened model.AskEventPayload
	if e.Type == model.AskOpened.Type() {
		if opened, err = model.AskOpened.Payload(e); err != nil {
			return err
		}
	}
	refreshed, takesOpenedEventID := refreshNamingNoOpenedEvent(e)
	event := &e
	var ownerProject *string
	if owner, owned := eventOwnerLock(e); locked != nil && owned {
		if project, held := (*locked)[owner]; held {
			ownerProject = project
		} else {
			project := new(string)
			lockEventOwner(batch, event, project)
			if *locked == nil {
				*locked = make(map[store.Owner]*string, 1)
			}
			(*locked)[owner] = project
			ownerProject = project
		}
	} else {
		lockEventOwner(batch, event, &event.Project)
	}
	storedPayload, storedLogins, storedClosedAt := `$6`, `null::jsonb`, `null::timestamptz`
	args := []any{e.IssueKey, e.ArtifactID, e.ProjectKey, e.Type, actor, payload, e.Notify, ReachesNobody(e)}
	if logins != nil {
		loginsSQL, loginsArgs := logins.SQL(9)
		storedPayload = `$6::jsonb || jsonb_build_object('thread_logins', (` + loginsSQL + `))`
		storedLogins = `payload->'thread_logins'`
		args = append(args, loginsArgs...)
	}
	if _, carriesOwnerSeq := e.Payload.(ownerLastSeqPayload); carriesOwnerSeq {
		storedPayload = `jsonb_set(` + storedPayload + `, '{last_seq}', to_jsonb(` + nextOwnerSeq + `))`
	}
	if carrier, carriesStopSource := e.Payload.(stopSourceSeqPayload); carriesStopSource {
		// The stopping event on the source issue is queued earlier in this same batch and has
		// already moved `issues.last_seq`, so reading it here is that event's own sequence rather
		// than a guess at it. Filling it in Go is not possible: the payload is encoded when the
		// statement is queued, before any of the batch has run.
		args = append(args, carrier.StopSourceIssue())
		storedPayload = `jsonb_set(` + storedPayload + `, '{` + contracts.DispatchStopBySeqField +
			`}', to_jsonb(coalesce((select last_seq from issues where key = $` + strconv.Itoa(len(args)) + `), 0)))`
	}
	storedOpenedEventID := `null::bigint`
	if takesOpenedEventID {
		args = append(args, refreshed.ID)
		storedPayload = `jsonb_set_lax(` + storedPayload + `, '{opened_event_id}', to_jsonb((select min(o.id) from events o
			where o.type in ` + openedEventTypes + ` and o.payload->>'id' = $` + strconv.Itoa(len(args)) + `)), true, 'return_target')`
		storedOpenedEventID = `(payload->>'opened_event_id')::bigint`
	}
	storedRankRevision := `null::bigint`
	if _, carriesRankRevision := e.Payload.(ownerRankRevisionPayload); carriesRankRevision {
		ownerRevision := store.StoredProjectRankRevision("$3")
		if e.IssueKey != nil {
			ownerRevision = store.StoredIssueRankRevision("$1")
		}
		if carrier, ok := e.Payload.(ownRankRevisionPayload); ok && carrier.OwnRankRevision() != nil {
			args = append(args, *carrier.OwnRankRevision())
			ownerRevision = `$` + strconv.Itoa(len(args)) + `::bigint`
		}
		storedPayload = `jsonb_set(` + storedPayload + `, '{rank_revision}', to_jsonb(` + ownerRevision + `))`
		storedRankRevision = `(payload->>'rank_revision')::bigint`
	}
	_, takesClosedAt := e.Payload.(ownerClosedAtPayload)
	if takesClosedAt && e.Type != "issue.closed" {
		stamped, ok := e.Payload.(optionalOwnerClosedAtPayload)
		takesClosedAt = ok && stamped.TakesOwnerClosedAt()
	}
	if takesClosedAt {
		storedPayload = `jsonb_set(` + storedPayload + `, '{closed_at}', ` + ownerClosedAtJSON + `)`
		storedClosedAt = `(payload->>'closed_at')::timestamptz`
	}
	storedUnmet := `null::jsonb`
	_, takesEligibility := e.Payload.(ownerEligibilityPayload)
	takesEligibility = takesEligibility && e.IssueKey != nil
	if takesEligibility {
		storedPayload = `(` + storedPayload + `) || (select jsonb_build_object('unmet_blockers', stood.unmet, 'eligible', cardinality(stood.unmet) = 0)
			from (select ` + store.IssueUnmetBlockersOf("$1") + ` as unmet offset 0) stood)`
		storedUnmet = `payload->'unmet_blockers'`
	}
	args = append(args, e.Actor.CausedBy)
	batch.Queue("", `
		with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, caused_by)
			values ($1, $2, $3, `+nextOwnerSeq+`, $4, $5, `+storedPayload+`, $7,
				string_to_array(nullif($`+strconv.Itoa(len(args))+`::text, ''), ','))
			returning id, seq, created_at, `+storedLogins+` as thread_logins, `+storedClosedAt+` as closed_at,
				`+storedRankRevision+` as rank_revision, `+storedUnmet+` as unmet_blockers, `+storedOpenedEventID+` as opened_event_id
		)`+b.deliverySQL(`$8::boolean`)+moveEventOwner(e, "appended")+`
		select id, seq, created_at, thread_logins, closed_at, rank_revision, unmet_blockers, opened_event_id from appended
	`, args...).QueryRow(func(row pgx.Row) error {
		var threadLogins []string
		var closedAt *time.Time
		var rankRevision *int64
		var unmet []string
		var openedEventID *int64
		if err := row.Scan(&event.ID, &event.Seq, &event.CreatedAt, &threadLogins, &closedAt, &rankRevision, &unmet, &openedEventID); err != nil {
			return fmt.Errorf("insert event: %w", err)
		}
		if ownerProject != nil {
			event.Project = *ownerProject
		}
		if takesOpenedEventID {
			refreshed.OpenedEventID = openedEventID
			event.Payload = refreshed
		}
		if logins != nil {
			withLogins, err := withThreadLogins(event.Payload, threadLogins)
			if err != nil {
				return err
			}
			event.Payload = withLogins
			opened.ThreadLogins = threadLogins
		}
		if carrier, ok := event.Payload.(ownerLastSeqPayload); ok {
			event.Payload = carrier.WithOwnerLastSeq(event.Seq)
		}
		if carrier, ok := event.Payload.(ownerRankRevisionPayload); ok {
			event.Payload = carrier.WithRankRevision(rankRevision)
		}
		if carrier, ok := event.Payload.(ownerClosedAtPayload); ok && takesClosedAt {
			event.Payload = carrier.WithOwnerClosedAt(closedAt)
		}
		if takesEligibility {
			event.Payload = event.Payload.(ownerEligibilityPayload).WithEligibility(unmet)
		}
		if event.Type != "ask.opened" {
			appended(*event)
		}
		return nil
	})
	if e.Type == "ask.opened" {
		batch.Queue("record ask.opened event identity", `
			update events set payload = jsonb_set(payload, '{opened_event_id}', to_jsonb(id))
			where id = `+store.LatestEventID+`
		`).Exec(func(pgconn.CommandTag) error {
			opened.OpenedEventID = &event.ID
			event.Payload = opened
			appended(*event)
			return nil
		})
	}
	if !b.recordsRecipients {
		return nil
	}
	return b.queueStaticRecipients(batch, e, payload)
}

// deliverySQL is the part of an append's statement that writes, for each row of appended, the event's
// delivery state and, while the broker records recipients, the event's mark. An event of which the
// SQL expression reachesNobody holds is stored as published.
func (b *Broker) deliverySQL(reachesNobody string) string {
	written := `, delivery as (
			insert into event_delivery_state (id, published_at) select id, case when ` + reachesNobody + ` then now() end from appended
			on conflict (id) do nothing
		)`
	if b.recordsRecipients {
		written += `, marked as (
			insert into event_recipients_written (event_id) select id from appended
		)`
	}
	return written
}

func encodeEvent(e model.Event) (actor, payload []byte, err error) {
	if err := model.CheckEventPayload(e.Type, e.Payload); err != nil {
		return nil, nil, err
	}
	if actor, err = json.Marshal(e.Actor); err != nil {
		return nil, nil, fmt.Errorf("encode event actor: %w", err)
	}
	if payload, err = json.Marshal(e.Payload); err != nil {
		return nil, nil, fmt.Errorf("encode event payload: %w", err)
	}
	return actor, payload, nil
}

func refreshNamingNoOpenedEvent(e model.Event) (model.AskEventPayload, bool) {
	if e.Type != "ask.anchor_refreshed" {
		return model.AskEventPayload{}, false
	}
	payload, ok := e.Payload.(model.AskEventPayload)
	return payload, ok && payload.OpenedEventID == nil
}

// OwnerAppender queues events onto one WriteBatch without repeating the advisory
// and row lock for an owner already locked by an earlier event in this batch.
// Callers must not insert intervening statements that alter a cached owner's lock
// target or project before the appender finishes.
type OwnerAppender struct {
	broker *Broker
	batch  *store.WriteBatch
	locked map[store.Owner]*string
}

// OwnerAppends returns a batch-scoped appender that reuses owner locks within one WriteBatch.
func (b *Broker) OwnerAppends(batch *store.WriteBatch) *OwnerAppender {
	return &OwnerAppender{broker: b, batch: batch}
}

// Queue appends one event, retaining QueueAppend's validation, encoding, insert,
// owner metadata update, callback order, and error behavior.
func (a *OwnerAppender) Queue(event model.Event, appended func(model.Event)) error {
	if a == nil {
		return fmt.Errorf("event broker required")
	}
	return a.broker.queueAppend(a.batch, event, nil, appended, &a.locked)
}

// QueueRun appends events in their order, as Queue does one at a time, and writes each run of two
// or more consecutive events of one owner with one statement. A run holds no ask.opened event, no
// ask.anchor_refreshed whose payload names no opened event and no payload that takes a value from
// its owner's row, which Queue writes one event at a time. While the broker records recipients, a run
// holds no event that a recipient's rule can take (recipients.MayAdmitArm) either: the statement that
// records an event's recipients finds it as the last event appended (queueStaticRecipients). A database
// error in a run's statement fails the run before any of its callbacks.
func (a *OwnerAppender) QueueRun(events []model.Event, appended func(model.Event)) error {
	if a == nil || a.broker == nil {
		return fmt.Errorf("event broker required")
	}
	for start := 0; start < len(events); {
		end := start + 1
		owner, runs := a.runOwner(events[start])
		for runs && end < len(events) {
			if next, ok := a.runOwner(events[end]); !ok || next != owner {
				break
			}
			end++
		}
		var err error
		if end-start > 1 {
			err = a.queueRun(events[start:end], appended)
		} else {
			err = a.Queue(events[start], appended)
		}
		if err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (a *OwnerAppender) runOwner(e model.Event) (store.Owner, bool) {
	if _, takesOpenedEventID := refreshNamingNoOpenedEvent(e); takesOpenedEventID || e.Type == "ask.opened" {
		return store.Owner{}, false
	}
	switch e.Payload.(type) {
	case ownerLastSeqPayload, ownerRankRevisionPayload, ownerClosedAtPayload, stopSourceSeqPayload, ownerEligibilityPayload:
		return store.Owner{}, false
	}
	if a.broker.recordsRecipients && recipients.MayAdmitArm(e.Type, a.broker.Notify(e)) {
		return store.Owner{}, false
	}
	if _, err := eventOwnerKey(e); err != nil {
		return store.Owner{}, false
	}
	return eventOwnerLock(e)
}

func (a *OwnerAppender) queueRun(run []model.Event, appended func(model.Event)) error {
	written := slices.Clone(run)
	types := make([]string, len(run))
	actors, payloads, causedBy := make([]string, len(run)), make([]string, len(run)), make([]string, len(run))
	notify, reachesNobody := make([]bool, len(run)), make([]bool, len(run))
	for index := range written {
		event := &written[index]
		event.Notify = a.broker.Notify(*event)
		actor, payload, err := encodeEvent(*event)
		if err != nil {
			if index > 0 {
				if prefix := a.QueueRun(run[:index], appended); prefix != nil {
					return prefix
				}
			}
			return err
		}
		types[index], actors[index], payloads[index], notify[index] = event.Type, string(actor), string(payload), event.Notify
		reachesNobody[index], causedBy[index] = ReachesNobody(*event), event.Actor.CausedBy
	}
	first := written[0]
	owner, _ := eventOwnerLock(first)
	project, held := a.locked[owner]
	if !held {
		project = new(string)
		lockEventOwner(a.batch, &first, project)
		if a.locked == nil {
			a.locked = make(map[store.Owner]*string, 1)
		}
		a.locked[owner] = project
	}
	a.batch.Queue("", `
		with appended as (
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, caused_by)
			select $1::text, $2::uuid, $3::text, `+nextOwnerSeq+` - 1 + run.ord, run.type, run.actor, run.payload, run.notify,
				string_to_array(nullif(run.caused_by, ''), ',')
			from unnest($4::text[], $5::jsonb[], $6::jsonb[], $7::boolean[], $9::text[])
				with ordinality as run(type, actor, payload, notify, caused_by, ord)
			order by run.ord
			returning id, seq, created_at
		), newest as (
			select id, seq, created_at from appended order by seq desc limit 1
		)`+a.broker.deliverySQL(`($8::boolean[])[row_number() over (order by seq)]`)+moveEventOwner(first, "newest")+`
		select id, seq, created_at from appended order by seq
	`, first.IssueKey, first.ArtifactID, first.ProjectKey, types, actors, payloads, notify, reachesNobody, causedBy).Query(func(rows pgx.Rows) error {
		index := 0
		for rows.Next() {
			if index == len(written) {
				return fmt.Errorf("insert event: more rows than the run's %d events", len(written))
			}
			event := written[index]
			if err := rows.Scan(&event.ID, &event.Seq, &event.CreatedAt); err != nil {
				return fmt.Errorf("insert event: %w", err)
			}
			event.Project = *project
			appended(event)
			index++
		}
		if rows.Err() == nil && index != len(written) {
			return fmt.Errorf("insert event: %d rows for the run's %d events", index, len(written))
		}
		return nil
	})
	return nil
}

const SessionAccessChannel = "dispatch_session_access_changed"

const randomSessionID = `^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`

var isRandomSessionID = regexp.MustCompile(randomSessionID).MatchString

// AnnounceSessionAccess tells every process, on SessionAccessChannel, that the access of the session whose id is the
// statement's first parameter changed. Its message is SessionAccessName, which the trigger function
// agent_sessions_access_changed sends too.
const AnnounceSessionAccess = `pg_notify('` + SessionAccessChannel + `', case when $1 ~ '` + randomSessionID + `' then encode(sha256(convert_to($1, 'UTF8')), 'hex') else '' end)`

// SessionAccessName is the message that names session on SessionAccessChannel: a hash of an id that is a UUID, and nothing for
// any other. Every login that can connect to the database may hear the channel, and could guess an id that somebody chose, such
// as a Legion daemon's, which holds the key of its project.
func SessionAccessName(session string) string {
	if !isRandomSessionID(session) {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(session)))
}

func eventOwnerKey(e model.Event) (string, error) {
	owners := 0
	if e.IssueKey != nil {
		owners++
	}
	if e.ArtifactID != nil {
		owners++
	}
	if e.ProjectKey != nil {
		owners++
	}
	if owners == 0 {
		switch payload := e.Payload.(type) {
		case model.PriorityEventPayload:
			if e.Type != model.PriorityUpdatedEventType || payload.ID == "" {
				return "", fmt.Errorf("ownerless priority event requires type priority.updated and a priority id")
			}
			return "priority:" + payload.ID, nil
		case model.AccessGroupEventPayload:
			if e.Type != "access_group.changed" || payload.Name == "" {
				return "", fmt.Errorf("ownerless group event requires type access_group.changed and a group name")
			}
			return "access_group:" + payload.Name, nil
		case model.ReferencesPublishedEventPayload:
			if e.Type != "references.published" || payload.ArtifactID == "" {
				return "", fmt.Errorf("ownerless references event requires type references.published and an artifact id")
			}
			return "references:" + payload.ArtifactID, nil
		case wireevents.GitHubRepositoryInvalidatedEventPayload:
			if e.Type != wireevents.GitHubRepositoryInvalidatedEvent || (len(payload.RepositoryIDs) == 0 && !payload.EveryRepository) {
				return "", fmt.Errorf("ownerless repository event requires type %s and a repository", wireevents.GitHubRepositoryInvalidatedEvent)
			}
			if payload.EveryRepository {
				return "github_repository:*", nil
			}
			return "github_repository:" + strings.Join(payload.RepositoryIDs, ","), nil
		case model.StepRecordedEventPayload:
			return recordOwnerKey(e.Type, model.StepRecordedEventType, payload.Issue)
		case model.PlanRecordedEventPayload:
			return recordOwnerKey(e.Type, model.PlanRecordedEventType, payload.Issue)
		case model.CheckInRemindedPayload:
			return recordOwnerKey(e.Type, model.CheckInReminded, payload.Issue)
		case model.MilestoneRecordedEventPayload:
			return recordOwnerKey(e.Type, model.MilestoneRecordedEventType, payload.Issue)
		}
		sessionID, err := agentEventSessionID(e)
		if err != nil {
			return "", err
		}
		return "agent:" + sessionID, nil
	}
	if owners != 1 {
		return "", fmt.Errorf("event requires at most one owner")
	}
	if e.IssueKey != nil {
		return issueOwnerPrefix + *e.IssueKey, nil
	}
	if e.ArtifactID != nil {
		return artifactOwnerPrefix + *e.ArtifactID, nil
	}
	return "project:" + *e.ProjectKey, nil
}

func recordOwnerKey(eventType, want, issue string) (string, error) {
	if eventType != want || issue == "" {
		return "", fmt.Errorf("ownerless record event requires type %s and an issue", want)
	}
	return "record:" + issue, nil
}

func agentEventSessionID(e model.Event) (string, error) {
	var target string
	switch payload := e.Payload.(type) {
	case model.MessageEventPayload:
		if payload.Target != nil {
			target = *payload.Target
		}
	case model.MessageDeliveryEventPayload:
		target = payload.Target
	case model.MessageAcceptedEventPayload:
		target = payload.Target
	case model.MessageWithdrawnEventPayload:
		target = payload.Target
	case model.UserAgentStateEventPayload:
		target = "session:" + payload.SessionID
	case model.CommentEventPayload:
		return directPostSession(payload.DirectSessionID)
	case model.CommentDeliveryEventPayload:
		return directPostSession(payload.DirectSessionID)
	case model.CommentAcceptedEventPayload:
		return directPostSession(&payload.DirectSessionID)
	case model.CommentWithdrawnEventPayload:
		return directPostSession(&payload.DirectSessionID)
	case model.CommentWrittenEventPayload:
		return directPostSession(&payload.DirectSessionID)
	}
	route, err := model.ParseRoute(target)
	if err != nil || route.Kind != "session" {
		return "", fmt.Errorf("ownerless event requires session target")
	}
	return route.ID, nil
}

func directPostSession(session *string) (string, error) {
	if session == nil || *session == "" {
		return "", fmt.Errorf("ownerless comment event requires the session of a direct post")
	}
	return *session, nil
}

func eventOwnerLock(e model.Event) (store.Owner, bool) {
	if owner := store.OwnerOf(e.IssueKey, e.ArtifactID); owner != nil {
		return *owner, true
	}
	if e.ProjectKey != nil {
		return store.ProjectOwner(*e.ProjectKey), true
	}
	return store.Owner{}, false
}

func lockEventOwner(batch *store.WriteBatch, e *model.Event, project *string) {
	owner, ok := eventOwnerLock(*e)
	if !ok {
		batch.Queue("take transaction id for event", `select pg_current_xact_id()`)
		return
	}
	var what, row string
	switch owner.Kind {
	case store.OwnerIssue:
		what = "issue"
		row = `select project_key, pg_current_xact_id() from issues where key = $1 for no key update`
	case store.OwnerArtifact:
		what = "unlinked artifact"
		row = `
			select project_key, pg_current_xact_id()
			from artifacts
			where id = $1 and issue_key is null
			for no key update
		`
	default:
		what = "project"
		row = `select key, pg_current_xact_id() from projects where key = $1 for no key update`
	}
	store.QueueLockOwner(batch, owner)
	batch.QueueLockRows("", row, owner.Key).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(project, nil); err != nil {
			return fmt.Errorf("lock %s for event: %w", what, err)
		}
		return nil
	})
}

// ReachesNobody reports whether an event is sent to nobody:
// a withdrawn message, an agent's report that it ended its own subscription, and a check-in
// reminder, whose recorder gives it to the agent and no copy repeats. Such an event
// is stored as published, so the outbox never takes it up, and the write that made it names no
// recipient.
func ReachesNobody(e model.Event) bool {
	switch e.Type {
	case "message.withdrawn", "comment.withdrawn", model.CheckInReminded:
		return true
	case "subscription.removed":
		removal, err := model.SubscriptionRemoved.Payload(e)
		return err == nil && removal.Reported
	}
	return false
}

func Quiet(e model.Event) bool {
	switch e.Type {
	case "message.delivery", "comment.delivery", "message.withdrawn", "comment.withdrawn", "comment.written":
		return true
	case "message.created", "message.answered":
		if message, decoded := model.DecodedEventPayload(e).(model.MessageEventPayload); decoded && message.Target != nil {
			return true
		}
	case "comment.created", "comment.answered":
		if comment, decoded := model.DecodedEventPayload(e).(model.CommentEventPayload); decoded && comment.DirectSessionID != nil {
			return true
		}
	}
	switch e.Type {
	case "references.published":
		return true
	case "issue.updated":
		update, err := model.IssueUpdated.Payload(e)
		return err == nil && (resolvedPriorityOnly(update) || rankCaused(update))
	case "project.updated":
		update, err := model.ProjectUpdated.Payload(e)
		return err == nil && len(update.Changed) == 1 && update.Changed[0] == model.ProjectRankOrderField
	case "comment.anchor_refreshed", "ask.anchor_refreshed":
		return true
	case model.CheckInChanged, model.CheckInReminded:
		return true
	case "ask.rewriting", "ask.rewrite_failed":
		return true
	case "project.created", "settings.repo_project.updated", "settings.architecture_source.updated",
		"settings.project_default_assignee.updated", "settings.spec_source.updated",
		"architecture.synced", "architecture.sync_failed", model.UserStateUpdatedEventType, model.UserAgentStateUpdatedEventType,
		model.UserThreadStateUpdatedEventType, "decision.kept", model.PriorityUpdatedEventType,
		"project.access_changed", "access_group.changed", "issue.role_holders_changed", model.IssueRoleFailedEventType, "project.controller_changed",
		"deploy.written", "merge_bot.group_recorded", "merge_window.stack_lending_changed", wireevents.GitHubRepositoryInvalidatedEvent,
		model.StepRecordedEventType, model.PlanRecordedEventType, model.MilestoneRecordedEventType, model.IssueEligibilityChangedEventType:
		return true
	case "ask.edited":
		edit, err := model.AskEdited.Payload(e)
		return err == nil && edit.Quiet
	case "ask.resolved":
		resolution, err := model.AskResolved.Payload(e)
		return err == nil && resolution.Quiet
	case model.CheckStateChangedEventType:
		if quietCheckState(e) {
			return true
		}
	case model.NodeChangedEventType:
		changed, err := model.NodeChanged.Payload(e)
		return err == nil && (!changed.ByPerson || movesPostsAlone(changed.Nodes))
	case "artifact.version":
		added, err := model.ArtifactVersion.Payload(e)
		return err == nil && !added.Version.Named
	}
	return false
}

func (b *Broker) Notify(e model.Event) bool {
	if Quiet(e) {
		return false
	}
	switch e.Type {
	case model.ControllerFeedEventType:
		return true
	case "child.status", "child.added", "child.removed":
		return true
	}
	return e.Actor.Kind == "user"
}

func quietCheckState(e model.Event) bool {
	state, err := model.CheckStateChanged.Payload(e)
	return err == nil && state.Quiet
}

// movesPostsAlone reports whether nodes, the nodes of one node.changed, are all asks and comments
// the write moved (model.ChangedNode.MovesPost): a move of a question or a post wakes nobody.
func movesPostsAlone(nodes []model.ChangedNode) bool {
	return len(nodes) > 0 && !slices.ContainsFunc(nodes, func(node model.ChangedNode) bool { return !node.MovesPost() })
}

func resolvedPriorityOnly(update model.IssueEventPayload) bool {
	for _, field := range update.Changed {
		if !resolvedPriorityField(field) {
			return false
		}
	}
	return len(update.Changed) > 0
}

func rankCaused(update model.IssueEventPayload) bool {
	return update.Cause != nil && update.Cause.Kind == model.IssueEventCauseRank
}

func resolvedPriorityField(field string) bool {
	return field == "resolved_priority" || field == "priority_from"
}

func (b *Broker) Subscribe() (<-chan model.Event, func()) { return b.stream.Subscribe(brokerBuffer) }

// TimeDeliveries has delivery stamp every event the broker is handed as committed from then on.
func (b *Broker) TimeDeliveries(delivery *LiveDelivery) { b.delivery.Store(delivery) }

// Delivery is what TimeDeliveries gave the broker, or nil.
func (b *Broker) Delivery() *LiveDelivery {
	if b == nil {
		return nil
	}
	return b.delivery.Load()
}

// CommitReturned reads the time to give PublishAt for a write whose commit was just answered: zero
// where nothing times deliveries. A writer calls it before any other work that follows the commit.
func (b *Broker) CommitReturned() time.Time {
	delivery := b.Delivery()
	if delivery == nil {
		return time.Time{}
	}
	return delivery.clock.Now()
}

// Publish stamps and counts the events of one committed write, once for them all, and then fans each
// out to local subscribers in turn. With no event it does nothing, on a nil broker too.
// The caller invokes it once, as soon as the appending transaction commits.
func (b *Broker) Publish(committed ...model.Event) { b.PublishAt(time.Time{}, committed...) }

// PublishAt is Publish for a write whose commit was answered at at (CommitReturned), for a caller that
// has work to do between the two. A zero at is the time of the call.
func (b *Broker) PublishAt(at time.Time, committed ...model.Event) {
	if len(committed) == 0 {
		return
	}
	if at.IsZero() {
		at = b.CommitReturned()
	}
	b.committedAt(at, committed)
	for _, event := range committed {
		b.stream.Publish(event)
	}
}
