package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The refusals a ceremony's caller maps to its HTTP contract.
var (
	ErrInvitationUnknown    = errors.New("no invitation has this token")
	ErrInvitationUsed       = errors.New("the invitation was used")
	ErrInvitationExpired    = errors.New("the invitation has expired")
	ErrEnrollmentSuperseded = errors.New("another enrollment of this address finished first")
	ErrPasskeyUnknown       = errors.New("no passkey has this credential")
	ErrPasskeySignCount     = errors.New("the passkey's signature counter did not advance")
	ErrPasskeyCeremonyUsed  = errors.New("the passkey ceremony's answer was used")
)

// PasskeyLinkLifetime is how long an admin's unused enrollment link lasts.
const PasskeyLinkLifetime = 7 * 24 * time.Hour

// PasskeyLink is a link's state, judged by the database's clock. It holds no token.
type PasskeyLink struct {
	Email   string
	MadeBy  string
	Used    bool
	Expired bool
}

// Refusal is nil for a link that still enrolls. A used link stays used after its expiry.
func (link PasskeyLink) Refusal() error {
	switch {
	case link.Used:
		return ErrInvitationUsed
	case link.Expired:
		return ErrInvitationExpired
	default:
		return nil
	}
}

// PasskeyCredential is a WebAuthn credential: its id, stable user handle, COSE public key,
// counter, AAGUID, browser-reported transports and go-webauthn's one-byte credential flags.
type PasskeyCredential struct {
	ID         []byte
	UserHandle []byte
	PublicKey  []byte
	SignCount  uint32
	AAGUID     []byte
	Transports []string
	Flags      byte
}

// StoredPasskey is a credential and the person it signs in.
type StoredPasskey struct {
	Email string
	PasskeyCredential
}

// PasskeyAccount holds an email's stable user handle and whether its passkey sign-in stands.
// Account also fills Credentials, the ids a new enrollment must exclude.
type PasskeyAccount struct {
	UserHandle  []byte
	Confirmed   bool
	Credentials [][]byte
}

// PgPasskeys stores passkey identity on the system pool, separately from Google's people columns.
// A transaction that also locks people does so first. Every credential or confirmation write
// then locks the account's address and row before any link or credential, and takes the session
// row last. The address lock also serializes an account's first enrollment with its deletion,
// when no account row exists yet. This order keeps every passkey write free of lock cycles.
type PgPasskeys struct {
	pool *Pool
}

func NewPgPasskeys(pool *Pool) *PgPasskeys {
	return &PgPasskeys{pool: pool}
}

// Begin opens a transaction on the system pool for an invitation check and its passkey writes.
func (p *PgPasskeys) Begin(ctx context.Context) (pgx.Tx, error) {
	return p.pool.Begin(ctx)
}

// UsedCeremony is the challenge a finish consumed and when its signed cookie lapses.
type UsedCeremony struct {
	Challenge string
	Expires   time.Time
}

// useCeremonyTx retains each challenge's hash until a minute after expiry. The margin keeps a
// database clock ahead of a process from freeing a challenge while its cookie still verifies.
// Enrollment calls this in its write transaction; sign-in calls UseCeremony before verification,
// so even a refused sign-in answer consumes its challenge. Begins write nothing.
func useCeremonyTx(ctx context.Context, tx pgx.Tx, ceremony UsedCeremony) error {
	if _, err := tx.Exec(ctx, `delete from passkey_ceremonies where expires_at <= now() - interval '1 minute'`); err != nil {
		return fmt.Errorf("delete the lapsed passkey ceremonies: %w", err)
	}
	hash := sha256.Sum256([]byte(ceremony.Challenge))
	used, err := tx.Exec(ctx, `insert into passkey_ceremonies (challenge_sha256, expires_at) values ($1, $2)
		on conflict (challenge_sha256) do nothing`, hash[:], ceremony.Expires)
	if err != nil {
		return fmt.Errorf("record the passkey ceremony used: %w", err)
	}
	if used.RowsAffected() == 0 {
		return ErrPasskeyCeremonyUsed
	}
	return nil
}

