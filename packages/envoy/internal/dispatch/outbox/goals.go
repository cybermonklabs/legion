package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roles"
)

// The active goal can change between the comment write and publication. A terminal event
// instead belongs to the exact goal it ended, even if a newer goal is already active.
const goalHolderJoin = `
	left join lateral (
		select g.holder_kind, g.holder_session
		from dispatch_goals g
		where e.type = 'comment.created' and e.notify and e.actor->>'kind' = 'user'
		  and g.issue_key = e.issue_key and g.ended_at is null
		union all
		select g.holder_kind, g.holder_session
		from dispatch_goals g
		where e.type in ('goal.ended', 'goal.stopped') and g.issue_key = e.issue_key
		  and g.goal_id = case when pg_input_is_valid(e.payload->>'goal_id', 'uuid')
		                       then (e.payload->>'goal_id')::uuid end
	) goal_holder on true
`

type goalHolder struct {
	kind, session string
}

const goalWakeEvent = "goal.wake"

func privateGoalEvent(kind string) bool {
	return kind == goalWakeEvent || goalLifecycleEvent(kind)
}

func goalLifecycleEvent(kind string) bool {
	switch kind {
	case "goal.started", "goal.moved", "goal.ended", "goal.stopped":
		return true
	default:
		return false
	}
}

func payloadGoalHolder(payload map[string]any, field string) goalHolder {
	holder := payload[field]
	return goalHolder{kind: payloadString(holder, "kind"), session: payloadString(holder, "session_id")}
}

func goalArchitectRole(event model.Event) string {
	return legionclaim.RoleToken(strings.ToLower(event.Project), *event.IssueKey, "architect")
}

type goalWakeRoute struct {
	issued, architect bool
	holder, pinned    string
}

func resolveGoalWake(ctx context.Context, deps Deps, item *batchEvent, publisher uuid.UUID) (*destinations, error) {
	event, wake := item.event, item.routing.wake
	d := &destinations{seen: map[string]struct{}{}, delivered: item.delivered}
	if !wake.issued || event.IssueKey == nil || event.Project == "" {
		return d, fmt.Errorf("goal wake %d has no issued route for its issue", event.ID)
	}
	const label = "publish goal wake to"
	if wake.architect {
		role := goalArchitectRole(event)
		d.addRole(role, label, role)
		return d, nil
	}
	if wake.pinned != "" {
		d.addSession(wake.pinned, label, wake.pinned)
		return d, nil
	}
	if !item.due {
		return d, nil
	}

	var gone bool
	if wake.holder != "" {
		if deps.WakeSessionGone == nil {
			return d, fmt.Errorf("resolve goal wake holder %q: no Envoy session lookup", wake.holder)
		}
		var err error
		gone, err = deps.WakeSessionGone(ctx, wake.holder)
		if err != nil {
			return d, fmt.Errorf("resolve goal wake holder %q: %w", wake.holder, err)
		}
	}
	// NATS can store the wake before Dispatch records the send. Pin the recipient first,
	// including a fallback to the exact goal's holder read at that point.
	var recipient *string
	err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, `
			update plan_goal_wakes w
			set delivery_session = coalesce(w.delivery_session, case
				when $3 or w.holder_session = '' then (
					select g.holder_session from dispatch_goals g
					where g.goal_id = w.goal_id and g.issue_key = w.issue_key and g.holder_kind = 'session'
				)
				else w.holder_session
			end)
			where w.event_id = $1 and w.issue_key = $2 and not w.architect_route
			  and exists (
				select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now()
			  )
			returning w.delivery_session
		`, event.ID, *event.IssueKey, gone, publisherHold, publisher).Scan(&recipient)
	})
	if err != nil {
		return d, fmt.Errorf("pin goal wake %d to a session: %w", event.ID, err)
	}
	if recipient == nil || *recipient == "" {
		return d, fmt.Errorf("goal wake %d has no session-held goal", event.ID)
	}
	d.addSession(*recipient, label, *recipient)
	return d, nil
}

func addGoalLifecycleRoutes(event model.Event, stored goalHolder, d *destinations) error {
	if event.IssueKey == nil || event.Project == "" {
		return fmt.Errorf("%s has no issue project", event.Type)
	}
	const label = "publish goal event to"
	payload, _ := event.Payload.(map[string]any)
	switch event.Type {
	case "goal.started":
		holder := payloadGoalHolder(payload, "holder")
		if holder.kind == "session" && holder.session != "" {
			d.addSession(holder.session, label, holder.session)
		}
	case "goal.moved":
		from, to := payloadGoalHolder(payload, "from"), payloadGoalHolder(payload, "to")
		if to.kind == "session" && to.session != "" {
			d.addSession(to.session, label, to.session)
		}
		if from.kind == "session" && from.session != "" {
			d.addSession(from.session, label, from.session)
		}
	case "goal.ended", "goal.stopped":
		switch stored.kind {
		case "session":
			d.addSession(stored.session, label, stored.session)
		case "architect_role":
			role := goalArchitectRole(event)
			d.addRole(role, label, role)
		default:
			return fmt.Errorf("%s goal %q does not belong to issue %s", event.Type, payloadString(payload, "goal_id"), *event.IssueKey)
		}
	}
	return nil
}

func addGoalCommentRoute(event model.Event, holder goalHolder, d *destinations) {
	const label = "publish comment to goal holder"
	switch holder.kind {
	case "session":
		d.addWorkingSession(holder.session, label, holder.session)
	case "architect_role":
		role := goalArchitectRole(event)
		before := len(d.list)
		d.addRole(role, label, role)
		if len(d.list) > before {
			d.list[before].goalCommentRole = true
		}
	}
}

func dropDuplicateGoalCommentRole(event *batchEvent, resolved map[string]roleResolution) {
	for index := range event.destinationsOf {
		dest := &event.destinationsOf[index]
		if !dest.goalCommentRole {
			continue
		}
		if goalCommentRoleDuplicates(resolved[dest.role], event.destinationsOf, event.delivered) {
			event.destinationsOf = slices.Delete(event.destinationsOf, index, index+1)
		}
		return
	}
}

// Role forwards and direct copies have different delivery keys.
func goalCommentRoleDuplicates(result roleResolution, selected []destination, delivered map[string]struct{}) bool {
	if result.err != nil || result.resolution.State != roles.Live {
		return false
	}
	subject := contracts.LegacyAgentSubject(result.resolution.Holder)
	if _, direct := delivered[subject]; direct {
		return true
	}
	for i := range selected {
		if selected[i].subject == subject {
			return true
		}
	}
	return false
}
