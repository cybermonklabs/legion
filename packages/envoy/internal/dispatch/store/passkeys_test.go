package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPasskeySessionIsIssuedOnlyAtAConfirmedGeneration(t *testing.T) {
	t.Parallel()
	for _, state := range []string{
		"a_confirmed_account_at_the_captured_generation_stands",
		"an_unconfirmed_account_at_the_captured_generation_does_not_stand",
		"a_deletion_after_the_finish_does_not",
		"an_end_at_the_recheck_after_the_finish_does_not",
		"deletion_and_new_enrollment_cannot_revive_the_old_generation",
		"another_emails_account_does_not",
	} {
		t.Run(state, func(t *testing.T) {
			database := openTestStore(t)
			passkeys := NewPgPasskeys(database.Pool)
			const email = "person@example.com"
			credential := testPasskeyCredential("first")
			generation := enrollTestPasskey(t, database, passkeys, email, credential)
			want := false
			checkedEmail := email
			switch state {
			case "a_confirmed_account_at_the_captured_generation_stands":
				want = true
			case "an_unconfirmed_account_at_the_captured_generation_does_not_stand":
				if _, err := database.Pool.Exec(t.Context(), `update people set passkey_confirmed_at = null where email = $1`, email); err != nil {
					t.Fatal(err)
				}
			case "a_deletion_after_the_finish_does_not", "deletion_and_new_enrollment_cannot_revive_the_old_generation":
				passkeyTransaction(t, database, func(tx pgx.Tx) error {
					revoked, err := DeletePasskeysTx(t.Context(), tx, email)
					if err == nil && !revoked {
						t.Fatal("the deletion revoked nothing")
					}
					return err
				})
				if state == "deletion_and_new_enrollment_cannot_revive_the_old_generation" {
					next := enrollTestPasskey(t, database, passkeys, email, testPasskeyCredential("second"))
					if next != generation+1 {
						t.Fatalf("new enrollment captured generation %d, want %d", next, generation+1)
					}
					if stands, err := passkeys.SessionStands(t.Context(), email, next); err != nil || !stands {
						t.Fatalf("new finish stands %t (%v), want true", stands, err)
					}
				}
			case "an_end_at_the_recheck_after_the_finish_does_not":
				passkeyTransaction(t, database, func(tx pgx.Tx) error {
					ended, err := EndPasskeySignInTx(t.Context(), tx, email)
					if err == nil && !ended {
						t.Fatal("the recheck ended nothing")
					}
					return err
				})
			case "another_emails_account_does_not":
				checkedEmail = "other@example.com"
				if _, err := EnsureSessionIn(t.Context(), database.Pool, checkedEmail); err != nil {
					t.Fatal(err)
				}
			}
			stands, err := passkeys.SessionStands(t.Context(), checkedEmail, generation)
			if err != nil || stands != want {
				t.Fatalf("captured finish stands %t (%v), want %t", stands, err, want)
			}
		})
	}
}

func testPasskeyCredential(id string) PasskeyCredential {
	return PasskeyCredential{
		ID: []byte(id), UserHandle: []byte("0123456789abcdef"), PublicKey: []byte("cose-public-key"),
		Transports: []string{"internal"}, Flags: 5,
	}
}

func passkeyTransaction(t *testing.T, database *Store, write func(pgx.Tx) error) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := write(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func makeTestPasskeyLink(t *testing.T, database *Store, email string) [32]byte {
	t.Helper()
	hash := sha256.Sum256([]byte(randomDatabaseSuffix(t)))
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		_, _, err := MakeLinkTx(t.Context(), tx, hash, email, "admin@example.com")
		return err
	})
	return hash
}