// UseCeremony consumes a sign-in challenge in its own transaction, before verification.
func (p *PgPasskeys) UseCeremony(ctx context.Context, ceremony UsedCeremony) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("record the passkey ceremony used: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := useCeremonyTx(ctx, tx, ceremony); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record the passkey ceremony used: %w", err)
	}
	return nil
}

// MakeLinkTx replaces every unused link of email and returns the new link's database-clock
// timestamps. tokenHash is the SHA-256 of 32 random bytes; the token itself is never stored.
// The caller has checked the admin's authority and the email's invitation and Workspace rule.
func MakeLinkTx(ctx context.Context, tx pgx.Tx, tokenHash [32]byte, email, madeBy string) (madeAt, expiresAt time.Time, err error) {
	login := model.CanonicalLogin(email)
	// Serialize two link makers even when no link or account exists yet. No other operation
	// takes this lock, and this operation takes no account or credential lock afterwards.
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('dispatch passkey links:' || $1, 0))`, login); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("lock the person's enrollment links: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from passkey_links where email = $1 and used_at is null`, login); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("end the person's earlier links: %w", err)
	}
	err = tx.QueryRow(ctx, `insert into passkey_links (token_sha256, email, made_by, expires_at)
		values ($1, $2, $3, now() + $4::bigint * interval '1 second') returning made_at, expires_at`,
		tokenHash[:], login, madeBy, int64(PasskeyLinkLifetime/time.Second)).Scan(&madeAt, &expiresAt)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("record the passkey link: %w", err)
	}
	return madeAt, expiresAt, nil
}

// Link reads the hashed token's state without locking it. EnrollTx checks it again under lock.
func (p *PgPasskeys) Link(ctx context.Context, tokenHash [32]byte) (PasskeyLink, error) {
	return readPasskeyLink(ctx, p.pool, tokenHash, "")
}

func readPasskeyLink(ctx context.Context, q Queryer, tokenHash [32]byte, lock string) (PasskeyLink, error) {
	var link PasskeyLink
	err := q.QueryRow(ctx, `select email, made_by, used_at is not null, expires_at <= now()
		from passkey_links where token_sha256 = $1 `+lock, tokenHash[:]).Scan(&link.Email, &link.MadeBy, &link.Used, &link.Expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return PasskeyLink{}, ErrInvitationUnknown
	}
	if err != nil {
		return PasskeyLink{}, fmt.Errorf("read the passkey link: %w", err)
	}
	return link, nil
}

// Account reads the handle and exclusions an enrollment begins from. A new email has no handle;
// the caller makes 16 random bytes for its ceremony, and EnrollTx records them only at finish.
func (p *PgPasskeys) Account(ctx context.Context, email string) (PasskeyAccount, error) {
	login := model.CanonicalLogin(email)
	account, _, err := readPasskeyAccount(ctx, p.pool, login, "")
	if err != nil {
		return PasskeyAccount{}, err
	}
	rows, err := p.pool.Query(ctx, `select credential_id from passkeys where email = $1 order by created_at, credential_id`, login)
	if err != nil {
		return PasskeyAccount{}, fmt.Errorf("read the person's passkeys: %w", err)
	}
	account.Credentials, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return PasskeyAccount{}, fmt.Errorf("read the person's passkeys: %w", err)
	}
	return account, nil
}

func readPasskeyAccount(ctx context.Context, q Queryer, email, lock string) (PasskeyAccount, bool, error) {
	var account PasskeyAccount
	err := q.QueryRow(ctx, `select user_handle, confirmed_at is not null from passkey_accounts where email = $1 `+lock,
		email).Scan(&account.UserHandle, &account.Confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return PasskeyAccount{}, false, nil
	}
	if err != nil {
		return PasskeyAccount{}, false, fmt.Errorf("read the person's passkey account: %w", err)
	}
	return account, true, nil
}

// LockAccountTx locks the address and any existing account before an invitation read and its
// confirmation or end. A missing account returns found false. It creates no account.
func (p *PgPasskeys) LockAccountTx(ctx context.Context, tx pgx.Tx, email string) (account PasskeyAccount, found bool, err error) {
	return lockPasskeyAccountTx(ctx, tx, model.CanonicalLogin(email))
}

