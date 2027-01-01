package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedConfirmedPasskey(t *testing.T, pool *store.Pool, email string, handleByte byte, at *time.Time, listed, hasKey bool) {
	t.Helper()
	handle := make([]byte, 16)
	handle[0] = handleByte
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email, member_kind) values ($1, 'restricted')`, email)
	if listed {
		listPasskeyPerson(t, pool, email)
	}
	exec(`update people set passkey_handle = $2, passkey_signed_in_at = now() - interval '2 hours', passkey_confirmed_at = $3
		where email = $1`, email, handle, at)
	if hasKey {
		exec(`insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags)
			values ($1, $2, $3, $4, $5, 5)`, []byte(email), email, handle, []byte("public-key"), []byte{})
	}
	hash := sha256.Sum256([]byte(email))
	exec(`insert into passkey_links (token_sha256, email, made_by, made_at, expires_at) values ($1, $2, 'admin@example.com', now(), now() + interval '7 days')`, hash[:], email)
	if _, err := store.EnsureSessionIn(t.Context(), pool, email); err != nil {
		t.Fatal(err)
	}
}

// listPasskeyPerson lists email directly on a project's access list, as an admin does.
func listPasskeyPerson(t *testing.T, pool *store.Pool, email string) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email) values ('admin@example.com') on conflict do nothing`)
	exec(`insert into projects (key, name, default_assignee) values ('PASSKEY', 'Passkey project', 'admin@example.com') on conflict (key) do nothing`)
	exec(`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('PASSKEY', 'person', $1, '{"kind":"user","id":"admin@example.com"}')`, email)
}