// recordTestPerson makes email's people row, where there is none, as the invited-member settlement
// (access.PrepareInvitedMember) does before an enrollment records the person's handle in it.
func recordTestPerson(t *testing.T, database *Store, email string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email) values ($1) on conflict (email) do nothing`, email); err != nil {
		t.Fatal(err)
	}
}

func enrollTestPasskey(t *testing.T, database *Store, passkeys *PgPasskeys, email string, credential PasskeyCredential) int64 {
	t.Helper()
	recordTestPerson(t, database, email)
	hash := makeTestPasskeyLink(t, database, email)
	var generation int64
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		var err error
		generation, err = passkeys.EnrollTx(t.Context(), tx, hash, email, credential)
		return err
	})
	return generation
}

func TestPasskeyLinksReplaceOnlyTheEmailsUnusedLinks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "person@example.com"
	used := makeTestPasskeyLink(t, database, email)
	if _, err := database.Pool.Exec(t.Context(), `update passkey_links set used_at = now() where token_sha256 = $1`, used[:]); err != nil {
		t.Fatal(err)
	}
	prior := makeTestPasskeyLink(t, database, email)
	other := makeTestPasskeyLink(t, database, "other@example.com")
	var made, expires time.Time
	before := databaseNow(t, database.Pool)
	hash := sha256.Sum256([]byte("the new token's decoded bytes"))
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		var err error
		made, expires, err = MakeLinkTx(t.Context(), tx, hash, " PERSON@EXAMPLE.COM ", "admin@example.com")
		return err
	})
	after := databaseNow(t, database.Pool)
	if made.Before(before) || made.After(after) || expires.Sub(made) != 7*24*time.Hour {
		t.Fatalf("link made %s, expires %s, database bracket [%s, %s]; want seven days from a database timestamp", made, expires, before, after)
	}
	if _, err := passkeys.Link(t.Context(), prior); !errors.Is(err, ErrInvitationUnknown) {
		t.Fatalf("replaced link: %v, want unknown", err)
	}
	for _, kept := range [][32]byte{used, other, hash} {
		link, err := passkeys.Link(t.Context(), kept)
		if err != nil {
			t.Fatal(err)
		}
		want := error(nil)
		if kept == used {
			want = ErrInvitationUsed
		}
		if !errors.Is(link.Refusal(), want) {
			t.Fatalf("kept link: %v, want %v", link.Refusal(), want)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update passkey_links set made_at = now() - interval '7 days',
		expires_at = now() where token_sha256 = $1`, hash[:]); err != nil {
		t.Fatal(err)
	}
	lapsed, err := passkeys.Link(t.Context(), hash)
	if err != nil || !errors.Is(lapsed.Refusal(), ErrInvitationExpired) {
		t.Fatalf("lapsed link: %+v (%v), want expired", lapsed, err)
	}
}

func TestPasskeyEnrollmentRollsBackAndSpendsItsLinkOnce(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "person@example.com"
	recordTestPerson(t, database, email)
	hash := makeTestPasskeyLink(t, database, email)
	credential := testPasskeyCredential("enrolled")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := passkeys.EnrollTx(t.Context(), tx, hash, email, credential); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	for what, count := range map[string]string{
		"passkeys":         `select count(*) from passkeys`,
		"passkey handles":  `select count(*) from people where passkey_handle is not null or passkey_confirmed_at is not null`,
		"browser sessions": `select count(*) from user_sessions`,
	} {
		var rows int
		if err := database.Pool.QueryRow(t.Context(), count).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("rolled-back %s: %d rows (%v), want none", what, rows, err)
		}
	}
	link, err := passkeys.Link(t.Context(), hash)
	if err != nil || link.Refusal() != nil {
		t.Fatalf("rolled-back link: %+v (%v), want usable", link, err)
	}
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		_, err := passkeys.EnrollTx(t.Context(), tx, hash, email, credential)
		return err
	})
	secondTx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer secondTx.Rollback(context.Background())
	if _, err := passkeys.EnrollTx(t.Context(), secondTx, hash, email, testPasskeyCredential("second")); !errors.Is(err, ErrInvitationUsed) {
		t.Fatalf("second enrollment: %v, want %v", err, ErrInvitationUsed)
	}
	if account, err := passkeys.Account(t.Context(), email); err != nil || len(account.Credentials) != 1 ||
		!reflect.DeepEqual(account.UserHandle, credential.UserHandle) || !account.Confirmed {
		t.Fatalf("enrolled account: %+v (%v), want one key and its confirmed handle", account, err)
	}
}

// TestAPasskeyEnrollmentNeedsThePersonsRow: EnrollTx records the handle in the people row that the
// invited-member settlement made, and makes none itself, so an enrollment of an address with no row
// is refused and its transaction stores nothing.
func TestAPasskeyEnrollmentNeedsThePersonsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "rowless@example.com"
	hash := makeTestPasskeyLink(t, database, email)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := passkeys.EnrollTx(t.Context(), tx, hash, email, testPasskeyCredential("rowless")); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("an enrollment of an address with no people row: %v, want pgx.ErrNoRows", err)
	}
	var people int
	if err := tx.QueryRow(t.Context(), `select count(*) from people where email = $1`, email).Scan(&people); err != nil || people != 0 {
		t.Fatalf("the refused enrollment left %d people rows (%v), want none", people, err)
	}
}

