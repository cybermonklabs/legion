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
	ConfirmJudged(ctx context.Context, email string, judged PersonMembership, refreshToken string) (confirmed bool, err error)
	EndJudged(ctx context.Context, email string, judged PersonMembership) (ended bool, err error)
	End(ctx context.Context, email string) error
}
