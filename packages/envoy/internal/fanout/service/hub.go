package service

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

// OldBlockGetFix is the member of the hub's rule for a build that reads an old message by its number without its
// whole block. Fan-out reads old mail that way, so on a build that is not listed with it such a reading can be slow.
// It goes on there with an alarm, since a missing entry in the list must not stop all mail.
const OldBlockGetFix = "fix-numbered-old-block-get"

func (s *Service) checkBuild(ctx context.Context, conn *nats.Conn) (natsversion.HubBuild, error) {
	if err := s.newGate(func() *nats.Conn { return conn }).Serving(ctx); err != nil {
		return natsversion.HubBuild{}, err
	}
	build, err := bus.HubBuildOf(ctx, conn)
	if err != nil {
		return natsversion.HubBuild{}, fmt.Errorf("%w: %w", natsversion.ErrHubUnread, err)
	}
	return build, nil
}

func (s *Service) noteListed(at *servers, builds ...natsversion.HubBuild) {
	unlisted := 0.0
	for _, build := range builds {
		if !s.rule.Carries(build, OldBlockGetFix) {
			unlisted = 1
			s.logger.Warn("the list of builds does not name this nats-server as one that reads an old message without its whole block, and fan-out goes on",
				"servers", at.name, "version", build.Version, "commit", build.GitCommit, "member", OldBlockGetFix)
		}
	}
	s.series.unlisted.Set(unlisted, at.name)
}