func TestPasskeyCeremoniesAreSingleUseAndKeepTheirClockMargin(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	now := databaseNow(t, database.Pool)
	used := UsedCeremony{Challenge: "one challenge", Expires: now.Add(5 * time.Minute)}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- passkeys.UseCeremony(t.Context(), used)
		}()
	}
	close(start)
	succeeded, refused := 0, 0
	for range 2 {
		switch err := testwait.Receive(t, "a concurrent challenge use", results); {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrPasskeyCeremonyUsed):
			refused++
		default:
			t.Fatalf("challenge use: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("challenge uses: %d committed, %d replayed; want one each", succeeded, refused)
	}
	hash := sha256.Sum256([]byte(used.Challenge))
	var stored []byte
	if err := database.Pool.QueryRow(t.Context(), `select challenge_sha256 from passkey_ceremonies`).Scan(&stored); err != nil ||
		!reflect.DeepEqual(stored, hash[:]) {
		t.Fatalf("stored challenge: %x (%v), want its SHA-256 %x", stored, err, hash)
	}
	recent, old := sha256.Sum256([]byte("recent")), sha256.Sum256([]byte("old"))
	if _, err := database.Pool.Exec(t.Context(), `insert into passkey_ceremonies values
		($1, now()), ($2, now() - interval '2 minutes')`, recent[:], old[:]); err != nil {
		t.Fatal(err)
	}
	if err := passkeys.UseCeremony(t.Context(), UsedCeremony{Challenge: "next", Expires: now.Add(5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	var keptRecent, keptOld bool
	if err := database.Pool.QueryRow(t.Context(), `select
		exists(select 1 from passkey_ceremonies where challenge_sha256 = $1),
		exists(select 1 from passkey_ceremonies where challenge_sha256 = $2)`, recent[:], old[:]).Scan(&keptRecent, &keptOld); err != nil ||
		!keptRecent || keptOld {
		t.Fatalf("challenge retention: recent %t, old %t (%v), want true, false", keptRecent, keptOld, err)
	}
}

func TestPasskeyCountersAdvanceAtomicallyAndDeletedKeysStayDeleted(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "person@example.com"
	credential := testPasskeyCredential("counter")
	credential.SignCount = 5
	enrollTestPasskey(t, database, passkeys, email, credential)
	read, err := passkeys.Passkey(t.Context(), credential.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range []uint32{0, 4, 5} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, got := passkeys.SignInTx(t.Context(), tx, read, count, 5)
		tx.Rollback(t.Context())
		if !errors.Is(got, ErrPasskeySignCount) {
			t.Fatalf("counter 5 -> %d: %v, want counter refusal", count, got)
		}
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				results <- err
				return
			}
			defer tx.Rollback(context.Background())
			if _, err = passkeys.SignInTx(t.Context(), tx, read, 6, 13); err == nil {
				err = tx.Commit(t.Context())
			}
			results <- err
		}()
	}
	close(start)
	succeeded, refused := 0, 0
	for range 2 {
		switch err := testwait.Receive(t, "a concurrent sign-in", results); {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrPasskeySignCount):
			refused++
		default:
			t.Fatalf("concurrent counter update: %v", err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("counter updates: %d committed, %d refused, want one each", succeeded, refused)
	}
	stored, err := passkeys.Passkey(t.Context(), credential.ID)
	if err != nil || stored.SignCount != 6 || stored.Flags != 13 {
		t.Fatalf("updated key: %+v (%v), want count 6, flags 13", stored, err)
	}
	var used, confirmed bool
	if err := database.Pool.QueryRow(t.Context(), `select k.last_used_at is not null,
		a.passkey_signed_in_at is not null and a.passkey_confirmed_at is not null
		from passkeys k join people a using (email) where k.credential_id = $1`, credential.ID).Scan(&used, &confirmed); err != nil || !used || !confirmed {
		t.Fatalf("sign-in stamps: used %t, confirmed %t (%v), want both", used, confirmed, err)
	}
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		_, err := EndPasskeySignInTx(t.Context(), tx, email)
		return err
	})
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := passkeys.SignInTx(t.Context(), tx, stored, 7, 13); !errors.Is(err, ErrPasskeyUnknown) {
		t.Fatalf("verified key deleted before finish: %v, want unknown", err)
	}
}

