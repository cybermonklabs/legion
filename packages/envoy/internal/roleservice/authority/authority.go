// Package authority binds the canonical role-lease object boundary to a generation authority.
//
// It uses the current Backend contract for both Cloud Storage and Postgres and never provisions
// authority storage. An unclassified write error remains an unknown outcome. The serving anchor
// comes only from ReadToken's matching body, token and server creation time, never a current read.
package authority

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
)

// Object adapts either generation-authority backend without provisioning its store.
type Object struct {
	authority *rolegeneration.Authority
}

// New binds an already opened authority to the role-lease object boundary.
func New(a *rolegeneration.Authority) *Object { return &Object{authority: a} }

// Read returns the current body and its compare-and-set token.
func (o *Object) Read(ctx context.Context) (rolelease.GenerationCopy, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	copy, err := o.authority.Read(ctx)
	if err != nil {
		return rolelease.GenerationCopy{}, classify(err)
	}
	return rolelease.GenerationCopy{Body: fromBody(copy.Body), Token: copy.Token}, nil
}

// Replace conditions a whole-body write on the exact token read.
func (o *Object) Replace(ctx context.Context, read rolelease.GenerationCopy, next rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	previous, err := toBody(read.Body)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	body, err := toBody(next)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	if read.Token == "" {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: the read has no token", rolelease.ErrObjectRefused)
	}
	token, err := o.authority.Replace(ctx, rolegeneration.Copy{Body: previous, Token: read.Token}, body)
	if err != nil {
		switch {
		case errors.Is(err, rolegeneration.ErrNoObject), errors.Is(err, rolegeneration.ErrUnreadable),
			errors.Is(err, rolegeneration.ErrPrecondition), errors.Is(err, rolegeneration.ErrLowerGeneration),
			errors.Is(err, rolegeneration.ErrWriteRefused), errors.Is(err, rolegeneration.ErrMaxGeneration):
			return rolelease.GenerationCopy{}, classify(err)
		default:
			return rolelease.GenerationCopy{}, fmt.Errorf("%w: %w", rolelease.ErrAnswerLost, err)
		}
	}
	return rolelease.GenerationCopy{Body: fromBody(body), Token: token}, nil
}

// Anchor obtains the store's creation time of the exact serving body and token.
func (o *Object) Anchor(ctx context.Context, serving rolelease.GenerationCopy) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	if serving.Token == "" || serving.Body.State != rolelease.GenerationServing {
		return time.Time{}, fmt.Errorf("%w: the anchor needs a serving copy and token", rolelease.ErrObjectUnreadable)
	}
	copy, err := o.authority.ReadToken(ctx, serving.Token)
	if err != nil {
		return time.Time{}, classify(err)
	}
	read := rolelease.GenerationCopy{Body: fromBody(copy.Body), Token: copy.Token}
	if read.Token != serving.Token || !rolelease.KeepServing(serving.Body, read, nil) || copy.Created.IsZero() {
		return time.Time{}, fmt.Errorf("%w: the pinned version has a different body or token, or no creation time", rolelease.ErrObjectUnreadable)
	}
	return copy.Created, nil
}

func toBody(b rolelease.GenerationBody) (rolegeneration.Body, error) {
	if b.Generation > uint64(rolegeneration.MaxGeneration) || b.From != nil && *b.From > uint64(rolegeneration.MaxGeneration) {
		return rolegeneration.Body{}, fmt.Errorf("%w: generation or from is above 2^53-1", rolelease.ErrObjectRefused)
	}
	out := rolegeneration.Body{Generation: int64(b.Generation), RecoveryID: b.RecoveryID, State: rolegeneration.State(b.State), Stamp: b.Stamp}
	if b.From != nil {
		from := int64(*b.From)
		out.From = &from
	}
	return out, nil
}

func fromBody(b rolegeneration.Body) rolelease.GenerationBody {
	out := rolelease.GenerationBody{Generation: uint64(b.Generation), RecoveryID: b.RecoveryID, State: rolelease.GenerationState(b.State)}
	if b.From != nil {
		from := uint64(*b.From)
		out.From = &from
	}
	if b.Stamp != nil {
		stamp := *b.Stamp
		out.Stamp = &stamp
	}
	return out
}

func classify(err error) error {
	for _, pair := range []struct{ source, target error }{
		{rolegeneration.ErrNoObject, rolelease.ErrNoObject},
		{rolegeneration.ErrUnreadable, rolelease.ErrObjectUnreadable},
		{rolegeneration.ErrPrecondition, rolelease.ErrObjectConflict},
		{rolegeneration.ErrLowerGeneration, rolelease.ErrLowerGeneration},
		{rolegeneration.ErrWriteRefused, rolelease.ErrObjectRefused},
		{rolegeneration.ErrMaxGeneration, rolelease.ErrObjectRefused},
	} {
		if errors.Is(err, pair.source) {
			return fmt.Errorf("%w: %w", pair.target, err)
		}
	}
	return err
}

var _ rolelease.Object = (*Object)(nil)
