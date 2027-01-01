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
	// InvitedSignIn is whether the person's last Google sign-in was admitted by an invitation
	// rather than by the Workspace's hd, so a confirmation reads that invitation again.
	InvitedSignIn bool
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
