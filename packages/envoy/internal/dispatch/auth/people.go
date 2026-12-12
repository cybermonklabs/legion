package auth

import (
	"context"
	"time"
)

// PersonMembership is what Dispatch holds to confirm that a person signed in through the sign-in
// issuer may still use it: the issuer's refresh token for them and how long ago their membership
// was last confirmed. A person recorded any other way (the local/test identity header, the local
// dev sign-in, the people migration), whose sign-in has ended, or whose stored refresh token does
// not open (store.PgPeopleStore keeps it sealed under the signing key), holds neither: an empty
// RefreshToken and Confirmed false. ConfirmedAge is the confirmation's age as the store's clock
// measures it (the database's now() minus the time it recorded), never a server process's clock,
// so every process judges a confirmation's age alike; it is zero when Confirmed is false. Subject
// is the Google account (`sub`) that last signed in to the address with Google for a Workspace
// domain; empty for an address no such sign-in recorded. Ending a sign-in keeps it.
// InvitedSignIn is whether an invitation (an access list, or an admin's registration) admitted the
// last sign-in, false where the Workspace or the sign-in pool's group did, and SignedInAt is when
// that sign-in was recorded, by the store's clock; ending a sign-in keeps both. A check of a sign-in
// hands this membership back to the store's writes (PeopleStore.EndSubject, .ConfirmSubject), which
// change the row only while it still records the sign-in the check read.
// PasskeyConfirmed and PasskeyConfirmedAge describe the separate passkey account's confirmation,
// also aged by the database. A row with no refresh token is checked through that account.
type PersonMembership struct {
	RefreshToken        string
	Confirmed           bool
	ConfirmedAge        time.Duration
	Subject             string
	InvitedSignIn       bool
	SignedInAt          time.Time
	PasskeyConfirmed    bool
	PasskeyConfirmedAge time.Duration
}

// PeopleStore persists the people who have signed in to Dispatch, keyed by lowercase email: the
// assignee picker's options, and each sign-in's membership. Every sign-in and confirmation is
// dated by the store's own clock (the database's now()), not by the caller's.
type PeopleStore interface {
	// Record notes that email has signed in, keeping any membership it already holds.
	Record(ctx context.Context, email string) error
	// SignIn records a sign-in through a Cognito sign-in pool, confirmed now; the stored subject
	// is neither read nor written. When email already holds a refresh token stored in plain text,
	// the sign-in retires it first.
	SignIn(ctx context.Context, email, refreshToken string) error
	// SignInSubject records a sign-in for a Workspace domain, confirmed now: subject is the Google
	// account's `sub`. When email already holds another subject, the sign-in ends every session
	// of email (SessionStore.RevokeSessions) before it records subject, so a revoke that fails
	// leaves the old subject for the next sign-in to revoke again. A refresh token stored in plain
	// text that the sign-in replaces is revoked once, after the sign-in commits; a sign-in that does
	// not commit leaves the token and its confirmation for the next boot to retire.
	SignInSubject(ctx context.Context, email, subject, refreshToken string) error
	// Membership reads email's membership; found is false for a person who never signed in.
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	// Confirm records a refresh that confirmed email's Cognito-pool membership now, with the
	// refresh token to use next.
	Confirm(ctx context.Context, email, refreshToken string) error
	// ConfirmSubject records a refresh that confirmed email's domain-mode membership now, with the
	// refresh token to use next: the write happens only while the row still records the sign-in
	// checked names (its Subject, empty for none, its SignedInAt and its InvitedSignIn), the
	// membership the check read, so a refresh that began before the address signed in again, by
	// another Google account or by the same one, cannot overwrite the newer sign-in's token.
	// confirmed reports that it wrote.
	ConfirmSubject(ctx context.Context, email string, checked PersonMembership, refreshToken string) (confirmed bool, err error)
	// EndSubject ends email's domain-mode sign-in only while its row still records the sign-in
	// checked names (its Subject, empty for none, its SignedInAt and its InvitedSignIn). In one
	// transaction it advances email's session generation and forgets the refresh token and
	// confirmation, and ended reports that it did; a row the address has signed in to again since
	// is left as it is, so a failed refresh of the old sign-in never ends the new one's sessions.
	EndSubject(ctx context.Context, email string, checked PersonMembership) (ended bool, err error)
	// End forgets email's refresh token and confirmation, keeping the person and their subject.
	End(ctx context.Context, email string) error
}