func TestPasskeyZeroCountersStillRequireASingleUseCeremony(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	credential := testPasskeyCredential("zero-counter")
	enrollTestPasskey(t, database, passkeys, "person@example.com", credential)
	read, err := passkeys.Passkey(t.Context(), credential.ID)
	if err != nil {
		t.Fatal(err)
	}
	ceremony := UsedCeremony{Challenge: "zero-counter-sign-in", Expires: databaseNow(t, database.Pool).Add(5 * time.Minute)}
	if err := passkeys.UseCeremony(t.Context(), ceremony); err != nil {
		t.Fatal(err)
	}
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		_, err := passkeys.SignInTx(t.Context(), tx, read, 0, 5)
		return err
	})
	if err := passkeys.UseCeremony(t.Context(), ceremony); !errors.Is(err, ErrPasskeyCeremonyUsed) {
		t.Fatalf("same zero-counter answer's ceremony: %v, want replay refused", err)
	}
}

func TestEndingAPasskeySignInRevokesOnlyOnceAndKeepsTheHandle(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "person@example.com"
	credential := testPasskeyCredential("deleted")
	generation := enrollTestPasskey(t, database, passkeys, email, credential)
	makeTestPasskeyLink(t, database, email)
	for i := range 2 {
		passkeyTransaction(t, database, func(tx pgx.Tx) error {
			ended, err := EndPasskeySignInTx(t.Context(), tx, email)
			if err == nil && ended != (i == 0) {
				t.Fatalf("end %d ended %t, want %t", i, ended, i == 0)
			}
			return err
		})
		got, found, err := CurrentSessionGeneration(t.Context(), database.Pool, email)
		if err != nil || !found || got != generation+1 {
			t.Fatalf("end %d generation %d, found %t (%v), want %d", i, got, found, err, generation+1)
		}
	}
	account, err := passkeys.Account(t.Context(), email)
	if err != nil || account.Confirmed || len(account.Credentials) != 0 || !reflect.DeepEqual(account.UserHandle, credential.UserHandle) {
		t.Fatalf("ended account: %+v (%v), want stable handle, no keys or confirmation", account, err)
	}
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		if _, _, err := passkeys.LockAccountTx(t.Context(), tx, email); err != nil {
			return err
		}
		renewed, err := passkeys.ConfirmLockedTx(t.Context(), tx, email)
		if err == nil && renewed {
			t.Fatal("an ended confirmation was renewed")
		}
		return err
	})
	next := enrollTestPasskey(t, database, passkeys, email, testPasskeyCredential("re-enrolled"))
	if next != generation+1 {
		t.Fatalf("re-enrollment captured %d, want %d", next, generation+1)
	}
	hash := makeTestPasskeyLink(t, database, email)
	moved := testPasskeyCredential("another-handle")
	moved.UserHandle = []byte("fedcba9876543210")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := passkeys.EnrollTx(t.Context(), tx, hash, email, moved); !errors.Is(err, ErrEnrollmentSuperseded) {
		t.Fatalf("different account handle: %v, want enrollment superseded", err)
	}
}

func TestEndingOnlyPasskeyLinksDoesNotRevokeSessions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const email = "links-only@example.com"
	generation, err := EnsureSessionIn(t.Context(), database.Pool, email)
	if err != nil {
		t.Fatal(err)
	}
	hash := makeTestPasskeyLink(t, database, email)
	passkeyTransaction(t, database, func(tx pgx.Tx) error {
		ended, err := EndPasskeySignInTx(t.Context(), tx, email)
		if err == nil && !ended {
			t.Fatal("the unused link was not ended")
		}
		return err
	})
	got, found, err := CurrentSessionGeneration(t.Context(), database.Pool, email)
	if err != nil || !found || got != generation {
		t.Fatalf("links-only end generation %d, found %t (%v), want %d", got, found, err, generation)
	}
	if _, err := NewPgPasskeys(database.Pool).Link(t.Context(), hash); !errors.Is(err, ErrInvitationUnknown) {
		t.Fatalf("ended link: %v, want unknown", err)
	}
}

