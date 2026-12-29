package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const wouldDeliverRoutingSQL = `
	select coalesce(i.route, ai.route), ` + threadreach.IssueSessionClaimantSQL + `,
	       coalesce(ar.slug, ''), coalesce(i.project_key, ar.project_key, '')
	from (select $1::text as issue_key, $2::uuid as artifact_id) e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join issues ai on ai.key = ar.issue_key
`

// WouldDeliver reports whether event, were its actor to write it now, would reach an agent
// session: whether the destinations the publisher selects for it (eventDestinations) hold a
// session's own subject or a role's topic. The selection reads the routing a batch would read of
// the event's owner now, with the recipients a batch's lookups would read, and the payload decoded
// from JSON as a batch decodes a stored event's. routeSet is the route the write that appends
// event sets on its issue ("" clears it), nil for a write that sets none: a batch reads the route
// when it publishes the event, so the write's own event goes to the route it sets. notify says
// whether the broker would mark the event as one that notifies (events.Broker.Notify). It writes
// nothing. An event that names no issue, document or project reaches nobody.
func WouldDeliver(ctx context.Context, db store.Queryer, notify func(model.Event) bool, event model.Event, routeSet *string) (bool, error) {
	if event.IssueKey == nil && event.ArtifactID == nil && event.ProjectKey == nil && event.Project == "" {
		return false, nil
	}
	event.Notify = notify(event)
	encoded, err := json.Marshal(event.Payload)
	if err != nil {
		return false, fmt.Errorf("encode the payload of a %s event: %w", event.Type, err)
	}
	event.Payload = nil
	if err := json.Unmarshal(encoded, &event.Payload); err != nil {
		return false, fmt.Errorf("decode the payload of a %s event: %w", event.Type, err)
	}
	if members, ok := event.Payload.(map[string]any); ok {
		delete(members, "mentions")
	}
	item := &batchEvent{pendingEvent: pendingEvent{event: event}}
	var project string
	err = db.QueryRow(ctx, wouldDeliverRoutingSQL, event.IssueKey, event.ArtifactID).Scan(
		&item.routing.route, &item.routing.claimant, &item.slug, &project)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read the routing of a %s event: %w", event.Type, err)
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
	if carried, err := envelope(item.event, item.slug, nil); err == nil {
		item.item = carried
	}
	want := newWanted()
	_, _ = eventDestinations(item, want)
	found, err := loadLookups(ctx, db, want)
	if err != nil {
		return false, fmt.Errorf("read the recipients of a %s event: %w", event.Type, err)
	}
	selected, err := eventDestinations(item, found)
	if err != nil {
		return false, fmt.Errorf("list the destinations of a %s event: %w", event.Type, err)
	}
	for _, destination := range selected.list {
		if reachesSession(destination.subject) {
			return true, nil
		}
	}
	return false, nil
}

func reachesSession(subject string) bool {
	return strings.HasPrefix(subject, contracts.RoleTopicPrefix) || strings.HasPrefix(subject, agentSubjectPrefix)
}

var agentSubjectPrefix = strings.TrimSuffix(contracts.LegacyAgentSubject("-"), "-")
