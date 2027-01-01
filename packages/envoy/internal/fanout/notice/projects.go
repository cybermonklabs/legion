package notice

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	fanoutlook "github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
)

const (
	agentStream  = "KV_" + bus.LegionAgentBucket
	agentSession = "$KV." + bus.LegionAgentBucket + ".session."
)

// Projects reads Legion's agent registry at its stream's leader, since another replica can lack the entry of a
// private project's session, which would then be woken in public.
type Projects struct{ leader *fanoutlook.StreamLeader }

// NewProjects reads the registry through js, and never makes it.
func NewProjects(js jetstream.JetStream) *Projects {
	return &Projects{leader: fanoutlook.NewStreamLeader(js, agentStream)}
}

// Project reads the token of the project whose daemon runs session, "" only where the registry has no entry for
// it. An entry that cannot be used is an error, since its session can belong to a private project.
func (p *Projects) Project(ctx context.Context, session string) (string, error) {
	stored, err := p.leader.Newest(ctx, agentSession+session)
	if errors.Is(err, nats.ErrMsgNotFound) || err == nil && isDeleted(stored.Header) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("notice: read the project of %s: %w", session, err)
	}
	entry, err := legionagents.DecodeEntry(session, stored.Data)
	if err == nil && entry.SessionID != session {
		err = fmt.Errorf("%w: it names the session %q", legionagents.ErrMalformedRecord, entry.SessionID)
	}
	if err == nil {
		err = legionagents.ValidateProject(entry.LegionProject)
	}
	if err != nil {
		return "", fmt.Errorf("notice: read the project of %s: %w", session, err)
	}
	return entry.LegionProject, nil
}
