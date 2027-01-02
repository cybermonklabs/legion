package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const wouldDeliverRoutingSQL = `
	select coalesce(i.route, ai.route), ` + recipients.IssueSessionClaimantSQL + `,
	       coalesce(ar.slug, ''), coalesce(i.project_key, ar.project_key, '')
	from (select $1::text as issue_key, $2::uuid as artifact_id) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
`

const controllerFeedSQL = `
	select exists (select 1 from public.project_controllers c where c.project_key = $1 and c.publication_revision is not null),
	       (select coalesce(substring(pg_catalog.pg_get_triggerdef(t.oid) from ' WHEN (.*) EXECUTE FUNCTION '), 'true')
	        from pg_catalog.pg_trigger t
	        where t.tgrelid = 'public.events'::pg_catalog.regclass and t.tgname = 'events_controller_feed')
`

const lastEventIDSQL = `select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('public.events', 'id'))`

// WouldDeliver reports whether event, were its actor to write it now, would reach an agent
// session: whether the destinations the publisher selects for it (eventDestinations) hold a
// session's own subject or a role's topic. The selection reads the routing a batch would read of
// the event's owner now, with the recipients a batch's lookups would read, and the payload decoded
// from JSON as a batch decodes a stored event's. routeSet is the route the write that appends
// event sets on its issue ("" clears it), nil for a write that sets none: a batch reads the route
// when it publishes the event, so the write's own event goes to the route it sets. notify says
// whether the broker would mark the event, its payload in that decoded form, as one that notifies
// (events.Broker.Notify). It also answers the owner subjects the publisher sends the event on for
// whoever follows its owner (ownerSubjects), none for a quiet event: no recipient lookup names who
// listens there, and a session that subscribed to one of them hears the event too, so the caller
// asks the listener. It writes nothing. An event that names no issue, document or project reaches
// nobody.
func WouldDeliver(ctx context.Context, db store.Queryer, notify func(model.Event) bool, event model.Event, routeSet *string) (bool, []string, error) {
	if event.IssueKey == nil && event.ArtifactID == nil && event.ProjectKey == nil && event.Project == "" {
		return false, nil, nil
	}
	stored, err := json.Marshal(event.Payload)
	if err != nil {
		return false, nil, fmt.Errorf("encode the payload of a %s event: %w", event.Type, err)
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(stored, &members) == nil && members != nil {
		delete(members, "mentions")
		if stored, err = json.Marshal(members); err != nil {
			return false, nil, fmt.Errorf("encode the payload of a %s event: %w", event.Type, err)
		}
	}
	if event.Payload, err = model.DecodeEventPayload(event.Type, stored); err != nil {
		return false, nil, fmt.Errorf("decode the payload of a %s event: %w", event.Type, err)
	}
	event.Notify = notify(event)
	item := &batchEvent{pendingEvent: pendingEvent{event: event}}
	item.event, item.asksUnfollow = asPublished(event)
	var project string
	err = db.QueryRow(ctx, wouldDeliverRoutingSQL, event.IssueKey, event.ArtifactID).Scan(
		&item.routing.route, &item.routing.claimant, &item.slug, &project)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, nil, fmt.Errorf("read the routing of a %s event: %w", event.Type, err)
	}
	if routeSet != nil {
		item.routing.route = nil
		if *routeSet != "" {
			item.routing.route = routeSet
		}
	}
	if item.event.Project == "" && event.ProjectKey != nil {
		item.event.Project = *event.ProjectKey
	}
	if item.event.Project == "" {
		item.event.Project = project
	}
	if item.item, err = envelope(item.event, item.slug, nil); err != nil {
		return false, nil, fmt.Errorf("build the envelope of a %s event: %w", event.Type, err)
	}
	reaches, err := reachAgentSession(ctx, db, []*batchEvent{item})
	if err == nil && !reaches {
		reaches, err = feedCarries(ctx, db, item.event.Project, event.Type, stored)
	}
	if err != nil {
		return false, nil, err
	}
	return reaches, heardOwnerSubjects(item), nil
}