func removePasskeyListing(t *testing.T, pool *store.Pool, email string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from project_access where project_key = 'PASSKEY' and principal_kind = 'person' and principal = $1`, email)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove the person's listing: %v (%v), want one deleted row", tag, err)
	}
}

func passkeyState(t *testing.T, pool *store.Pool, email string) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(t.Context(), `select jsonb_build_object(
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
	passkeys, err := NewPasskeys([]string{"http://localhost"}, pool, nil, DomainRule{Domain: "workspace.example"})
	if err != nil {
		t.Fatal(err)
	}
	return passkeys
}

func TestPasskeyEnrollmentReadsTheListingOnTheSystemPool(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const email = "invited@outside.example"
	token, hash, err := NewLinkToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, _, err := store.MakeLinkTx(t.Context(), tx, hash, email, "admin@workspace.example")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := confirmationPasskeys(t, pool)
	listingErr := errors.New("listing unavailable")
	p.invited = func(_ context.Context, q store.Queryer, login string) (bool, error) {
		if q != pool || login != email {
			t.Fatalf("enrollment read %q through %T, want %q through the system pool", login, q, email)
		}
		return false, listingErr
	}
	if _, _, err := p.BeginEnrollment(t.Context(), "http://localhost", token); !errors.Is(err, ErrInvitationsUnreadable) || !errors.Is(err, listingErr) {
		t.Fatalf("begin enrollment error = %v, want a listing read failure", err)
	}
}

func TestPasskeyConfirmationRenewsOrEndsInTheListingTransaction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, email string
		listed      bool
		cleared     bool
		unreadable  bool
		want        error
	}{
		{name: "directly_listed", email: "listed@outside.example", listed: true},
		{name: "listing_removed", email: "withdrawn@outside.example", listed: true, want: ErrNoIdentity},
		{name: "primary_workspace", email: "member@workspace.example", listed: true, want: ErrNoIdentity},
		{name: "cleared", email: "cleared@outside.example", listed: true, cleared: true, want: ErrNoIdentity},
		{name: "unreadable", email: "unreadable@outside.example", listed: true, unreadable: true, want: ErrInvitationsUnreadable},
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
			seedConfirmedPasskey(t, pool, row.email, 1, at, row.listed, true)
			if row.name == "listing_removed" {
				removePasskeyListing(t, pool, row.email)
			}
			p := confirmationPasskeys(t, pool)
			p.Cache = NewCache(clocktest.New(now))
			p.Cache.KeepSession(row.email, 0, p.Cache.startRead(), time.Hour)
			const otherEmail = "other@outside.example"
			p.Cache.KeepSession(otherEmail, 1, p.Cache.startRead(), time.Hour)
			if generation, held := p.Cache.Session(row.email); !held || generation != 0 {
				t.Fatalf("preloaded session = %d, %t; want 0, true", generation, held)
			}
			readErr := errors.New("the listing read failed")
			var readAt time.Time
			reads := 0
			listed := p.invited
			p.invited = func(ctx context.Context, q store.Queryer, email string) (bool, error) {
				reads++
				if _, ok := q.(pgx.Tx); !ok {
					t.Fatal("the listing was not read in the account's transaction")
				}
				if err := q.QueryRow(ctx, `select now()`).Scan(&readAt); err != nil {
					return false, err
				}
				if row.unreadable {
					return false, readErr
				}
				return listed(ctx, q, email)
			}
			before := passkeyState(t, pool, row.email)
			err := p.Confirm(t.Context(), row.email)
			if !errors.Is(err, row.want) {
				t.Fatalf("Confirm = %v, want %v", err, row.want)
			}
			if row.unreadable && !errors.Is(err, readErr) {
				t.Fatalf("Confirm lost the read's error: %v", err)
			}
			if _, held := p.Cache.Session(row.email); held != (row.want == nil || row.unreadable) {
				t.Fatalf("cache held the checked login = %t after Confirm = %v", held, err)
			}
			if generation, held := p.Cache.Session(otherEmail); !held || generation != 1 {
				t.Fatalf("other login's cached session = %d, %t; want 1, true", generation, held)
			}
			if row.cleared || row.unreadable {
				if after := passkeyState(t, pool, row.email); after != before {
					t.Fatalf("the refused check wrote state:\nbefore %s\nafter %s", before, after)
				}
			}
			if row.cleared || row.name == "primary_workspace" {
				if reads != 0 {
					t.Fatalf("a cleared or Workspace account read its listing %d times", reads)
				}
			} else if reads != 1 {
				t.Fatalf("the account read its listing %d times, want once", reads)
			}
			if row.cleared || row.unreadable {
				return
			}
			var confirmedAt *time.Time
			var keys, links int
			var generation int64
			if err := pool.QueryRow(t.Context(), `select passkey_confirmed_at,
				(select count(*) from passkeys where email = $1),
				(select count(*) from passkey_links where email = $1),
				(select generation from user_sessions where login = $1)
				from people where email = $1`, row.email).Scan(&confirmedAt, &keys, &links, &generation); err != nil {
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
	const interval = time.Minute
	dueAge := SweepDueAge(interval)
	if dueAge+2*interval >= MembershipMaxAge {
		t.Fatalf("a sweep every %s checks accounts %s old, which leaves no two passes before the hour", interval, dueAge)
	}
	old, cutoff, fresh := now.Add(-2*MembershipMaxAge), now.Add(-dueAge), now.Add(-dueAge+time.Second)
	rows := []struct {
		email          string
		at             *time.Time
		listed, hasKey bool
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
		seedConfirmedPasskey(t, pool, row.email, byte(index+1), row.at, row.listed, row.hasKey)
		before[row.email] = passkeyState(t, pool, row.email)
	}
	p := confirmationPasskeys(t, pool)
	p.Cache = NewCache(clocktest.New(now))
	for _, row := range rows {
		p.Cache.KeepSession(row.email, 0, p.Cache.startRead(), time.Hour)
	}
	var read []string
	listed := p.invited
	p.invited = func(ctx context.Context, q store.Queryer, email string) (bool, error) {
		read = append(read, email)
		if email == rows[0].email {
			return false, errors.New("the first account's listing cannot be read")
		}
		return listed(ctx, q, email)
	}
	if err := p.SweepUninvited(t.Context(), interval); err != nil {
		t.Fatal(err)
	}
	wantRead := []string{rows[0].email, rows[1].email, rows[2].email, rows[3].email}
	if !slices.Equal(read, wantRead) {
		t.Fatalf("the sweep read %v, want only due accounts with a credential, %v", read, wantRead)
	}
	for index, row := range rows {
		if _, held := p.Cache.Session(row.email); held != (index != 1) {
			t.Errorf("sweep left %s in the cache = %t, want %t", row.email, held, index != 1)
		}
	}
	for _, index := range []int{0, 4, 5} {
		if after := passkeyState(t, pool, rows[index].email); after != before[rows[index].email] {
			t.Fatalf("the failed or unselected account %s changed:\nbefore %s\nafter %s", rows[index].email, before[rows[index].email], after)
		}
	}
	for _, index := range []int{2, 3} {
		var confirmedAt time.Time
		if err := pool.QueryRow(t.Context(), `select passkey_confirmed_at from people where email = $1`, rows[index].email).Scan(&confirmedAt); err != nil || !confirmedAt.Equal(now) {
			t.Fatalf("the listed account %s was confirmed at %s (%v), want %s", rows[index].email, confirmedAt, err, now)
		}
	}
	var keys int
	var generation int64
	if err := pool.QueryRow(t.Context(), `select (select count(*) from passkeys where email = $1), generation from user_sessions where login = $1`, rows[1].email).Scan(&keys, &generation); err != nil || keys != 0 || generation != 1 {
		t.Fatalf("the unlisted account holds %d keys at generation %d (%v), want 0, 1", keys, generation, err)
	}
	ended := passkeyState(t, pool, rows[1].email)
	read = nil
	if err := p.SweepUninvited(t.Context(), interval); err != nil {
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
	now := time.Now().Truncate(time.Second).Add(-2 * time.Hour)
	pool := fixedDatabaseClock(t, database, now)
	at := now.Add(-MembershipMaxAge + time.Second)
	seedConfirmedPasskey(t, pool, memberEmail, 1, &at, true, true)
	p := confirmationPasskeys(t, pool)
	people := peoplestore.NewPgPeopleStore(pool, testSigningKey, nil)
	calls := 0
	// The membership's own clock stands still, so that its answers are the ages the database gives.
	membership := &Membership{People: people, Clock: clocktest.New(time.Now()), Passkeys: passkeyConfirmerFunc(func(ctx context.Context, email string) error {
		calls++
		return p.Confirm(ctx, email)
	})}
	if stands, err := membership.Confirm(t.Context(), memberEmail); err != nil || stands != time.Second || calls != 0 {
		t.Fatalf("fresh passkey confirmation: stands %s, error %v, checks %d; want one second, nil and none", stands, err, calls)
	}
	if _, err := pool.Exec(t.Context(), `update people set passkey_confirmed_at = now() - make_interval(secs => $2) where email = $1`, memberEmail, MembershipMaxAge.Seconds()); err != nil {
		t.Fatal(err)
	}
	if stands, err := membership.Confirm(t.Context(), memberEmail); err != nil || stands != time.Hour || calls != 1 {
		t.Fatalf("hour-old passkey confirmation: stands %s, error %v, checks %d; want one hour, nil and one", stands, err, calls)
	}
	got, found, err := people.Membership(t.Context(), memberEmail)
	if err != nil || !found || !got.PasskeyConfirmed || got.PasskeyConfirmedAge != 0 || got.RefreshToken != "" || got.Confirmed {
		t.Fatalf("the renewed membership = %+v, found %t, %v; want only a fresh passkey confirmation", got, found, err)
	}
	if _, err := pool.Exec(t.Context(), `update people set passkey_confirmed_at = null where email = $1`, memberEmail); err != nil {
		t.Fatal(err)
	}
	if stands, err := membership.Confirm(t.Context(), memberEmail); !errors.Is(err, ErrNoIdentity) || stands != 0 || calls != 1 {
		t.Fatalf("cleared passkey confirmation: stands %s, error %v, checks %d; want zero, ErrNoIdentity and still one", stands, err, calls)
	}
}

func TestRemovingThePersonFromTheListEndsTheirPasskeySessionWithinAnHour(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	now := time.Now().Truncate(time.Second)
	pool := fixedDatabaseClock(t, database, now)
	const email = "withdrawn@outside.example"
	at := now.Add(-time.Hour + time.Second)
	seedConfirmedPasskey(t, pool, email, 1, &at, true, true)

	cacheClock := clocktest.New(now)
	passkeys := confirmationPasskeys(t, pool)
	passkeys.Cache = NewCache(cacheClock)
	cookies := CookieIdentity{
		SigningKey: testSigningKey,
		Sessions:   peoplestore.NewPgSessionStore(pool),
		Membership: &Membership{
			People:   peoplestore.NewPgPeopleStore(pool, testSigningKey, nil),
			Passkeys: passkeys,
		},
		Cache: passkeys.Cache,
	}
	request := cookieRequest(t, email, 0)
	if login, err := cookies.Login(request); err != nil || login != email {
		t.Fatalf("listed person's cookie: login %q, error %v; want %q", login, err, email)
	}
	removePasskeyListing(t, pool, email)
	if login, err := cookies.Login(request); err != nil || login != email {
		t.Fatalf("cookie before the confirmation expires: login %q, error %v; want %q", login, err, email)
	}
	cacheClock.Advance(time.Second)
	if _, err := pool.Exec(t.Context(), `update people set passkey_confirmed_at = now() - interval '1 hour' where email = $1`, email); err != nil {
		t.Fatal(err)
	}
	if login, err := cookies.Login(request); !errors.Is(err, ErrNoIdentity) || login != "" {
		t.Fatalf("cookie at the confirmation deadline: login %q, error %v; want empty login and ErrNoIdentity", login, err)
	}
	if generation, found, err := store.CurrentSessionGeneration(t.Context(), pool, email); err != nil || !found || generation != 1 {
		t.Fatalf("generation after removal: %d, found %t, error %v; want 1, true, nil", generation, found, err)
	}
}

// TestASignInRefusalEndsNothingARelistingRestored: a passkey sign-in refused because its person
// was no longer listed ends their passkey sign-in in a transaction of its own (Passkeys.end). An
// admin who listed them again and made them a new link before that end keeps the link, and their
// passkey and session stay: the end reads the listing again.
func TestASignInRefusalEndsNothingARelistingRestored(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const email = "relisted@outside.example"
	now := time.Now()
	seedConfirmedPasskey(t, pool, email, 1, &now, true, true)
	removePasskeyListing(t, pool, email)
	listPasskeyPerson(t, pool, email)
	_, fresh, err := NewLinkToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, _, err := store.MakeLinkTx(t.Context(), tx, fresh, email, "admin@example.com")
		return err
	}); err != nil {
		t.Fatalf("make the new link: %v", err)
	}
	before := passkeyState(t, pool, email)
	if err := confirmationPasskeys(t, pool).end(t.Context(), email); err != nil {
		t.Fatalf("end the refused sign-in: %v", err)
	}
	if after := passkeyState(t, pool, email); after != before {
		t.Fatalf("the end of a refusal that a relisting overtook changed the person's passkey state:\nbefore %s\nafter %s", before, after)
	}
}

