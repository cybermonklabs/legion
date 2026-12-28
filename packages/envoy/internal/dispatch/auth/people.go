package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type PersonMembership struct {
	RefreshToken   string
	Confirmed      bool
	ConfirmedAge   time.Duration
	Subject        string
	TokenRead      string
	Unopenable     bool
	Held           bool
	HeldEarlierSub string
	SignedOut      bool
	SignedInAt     time.Time
	HostedDomain   string
	ReadAt         time.Time
}

type ConfirmationClaim struct {
	Email        string
	TriedAt      time.Time
	PriorTriedAt *time.Time
}

type SignedOutClaim struct {
	Email          string
	SignedOutAt    time.Time
	SignedInAt     time.Time
	CheckedAt      time.Time
	PriorCheckedAt *time.Time
}

type EndMode int

const (
	EndForget EndMode = iota
	EndHold
	EndKeep
)

type OutlivingAsk func(ctx context.Context, email string) (bool, error)

type PassOutlivingAsk func(ctx, beforeStart context.Context, email string, mayStart func() bool) (bool, error)

var ErrOutlivingStartWindow = errors.New("the membership pass's signed-out check start window ended")

type SignInOutlivingAsk func(ctx context.Context, tx pgx.Tx, email string) (bool, error)

type PeopleStore interface {
	Record(ctx context.Context, email string) error
	SignIn(ctx context.Context, email, refreshToken, name string) error
	SignInSubject(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives SignInOutlivingAsk) (held bool, err error)
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	Confirm(ctx context.Context, email, refreshToken string) error
	ConfirmSubject(ctx context.Context, email, subject, tokenRead, refreshToken, hostedDomain string) (wrote bool, err error)
	EndSubject(ctx context.Context, email, subject, tokenRead string, mode EndMode) (ended bool, err error)
	KeepAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (wrote bool, err error)
	ForgetAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (wrote bool, err error)
	End(ctx context.Context, email string) error
}