func feedCarries(ctx context.Context, db store.Queryer, project, eventType string, payload []byte) (bool, error) {
	var published bool
	var condition *string
	if err := db.QueryRow(ctx, controllerFeedSQL, project).Scan(&published, &condition); err != nil {
		return false, fmt.Errorf("read the controller feed of project %q: %w", project, err)
	}
	if !published || condition == nil {
		return false, nil
	}
	var carries bool
	err := db.QueryRow(ctx, `select coalesce((`+*condition+`), false)
		from pg_catalog.jsonb_populate_record(null::public.events, pg_catalog.jsonb_build_object('type', $1::text, 'payload', $2::jsonb)) new`,
		eventType, string(payload)).Scan(&carries)
	if err != nil {
		return false, fmt.Errorf("ask the controller feed's trigger about a %s event: %w", eventType, err)
	}
	return carries, nil
}

func feedsAtCommit(ctx context.Context, tx pgx.Tx) (bool, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("open a savepoint to run the controller feed: %w", err)
	}
	var before, after int64
	err = savepoint.QueryRow(ctx, lastEventIDSQL).Scan(&before)
	if err == nil {
		_, err = savepoint.Exec(ctx, `set constraints events_controller_feed immediate`)
	}
	if err == nil {
		err = savepoint.QueryRow(ctx, lastEventIDSQL).Scan(&after)
	}
	if undone := store.RollbackAndRelease(ctx, savepoint); err == nil {
		err = undone
	}
	if err != nil {
		return false, fmt.Errorf("run the controller feed of the write before its commit: %w", err)
	}
	return after != before, nil
}

// WouldDeliverStored is WouldDeliver over the events stored with ids, read through db as the
// publisher reads them, also from the transaction that stored them before it commits: whether one
// reaches an agent session, and the owner subjects each is sent on. An event stored as reaching
// nobody (events.ReachesNobody) is sent nowhere; an event with no owner is sent to the session it
// targets, so it reaches one; and an id db holds no row of, such as one an attempt that rolled back
// stored, is left out.
func WouldDeliverStored(ctx context.Context, db store.Queryer, ids []int64) (bool, []string, error) {
	if len(ids) == 0 {
		return false, nil, nil
	}
	items, err := readEventsOn(ctx, db, Deps{}, ids)
	if err != nil {
		return false, nil, fmt.Errorf("read the stored events: %w", err)
	}
	var owned []*batchEvent
	var owners []string
	for _, item := range items {
		if item.reachesNobody {
			continue
		}
		if item.event.IssueKey == nil && item.event.ArtifactID == nil && item.event.ProjectKey == nil {
			return true, nil, nil
		}
		if item.item, err = envelope(item.event, item.slug, nil); err != nil {
			return false, nil, fmt.Errorf("build the envelope of stored event %d: %w", item.event.ID, err)
		}
		owned = append(owned, item)
		owners = append(owners, heardOwnerSubjects(item)...)
	}
	reaches, err := reachAgentSession(ctx, db, owned)
	if tx, open := db.(pgx.Tx); open && err == nil && !reaches {
		reaches, err = feedsAtCommit(ctx, tx)
	}
	if err != nil {
		return false, nil, err
	}
	return reaches, owners, nil
}

func heardOwnerSubjects(item *batchEvent) []string {
	if events.Quiet(item.event) {
		return nil
	}
	return ownerSubjects(item.event, item.item)
}

func reachAgentSession(ctx context.Context, db store.Queryer, items []*batchEvent) (bool, error) {
	want := newWanted()
	for _, item := range items {
		_, _ = eventDestinations(item, want)
	}
	found, err := loadLookups(ctx, db, nil, want)
	if err != nil {
		return false, fmt.Errorf("read the recipients of %d events: %w", len(items), err)
	}
	for _, item := range items {
		selected, err := eventDestinations(item, found)
		if err != nil {
			return false, fmt.Errorf("list the destinations of a %s event: %w", item.event.Type, err)
		}
		for _, destination := range selected.list {
			if reachesSession(destination.subject) {
				return true, nil
			}
		}
	}
	return false, nil
}

func reachesSession(subject string) bool {
	return strings.HasPrefix(subject, contracts.RoleTopicPrefix) || strings.HasPrefix(subject, agentSubjectPrefix)
}

var agentSubjectPrefix = strings.TrimSuffix(contracts.LegacyAgentSubject("-"), "-")
