package outbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	issued, architect, terminal bool
	holder, pinned              string
	targetKind, targetRef       string
	reason                      string
	publisher                   uuid.UUID
	fallback                    bool
}

const goalWakeSession = `case
	when $3 or w.holder_session = '' then (
		select g.holder_session from dispatch_goals g
		where g.goal_id = w.goal_id and g.issue_key = w.issue_key and g.holder_kind = 'session'
	)
	else w.holder_session
end`

const goalWakeSessionRow = `w.event_id = $1 and w.issue_key = $2 and not w.architect_route`

const pinTimedGoalWake = `
	update plan_goal_wakes w
	set delivery_session = coalesce(w.delivery_session, ` + goalWakeSession + `)
	where ` + goalWakeSessionRow + `
	  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
	returning w.delivery_session`

const readTerminalGoalWakeSession = `
	select ` + goalWakeSession + ` from plan_goal_wakes w where ` + goalWakeSessionRow

const pinTerminalGoalWake = `
	update plan_goal_wakes w set delivery_session = $6
	where ` + goalWakeSessionRow + `
	  and coalesce(w.delivery_session, ` + goalWakeSession + `) = $6
	  and exists (select 1 from duty_holds where name = $4 and holder = $5 and expires_at > now())
	returning w.delivery_session`

