package live

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/natscred"
)

// Operator sends the sign-in service the two requests about the old path that are the operator's alone. Each
// error is a sessionmove.Refused or a sessionmove.Unanswered.
type Operator struct{ signIn *signIn }

// NewOperator is the operator at the sign-in service at base, with the token that reader gives.
func NewOperator(base string, reader natscred.TokenReader) (Operator, error) {
	signIn, err := newSignIn(base, reader)
	return Operator{signIn}, err
}

// EndSession ends a session on the old path, for reason, and answers since when it has ended. The same
// request again answers the first end.
func (o Operator) EndSession(ctx context.Context, sessionID, reason string) (time.Time, error) {
	var answer struct {
		Session string    `json:"session"`
		Path    string    `json:"path"`
		EndedAt time.Time `json:"ended_at"`
	}
	if err := o.signIn.ask(ctx, http.MethodPost, sessions+url.PathEscape(sessionID)+"/end", map[string]string{"reason": reason}, &answer); err != nil {
		return time.Time{}, err
	}
	if answer.Session != sessionID || answer.Path != sessionmove.PathEnded || answer.EndedAt.IsZero() {
		return time.Time{}, &sessionmove.Unanswered{Err: errors.New("its answer is not the end of this session")}
	}
	return answer.EndedAt, nil
}

// ResumeOldPath takes the end of the stack's old path back, and answers who changed it last and when: "" and
// the zero time where the old path has never ended.
func (o Operator) ResumeOldPath(ctx context.Context) (by string, at time.Time, err error) {
	var answer struct {
		Ended     *bool     `json:"ended"`
		ChangedAt time.Time `json:"changed_at"`
		ChangedBy string    `json:"changed_by"`
	}
	if err := o.signIn.ask(ctx, http.MethodPut, "/v1/nats/old-path", map[string]bool{"ended": false}, &answer); err != nil {
		return "", time.Time{}, err
	}
	if answer.Ended == nil || *answer.Ended {
		return "", time.Time{}, &sessionmove.Unanswered{Err: errors.New("its answer does not say that the old path goes on")}
	}
	return answer.ChangedBy, answer.ChangedAt, nil
}