// TestPasskeyStoreSignInLeavesGooglesPeopleColumnsAlone: an enrollment and a sign-in write only the
// passkey columns of the person's people row, and no column of Google's sign-in, their kind or their
// sign-in epoch.
func TestPasskeyStoreSignInLeavesGooglesPeopleColumnsAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind string
		issuer     bool
	}{
		{name: "member_without_an_issuer_sign_in", kind: "restricted"},
		{name: "member_with_an_issuer_sign_in", kind: "full", issuer: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := openTestStore(t)
			passkeys := NewPgPasskeys(database.Pool)
			const email = "person@example.com"
			if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind, signed_in_at, sub, refresh_token, confirmed_at)
				values ($1, $2, now() - interval '1 day', case when $3 then 'issuer-subject' end,
				case when $3 then 'stored-issuer-token' end, case when $3 then now() - interval '1 day' end)`,
				email, row.kind, row.issuer); err != nil {
				t.Fatal(err)
			}
			readPerson := func() string {
				t.Helper()
				var state string
				if err := database.Pool.QueryRow(t.Context(), `select (to_jsonb(p) - 'passkey_handle' - 'passkey_signed_in_at' - 'passkey_confirmed_at')::text
					from people p where email = $1`, email).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			before := readPerson()
			credential := testPasskeyCredential("sign-in")
			generation := enrollTestPasskey(t, database, passkeys, email, credential)
			read, err := passkeys.Passkey(t.Context(), credential.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update people
				set passkey_signed_in_at = now() - interval '1 day', passkey_confirmed_at = null where email = $1`, email); err != nil {
				t.Fatal(err)
			}
			passkeyTransaction(t, database, func(tx pgx.Tx) error {
				got, err := passkeys.SignInTx(t.Context(), tx, read, 1, credential.Flags)
				if err == nil && got != generation {
					t.Fatalf("sign-in captured generation %d, want %d", got, generation)
				}
				return err
			})
			if account, err := passkeys.Account(t.Context(), email); err != nil || !account.Confirmed {
				t.Fatalf("signed-in passkey account: %+v (%v), want confirmed", account, err)
			}
			if after := readPerson(); before != after {
				t.Fatalf("passkey writes changed the people row's other columns:\nbefore %s\nafter %s", before, after)
			}
		})
	}
}

func TestPasskeySchemaRejectsMalformedIdentityRows(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct{ name, sql string }{
		{"link_hash", `insert into passkey_links values ('x', 'a@example.com', 'admin', now(), now() + interval '7 days', null)`},
		{"link_email", `insert into passkey_links values (decode(repeat('00', 32), 'hex'), 'A@example.com', 'admin', now(), now() + interval '7 days', null)`},
		{"link_expiry", `insert into passkey_links values (decode(repeat('00', 32), 'hex'), 'a@example.com', 'admin', now(), now(), null)`},
		{"credential_id_empty", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('', 'a@example.com', 'handle', 'key', '', 0)`},
		{"credential_id_long", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values (decode(repeat('00', 1024), 'hex'), 'a@example.com', 'handle', 'key', '', 0)`},
		{"key_handle_empty", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', '', 'key', '', 0)`},
		{"key_handle_long", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', decode(repeat('00', 65), 'hex'), 'key', '', 0)`},
		{"key_public_empty", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', 'handle', '', '', 0)`},
		{"counter_negative", `insert into passkeys (credential_id, email, user_handle, public_key, sign_count, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', -1, '', 0)`},
		{"counter_overflow", `insert into passkeys (credential_id, email, user_handle, public_key, sign_count, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', 4294967296, '', 0)`},
		{"aaguid_length", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', 'short', 0)`},
		{"flags_negative", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', '', -1)`},
		{"flags_overflow", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', '', 256)`},
		{"account_handle", `insert into people (email, passkey_handle) values ('a@example.com', 'short')`},
		{"account_sign_in_without_handle", `insert into people (email, passkey_signed_in_at) values ('a@example.com', now())`},
		{"account_confirmation_without_handle", `insert into people (email, passkey_confirmed_at) values ('a@example.com', now())`},
		{"challenge_hash", `insert into passkey_ceremonies values ('short', now())`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), row.sql)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Fatalf("malformed identity row: %v, want check_violation", err)
			}
		})
	}
	for _, row := range []struct{ name, sql string }{
		{"stable_handle_unique", `insert into people (email, passkey_handle) values ('a@example.com', '0123456789abcdef'), ('b@example.com', '0123456789abcdef')`},
		{"credential_id_unique", `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags) values ('id', 'a@example.com', 'handle', 'key', '', 0), ('id', 'b@example.com', 'handle', 'key', '', 0)`},
		{"challenge_unique", `insert into passkey_ceremonies values (decode(repeat('00', 32), 'hex'), now()), (decode(repeat('00', 32), 'hex'), now())`},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), row.sql)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
				t.Fatalf("duplicate identity row: %v, want unique_violation", err)
			}
		})
	}
}

