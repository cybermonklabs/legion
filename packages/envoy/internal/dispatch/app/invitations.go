package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Invitations joins access-list and registration reads and member-kind writes to the people
// store's Google sign-in operations. It implements identity.Invitations on pool, the server's
// system pool, as the owner of every table: a person signing in has no viewer yet, and
// project_access has row security on the request pool. A sign-in that changes who is limited
// writes limited-members to bucket before it commits (access.WriteWithBucket).
type Invitations struct {
	pool   access.Beginner
	bucket *access.Bucket
	people *store.PgPeopleStore
	// invited reads whether an invitation stands: access.Invited, which a test replaces with a
	// read that fails.
	invited func(ctx context.Context, q access.Querier, email string) (bool, error)
}

var _ identity.Invitations = (*Invitations)(nil)
var _ identity.PasskeySignIns = (*Invitations)(nil)

// NewInvitations is the invited sign-in over pool, the system pool, bucket, the server's bucket
// envoy_private_projects (access.NoBucket where it serves no bus), and people, its people store.
func NewInvitations(pool access.Beginner, bucket *access.Bucket, people *store.PgPeopleStore) *Invitations {
	return &Invitations{pool: pool, bucket: bucket, people: people, invited: access.Invited}
}

// unreadable is a failed read of the invitations: no refusal, since nothing was decided.
func unreadable(err error) error {
	return fmt.Errorf("%w: %w", identity.ErrInvitationsUnreadable, err)
}

// Invited reports whether an invitation stands for email (access.Invited), read in a transaction
// of the pool: the callback's read before it admits a sign-in. A read that fails answers an error
// that wraps identity.ErrInvitationsUnreadable and the read's own.
func (i *Invitations) Invited(ctx context.Context, email string) (bool, error) {
	var invited bool
	if err := pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		var err error
		invited, err = i.invited(ctx, tx, email)
		return err
	}); err != nil {
		return false, unreadable(err)
	}
	return invited, nil
}

// prepareInvited settles login's member row in tx through access.PrepareInvitedMember, which
// rereads the invitation under the row lock. A read that fails answers an error that wraps
// identity.ErrInvitationsUnreadable and the read's own, and an invitation no longer standing
// refuses with identity.ErrNotInvited.
func prepareInvited(ctx context.Context, tx pgx.Tx, write *access.BucketWrite, login string) error {
	invited, err := access.PrepareInvitedMember(ctx, tx, write, login)
	if err != nil {
		var read *access.InvitationReadError
		if errors.As(err, &read) {
			return unreadable(err)
		}
		return err
	}
	if !invited {
		return identity.ErrNotInvited
	}
	return nil
}

// SignIn records the kind and Google sign-in in one system-pool transaction. PrepareInvitedMember
// takes the access-write locks, rereads the invitation under the row lock and writes any kind and
// bucket change. An invitation withdrawn since the callback's read refuses with
// identity.ErrNotInvited. A refusal, failed write or failed commit changes nothing, including an
// earlier plaintext token and its confirmation. Only after commit does SignInCommitted retire a
// replaced plaintext token and log any ended sessions, with no transaction or row lock held.
func (i *Invitations) SignIn(ctx context.Context, email, subject, refreshToken string) error {
	login := model.CanonicalLogin(email)
	var effects store.SignInEffects
	if err := access.WriteWithBucket(ctx, i.pool.Begin, i.bucket, func(tx pgx.Tx, write *access.BucketWrite) error {
		err := prepareInvited(ctx, tx, write, login)
		if err != nil {
			return err
		}
		effects, err = i.people.SignInSubjectIn(ctx, tx, login, subject, refreshToken, true)
		return err
	}); err != nil {
		return err
	}
	i.people.SignInCommitted(ctx, login, effects)
	return nil
}

// SignInPasskey settles an invited member and records their passkey sign-in in one system-pool
// transaction. A withdrawn invitation or a failed write rolls back the settlement too.
func (i *Invitations) SignInPasskey(ctx context.Context, email string, write func(tx pgx.Tx) error) error {
	login := model.CanonicalLogin(email)
	return access.WriteWithBucket(ctx, i.pool.Begin, i.bucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if err := prepareInvited(ctx, tx, bucket, login); err != nil {
			return err
		}
		if err := write(tx); err != nil {
			return err
		}
		return i.people.SignInPasskeyIn(ctx, tx, login)
	})
}

// Confirm is the hourly check's write for a sign-in an invitation admitted, in one transaction of
// the pool. It locks email's row and changes nothing, answering false, when the row no longer
// records the sign-in checked names (its subject, signed_in_at and invited_sign_in). Else it reads
// the invitation in that transaction. A read that fails changes nothing and answers an error that
// wraps identity.ErrInvitationsUnreadable and the read's own. With none standing it ends every
// session there and answers identity.ErrNotInvited. With one standing it records refreshToken
// confirmed at the transaction's now(), its start, before the read: the hour of the confirmation
// runs from no later than the read that found the invitation.
func (i *Invitations) Confirm(ctx context.Context, email string, checked auth.PersonMembership, refreshToken string) (bool, error) {
	login := model.CanonicalLogin(email)
	var confirmed, ended bool
	err := pgx.BeginFunc(ctx, i.pool, func(tx pgx.Tx) error {
		held, err := i.people.LockCheckedSignIn(ctx, tx, login, checked)
		if err != nil || !held {
			return err
		}
		invited, err := i.invited(ctx, tx, login)
		if err != nil {
			return unreadable(err)
		}
		if !invited {
			ended, err = i.people.EndSubjectIn(ctx, tx, login, checked)
			return err
		}
		confirmed, err = i.people.ConfirmSubjectIn(ctx, tx, login, checked, refreshToken)
		return err
	})
	if err != nil {
		return false, err
	}
	if ended {
		slog.Warn("dispatch: sign-in ended: no invitation admits the person any more", "email", login)
		return false, identity.ErrNotInvited
	}
	return confirmed, nil
}
