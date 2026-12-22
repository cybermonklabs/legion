package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Invitations struct{ Pool *store.Pool }

// SignInPasskey settles the member and finishes the verified ceremony in the same transaction.
func (i Invitations) SignInPasskey(ctx context.Context, email string, write func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, i.Pool, func(tx pgx.Tx) error {
		listed, err := access.PrepareInvitedMember(ctx, tx, email)
		if err != nil {
			var read *access.InvitationReadError
			if errors.As(err, &read) {
				return fmt.Errorf("%w: %w", identity.ErrInvitationsUnreadable, err)
			}
			var owns *access.MemberOwns
			if errors.As(err, &owns) {
				return identity.ErrPasskeyMemberOwns
			}
			return err
		}
		if !listed {
			return identity.ErrNotInvited
		}
		return write(tx)
	})
}
