package outbox

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
)

type placedNotices struct {
	events  []*batchEvent
	notices []access.Notice
}

func (n *placedNotices) add(event *batchEvent) error {
	if !event.anyPrivate {
		return nil
	}
	agents, err := contracts.FindDispatchAgents([]byte(event.item.Payload))
	if err != nil {
		return fmt.Errorf("read the agents that the event names: %w", err)
	}
	if len(agents.Placed()) > 0 {
		n.events = append(n.events, event)
		n.notices = append(n.notices, access.Notice{Agents: agents, Project: event.project()})
	}
	return nil
}

func (n *placedNotices) hideOrigins(ctx context.Context, deps Deps) {
	if len(n.events) == 0 {
		return
	}
	frames, err := access.NoticesWithoutHiddenOrigins(ctx, deps.Store.Pool, n.notices)
	if err != nil {
		deps.log().Warn("dispatch outbox: notices leave without the origins of their agents, since it could not be read which of them work in a private project",
			"events", len(n.events), "error", err)
	}
	for index, event := range n.events {
		event.item.Payload = string(frames[index])
	}
}