func TestPasskeyDeletionLocksAnAddressBeforeItsFirstEnrollment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	passkeys := NewPgPasskeys(database.Pool)
	const email = "first@example.com"
	recordTestPerson(t, database, email)
	hash := makeTestPasskeyLink(t, database, email)
	deleting, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer deleting.Rollback(context.Background())
	if revoked, err := DeletePasskeysTx(t.Context(), deleting, email); err != nil || revoked {
		t.Fatalf("delete before an account exists: revoked %t (%v), want false", revoked, err)
	}
	enrolling, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer enrolling.Rollback(context.Background())
	enrollingPID, deletingPID := int(BackendPID(enrolling)), int(BackendPID(deleting))
	results := make(chan error, 1)
	go func() {
		_, err := passkeys.EnrollTx(t.Context(), enrolling, hash, email, testPasskeyCredential("first"))
		if err == nil {
			err = enrolling.Commit(t.Context())
		}
		results <- err
	}()
	testwait.Until(t, "the first enrollment to wait for the deletion's account lock", func() (bool, bool) {
		select {
		case err := <-results:
			t.Fatalf("the first enrollment finished before deletion released the account lock: %v", err)
		default:
		}
		var blocked bool
		if err := database.Pool.QueryRow(t.Context(), `select $2::int = any(pg_blocking_pids($1::int))`,
			enrollingPID, deletingPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if err := deleting.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first enrollment after deletion", results); err != nil {
		t.Fatal(err)
	}
	account, err := passkeys.Account(t.Context(), email)
	if err != nil || !account.Confirmed || len(account.Credentials) != 1 {
		t.Fatalf("the later enrollment: %+v (%v), want one confirmed credential", account, err)
	}
}

func TestConcurrentPasskeyLinksLeaveOneUnusedLink(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, token := range []string{"first link", "second link"} {
		hash := sha256.Sum256([]byte(token))
		go func() {
			<-start
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				results <- err
				return
			}
			defer tx.Rollback(context.Background())
			if _, _, err = MakeLinkTx(t.Context(), tx, hash, "person@example.com", "admin@example.com"); err == nil {
				err = tx.Commit(t.Context())
			}
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := testwait.Receive(t, "a concurrent link maker", results); err != nil {
			t.Fatal(err)
		}
	}
	var unused int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from passkey_links where email = 'person@example.com' and used_at is null`).Scan(&unused); err != nil || unused != 1 {
		t.Fatalf("concurrent link makers left %d unused links (%v), want 1", unused, err)
	}
}

func TestEndingAPasskeySignInRevokesForKeysOrConfirmation(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"keys_only", "confirmation_only"} {
		t.Run(state, func(t *testing.T) {
			database := openTestStore(t)
			passkeys := NewPgPasskeys(database.Pool)
			const email = "person@example.com"
			generation := enrollTestPasskey(t, database, passkeys, email, testPasskeyCredential("ended"))
			stage := `update people set passkey_confirmed_at = null where email = $1`
			if state == "confirmation_only" {
				stage = `delete from passkeys where email = $1`
			}
			if _, err := database.Pool.Exec(t.Context(), stage, email); err != nil {
				t.Fatal(err)
			}
			for attempt := range 2 {
				passkeyTransaction(t, database, func(tx pgx.Tx) error {
					ended, err := EndPasskeySignInTx(t.Context(), tx, email)
					if err == nil && ended != (attempt == 0) {
						t.Fatalf("end %d: ended %t, want %t", attempt, ended, attempt == 0)
					}
					return err
				})
			}
			got, found, err := CurrentSessionGeneration(t.Context(), database.Pool, email)
			if err != nil || !found || got != generation+1 {
				t.Fatalf("generation after two ends: %d, found %t (%v), want %d", got, found, err, generation+1)
			}
			account, err := passkeys.Account(t.Context(), email)
			if err != nil || account.Confirmed || len(account.Credentials) != 0 {
				t.Fatalf("ended account: %+v (%v), want no keys or confirmation", account, err)
			}
		})
	}
}
