package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// copyReach judges, for one event, whether the event's writer may reach a route the event would be
// sent to because something stored names it: the owner's route (addRoute), an ask's follower row
// (addFollowerRoutes), a session a comment's thread or document names - a writer there, a
// follower, a credited author - and the session a follow or an unfollow names (addAuthorRoutes),
// by the rule a message to the route is held to (Deps.WriterReaches). Anyone who may reach a
// session may store such a route to it, a session may write in a thread of a project its later
// writers may not reach, and a follower row may predate the follow routes' own check or outlive
// its writer's reach, so the copy is judged by the writer of the text it carries, when it is sent.
// A route its writer
// may not reach is no error: its copy is left out of the event's destinations for good, with one
// line naming the event, the route and the way it came, and the event publishes the rest. A
// judgment that fails is the event's error, which ends its destinations there and backs it off as
// a failed lookup does (eventDestinations). Each route is judged once per event, so a selection
// made again reads no listener twice.
type copyReach struct {
	ctx    context.Context
	deps   Deps
	event  model.Event
	sends  bool
	judged map[model.Route]bool
}

// newCopyReach is the copyReach of event, nil where deps judges nothing (Deps.WriterReaches).
// sends is whether the selection is the one the event is sent by; a write's answer of its
// recipients (SelectWriteDestinations) sends nothing, and its line says the copy is left out of
// that answer rather than not sent.
func newCopyReach(ctx context.Context, deps Deps, event model.Event, sends bool) *copyReach {
	if deps.WriterReaches == nil {
		return nil
	}
	// The judgment reads the API server's pool, never the outbox's, so it runs on a mark of its
	// own rather than the scan's one, which a sibling batch's cursor or transaction may hold
	// (lease.go's scan): on that mark each of its reads would be refused as a second connection
	// of one caller, and the event held back for a refusal of nothing it asked.
	return &copyReach{ctx: poolguard.ForConcurrentWorker(ctx), deps: deps, event: event, sends: sends, judged: map[model.Route]bool{}}
}

// reaches reports whether the event's copy goes to route; way names, for the line of a copy left
// out, how the event came to name the route. A nil copyReach judges nothing.
func (c *copyReach) reaches(route model.Route, way string) (bool, error) {
	if c == nil {
		return true, nil
	}
	if reached, judged := c.judged[route]; judged {
		return reached, nil
	}
	reached, err := c.deps.WriterReaches(c.ctx, c.event.Actor, c.event.IssueKey, c.event.ArtifactID, route)
	if err != nil {
		return false, fmt.Errorf("judge whether the writer of event %d may reach %s:%s: %w", c.event.ID, route.Kind, route.ID, err)
	}
	c.judged[route] = reached
	if !reached {
		message := "dispatch outbox: an event's copy to a route its writer may not reach is not sent"
		if !c.sends {
			message = "dispatch outbox: an event's copy to a route its writer may not reach is left out of the write's recipients"
		}
		c.deps.log().Info(message, "event", c.event.ID, "type", c.event.Type, "route", route.Kind+":"+route.ID, "way", way)
	}
	return reached, nil
}

// session is reaches for the session route of sessionID.
func (c *copyReach) session(sessionID, way string) (bool, error) {
	return c.reaches(model.Route{Kind: "session", ID: sessionID}, way)
}
