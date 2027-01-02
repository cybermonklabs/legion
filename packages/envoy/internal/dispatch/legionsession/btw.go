package legionsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

var (
	ErrForbidden           = errors.New("the asker may not fork this session")
	ErrSideQuestionTimeout = errors.New("the side question did not finish before its deadline")
	ErrSessionEnded        = errors.New("the harness session has ended")
)

type BTWQuestion struct {
	Question, DeliveryID, ActingFor string
	Deadline                        time.Duration
}

// BTW asks a one-turn fork; no tool or MCP grant crosses from Dispatch into the fork.
func (c *ACPClient) BTW(ctx context.Context, target uuid.UUID, q BTWQuestion) (legionacp.BTWResult, error) {
	if target == uuid.Nil || strings.TrimSpace(q.Question) == "" || strings.TrimSpace(q.ActingFor) == "" || q.Deadline < 0 {
		return legionacp.BTWResult{}, errors.New("BTW requires a session, a question and its asker, and a non-negative time bound")
	}
	ms := q.Deadline.Milliseconds()
	if q.Deadline > 0 && ms == 0 {
		ms = 1
	}
	params := struct {
		legionacp.BTWParams
		Meta acp.Meta `json:"_meta"`
	}{legionacp.BTWParams{SessionID: target.String(), Question: q.Question, DeliveryID: q.DeliveryID, DeadlineMS: ms},
		acp.Meta{legionacp.KeyActingFor: jsonValue(q.ActingFor)}}
	var out legionacp.BTWResult
	var err error
	if q.DeliveryID != "" {
		out, err = request[legionacp.BTWResult](ctx, c, legionacp.MethodBTW, params)
	} else {
		// Without a stable caller key the gateway mints one; repeating the call would create another fork.
		var p peer
		p, err = c.connect(ctx, ignoreNotification)
		if err == nil {
			defer p.close()
			out, err = acp.SendRequest[legionacp.BTWResult](p.rpc, ctx, legionacp.MethodBTW, params)
			err = p.error(ctx, legionacp.MethodBTW, err)
		}
	}
	if err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case legionacp.ErrForbidden:
				err = ErrForbidden
			case legionacp.ErrBTWTimeout:
				err = ErrSideQuestionTimeout
			case legionacp.ErrSessionEnded:
				err = ErrSessionEnded
			}
		} else if errors.Is(err, context.DeadlineExceeded) {
			err = ErrSideQuestionTimeout
		}
		return legionacp.BTWResult{}, err
	}
	fork, err := uuid.Parse(out.SessionID)
	if err != nil || fork == uuid.Nil || fork == target || out.Seq <= 0 {
		return legionacp.BTWResult{}, errors.New("the harness did not identify a completed fork")
	}
	if out.Code != "done" {
		return legionacp.BTWResult{}, fmt.Errorf("the side question's fork ended with code %q", out.Code)
	}
	if strings.TrimSpace(out.Answer) == "" {
		return legionacp.BTWResult{}, errors.New("the side question's fork did not answer")
	}
	return out, nil
}
