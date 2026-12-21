package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

const withheldLog = "dispatch outbox: a destination is withheld: its session does not see the event's project"
const heldUnseen = "the role's holder does not see the event's project"
const heldStateProjectSight = "project_sight"

var errRoleNeedsProjectSight = errors.New("the role has no live holder whose project sight can be checked")

// The listener's shared lane cannot check project sight for its next holder.
func (f *roleForward) requireKnownHolder() {
	if f.keptFor != "" {
		f.keptFor = ""
		f.heldState = heldStateProjectSight
		f.err = errRoleNeedsProjectSight
	}
}

func (l *lookups) sees(session, project string) bool {
	return l.sight.Sees(session, project)
}

func readLookups(ctx context.Context, deps Deps, want *wanted) (*lookups, error) {
	var found *lookups
	err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, deps.Store.Pool, want)
		if err != nil || len(want.projects) == 0 {
			return err
		}
		found.addSightSessions(want.sessions)
		found.sight, err = accessrule.ReadSessionSight(ctx, deps.Store.Pool, slices.Sorted(maps.Keys(want.sessions)), slices.Sorted(maps.Keys(want.projects)))
		return err
	})
	return found, err
}

func (l *lookups) addSightSessions(sessions map[string]struct{}) {
	for _, lists := range [...]map[string][]string{l.asks, l.documents, l.primaries} {
		for _, list := range lists {
			for _, id := range list {
				sessions[id] = struct{}{}
			}
		}
	}
	for _, recipients := range l.threads {
		for _, recipient := range recipients {
			sessions[recipient.sessionID] = struct{}{}
		}
	}
	for _, authors := range [...]map[string]json.RawMessage{l.roots, l.messages} {
		for _, raw := range authors {
			var actor model.Actor
			if json.Unmarshal(raw, &actor) == nil && actor.Kind == "session" {
				sessions[actor.ID] = struct{}{}
			}
		}
	}
}

func (d *destinations) withheld(session, route string) bool {
	if d.project == "" || d.look.sees(session, d.project) {
		return false
	}
	if _, logged := d.withheldFrom[session]; !logged {
		if d.withheldFrom == nil {
			d.withheldFrom = make(map[string]struct{})
		}
		d.withheldFrom[session] = struct{}{}
		slog.Info(withheldLog, "event", d.eventID, "project", d.project, "session", session, "route", route)
	}
	return true
}

func readSight(ctx context.Context, deps Deps, sessions, projects []string) (accessrule.SessionSight, error) {
	var sight accessrule.SessionSight
	err := deps.lanes.statement(func() error {
		var err error
		sight, err = accessrule.ReadSessionSight(ctx, deps.Store.Pool, sessions, projects)
		return err
	})
	return sight, err
}

func (f *roleForward) reachesHolder() bool {
	return f.holder != "" && f.keptFor == "" && f.skip == "" && f.err == nil
}

func (f *roleForward) judgeSight(sees bool, err error, project string, eventID int64) {
	switch {
	case err != nil:
		f.heldState = heldStateUnresolved
		f.err = fmt.Errorf("read the sight of role holder %s for event %d: %w", f.holder, eventID, err)
	case !sees:
		f.skip = heldUnseen
		slog.Info(withheldLog, "event", eventID, "project", project, "session", f.holder)
	}
}

func withholdUnseenHolders(ctx context.Context, deps Deps, events []*batchEvent) {
	var pending []struct {
		forward *roleForward
		event   *batchEvent
	}
	var holders, projects map[string]struct{}
	for _, event := range events {
		if !event.judgeSight || event.event.Project == "" {
			continue
		}
		for _, dest := range event.destinationsOf {
			if dest.forward == nil {
				continue
			}
			dest.forward.requireKnownHolder()
			if !dest.forward.reachesHolder() {
				continue
			}
			if holders == nil {
				holders, projects = make(map[string]struct{}), make(map[string]struct{})
			}
			holders[dest.forward.holder], projects[event.event.Project] = struct{}{}, struct{}{}
			pending = append(pending, struct {
				forward *roleForward
				event   *batchEvent
			}{dest.forward, event})
		}
	}
	if len(pending) == 0 {
		return
	}
	read, err := readSight(ctx, deps, slices.Sorted(maps.Keys(holders)), slices.Sorted(maps.Keys(projects)))
	for _, p := range pending {
		project, eventID := p.event.event.Project, p.event.event.ID
		p.forward.judgeSight(read.Sees(p.forward.holder, project), err, project, eventID)
	}
}

func withholdFromUnseenHolder(ctx context.Context, deps Deps, f *roleForward, eventID int64, project string) {
	if project == "" || !f.reachesHolder() {
		return
	}
	sight, err := readSight(ctx, deps, []string{f.holder}, []string{project})
	f.judgeSight(sight.Sees(f.holder, project), err, project, eventID)
}

func readFallbackSight(ctx context.Context, deps Deps, copies []fallbackCopy, events map[int64]fallbackEvent) (accessrule.SessionSight, error) {
	var sessions, projects map[string]struct{}
	for _, copy := range copies {
		event := events[copy.eventID]
		id, own := strings.CutPrefix(copy.destination, contracts.AgentTopicPrefix)
		if !own || id == "" || !event.judgeSight || event.event.Project == "" {
			continue
		}
		if sessions == nil {
			sessions, projects = make(map[string]struct{}), make(map[string]struct{})
		}
		sessions[id], projects[event.event.Project] = struct{}{}, struct{}{}
	}
	if len(sessions) == 0 {
		return accessrule.SessionSight{}, nil
	}
	return readSight(ctx, deps, slices.Sorted(maps.Keys(sessions)), slices.Sorted(maps.Keys(projects)))
}
