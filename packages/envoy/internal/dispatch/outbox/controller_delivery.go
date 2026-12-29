package outbox

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func routineRoleDelivery(item contracts.Envelope) bool {
	lane, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	if !ok {
		return false
	}
	claim, err := contracts.RoleClaimOf(lane)
	return err == nil && bus.IsRoutineDispatchRoleCopy(item, claim.Role)
}

func publishAutomaticCopy(ctx context.Context, deps Deps, holder, subject string, item contracts.Envelope, messageID string) <-chan error {
	publisher, ok := deps.Publisher.(interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error)
	})
	if !ok {
		return failedAnswer(fmt.Errorf("the outbox publisher cannot reserve delivery for %s", holder))
	}
	answer := make(chan error, 1)
	go func() {
		_, err := publisher.PublishAutomaticEnvelope(ctx, holder, subject, item, messageID, bus.Keep{})
		answer <- err
	}()
	return answer
}
