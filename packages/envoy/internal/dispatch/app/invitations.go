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
// lock, where it is not nil, takes the ceremony's own locks inside the settlement
// (access.PrepareInvitedMember), before any write of the person's kind.
func (i Invitations) SignInPasskey(ctx context.Context, email string, lock func(context.Context, pgx.Tx) error, write func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, i.Pool, func(tx pgx.Tx) error {
		listed, err := access.PrepareInvitedMember(ctx, tx, email, lock)
		if err != nil {
			var read *access.InvitationReadError
			if errors.As(err, &read) {
				return fmt.Errorf("%w: %w", identity.ErrInvitationsUnreadable, err)
			}
			var owns *access.MemberOwns
			if errors.As(err, &owns) {
				return identity.ErrPasskeyMemberOwns
			}
			if errors.Is(err, access.ErrFullMemberStays) {
				return identity.ErrPasskeyFullMember
			}
			return err
		}
		if !listed {
			return identity.ErrNotInvited
		}
		return write(tx)
	})
}