func lockPasskeyAccountTx(ctx context.Context, tx pgx.Tx, email string) (PasskeyAccount, bool, error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('dispatch passkey account:' || $1, 0))`, email); err != nil {
		return PasskeyAccount{}, false, fmt.Errorf("lock the person's passkey account: %w", err)
	}
	return readPasskeyAccount(ctx, tx, email, "for update")
}

// EnrollTx records a verified enrollment in the invited-member settlement's transaction. It
// consumes the challenge, establishes or locks the stable handle, locks and spends the link,
// stores the credential and confirms the account. A different first enrollment's handle is
// refused. It returns the session generation captured while the account lock is still held;
// the caller commits before checking SessionStands and signs only that captured generation.
// Any error requires the caller to roll back the entire transaction.
func (p *PgPasskeys) EnrollTx(ctx context.Context, tx pgx.Tx, ceremony UsedCeremony, tokenHash [32]byte, email string, credential PasskeyCredential) (int64, error) {
	login := model.CanonicalLogin(email)
	if err := useCeremonyTx(ctx, tx, ceremony); err != nil {
		return 0, err
	}
	account, found, err := p.LockAccountTx(ctx, tx, login)
	if err != nil {
		return 0, err
	}
	// A consumed link stays used even when another tab proposed a different first handle.
	// Judge it under lock before establishing the handle or refusing a superseded enrollment.
	link, err := readPasskeyLink(ctx, tx, tokenHash, "for update")
	if err != nil {
		return 0, err
	}
	if link.Email != login {
		return 0, ErrInvitationUnknown
	}
	if err := link.Refusal(); err != nil {
		return 0, err
	}
	if !found {
		if _, err := tx.Exec(ctx, `insert into passkey_accounts (email, user_handle) values ($1, $2)`,
			login, credential.UserHandle); err != nil {
			return 0, fmt.Errorf("record the person's passkey handle: %w", err)
		}
	} else if !bytes.Equal(account.UserHandle, credential.UserHandle) {
		return 0, ErrEnrollmentSuperseded
	}
	if _, err := tx.Exec(ctx, `insert into passkeys (credential_id, email, user_handle, public_key, sign_count, aaguid, transports, flags)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, credential.ID, login, credential.UserHandle, credential.PublicKey,
		int64(credential.SignCount), aaguidOf(credential.AAGUID), transportsOf(credential.Transports), int16(credential.Flags)); err != nil {
		return 0, fmt.Errorf("store the passkey: %w", err)
	}
	if _, err := tx.Exec(ctx, `update passkey_links set used_at = now() where token_sha256 = $1`, tokenHash[:]); err != nil {
		return 0, fmt.Errorf("use the passkey link: %w", err)
	}
	return confirmPasskeySignInTx(ctx, tx, login)
}

// Passkey reads the credential used to verify an assertion. SignInTx reads it again under lock.
func (p *PgPasskeys) Passkey(ctx context.Context, credentialID []byte) (StoredPasskey, error) {
	return readPasskey(ctx, p.pool, credentialID, "")
}

func readPasskey(ctx context.Context, q Queryer, credentialID []byte, lock string) (StoredPasskey, error) {
	var passkey StoredPasskey
	var signCount int64
	var flags int16
	err := q.QueryRow(ctx, `select email, credential_id, user_handle, public_key, sign_count, aaguid, transports, flags
		from passkeys where credential_id = $1 `+lock, credentialID).
		Scan(&passkey.Email, &passkey.ID, &passkey.UserHandle, &passkey.PublicKey, &signCount, &passkey.AAGUID, &passkey.Transports, &flags)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredPasskey{}, ErrPasskeyUnknown
	}
	if err != nil {
		return StoredPasskey{}, fmt.Errorf("read the passkey: %w", err)
	}
	passkey.SignCount, passkey.Flags = uint32(signCount), byte(flags)
	return passkey, nil
}