// TestASignInRefusalEndsBeforeALinkMintedAfterItsListingRead: the end of a refused sign-in reads
// the listing under the email's link lock, which a link's mint takes before its own listing read
// (store.MakeLinkTx). A relisting that commits after the end's listing read, and a link minted
// after it, wait for the end, so the end removes only what it read as unlisted and the new link
// outlives it.
func TestASignInRefusalEndsBeforeALinkMintedAfterItsListingRead(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const email = "minted-late@outside.example"
	now := time.Now()
	seedConfirmedPasskey(t, pool, email, 1, &now, true, true)
	removePasskeyListing(t, pool, email)
	_, fresh, err := NewLinkToken()
	if err != nil {
		t.Fatal(err)
	}
	minter, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer minter.Release()
	mintPID := minter.Conn().PgConn().PID()
	minted := make(chan error, 1)
	p := confirmationPasskeys(t, pool)
	listed := p.invited
	reads := 0
	p.invited = func(ctx context.Context, q store.Queryer, login string) (bool, error) {
		reads++
		admitted, err := listed(ctx, q, login)
		if err != nil || admitted {
			return admitted, err
		}
		holder, ok := q.(pgx.Tx)
		if !ok {
			t.Fatal("the end read the listing outside its transaction")
		}
		listPasskeyPerson(t, pool, email)
		go func() {
			minted <- pgx.BeginFunc(context.Background(), minter, func(tx pgx.Tx) error {
				_, _, err := store.MakeLinkTx(context.Background(), tx, fresh, email, "admin@example.com")
				return err
			})
		}()
		if answer, early := storetest.WaitForQueuedBehind(t, holder, mintPID, minted); early {
			minted <- answer
		}
		return false, nil
	}
	if err := p.end(t.Context(), email); err != nil {
		t.Fatalf("end the refused sign-in: %v", err)
	}
	if reads != 1 {
		t.Fatalf("the end read the listing %d times, want once", reads)
	}
	if err := testwait.Receive(t, "the link minted after the relisting to commit", minted); err != nil {
		t.Fatalf("mint the link after the relisting: %v", err)
	}
	var links, keys int
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from passkey_links where token_sha256 = $1 and email = $2 and used_at is null and not withdrawn),
		(select count(*) from passkeys where email = $2)`, fresh[:], email).Scan(&links, &keys); err != nil {
		t.Fatal(err)
	}
	if links != 1 || keys != 0 {
		t.Fatalf("after the end and the later mint: %d unused new links and %d passkeys, want 1 and 0: the end removed a link minted after its listing read", links, keys)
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
	rig := newDomainMembershipRig(t)
	rig.now = rig.now.Add(2 * MembershipMaxAge)
	rig.membership.People = passkeyMembershipPeople{PeopleStore: rig.people}
	// The membership reads the rig's clock, so that no time passes during the refresh.
	rig.membership.Clock = clocktest.WithNow(clocktest.TimeoutsAtGiveUp(t, clock.Real()), func() time.Time { return rig.now })
	checks := 0
	rig.membership.Passkeys = passkeyConfirmerFunc(func(context.Context, string) error {
		checks++
		return errors.New("the passkey path must not be used")
	})
	if stands, err := rig.membership.Confirm(t.Context(), memberEmail); err != nil || stands != time.Hour || rig.issuer.Refreshes() != 1 || checks != 0 {
		t.Fatalf("Confirm: stands %s, error %v, Google refreshes %d, passkey checks %d; want one hour, nil, 1, 0", stands, err, rig.issuer.Refreshes(), checks)
	}
}

// restoredGooglePeople answers the first membership read as a passkey member whose confirmation has
// lapsed, and each later read as if a sign-in to the same Google account had restored a fresh
// refresh token in between.
type restoredGooglePeople struct {
	auth.PeopleStore
	reads int
}

func (p *restoredGooglePeople) Membership(context.Context, string) (auth.PersonMembership, bool, error) {
	p.reads++
	membership := auth.PersonMembership{PasskeyConfirmed: true, PasskeyConfirmedAge: 2 * MembershipMaxAge}
	if p.reads > 1 {
		membership.RefreshToken, membership.Subject, membership.Confirmed = "a restored refresh token", "google-subject", true
	}
	return membership, true, nil
}

// A refresh that a request with no refresh token starts is shared under the passkey's key, so every
// request that joins it read no Google token. It rechecks the passkey alone, even when its own read
// finds that a Google sign-in restored a token after the request's read: a Google answer would be
// handed to requests whose token a retirement may since have cleared.
func TestAPasskeyRecheckAnswersForThePasskeyWhenItsReadFindsAGoogleToken(t *testing.T) {
	t.Parallel()
	people := &restoredGooglePeople{}
	checks := 0
	membership := &Membership{People: people, Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
		checks++
		return ErrNoIdentity
	})}
	stands, err := membership.Confirm(t.Context(), memberEmail)
	if !errors.Is(err, ErrNoIdentity) || stands != 0 || checks != 1 || people.reads != 2 {
		t.Fatalf("Confirm: stands %s, error %v, passkey checks %d, membership reads %d; want zero, ErrNoIdentity, 1 and 2", stands, err, checks, people.reads)
	}
}

// onePersonPeople answers one membership for every address.
type onePersonPeople struct {
	auth.PeopleStore
	membership auth.PersonMembership
}

func (p onePersonPeople) Membership(context.Context, string) (auth.PersonMembership, bool, error) {
	return p.membership, true, nil
}

// googleAndPasskey is a membership whose Google confirmation is a minute old, beside a passkey
// confirmation passkeyAge old, or no passkey account where passkeyAge is negative.
func googleAndPasskey(passkeyAge time.Duration) auth.PersonMembership {
	return auth.PersonMembership{
		RefreshToken: "a Google refresh token", Subject: "google-subject", Confirmed: true, ConfirmedAge: time.Minute,
		PasskeyConfirmed: passkeyAge >= 0, PasskeyConfirmedAge: max(passkeyAge, 0),
	}
}

// Every session of an address rechecks the address's lapsed passkey, also where the address holds a
// fresh Google confirmation: a session that a passkey signed in answers for the passkey alone, and
// one that Google signed in stands no longer than the passkey does.
func TestEverySessionOfAnAddressRechecksItsLapsedPasskey(t *testing.T) {
	t.Parallel()
	checks := 0
	cookies := CookieIdentity{
		SigningKey: testSigningKey,
		Sessions:   &testSessionStore{generations: map[string]int64{memberEmail: 1}},
		Membership: &Membership{People: onePersonPeople{membership: googleAndPasskey(2 * MembershipMaxAge)}, Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
			checks++
			return ErrNoIdentity
		})},
	}
	if _, err := cookies.Login(sessionCookieRequest(t, auth.IssuePasskeySessionCookie(memberEmail, 1, testSigningKey, true))); !errors.Is(err, ErrNoIdentity) || checks != 1 {
		t.Fatalf("passkey session: error %v, passkey checks %d; want ErrNoIdentity and 1: a Google confirmation answered for the passkey's invitation", err, checks)
	}
	if email, err := cookies.Login(cookieRequest(t, memberEmail, 1)); !errors.Is(err, ErrNoIdentity) || checks != 2 {
		t.Fatalf("Google session: %q, error %v, passkey checks %d; want ErrNoIdentity and 2: the Google confirmation outlived the address's passkey", email, err, checks)
	}
}

// A Google confirmation of an address that also holds a passkey account stands no longer than the
// passkey's own confirmation. A lapsed one is rechecked first, and a recheck that ends the account or
// fails refuses, so the command-bar grants (Confirm, ConfirmCurrent) and push deliveries
// (ConfirmUntilCanceled) of the address's sign-ins stop within the passkey's hour whether or not the
// sweep kept up. ConfirmCurrent cannot recheck and refuses a lapsed passkey as a lapsed Google
// confirmation.
func TestAGoogleConfirmationStandsNoLongerThanTheAddresssPasskey(t *testing.T) {
	t.Parallel()
	lockWait := errors.New("canceling statement due to statement timeout")
	lapsed := MembershipMaxAge + time.Minute
	for _, row := range []struct {
		name       string
		membership auth.PersonMembership
		recheck    error
		stands     time.Duration
		refused    error
		current    error
		checks     int
	}{
		{name: "no_passkey_account", membership: googleAndPasskey(-1), stands: MembershipMaxAge - time.Minute},
		{name: "fresh_passkey_shortens_the_answer", membership: googleAndPasskey(50 * time.Minute), stands: 10 * time.Minute},
		{name: "lapsed_passkey_renewed", membership: googleAndPasskey(lapsed), stands: MembershipMaxAge - time.Minute, current: ErrSignInUnavailable, checks: 1},
		{name: "lapsed_passkey_ended", membership: googleAndPasskey(lapsed), recheck: ErrNoIdentity, refused: ErrNoIdentity, current: ErrSignInUnavailable, checks: 1},
		{name: "lapsed_passkey_unreadable", membership: googleAndPasskey(lapsed), recheck: lockWait, refused: lockWait, current: ErrSignInUnavailable, checks: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checks := 0
			frozen := clocktest.New(time.Now())
			membership := &Membership{People: onePersonPeople{membership: row.membership}, Clock: frozen, Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
				checks++
				return row.recheck
			})}
			stands, err := membership.Confirm(t.Context(), memberEmail)
			if row.refused != nil && (!errors.Is(err, row.refused) || stands != 0) || row.refused == nil && (err != nil || stands != row.stands) || checks != row.checks {
				t.Fatalf("Confirm: stands %s, error %v, passkey checks %d; want %s, %v and %d", stands, err, checks, row.stands, row.refused, row.checks)
			}
			if until, err := membership.ConfirmUntilCanceled(t.Context(), memberEmail); !errors.Is(err, row.refused) || row.refused == nil && until.Sub(frozen.Now()) != row.stands || checks != 2*row.checks {
				t.Fatalf("ConfirmUntilCanceled: until %s, error %v, passkey checks %d; want %s after %s, %v and %d", until, err, checks, row.stands, frozen.Now(), row.refused, 2*row.checks)
			}
			read := func(context.Context, string) (auth.PersonMembership, bool, error) { return row.membership, true, nil }
			if err := membership.ConfirmCurrent(t.Context(), memberEmail, read); !errors.Is(err, row.current) || checks != 2*row.checks {
				t.Fatalf("ConfirmCurrent: error %v, passkey checks %d; want %v and still %d", err, checks, row.current, 2*row.checks)
			}
		})
	}
}

// agingPeople answers one address that holds a Google sign-in and a passkey account, and ages both
// confirmations by its clock. A Google confirmation or passkey recheck it records dates from that
// clock.
type agingPeople struct {
	auth.PeopleStore
	now func() time.Time

	mu                  sync.Mutex
	googleAt, passkeyAt time.Time
}

func (p *agingPeople) Membership(context.Context, string) (auth.PersonMembership, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	return auth.PersonMembership{
		RefreshToken: "a Google refresh token", Subject: "google-subject", Confirmed: true, ConfirmedAge: now.Sub(p.googleAt),
		PasskeyConfirmed: true, PasskeyConfirmedAge: now.Sub(p.passkeyAt),
	}, true, nil
}

func (p *agingPeople) ConfirmJudged(context.Context, string, auth.PersonMembership, string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.googleAt = p.now()
	return true, nil
}

func (p *agingPeople) renewPasskey() {
	p.renewPasskeyAt(p.now())
}

func (p *agingPeople) renewPasskeyAt(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passkeyAt = at
}

// A slow recheck of one of an address's confirmations does not carry the other's earlier answer
// past that answer's end. An answer that comes after the end of the earliest confirmation reads and
// rechecks again before it admits: a passkey that lapsed during a Google refresh is rechecked, and
// refuses where its invitation went, and a Google confirmation that lapsed during a passkey recheck
// is refreshed. Both the command-bar grants (Confirm) and push deliveries (ConfirmUntilCanceled)
// answer so.
func TestNoSlowRecheckCarriesTheOtherConfirmationPastItsEnd(t *testing.T) {
	t.Parallel()
	const half, late = 500 * time.Millisecond, 750 * time.Millisecond
	for _, row := range []struct {
		name                      string
		googleLeft, passkeyLeft   time.Duration
		googleTakes, passkeyTakes time.Duration
		recheck                   error
		stands                    time.Duration
		refused                   error
		refreshes, checks         int
	}{
		{name: "a_google_refresh_within_the_passkeys_end", passkeyLeft: half, googleTakes: 250 * time.Millisecond, stands: 250 * time.Millisecond, refreshes: 1},
		{name: "a_google_refresh_past_the_passkeys_end_rechecks_it", passkeyLeft: half, googleTakes: late, stands: MembershipMaxAge, refreshes: 1, checks: 1},
		{name: "a_google_refresh_past_the_passkeys_end_refuses_a_gone_invitation", passkeyLeft: half, googleTakes: late, recheck: ErrNoIdentity, refused: ErrNoIdentity, refreshes: 1, checks: 1},
		{name: "a_passkey_recheck_past_the_googles_end_refreshes_it", googleLeft: half, passkeyTakes: late, stands: MembershipMaxAge, refreshes: 1, checks: 1},
	} {
		for _, method := range []struct {
			name    string
			confirm func(*Membership, *clocktest.Fake) (time.Duration, error)
		}{
			{"Confirm", func(m *Membership, _ *clocktest.Fake) (time.Duration, error) {
				return m.Confirm(t.Context(), memberEmail)
			}},
			// ConfirmUntilCanceled answers the moment the confirmation ends; what is left of it is
			// read on the same clock when it answers.
			{"ConfirmUntilCanceled", func(m *Membership, fake *clocktest.Fake) (time.Duration, error) {
				until, err := m.ConfirmUntilCanceled(t.Context(), memberEmail)
				if err != nil {
					return 0, err
				}
				return until.Sub(fake.Now()), nil
			}},
		} {
			t.Run(row.name+"/"+method.name, func(t *testing.T) {
				t.Parallel()
				start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
				fake := clocktest.New(start)
				people := &agingPeople{now: fake.Now, googleAt: start.Add(row.googleLeft - MembershipMaxAge), passkeyAt: start.Add(row.passkeyLeft - MembershipMaxAge)}
				refreshes, checks := 0, 0
				membership := &Membership{People: people, Rule: DomainRule{Domain: memberDomain}, Clock: fake,
					SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
						refreshes++
						fake.Advance(row.googleTakes)
						claims := oidc.Claims{Subject: "google-subject", Email: memberEmail, EmailVerified: true, HostedDomain: memberDomain}
						return oidc.Session{Claims: claims, RefreshToken: "a newer Google refresh token"}, nil
					}),
					Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
						checks++
						fake.Advance(row.passkeyTakes)
						if row.recheck == nil {
							people.renewPasskey()
						}
						return row.recheck
					}),
				}
				stands, err := method.confirm(membership, fake)
				if row.refused != nil && (!errors.Is(err, row.refused) || stands != 0) || row.refused == nil && (err != nil || stands != row.stands) ||
					refreshes != row.refreshes || checks != row.checks {
					t.Fatalf("stands %s, error %v, Google refreshes %d, passkey checks %d; want %s, %v, %d and %d", stands, err, refreshes, checks, row.stands, row.refused, row.refreshes, row.checks)
				}
			})
		}
	}
}

// slowGenerationReads answers as its testSessionStore does, and advances clock by wait on the
// generation read numbered slow.
type slowGenerationReads struct {
	*testSessionStore
	clock *clocktest.Fake
	slow  int
	wait  time.Duration
	reads int
}

func (s *slowGenerationReads) CurrentSessionGeneration(ctx context.Context, login string) (int64, bool, error) {
	if s.reads++; s.reads == s.slow {
		s.clock.Advance(s.wait)
	}
	return s.testSessionStore.CurrentSessionGeneration(ctx, login)
}

// A cookie is admitted only while its confirmation stands after the cookie's generation is read
// (CookieIdentity.confirmSession). The generation here stays unchanged. In the rows that refresh, both
// confirmations have lapsed, so the generation is read before the refresh too; the first passkey
// recheck takes all but 100 ms of the hour it renews, and the read after the confirmation is the slow
// one: a read that answers past the confirmation's end confirms again, which rechecks the passkey, and
// refuses where its invitation went. Each recheck dates its renewal from when it began, as
// PostgreSQL's now() in the recheck's transaction does. A confirmation from the rows alone reads the
// generation once, after it. Both a Google cookie and a passkey cookie answer so; only the Google
// cookie refreshes its Google confirmation.
func TestAGenerationReadPastTheConfirmationsEndConfirmsAgain(t *testing.T) {
	t.Parallel()
	const left = 100 * time.Millisecond
	for _, row := range []struct {
		name          string
		fresh         bool
		readTakes     time.Duration
		recheck       error
		refused       error
		checks, reads int
	}{
		{name: "a_confirmation_from_the_rows_reads_the_generation_once", fresh: true, readTakes: 3 * left / 2, reads: 1},
		{name: "a_read_within_the_end_admits", readTakes: left / 2, checks: 1, reads: 2},
		{name: "a_read_past_the_end_rechecks_the_passkey", readTakes: 3 * left / 2, checks: 2, reads: 3},
		{name: "a_read_past_the_end_refuses_a_gone_invitation", readTakes: 3 * left / 2, recheck: ErrNoIdentity, refused: ErrNoIdentity, checks: 2, reads: 2},
	} {
		for _, cookie := range []struct {
			name   string
			issue  func(string, int64, auth.SigningKeys, bool) string
			google bool
		}{
			{"google_cookie", auth.IssueSessionCookie, true},
			{"passkey_cookie", auth.IssuePasskeySessionCookie, false},
		} {
			t.Run(row.name+"/"+cookie.name, func(t *testing.T) {
				t.Parallel()
				start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
				fake := clocktest.New(start)
				people := &agingPeople{now: fake.Now, googleAt: start.Add(-MembershipMaxAge), passkeyAt: start.Add(-MembershipMaxAge)}
				if row.fresh {
					people.googleAt, people.passkeyAt = start, start.Add(left-MembershipMaxAge)
				}
				refreshes, checks := 0, 0
				membership := &Membership{People: people, Rule: DomainRule{Domain: memberDomain}, Clock: fake,
					SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
						refreshes++
						claims := oidc.Claims{Subject: "google-subject", Email: memberEmail, EmailVerified: true, HostedDomain: memberDomain}
						return oidc.Session{Claims: claims, RefreshToken: "a newer Google refresh token"}, nil
					}),
					Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
						began := fake.Now()
						if checks++; checks == 1 {
							fake.Advance(MembershipMaxAge - left)
							people.renewPasskeyAt(began)
							return nil
						}
						if row.recheck == nil {
							people.renewPasskeyAt(began)
						}
						return row.recheck
					}),
				}
				sessions := &slowGenerationReads{testSessionStore: &testSessionStore{generations: map[string]int64{memberEmail: 0}}, clock: fake, slow: 2, wait: row.readTakes}
				login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership}
				_, err := login.Login(sessionCookieRequest(t, cookie.issue(memberEmail, 0, testSigningKey, true)))
				wantRefreshes := 0
				if cookie.google && !row.fresh {
					wantRefreshes = 1
				}
				if !errors.Is(err, row.refused) || checks != row.checks || sessions.reads != row.reads || refreshes != wantRefreshes {
					t.Fatalf("error %v, passkey checks %d, generation reads %d, Google refreshes %d; want %v, %d, %d and %d",
						err, checks, sessions.reads, refreshes, row.refused, row.checks, row.reads, wantRefreshes)
				}
			})
		}
	}
}

// endingPeople answers one address whose Google confirmation is fresh, and whose passkey account
// ended in a transaction that committed just before the membership's read: the read finds no passkey
// confirmation, and the end moved the login's session generation.
type endingPeople struct {
	auth.PeopleStore
	sessions *testSessionStore
	reads    int
}

func (p *endingPeople) Membership(context.Context, string) (auth.PersonMembership, bool, error) {
	p.reads++
	p.sessions.mu.Lock()
	p.sessions.generations[memberEmail]++
	p.sessions.mu.Unlock()
	return auth.PersonMembership{RefreshToken: "a Google refresh token", Subject: "google-subject", Confirmed: true, ConfirmedAge: time.Minute}, true, nil
}

// A Google cookie whose address's passkey account ends before the membership's read is refused,
// though that read finds a fresh Google confirmation and no passkey to recheck, so nothing refreshes:
// the generation is read after the membership's read, and the end moved it.
func TestAGoogleCookieWhosePasskeyAccountEndsBeforeTheMembershipReadIsRefused(t *testing.T) {
	t.Parallel()
	sessions := &testSessionStore{generations: map[string]int64{memberEmail: 7}}
	people := &endingPeople{sessions: sessions}
	checks, refreshes := 0, 0
	membership := &Membership{People: people, Rule: DomainRule{Domain: memberDomain}, Clock: clocktest.New(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)),
		SignIn: refresherFunc(func(context.Context, string) (oidc.Session, error) {
			refreshes++
			return oidc.Session{}, errors.New("no refresh is due")
		}),
		Passkeys: passkeyConfirmerFunc(func(context.Context, string) error {
			checks++
			return nil
		}),
	}
	login := CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Membership: membership}
	if _, err := login.Login(cookieRequest(t, memberEmail, 7)); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("the cookie of generation 7 after the account's end moved it to 8: err = %v, want ErrNoIdentity", err)
	}
	if people.reads != 1 || sessions.currentGenerationCalls != 1 || checks != 0 || refreshes != 0 {
		t.Fatalf("membership reads %d, generation reads %d, passkey checks %d, Google refreshes %d; want 1, 1, 0 and 0",
			people.reads, sessions.currentGenerationCalls, checks, refreshes)
	}
}

func TestWorkspacePasskeyAddressesComeOnlyFromTheDomainRule(t *testing.T) {
	t.Parallel()
	rule := DomainRule{Domain: "workspace.example"}
	for _, row := range []struct {
		name, email string
		rule        SignInRule
		want        bool
	}{
		{name: "primary_domain", email: "person@workspace.example", rule: rule, want: true},
		{name: "canonical_address", email: " PERSON@WORKSPACE.EXAMPLE ", rule: rule, want: true},
		{name: "subdomain_is_the_workspaces", email: "person@sub.workspace.example", rule: rule, want: true},
		{name: "another_domain_is_outside", email: "person@other.example", rule: rule},
		{name: "a_named_workspace_domain", email: "person@sub.other.example", want: true,
			rule: DomainRule{Domain: "workspace.example", WorkspaceDomains: []string{"other.example"}}},
		{name: "a_lookalike_of_the_domain_is_outside", email: "person@notworkspace.example", rule: rule},
		{name: "group_rule_has_no_workspace", email: "person@workspace.example", rule: GroupRule{Group: memberGroup}},
		{name: "nil_rule_has_no_workspace", email: "person@workspace.example"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := WorkspaceAddress(row.rule, row.email); got != row.want {
				t.Errorf("WorkspaceAddress(%T, %q) = %t, want %t", row.rule, row.email, got, row.want)
			}
		})
	}
}

type passkeySignInsFunc func(context.Context, string, func(pgx.Tx) error) error

func (f passkeySignInsFunc) SignInPasskey(ctx context.Context, email string, _ func(context.Context, pgx.Tx) error, write func(pgx.Tx) error) error {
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
			p, err := NewPasskeys([]string{origin}, database.Pool, passkeySignInsFunc(func(context.Context, string, func(pgx.Tx) error) error {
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
