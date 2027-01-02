package programcalls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
)

var errAgentUnread = errors.New("the listener cannot read now whether Legion's registry names the session")

type agentRead struct {
	entry *legionagents.Entry
	err   error
}

func (r agentRead) rights() rights {
	if r.entry == nil {
		return rights{}
	}
	project, ok := contracts.IssueProject(r.entry.Issue)
	if !ok {
		claim, _ := contracts.RoleClaimOf(r.entry.RoleToken)
		project = claim.Project
	}
	if project == "" || project == contracts.NoProject {
		return rights{}
	}
	return rights{projects: []string{project}, known: true}
}

func (c *call) rightsOf(ctx context.Context, sessionID string, last *listEntry) rights {
	if last != nil {
		return last.rights()
	}
	return c.agentOf(ctx, sessionID).rights()
}

func (c *call) sendsToNone(ctx context.Context, sessionID string) (bool, error) {
	hidden, err := c.looksLikeNone(ctx, sessionID)
	if err != nil || !hidden {
		return false, err
	}
	agent := c.agentOf(ctx, sessionID)
	if agent.err != nil {
		return false, agent.err
	}
	if last, err := c.listOf(ctx, sessionID); err != nil || last != nil {
		return true, nil
	}
	return c.hold.over(sessionID).hides(agent.rights())
}

func (c *call) agentOf(ctx context.Context, sessionID string) agentRead {
	c.mu.Lock()
	read, made := c.agents[sessionID]
	c.mu.Unlock()
	if made {
		return read
	}
	read.entry, read.err = c.readAgent(ctx, sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agents[sessionID] = read
	return read
}

func (f *Front) readAgent(ctx context.Context, sessionID string) (*legionagents.Entry, error) {
	ctx, cancel := clock.WithShownTimeout(f.clock, ctx, sessionReadTimeout)
	defer cancel()
	const bucket = bus.LegionAgentBucket
	stored, err := bus.LastValue(ctx, bus.TransferReads(f.client), "KV_"+bucket, "$KV."+bucket+"."+legionagents.SessionKey(sessionID))
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return nil, nil
	case err != nil:
		return nil, f.agentUnread(sessionID, err)
	case stored.Seq == 0 || stored.Marker:
		return nil, nil
	}
	entry, err := legionagents.DecodeEntry(sessionID, stored.Data)
	if err == nil && entry.SessionID != sessionID {
		err = fmt.Errorf("%w: it names the session %q", legionagents.ErrMalformedRecord, entry.SessionID)
	}
	if err != nil {
		return nil, f.agentUnread(sessionID, err)
	}
	return &entry, nil
}

func (f *Front) agentUnread(sessionID string, err error) error {
	f.logger.Warn("listener could not read whether Legion's registry names the recipient of a message",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return errAgentUnread
}
