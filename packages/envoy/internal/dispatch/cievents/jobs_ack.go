package cievents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

func init() { Register(WorkflowJobAckHandler()) }

// WorkflowJobAckHandler acknowledges workflow_job messages (effect ci_job_ack) and writes nothing:
// this build applies the kind nowhere, and a kind arriving about 30 times a second at the busiest
// hour would fill ci_event_parked if it were parked (plan D6). W1-D's and W2-E4's handlers apply it
// from their releases on, beside this one, with no replay.
func WorkflowJobAckHandler() Handler {
	return Handler{
		Kind: contracts.GithubWorkflowJob, Effect: "ci_job_ack", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) { return Applied{}, nil },
	}
}
