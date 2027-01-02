package service

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsversion"
)

// OldBlockGetFix is the member of the hub's rule that fan-out needs: without it each numbered get of an
// old message reads its whole block, and fan-out reads the log that way.
const OldBlockGetFix = "fix-numbered-old-block-get"

func (s *Service) checkBuild(ctx context.Context, conn *nats.Conn) (natsversion.HubBuild, error) {
	if err := s.newGate(func() *nats.Conn { return conn }).Serving(ctx); err != nil {
		return natsversion.HubBuild{}, err
	}
	build, err := bus.HubBuildOf(ctx, conn)
	if err != nil {
		return natsversion.HubBuild{}, fmt.Errorf("%w: %w", natsversion.ErrHubUnread, err)
	}
	if !s.rule.Carries(build, OldBlockGetFix) {
		return natsversion.HubBuild{}, fmt.Errorf("%w: no listed build is nats-server %q at commit %q with %s", natsversion.ErrHubNotFixed, build.Version, build.GitCommit, OldBlockGetFix)
	}
	return build, nil
}
