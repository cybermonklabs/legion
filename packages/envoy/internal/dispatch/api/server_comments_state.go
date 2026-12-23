package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type serverCommentsState struct {
	beforeCommentCommit func(ctx context.Context, events []model.Event) error
	mentionLookupBound  func(target string) time.Duration
	mentions            *mentionSender
}
