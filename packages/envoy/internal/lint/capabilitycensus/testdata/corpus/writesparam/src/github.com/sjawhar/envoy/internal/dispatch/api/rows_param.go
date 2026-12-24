package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/timeouts"
)

// judgeParam judges a step of POST /api/v2/writes/param: it bounds a statement of a batch by each
// of package timeouts' forms and gives the bound back.
func (s *server) judgeParam(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	b := &pgx.Batch{}
	restore := timeouts.QueueBound(b, time.Second)
	restore()
	restore = timeouts.QueueSessionBound(b, time.Second)
	restore()
	restore = timeouts.QueueRepinned(b, time.Second)
	restore()
	restore = timeouts.QueueUnpinned(b, time.Second)
	restore()
	if err := readCaseKeys(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	if err := readLeafCaseKeys(ctx, q, step.key == ""); err != nil {
		return nil, err
	}
	return nil, nil
}