func resolveGoalWake(ctx context.Context, deps Deps, item *batchEvent, publisher uuid.UUID) (*destinations, error) {
	event, wake := item.event, item.routing.wake
	d := &destinations{seen: map[string]struct{}{}, delivered: item.delivered}
	if !wake.issued || event.IssueKey == nil || event.Project == "" {
		return d, fmt.Errorf("goal wake %d has no issued route for its issue", event.ID)
	}
	if wake.terminal && !item.due {
		return d, nil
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
	// An unpinned timed wake may owe either session. Keep the owner's later sends behind it
	// if the recipient is unknown, including while this wake is backed off.
	item.incomplete = !wake.terminal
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
	// NATS can store the wake before Dispatch records the send, so its authorized
	// recipient must be pinned first. A denied terminal wake does not pin anyone.
	var recipient *string
	err := deps.lanes.statement(func() error {
		if wake.terminal {
			item.routing.wake.publisher, item.routing.wake.fallback = publisher, gone
			return deps.Store.Pool.QueryRow(ctx, readTerminalGoalWakeSession, event.ID, *event.IssueKey, gone).Scan(&recipient)
		}
		return deps.Store.Pool.QueryRow(ctx, pinTimedGoalWake, event.ID, *event.IssueKey, gone, publisherHold, publisher).Scan(&recipient)
	})
	if err != nil {
		return d, fmt.Errorf("choose goal wake %d's recipient: %w", event.ID, err)
	}
	if recipient == nil || *recipient == "" {
		return d, fmt.Errorf("goal wake %d has no session-held goal", event.ID)
	}
	d.addSession(*recipient, label, *recipient)
	item.incomplete = false
	return d, nil
}

func goalWakeTargetProject(ctx context.Context, q store.Queryer, wake goalWakeRoute) (project string, err error) {
	var row pgx.Row
	switch wake.targetKind {
	case "issue":
		row = q.QueryRow(ctx, `
			select project_key from issues where key = $1`, wake.targetRef)
	case "ask":
		row = q.QueryRow(ctx, `
			select coalesce(i.project_key, ar.project_key) from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where a.id = $1 and coalesce(i.project_key, ar.project_key) is not null`, wake.targetRef)
	case "pull_request":
		repo, number, ok := model.SplitGoalWakePullRequestRef(wake.targetRef)
		if !ok {
			return "", nil
		}
		row = q.QueryRow(ctx, `
			select min(i.project_key) from pull_request_heads h
			left join issues i on i.key = h.issue_key and h.attribution_complete
			where lower(h.repo) = $1 and h.number = $2
			having count(*) = 1 and count(i.key) = 1`, repo, number)
	default:
		return "", nil
	}
	err = row.Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return project, err
}

func authorizeTerminalGoalWake(ctx context.Context, deps Deps, item *batchEvent, dest *destination) error {
	wake := item.routing.wake
	var project string
	if err := deps.lanes.statement(func() error {
		var err error
		project, err = goalWakeTargetProject(ctx, deps.Store.Pool, wake)
		return err
	}); err != nil {
		return fmt.Errorf("read the wait target's project: %w", err)
	}
	if project == "" {
		return errors.New("the wait target has no proven project")
	}
	crossProject := project != item.event.Project
	// Pull request attribution can move to another project while a role copy is kept.
	dest.sessionOnly = crossProject || wake.targetKind == "pull_request"
	if dest.role == "" || dest.sessionOnly {
		if deps.WakeRecipient == nil {
			return errors.New("no verified wake recipient lookup")
		}
		recipient := dest.id
		if dest.role != "" {
			forward := dest.forward
			if forward == nil || forward.err != nil || forward.keptFor != "" || forward.skip != "" || forward.holder == "" {
				return errors.New("the role has no confirmed current holder for this wait")
			}
			recipient = forward.holder
		}
		entry, found, err := deps.WakeRecipient(ctx, recipient, dest.role)
		if err != nil {
			return fmt.Errorf("confirm the wake recipient: %w", err)
		}
		if !found || entry.SessionID != recipient {
			return errors.New("the wake recipient has no confirmed registration")
		}
		if crossProject {
			if deps.ResolveWakeViewer == nil {
				return errors.New("no wake recipient access resolver")
			}
			actor, ok := wakeRecipientActor(recipient, entry.Principal, entry.Projects)
			if !ok {
				return errors.New("the wake recipient has no confirmed project credential")
			}
			var viewer model.Viewer
			if err := deps.lanes.statement(func() error {
				var err error
				viewer, err = deps.ResolveWakeViewer(ctx, deps.Store.Pool, actor)
				return err
			}); err != nil {
				return fmt.Errorf("resolve the wake recipient's project access: %w", err)
			}
			if !slices.Contains(viewer.Sees, project) {
				return errors.New("the wake recipient does not see the wait target's project")
			}
		}
	}
	payload, ok := item.event.Payload.(map[string]any)
	if !ok || wake.reason == "" {
		return errors.New("the issued terminal wake has no payload or reason")
	}
	if !wake.architect && wake.pinned == "" {
		if err := deps.lanes.statement(func() error {
			var pinned string
			return deps.Store.Pool.QueryRow(ctx, pinTerminalGoalWake, item.event.ID, *item.event.IssueKey,
				wake.fallback, publisherHold, wake.publisher, dest.id).Scan(&pinned)
		}); err != nil {
			return fmt.Errorf("pin the authorized wake recipient: %w", err)
		}
	}
	event := item.event
	notice := maps.Clone(payload)
	notice["reason"] = wake.reason
	event.Payload = notice
	next, err := envelope(event, item.slug)
	if err != nil {
		return err
	}
	if dest.sessionOnly {
		// The stored subject is the one checked agent. An agent or role envelope topic
		// would let the listener copy the reason at handover without checking the target.
		next.Topic = contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)
	}
	item.item = next
	return nil
}

// Only registered broker principals prove a Dispatch credential. Named and consented
// principals carry their project or sign-in beside the login, not as part of it.
func wakeRecipientActor(sessionID, principal string, projects []string) (model.Actor, bool) {
	kind, subject, ok := strings.Cut(principal, ":")
	if !ok || subject == "" {
		return model.Actor{}, false
	}
	actor := model.Actor{
		Kind: "session", ID: sessionID, Credential: &model.Credential{Session: sessionID, Projects: projects},
	}
	switch kind {
	case "person":
		actor.Owner = &subject
	case "named":
		list, person, ok := strings.Cut(subject, ":")
		if !ok || person == "" || list != strings.Join(projects, ",") {
			return model.Actor{}, false
		}
		actor.Owner = &person
	case "consented":
		person, signIn, ok := strings.Cut(subject, ":")
		if !ok || person == "" || signIn == "" {
			return model.Actor{}, false
		}
		actor.Owner = &person
	case "service":
		actor.Service = &subject
	default:
		return model.Actor{}, false
	}
	return actor, true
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
