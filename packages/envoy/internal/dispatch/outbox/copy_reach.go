package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

type copyVerdict struct {
	allowed bool
	err     error
}

type copyReach struct {
	ctx         context.Context
	event       model.Event
	writerJudge func(context.Context, model.Actor, *string, *string) func(model.Route) (bool, error)
	judge       func(model.Route) (bool, error)
	judged      map[model.Route]copyVerdict
	logger      *slog.Logger
	sends       bool
}

func newCopyReach(ctx context.Context, deps Deps, event model.Event, sends bool) *copyReach {
	if deps.WriterJudge == nil {
		return nil
	}
	return &copyReach{ctx: ctx, event: event, writerJudge: deps.WriterJudge, logger: deps.log(), sends: sends}
}

// Stored routes can outlive the writer's access, so a copy uses the event's author and current policy.
func (c *copyReach) allows(subject, way string) (bool, error) {
	if c == nil {
		return true, nil
	}
	kind := "session"
	id, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !ok {
		kind = "role"
		id, ok = strings.CutPrefix(subject, contracts.RoleTopicPrefix)
		if !ok {
			return true, nil
		}
	}
	if id == "" || strings.ContainsAny(id, "*>") || strings.ContainsFunc(id, unicode.IsSpace) {
		return false, nil
	}
	if strings.Contains(id, ".") {
		// Only role subjects can name a single destination with a project prefix.
		if _, _, legacy := contracts.CanonicalRole(id); kind != "role" || legacy {
			return false, nil
		}
	}
	route := model.Route{Kind: kind, ID: id}
	if verdict, ok := c.judged[route]; ok {
		return verdict.allowed, verdict.err
	}
	if c.judge == nil {
		// The API's pool must not inherit the scan's mark, which another batch may hold.
		c.judge = c.writerJudge(poolguard.ForConcurrentWorker(c.ctx), c.event.Actor, c.event.IssueKey, c.event.ArtifactID)
		c.judged = make(map[model.Route]copyVerdict)
	}
	allowed, err := c.judge(route)
	if err != nil {
		err = fmt.Errorf("judge whether the writer of event %d may reach %s:%s: %w", c.event.ID, route.Kind, route.ID, err)
	} else if !allowed {
		message := "dispatch outbox: an event's copy to a route its writer may not reach is not sent"
		if !c.sends {
			message = "dispatch outbox: an event's copy to a route its writer may not reach is left out of the write's recipients"
		}
		c.logger.Info(message, "event", c.event.ID, "type", c.event.Type, "route", route.Kind+":"+route.ID, "way", way)
	}
	verdict := copyVerdict{allowed: allowed && err == nil, err: err}
	c.judged[route] = verdict
	return verdict.allowed, verdict.err
}