// SignInTx records a verified assertion in the invited-member settlement's transaction, after
// UseCeremony consumed its challenge. It locks the account before the key and accepts only the
// handle and counter read for verification. A nonzero counter must advance, and another finish
// that advanced it first is refused. Both-zero authenticators rely on the single-use challenge.
// It confirms the account and returns the captured session generation, as EnrollTx does.
func (p *PgPasskeys) SignInTx(ctx context.Context, tx pgx.Tx, read StoredPasskey, signCount uint32, flags byte) (int64, error) {
	account, found, err := p.LockAccountTx(ctx, tx, read.Email)
	if err != nil {
		return 0, err
	}
	if !found || !bytes.Equal(account.UserHandle, read.UserHandle) {
		return 0, ErrPasskeyUnknown
	}
	locked, err := readPasskey(ctx, tx, read.ID, "for update")
	if err != nil {
		return 0, err
	}
	if locked.Email != read.Email || !bytes.Equal(locked.UserHandle, read.UserHandle) {
		return 0, ErrPasskeyUnknown
	}
	if locked.SignCount != read.SignCount || ((locked.SignCount != 0 || signCount != 0) && signCount <= locked.SignCount) {
		return 0, ErrPasskeySignCount
	}
	if _, err := tx.Exec(ctx, `update passkeys set sign_count = $2, flags = $3, last_used_at = now() where credential_id = $1`,
		locked.ID, int64(signCount), int16(flags)); err != nil {
		return 0, fmt.Errorf("record the passkey's use: %w", err)
	}
	return confirmPasskeySignInTx(ctx, tx, locked.Email)
}

func confirmPasskeySignInTx(ctx context.Context, tx pgx.Tx, email string) (int64, error) {
	if _, err := tx.Exec(ctx, `update passkey_accounts set signed_in_at = now(), confirmed_at = now() where email = $1`, email); err != nil {
		return 0, fmt.Errorf("record the passkey sign-in: %w", err)
	}
	return EnsureSessionIn(ctx, tx, email)
}

// SessionStands checks the captured finish's generation and that same email's confirmation in
// one snapshot. A deletion followed by another enrollment cannot revive the old generation.
func (p *PgPasskeys) SessionStands(ctx context.Context, email string, generation int64) (bool, error) {
	var stands bool
	err := p.pool.QueryRow(ctx, `select exists (
		select 1 from passkey_accounts a join user_sessions s on s.login = a.email
		where a.email = $1 and a.confirmed_at is not null and s.generation = $2
	)`, model.CanonicalLogin(email), generation).Scan(&stands)
	if err != nil {
		return false, fmt.Errorf("check the passkey session's generation: %w", err)
	}
	return stands, nil
}

// ConfirmTx renews only a still-confirmed account with a credential, under its account lock.
// An end that committed first cannot be undone by a recheck that read the old confirmation.
func (p *PgPasskeys) ConfirmTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	login := model.CanonicalLogin(email)
	account, found, err := p.LockAccountTx(ctx, tx, login)
	if err != nil || !found || !account.Confirmed {
		return false, err
	}
	return p.ConfirmLockedTx(ctx, tx, login)
}

// AccountsDueForSweep reads only accounts that still hold a credential and whose confirmation
// is absent or at least maxAge old, judged by the database's clock.
func (p *PgPasskeys) AccountsDueForSweep(ctx context.Context, maxAge time.Duration) ([]string, error) {
	rows, err := p.pool.Query(ctx, `select a.email from passkey_accounts a where `+passkeySweepDueSQL+` order by a.email`, maxAge.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the passkey accounts due for a check: %w", err)
	}
	emails, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the passkey accounts due for a check: %w", err)
	}
	return emails, nil
}

const passkeySweepDueSQL = `(a.confirmed_at is null or a.confirmed_at <= now() - make_interval(secs => $1))
	and exists (select 1 from passkeys k where k.email = a.email)`

// LockAccountDueForSweepTx locks the account before rechecking the sweep's selection. A deletion
// or renewal since the selection makes this a miss, so no ended account's invitation is read.
func (p *PgPasskeys) LockAccountDueForSweepTx(ctx context.Context, tx pgx.Tx, email string, maxAge time.Duration) (bool, error) {
	_, found, err := p.LockAccountTx(ctx, tx, email)
	if err != nil || !found {
		return false, err
	}
	var due bool
	err = tx.QueryRow(ctx, `select `+passkeySweepDueSQL+` from passkey_accounts a where a.email = $2`,
		maxAge.Seconds(), model.CanonicalLogin(email)).Scan(&due)
	if err != nil {
		return false, fmt.Errorf("check whether the passkey account is still due: %w", err)
	}
	return due, nil
}

