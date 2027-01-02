package envoy

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/listenerwire"
)

// ReadAnswerTerminal asks the listener for the terminal evidence of one earlier unkeyed answer
// (INFRA-204, "One answer"). It POSTs query to listenerwire.AnswerTerminalPath, which the listener
// takes from Dispatch's own identity alone, so the call is made on that identity and never on the
// shared token (listenerCall, identityAlone), and a client that presents no identity makes no call.
// The listener forwards the query to the Legion daemon of the session's project and answers 200 with
// an AnswerTerminalResult once the daemon answered, or 504 at the forward's deadline.
//
// Every refusal, every status but 200 and every answer that does not decode is an error that wraps
// ErrUnavailable: the outcome of the earlier answer is unknown, and the caller refuses the move. A
// 200 is returned as the listener gave it: the caller judges it (AnswerTerminalQuery.Matches and
// AnswerTerminalResult.ClaimRevision). Each read logs one line with the listener's status.
func (c *Client) ReadAnswerTerminal(ctx context.Context, query listenerwire.AnswerTerminalQuery) (listenerwire.AnswerTerminalResult, error) {
	if !c.presentsIdentity() {
		err := fmt.Errorf("%w: POST %s: %w", ErrUnavailable, listenerwire.AnswerTerminalPath, ErrNoListenerIdentity)
		c.logger.Error("dispatch: answer terminal evidence read", "status", 0, "session", query.Session,
			"attempt", query.Attempt, "error", err.Error())
		return listenerwire.AnswerTerminalResult{}, err
	}
	call := c.newCall(http.MethodPost, listenerwire.AnswerTerminalPath)
	call.identityAlone = true
	call.answers = "answer terminal evidence"
	var result listenerwire.AnswerTerminalResult
	status, refusal, err := call.ask(ctx, "", query, &result)
	switch {
	case err != nil:
	case refusal != nil:
		err = unavailableGetStatus(refusal)
	case status != http.StatusOK:
		err = fmt.Errorf("%w: POST %s returned %d", ErrUnavailable, listenerwire.AnswerTerminalPath, status)
	}
	if err != nil {
		c.logger.Warn("dispatch: answer terminal evidence read", "status", status, "session", query.Session,
			"attempt", query.Attempt, "error", err.Error())
		return listenerwire.AnswerTerminalResult{}, err
	}
	c.logger.Info("dispatch: answer terminal evidence read", "status", status, "session", query.Session,
		"attempt", query.Attempt, "daemon_status", result.Status, "claim_revision", result.ClaimRevision)
	return result, nil
}
