package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedConfirmedPasskey(t *testing.T, pool *store.Pool, email string, handleByte byte, at *time.Time, invited, hasKey bool) {
	t.Helper()
	handle := make([]byte, 16)
	handle[0] = handleByte
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email, signed_in_at, registered_at) values ($1, now(), case when $2 then now() end)`, email, invited)
	exec(`insert into passkey_accounts (email, user_handle, signed_in_at, confirmed_at) values ($1, $2, now() - interval '2 hours', $3)`, email, handle, at)
	if hasKey {
		exec(`insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags)
			values ($1, $2, $3, $4, $5, 5)`, []byte(email), email, handle, []byte("public-key"), []byte{})
	}
	hash := sha256.Sum256([]byte(email))
	exec(`insert into passkey_links (token_sha256, email, made_by, made_at, expires_at) values ($1, $2, 'admin@example.com', now(), now() + interval '7 days')`, hash[:], email)
	if _, err := store.NewPgSessionStore(pool).EnsureSession(t.Context(), email); err != nil {
		t.Fatal(err)
	}
}

// passkeyState includes every account, credential, link and session value an end or renewal may
// change. Reading it also catches a write to signed_in_at during a confirmation.
func passkeyState(t *testing.T, pool *store.Pool, email string) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(t.Context(), `select jsonb_build_object(
		'account', (select to_jsonb(a) from passkey_accounts a where email = $1),
		'keys', (select jsonb_agg(to_jsonb(k) order by credential_id) from passkeys k where email = $1),
		'links', (select jsonb_agg(to_jsonb(l) order by token_sha256) from passkey_links l where email = $1),
		'session', (select to_jsonb(s) from user_sessions s where login = $1),
		'person', (select to_jsonb(p) from people p where email = $1))::text`, email).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func confirmationPasskeys(t *testing.T, pool *store.Pool) *Passkeys {
	t.Helper()
	rule, err := NewDomainRule("workspace.example", []string{"alias.example"}, &stubInvitations{})
	if err != nil {
		t.Fatal(err)
	}
	passkeys, err := NewPasskeys([]string{"http://localhost"}, store.NewPgPasskeys(pool), nil, rule)
	if err != nil {
		t.Fatal(err)
	}
	return passkeys
}

func TestPasskeyConfirmationRenewsOrEndsInTheInvitationTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, email string
		invited     bool
		cleared     bool
		unreadable  bool
		want        error
	}{
		{name: "invited", email: "invited@outside.example", invited: true},
		{name: "withdrawn", email: "withdrawn@outside.example", want: ErrNoIdentity},
		{name: "workspace", email: "member@workspace.example", invited: true, want: ErrNoIdentity},
		{name: "cleared", email: "cleared@outside.example", invited: true, cleared: true, want: ErrNoIdentity},
		{name: "unreadable", email: "unreadable@outside.example", invited: true, unreadable: true, want: ErrInvitationsUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
			pool := fixedDatabaseClock(t, database, now)
			old := now.Add(-2 * MembershipMaxAge)
			at := &old
			if row.cleared {
				at = nil
			}
			seedConfirmedPasskey(t, pool, row.email, 1, at, row.invited, true)
			p := confirmationPasskeys(t, pool)
			readErr := errors.New("the invitation read failed")
			var readAt time.Time
			reads := 0
			p.invited = func(ctx context.Context, q access.Querier, email string) (bool, error) {
				reads++
				if _, ok := q.(pgx.Tx); !ok {
					t.Fatal("the invitation was not read in the account's transaction")
				}
				if err := q.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
					return false, err
				}
				if row.unreadable {
					return false, readErr
				}
				return access.Invited(ctx, q, email)
			}
			before := passkeyState(t, pool, row.email)
			err := p.Confirm(t.Context(), row.email)
			if !errors.Is(err, row.want) {
				t.Fatalf("Confirm = %v, want %v", err, row.want)
			}
			if row.unreadable && !errors.Is(err, readErr) {
				t.Fatalf("Confirm lost the read's error: %v", err)
			}
			if row.cleared || row.unreadable {
				if after := passkeyState(t, pool, row.email); after != before {
					t.Fatalf("the refused check wrote state:\nbefore %s\nafter %s", before, after)
				}
			}
			if row.cleared || row.name == "workspace" {
				if reads != 0 {
					t.Fatalf("a cleared or Workspace account read the invitation %d times", reads)
				}
			} else if reads != 1 {
				t.Fatalf("the account read its invitation %d times, want once", reads)
			}
			if row.cleared || row.unreadable {
				return
			}
			var confirmedAt *time.Time
			var keys, links int
			var generation int64
			if err := pool.QueryRow(t.Context(), `select confirmed_at,
				(select count(*) from passkeys where email = $1),
				(select count(*) from passkey_links where email = $1),
				(select generation from user_sessions where login = $1)
				from passkey_accounts where email = $1`, row.email).Scan(&confirmedAt, &keys, &links, &generation); err != nil {
				t.Fatal(err)
			}
			if row.want == nil {
				if confirmedAt == nil || !confirmedAt.Equal(readAt) || keys != 1 || links != 1 || generation != 0 {
					t.Fatalf("renewal: confirmed %v, keys %d, links %d, generation %d; want read's now %s, 1, 1, 0", confirmedAt, keys, links, generation, readAt)
				}
			} else {
				if confirmedAt != nil || keys != 0 || links != 0 || generation != 1 {
					t.Fatalf("end: confirmed %v, keys %d, links %d, generation %d; want nil, 0, 0, 1", confirmedAt, keys, links, generation)
				}
				ended := passkeyState(t, pool, row.email)
				if err := p.Confirm(t.Context(), row.email); !errors.Is(err, ErrNoIdentity) || passkeyState(t, pool, row.email) != ended {
					t.Fatalf("a second confirmation changed the ended account: %v", err)
				}
			}
		})
	}
}

func TestPasskeySweepChecksOnlyDueCredentialsAndSkipsFailedReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	pool := fixedDatabaseClock(t, database, now)
	old, cutoff, fresh := now.Add(-2*MembershipMaxAge), now.Add(-MembershipMaxAge), now.Add(-MembershipMaxAge+time.Second)
	rows := []struct {
		email           string
		at              *time.Time
		invited, hasKey bool
	}{
		{"a-failed@outside.example", &old, false, true},
		{"b-ended@outside.example", &old, false, true},
		{"c-boundary@outside.example", &cutoff, true, true},
		{"d-null@outside.example", nil, true, true},
		{"e-fresh@outside.example", &fresh, false, true},
		{"f-no-key@outside.example", nil, false, false},
	}
	before := make(map[string]string, len(rows))
	for index, row := range rows {
		seedConfirmedPasskey(t, pool, row.email, byte(index+1), row.at, row.invited, row.hasKey)
		before[row.email] = passkeyState(t, pool, row.email)
	}
	p := confirmationPasskeys(t, pool)
	var read []string
	p.invited = func(ctx context.Context, q access.Querier, email string) (bool, error) {
		read = append(read, email)
		if email == rows[0].email {
			return false, errors.New("the first account's invitation cannot be read")
		}
		return access.Invited(ctx, q, email)
	}
	if err := p.SweepUninvited(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantRead := []string{rows[0].email, rows[1].email, rows[2].email, rows[3].email}
	if !slices.Equal(read, wantRead) {
		t.Fatalf("the sweep read %v, want only due accounts with a credential, %v", read, wantRead)
	}
	for _, index := range []int{0, 4, 5} {
		if after := passkeyState(t, pool, rows[index].email); after != before[rows[index].email] {
			t.Fatalf("the failed or unselected account %s changed:\nbefore %s\nafter %s", rows[index].email, before[rows[index].email], after)
		}
	}
	for _, index := range []int{2, 3} {
		var confirmedAt time.Time
		if err := pool.QueryRow(t.Context(), `select confirmed_at from passkey_accounts where email = $1`, rows[index].email).Scan(&confirmedAt); err != nil || !confirmedAt.Equal(now) {
			t.Fatalf("the invited account %s was confirmed at %s (%v), want %s", rows[index].email, confirmedAt, err, now)
		}
	}
	var keys int
	var generation int64
	if err := pool.QueryRow(t.Context(), `select (select count(*) from passkeys where email = $1), generation from user_sessions where login = $1`, rows[1].email).Scan(&keys, &generation); err != nil || keys != 0 || generation != 1 {
		t.Fatalf("the uninvited account holds %d keys at generation %d (%v), want 0, 1", keys, generation, err)
	}
	ended := passkeyState(t, pool, rows[1].email)
	read = nil
	if err := p.SweepUninvited(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, []string{rows[0].email}) || passkeyState(t, pool, rows[1].email) != ended {
		t.Fatalf("a second sweep read %v or rewrote the ended account; want only the failed account", read)
	}
}

type passkeyConfirmerFunc func(context.Context, string) error

func (f passkeyConfirmerFunc) Confirm(ctx context.Context, email string) error { return f(ctx, email) }

func TestPasskeyMembershipAgesItsSeparateConfirmationByTheDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	now := time.Now().Add(-2 * time.Hour)
	pool := fixedDatabaseClock(t, database, now)
	at := now.Add(-MembershipMaxAge + time.Second)
	seedConfirmedPasskey(t, pool, memberEmail, 1, &at, true, true)
	p := confirmationPasskeys(t, pool)
	people := store.NewPgPeopleStore(pool, testSigningKey, nil)
	calls := 0
	membership := &Membership{People: people, Passkeys: passkeyConfirmerFunc(func(ctx context.Context, email string) error {
		calls++
		return p.Confirm(ctx, email)
	})}
	if err := membership.Confirm(t.Context(), memberEmail); err != nil || calls != 0 {
		t.Fatalf("the fresh passkey confirmation = %v, checks %d; want nil and none", err, calls)
	}
	if _, err := pool.Exec(t.Context(), `update passkey_accounts set confirmed_at = now() - make_interval(secs => $2) where email = $1`, memberEmail, MembershipMaxAge.Seconds()); err != nil {
		t.Fatal(err)
	}
	if err := membership.Confirm(t.Context(), memberEmail); err != nil || calls != 1 {
		t.Fatalf("the hour-old passkey confirmation = %v, checks %d; want nil and one", err, calls)
	}
	got, found, err := people.Membership(t.Context(), memberEmail)
	if err != nil || !found || !got.PasskeyConfirmed || got.PasskeyConfirmedAge != 0 || got.RefreshToken != "" || got.Confirmed {
		t.Fatalf("the renewed membership = %+v, found %t, %v; want only a fresh passkey confirmation", got, found, err)
	}
	if _, err := pool.Exec(t.Context(), `update passkey_accounts set confirmed_at = null where email = $1`, memberEmail); err != nil {
		t.Fatal(err)
	}
	if err := membership.Confirm(t.Context(), memberEmail); !errors.Is(err, ErrNoIdentity) || calls != 1 {
		t.Fatalf("the cleared passkey confirmation = %v, checks %d; want ErrNoIdentity and still one", err, calls)
	}
}

type passkeyMembershipPeople struct {
	auth.PeopleStore
}

func (p passkeyMembershipPeople) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	membership, found, err := p.PeopleStore.Membership(ctx, email)
	membership.PasskeyConfirmed, membership.PasskeyConfirmedAge = true, 0
	return membership, found, err
}

func TestMembershipWithAGoogleRefreshTokenKeepsTheGooglePath(t *testing.T) {
	t.Parallel()
	rig := newMembershipRig(t)
	rig.now = rig.now.Add(2 * MembershipMaxAge)
	rig.membership.People = passkeyMembershipPeople{PeopleStore: rig.people}
	checks := 0
	rig.membership.Passkeys = passkeyConfirmerFunc(func(context.Context, string) error {
		checks++
		return errors.New("the passkey path must not be used")
	})
	if err := rig.membership.Confirm(t.Context(), memberEmail); err != nil || rig.issuer.Refreshes() != 1 || checks != 0 {
		t.Fatalf("Confirm = %v, Google refreshes %d, passkey checks %d; want nil, 1, 0", err, rig.issuer.Refreshes(), checks)
	}
}

func TestWorkspacePasskeyAddressesComeOnlyFromTheDomainRule(t *testing.T) {
	t.Parallel()
	rule, err := NewDomainRule("workspace.example", []string{"alias.example"}, &stubInvitations{})
	if err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{"person@workspace.example", "PERSON@ALIAS.EXAMPLE", "person@sub.workspace.example", "person@sub.alias.example", "person@outside.example"} {
		for _, candidate := range []SignInRule{rule, GroupRule{Group: memberGroup}, WorkspaceRule{Domain: "workspace.example"}, nil} {
			_, domain := candidate.(DomainRule)
			want := domain && email != "person@outside.example"
			if got := WorkspaceAddress(candidate, email); got != want {
				t.Errorf("WorkspaceAddress(%T, %s) = %t, want %t", candidate, email, got, want)
			}
		}
	}
}

type passkeySignInsFunc func(context.Context, string, func(pgx.Tx) error) error

func (f passkeySignInsFunc) SignInPasskey(ctx context.Context, email string, write func(pgx.Tx) error) error {
	return f(ctx, email, write)
}

type unreadPasskeyBody struct {
	reads int
}

func (b *unreadPasskeyBody) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("the ceremony body was read after UseCeremony failed")
}

func TestFinishEnrollmentFailsClosedOnCeremonyConsumeError(t *testing.T) {
	t.Parallel()
	const origin = "https://dispatch.example"
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, database *store.Store) context.Context
		want  error
	}{
		{
			name: "cancelled_context",
			setup: func(t *testing.T, _ *store.Store) context.Context {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return ctx
			},
			want: context.Canceled,
		},
		{
			name: "closed_pool",
			setup: func(t *testing.T, database *store.Store) context.Context {
				database.Pool.Close()
				return t.Context()
			},
		},
		{
			name: "write_error",
			setup: func(t *testing.T, database *store.Store) context.Context {
				if _, err := database.Pool.Exec(t.Context(), `drop table passkey_ceremonies`); err != nil {
					t.Fatal(err)
				}
				return t.Context()
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			signInCalls := 0
			p, err := NewPasskeys([]string{origin}, store.NewPgPasskeys(database.Pool), passkeySignInsFunc(func(context.Context, string, func(pgx.Tx) error) error {
				signInCalls++
				return errors.New("SignInPasskey must not be called after a UseCeremony error")
			}), nil)
			if err != nil {
				t.Fatal(err)
			}
			var ceremony PasskeyCeremony
			ceremony.Origin = origin
			ceremony.Enrollment = true
			ceremony.Session.Challenge = "enrollment-consume-" + row.name
			ceremony.Session.Expires = time.Now().Add(time.Hour)
			ceremony.LinkHash = make([]byte, sha256.Size)
			ceremony.UserHandle = make([]byte, passkeyUserHandleBytes)
			ceremony.Email = "person@outside.example"
			ctx := row.setup(t, database)
			body := &unreadPasskeyBody{}
			login, generation, err := p.FinishEnrollment(ctx, origin, ceremony, body)
			if err == nil {
				t.Fatal("FinishEnrollment returned nil error after a UseCeremony persistence error")
			}
			if row.want != nil && !errors.Is(err, row.want) {
				t.Fatalf("FinishEnrollment error = %v, want %v", err, row.want)
			}
			if errors.Is(err, ErrPasskeyRefused) || errors.Is(err, ErrPasskeyCeremonyExpired) || errors.Is(err, store.ErrPasskeyCeremonyUsed) {
				t.Fatalf("FinishEnrollment masked persistence error as refusal: %v", err)
			}
			if login != "" || generation != 0 || body.reads != 0 || signInCalls != 0 {
				t.Fatalf("FinishEnrollment = (%q, %d), body reads %d, SignInPasskey calls %d; want empty login, generation 0, 0 reads and 0 settlement calls",
					login, generation, body.reads, signInCalls)
			}
		})
	}
}