// ConfirmLockedTx renews an invited account that still holds a credential. Its caller holds
// LockAccountTx and has checked either the request's existing confirmation or the sweep's due
// predicate, then read the invitation in tx. Only the sweep may renew a null confirmation.
func (p *PgPasskeys) ConfirmLockedTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	updated, err := tx.Exec(ctx, `update passkey_accounts set confirmed_at = now()
		where email = $1 and exists (select 1 from passkeys where email = $1)`, model.CanonicalLogin(email))
	if err != nil {
		return false, fmt.Errorf("confirm the passkey sign-in: %w", err)
	}
	return updated.RowsAffected() > 0, nil
}

// CountsByEmail counts the requested emails in one grouped query through the caller's pool or
// transaction, preserving a member/access read's visibility context. Missing emails have zero.
func CountsByEmail(ctx context.Context, q Queryer, emails []string) (map[string]int, error) {
	counts := make(map[string]int, len(emails))
	for _, email := range emails {
		counts[email] = 0
	}
	if len(emails) == 0 {
		return counts, nil
	}
	rows, err := q.Query(ctx, `select email, count(*) from passkeys where email = any($1) group by email`, emails)
	if err != nil {
		return nil, fmt.Errorf("count the people's passkeys: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var email string
		var count int
		if err := rows.Scan(&email, &count); err != nil {
			return nil, fmt.Errorf("count the people's passkeys: %w", err)
		}
		counts[email] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count the people's passkeys: %w", err)
	}
	return counts, nil
}

// DeletePasskeysTx locks the account, deletes every key and clears its confirmation, keeping
// the handle for re-enrollment. It reports the deleted count and whether it cleared a
// confirmation. The admin's deletion revokes sessions in this transaction only if either is
// nonzero; EndPasskeySignInTx applies that rule and also deletes unused links.
func DeletePasskeysTx(ctx context.Context, tx pgx.Tx, email string) (deleted int64, confirmed bool, err error) {
	login := model.CanonicalLogin(email)
	account, _, err := lockPasskeyAccountTx(ctx, tx, login)
	if err != nil {
		return 0, false, err
	}
	keys, err := tx.Exec(ctx, `delete from passkeys where email = $1`, login)
	if err != nil {
		return 0, false, fmt.Errorf("delete the person's passkeys: %w", err)
	}
	if account.Confirmed {
		if _, err := tx.Exec(ctx, `update passkey_accounts set confirmed_at = null where email = $1`, login); err != nil {
			return 0, false, fmt.Errorf("end the passkey confirmation: %w", err)
		}
	}
	return keys.RowsAffected(), account.Confirmed, nil
}

// EndPasskeySignInTx deletes passkeys, clears confirmation, ends unused links and revokes
// browser sessions only if it deleted a key or cleared confirmation. A repeated end changes
// no generation and never writes Google's people columns or the account's stable handle.
// Its result reports whether any key, confirmation or unused link was ended.
func EndPasskeySignInTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	login := model.CanonicalLogin(email)
	deleted, confirmed, err := DeletePasskeysTx(ctx, tx, login)
	if err != nil {
		return false, err
	}
	links, err := tx.Exec(ctx, `delete from passkey_links where email = $1 and used_at is null`, login)
	if err != nil {
		return false, fmt.Errorf("end the person's unused passkey links: %w", err)
	}
	if deleted > 0 || confirmed {
		if _, err := tx.Exec(ctx, revokeSessionsSQL, login); err != nil {
			return false, fmt.Errorf("end the person's sessions: %w", err)
		}
	}
	return deleted > 0 || confirmed || links.RowsAffected() > 0, nil
}

// aaguidOf stores no AAGUID for an absent or all-zero authenticator id.
func aaguidOf(aaguid []byte) []byte {
	for _, b := range aaguid {
		if b != 0 {
			return aaguid
		}
	}
	return []byte{}
}

func transportsOf(transports []string) []string {
	if transports == nil {
		return []string{}
	}
	return transports
}
