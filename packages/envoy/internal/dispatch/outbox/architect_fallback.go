package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type architectRecipient struct {
	session, project string
}

// A child event is already owned by its parent. Walk from that owner, not from its payload's child.
// A link to another project does not give that project's architect access to a private issue.
func loadArchitects(ctx context.Context, db store.Queryer, issues []string) (map[string][]architectRecipient, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
		with recursive chain as (
			select i.key as origin, i.key, i.parent_key, i.project_key as source_project,
			       i.project_key, p.visibility = 'public' as public, 0 as depth
			from issues i join projects p on p.key = i.project_key
			where i.key = any($1::text[])
			union all
			select c.origin, i.key, i.parent_key, c.source_project,
			       i.project_key, c.public, c.depth + 1
			from chain c join issues i on i.key = c.parent_key
			where c.depth < $2
		)
		select distinct on (c.origin) c.origin, h.session, c.project_key
		from chain c join issue_role_session_holders h on h.issue_key = c.key and h.role = 'architect'
		where c.project_key = c.source_project or c.public
		order by c.origin, c.depth, h.works_step desc, h.recorded_at desc, h.session collate "C" desc
	`, issues, refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("load architects: %w", err)
	}
	defer rows.Close()
	architects := make(map[string][]architectRecipient)
	for rows.Next() {
		var issue string
		var recipient architectRecipient
		if err := rows.Scan(&issue, &recipient.session, &recipient.project); err != nil {
			return nil, err
		}
		architects[issue] = []architectRecipient{recipient}
	}
	return architects, rows.Err()
}

// A former controller remains a document's credited author after the role and the binding end.
func loadControllerSessions(ctx context.Context, db store.Queryer, projects []string) (map[string][]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	return loadKeyedSessions(ctx, db, "controller sessions of projects", `
		select project_key, s.session
		from project_controllers c
		cross join lateral (values (c.session), (c.published_session)) s(session)
		where c.project_key = any($1::text[]) and s.session is not null
		union
		select e.project_key, s.session
		from events e
		cross join lateral (values (e.payload->>'session'), (e.payload->>'previous_session')) s(session)
		where e.project_key = any($1::text[]) and e.type = 'project.controller_changed'
		  and s.session is not null
	`, projects)
}

func (l *lookups) readControllerClaims(ctx context.Context, deps Deps) {
	if deps.RoleClaims == nil {
		return
	}
	for project := range l.controllerProjects {
		role := contracts.ControllerRoleToken(strings.ToLower(project))
		claim, err := deps.RoleClaims.RoleClaim(ctx, role)
		if err != nil {
			// A failed live read must not discard controller identities that Dispatch proved.
			l.failed["controller-role:"+project] = &unansweredRecipients{err: fmt.Errorf("read claim for %s: %w", role, err)}
		} else if claim.HolderSessionID != "" && !slices.Contains(l.controllers[project], claim.HolderSessionID) {
			l.controllers[project] = append(l.controllers[project], claim.HolderSessionID)
		}
	}
}

// architectFallback is populated only for a route that can owe a controller a copy. It observes
// the existing selection so that a thread writer, follower or explicit mention alone cannot add
// an architect. The original copy and the architect's copy settle independently.
type architectFallback struct {
	architectRecipient
	controllers   []string
	architectErr  error
	controllerErr error
	creditChecked bool
	selected      bool
}

func fallbackForEvent(event model.Event, route *string, look lookup) architectFallback {
	if event.IssueKey == nil || event.Project == "" {
		return architectFallback{}
	}
	var parentControllerRole bool
	var parentSession string
	switch event.Type {
	case "child.status", "child.added", "child.removed":
		if route == nil || *route == "" {
			return architectFallback{}
		}
		parsed, err := model.ParseRoute(*route)
		if err != nil {
			return architectFallback{}
		}
		switch parsed.Kind {
		case "role":
			claim, err := contracts.RoleClaimOf(parsed.ID)
			if err != nil || claim.Project == contracts.NoProject || claim.Role != contracts.ControllerRoleToken(strings.ToLower(claim.Project)) {
				return architectFallback{}
			}
			parentControllerRole = true
		case "session":
			parentSession = parsed.ID
		}
	case "comment.created", "comment.edited", "comment.deleted", "artifact.human_edited":
	default:
		return architectFallback{}
	}

	f := architectFallback{selected: parentControllerRole}
	f.architectRecipient, f.architectErr = look.architectOf(*event.IssueKey)
	// The collection pass has no answers. It must still record this lookup for the resolved pass.
	_, collecting := look.(*wanted)
	if !parentControllerRole && (collecting || f.session != "" || f.architectErr != nil) {
		f.controllers, f.controllerErr = look.controllerSessions(event.Project)
		if parentSession != "" {
			f.checkController(parentSession)
		}
	}
	if event.Actor.SameAs(model.Actor{Kind: "session", ID: f.session}) {
		return architectFallback{}
	}
	return f
}

func (f *architectFallback) checkController(session string) {
	f.creditChecked = true
	f.selected = f.selected || slices.Contains(f.controllers, session)
}

func (f *architectFallback) add(d *destinations) error {
	if f.selected {
		if f.architectErr != nil {
			return f.architectErr
		}
		if f.session != "" {
			d.addWorkingSession(f.session, "publish architect fallback to", f.session, f.project)
		}
	} else if f.creditChecked {
		return f.controllerErr
	}
	return nil
}

func (l *lookups) loadArchitectFallbacks(ctx context.Context, db store.Queryer, w *wanted) {
	if len(w.architects) == 0 {
		return
	}
	l.architects = make(map[string][]architectRecipient)
	_ = loadRecipients(ctx, db, loadArchitects, slices.Sorted(maps.Keys(w.architects)), "architect", l.architects, l.failed)
	if len(w.controllerProjects) == 0 || (len(l.architects) == 0 && len(l.failed) == 0) {
		return
	}
	l.controllerProjects = w.controllerProjects
	l.controllers = make(map[string][]string)
	_ = loadRecipients(ctx, db, loadControllerSessions, slices.Sorted(maps.Keys(w.controllerProjects)), "controller", l.controllers, l.failed)
}
