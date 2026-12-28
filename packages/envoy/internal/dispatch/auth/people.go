package auth

import (
	"context"
	"time"
)

type PersonMembership struct {
	RefreshToken        string
	Confirmed           bool
	ConfirmedAge        time.Duration
	PasskeyConfirmed    bool
	PasskeyConfirmedAge time.Duration
	Subject             string
}

type PeopleStore interface {
	Record(ctx context.Context, email string) error
	SignIn(ctx context.Context, email, refreshToken, name string) error
	SignInSubject(ctx context.Context, email, subject, refreshToken, name string) error
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	Confirm(ctx context.Context, email, refreshToken string) error
	ConfirmSubject(ctx context.Context, email, subject, refreshToken string) error
	EndSubject(ctx context.Context, email, subject string) (ended bool, err error)
	End(ctx context.Context, email string) error
}
