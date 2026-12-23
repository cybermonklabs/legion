package cievents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

func init() { Register(WorkflowJobAckHandler()) }

func WorkflowJobAckHandler() Handler {
	return Handler{
		Kind: contracts.GithubWorkflowJob, Effect: "ci_job_ack", Version: 1,
		Apply: func(context.Context, pgx.Tx, Message) (Applied, error) { return Applied{}, nil },
	}
}
