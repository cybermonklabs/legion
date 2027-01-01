package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fold"
)

// The refusals a ceremony's caller maps to its HTTP contract.
var (
	ErrInvitationUnknown    = errors.New("no invitation has this token")
	ErrInvitationUsed       = errors.New("the invitation was used")
	ErrInvitationExpired    = errors.New("the invitation has expired")
	ErrInvitationWithdrawn  = errors.New("the invitation for this link was withdrawn")
	ErrEnrollmentSuperseded = errors.New("another enrollment of this address finished first")
	ErrPasskeyUnknown       = errors.New("no passkey has this credential")
	ErrPasskeySignCount     = errors.New("the passkey's signature counter did not advance")
	ErrPasskeyCeremonyUsed  = errors.New("the passkey ceremony's answer was used")
)

// PasskeyLinkLifetime is how long an admin's unused enrollment link lasts.
const PasskeyLinkLifetime = 7 * 24 * time.Hour

// PasskeyLink is a link's state, judged by the database's clock. It holds no token.
type PasskeyLink struct {
	Email     string
	Used      bool
	Expired   bool
	Withdrawn bool
}

// Refusal is nil for a link that still enrolls. A used link stays used after its expiry.
func (link PasskeyLink) Refusal() error {
	switch {
	case link.Used:
		return ErrInvitationUsed
	case link.Withdrawn:
		return ErrInvitationWithdrawn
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

// PasskeyAccount holds an email's stable user handle and whether its passkey sign-in stands, from
// the passkey columns of the person's people row. Account also fills Credentials, the ids a new
// enrollment must exclude.
type PasskeyAccount struct {
	UserHandle  []byte
	Confirmed   bool
	Credentials [][]byte
}

// PgPasskeys stores passkey identity on the system pool: links, credentials and used challenges in
// their own tables, and a person's stable handle and sign-in in the passkey columns of their people
// row, beside Google's columns, which it never writes. Every credential or confirmation write locks
// the account's address (LockPasskeyAddress) and then the person's row before any link or
// credential, and takes the session row last. The address lock also serializes a person's first
// enrollment with its deletion, when no handle exists yet. This order keeps every passkey write
// free of lock cycles.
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

// UseCeremony consumes an enrollment or sign-in challenge in its own transaction, before
// verification, so even a refused finish consumes its challenge. Begins write nothing.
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

// LockPasskeyLinks serializes replacement and withdrawal for a canonical login, even
// before its first link exists. Check the listing in a separate statement after the lock.
func LockPasskeyLinks(ctx context.Context, tx pgx.Tx, login string) error {
	if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('dispatch passkey links:' || $1, 0))`, login); err != nil {
		return fmt.Errorf("lock the person's enrollment links: %w", err)
	}
	return nil
}

// MakeLinkTx replaces every unused link of email and returns the new link's database-clock
// timestamps. tokenHash is the SHA-256 of 32 random bytes; the token itself is never stored.
// The caller must recheck the invitation before committing the transaction. It takes the unused
// links' rows as a lock wait (ExecLockWait) before it ends them: an enrollment holds its link's row
// from its settlement (LockPasskeyLink) through the person's sessions' lock, which waits past the
// role's default statement_timeout.
func MakeLinkTx(ctx context.Context, tx pgx.Tx, tokenHash [32]byte, email, madeBy string) (madeAt, expiresAt time.Time, err error) {
	login := fold.Login(email)
	if err := LockPasskeyLinks(ctx, tx, login); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if err := ExecLockWait(ctx, tx, `select 1 from passkey_links where email = $1 and used_at is null for update`, login); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("lock the person's earlier links: %w", err)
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
	return readPasskeyLink(ctx, p.pool, tokenHash)
}

// lockPasskeyLinkTx locks the hashed token's link row (LockPasskeyLink) and then reads it. A token
// that no row holds is ErrInvitationUnknown, as for readPasskeyLink.
func lockPasskeyLinkTx(ctx context.Context, tx pgx.Tx, tokenHash [32]byte) (PasskeyLink, error) {
	if err := LockPasskeyLink(ctx, tx, tokenHash); err != nil {
		return PasskeyLink{}, err
	}
	return readPasskeyLink(ctx, tx, tokenHash)
}

// LockPasskeyLink takes the hashed token's link row for update, as a lock wait (ExecLockWait): an
// access write that withdraws the email's unused links holds their rows through its whole
// transaction, whose own lock waits wait past the role's default statement_timeout. A token that no
// row holds locks nothing. An enrollment takes it in access.PrepareInvitedMember, before it writes
// the person's kind and takes their sessions' lock, the order an access write takes a link row and
// that lock in; EnrollTx takes it again, which waits for nothing.
func LockPasskeyLink(ctx context.Context, tx pgx.Tx, tokenHash [32]byte) error {
	if err := ExecLockWait(ctx, tx, `select 1 from passkey_links where token_sha256 = $1 for update`, tokenHash[:]); err != nil {
		return fmt.Errorf("lock the passkey link: %w", err)
	}
	return nil
}

func readPasskeyLink(ctx context.Context, q Queryer, tokenHash [32]byte) (PasskeyLink, error) {
	var link PasskeyLink
	err := q.QueryRow(ctx, `select email, used_at is not null, expires_at <= now(), withdrawn
		from passkey_links where token_sha256 = $1`, tokenHash[:]).Scan(&link.Email, &link.Used, &link.Expired, &link.Withdrawn)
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
	login := fold.Login(email)
	account, _, err := readPasskeyAccount(ctx, p.pool, login)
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

// readPasskeyAccount reads email's handle and confirmation from their people row. A person with no
// row, or whose row holds no handle, has no account: found is false.
func readPasskeyAccount(ctx context.Context, q Queryer, email string) (PasskeyAccount, bool, error) {
	var account PasskeyAccount
	err := q.QueryRow(ctx, `select passkey_handle, passkey_confirmed_at is not null from people
		where email = $1 and passkey_handle is not null`, email).Scan(&account.UserHandle, &account.Confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return PasskeyAccount{}, false, nil
	}
	if err != nil {
		return PasskeyAccount{}, false, fmt.Errorf("read the person's passkey account: %w", err)
	}
	return account, true, nil
}

// LockAccountTx locks the address and the person's row, where there is one, before an invitation
// read and its confirmation or end. A missing account returns found false. It creates no account.
func (p *PgPasskeys) LockAccountTx(ctx context.Context, tx pgx.Tx, email string) (account PasskeyAccount, found bool, err error) {
	return lockPasskeyAccountTx(ctx, tx, fold.Login(email))
}

// LockPasskeyAddress takes the address's passkey lock, the first lock LockAccountTx takes, as a
// lock wait (ExecLockWait). A passkey sign-in takes it before it creates the person's row
// (access.PrepareInvitedMember): the first sign-in of a new person holds the row it created
// through its whole transaction, whose link lock waits past the role's default
// statement_timeout, so a second sign-in of that person waits here past that default, and not on
// that uncommitted row under it. A provider sign-in (peoplestore's signIn) and a record of a new
// person (peoplestore's createPerson) take it before they create the person's row too, for the
// same reason. A transaction first takes it before the person's row and the email's link locks,
// and no transaction first takes it after either; EnrollTx takes it again in the settlement's
// transaction, which already holds it.
func LockPasskeyAddress(ctx context.Context, tx pgx.Tx, login string) error {
	if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('dispatch passkey account:' || $1, 0))`, login); err != nil {
		return fmt.Errorf("lock the person's passkey account: %w", err)
	}
	return nil
}

// lockPasskeyAccountTx takes the address's passkey lock, then the person's row for no key update as
// a lock wait (ExecLockWait), as every writer of a people row takes it: an owner write holds the row
// for share (access.OwnerAllowed) through its whole transaction, whose own lock waits wait past the
// role's default statement_timeout. Then it reads the account.
func lockPasskeyAccountTx(ctx context.Context, tx pgx.Tx, email string) (PasskeyAccount, bool, error) {
	if err := LockPasskeyAddress(ctx, tx, email); err != nil {
		return PasskeyAccount{}, false, err
	}
	if err := ExecLockWait(ctx, tx, `select 1 from people where email = $1 for no key update`, email); err != nil {
		return PasskeyAccount{}, false, fmt.Errorf("lock the person's passkey account: %w", err)
	}
	return readPasskeyAccount(ctx, tx, email)
}

// EnrollTx records a verified enrollment in the invited-member settlement's transaction, after
// UseCeremony consumed its challenge before verification. It establishes or locks the stable
// handle, locks and spends the link, stores the credential and confirms the account so
// credential, account, link and session-generation changes stay atomic. A different first
// enrollment's handle is refused. The handle goes into the person's people row, which the
// settlement made (access.PrepareInvitedMember); a person with no row is refused, and no row is
// made here. It returns the session generation captured while the account lock is still held;
// the caller commits before checking SessionStands and signs only that captured generation. Any
// error requires the caller to roll back the entire transaction.
func (p *PgPasskeys) EnrollTx(ctx context.Context, tx pgx.Tx, tokenHash [32]byte, email string, credential PasskeyCredential) (int64, error) {
	login := fold.Login(email)
	account, found, err := p.LockAccountTx(ctx, tx, login)
	if err != nil {
		return 0, err
	}
	link, err := lockPasskeyLinkTx(ctx, tx, tokenHash)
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
		recorded, err := tx.Exec(ctx, `update people set passkey_handle = $2 where email = $1 and passkey_handle is null`,
			login, credential.UserHandle)
		if err != nil {
			return 0, fmt.Errorf("record the person's passkey handle: %w", err)
		}
		if recorded.RowsAffected() == 0 {
			return 0, fmt.Errorf("record the person's passkey handle: the person has no row: %w", pgx.ErrNoRows)
		}
	} else if !bytes.Equal(account.UserHandle, credential.UserHandle) {
		return 0, ErrEnrollmentSuperseded
	}
	if _, err := tx.Exec(ctx, `insert into passkeys (credential_id, email, user_handle, public_key, sign_count, aaguid, transports, flags)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, credential.ID, login, credential.UserHandle, credential.PublicKey,
		int64(credential.SignCount), aaguidOf(credential.AAGUID), transportsOf(credential.Transports), int64(credential.Flags)); err != nil {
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
	var signCount, flags int64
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
		locked.ID, int64(signCount), int64(flags)); err != nil {
		return 0, fmt.Errorf("record the passkey's use: %w", err)
	}
	return confirmPasskeySignInTx(ctx, tx, locked.Email)
}

func confirmPasskeySignInTx(ctx context.Context, tx pgx.Tx, email string) (int64, error) {
	if _, err := tx.Exec(ctx, `update people set passkey_signed_in_at = now(), passkey_confirmed_at = now() where email = $1`, email); err != nil {
		return 0, fmt.Errorf("record the passkey sign-in: %w", err)
	}
	return EnsureSessionIn(ctx, tx, email)
}

// SessionStands checks the captured finish's generation and that same email's confirmation in
// one snapshot. A deletion followed by another enrollment cannot revive the old generation.
func (p *PgPasskeys) SessionStands(ctx context.Context, email string, generation int64) (bool, error) {
	var stands bool
	err := p.pool.QueryRow(ctx, `select exists (
		select 1 from people a join user_sessions s on s.login = a.email
		where a.email = $1 and a.passkey_confirmed_at is not null and s.generation = $2
	)`, fold.Login(email), generation).Scan(&stands)
	if err != nil {
		return false, fmt.Errorf("check the passkey session's generation: %w", err)
	}
	return stands, nil
}

// AccountsDueForSweep reads only accounts that still hold a credential and whose confirmation
// is absent or at least maxAge old, judged by the database's clock.
func (p *PgPasskeys) AccountsDueForSweep(ctx context.Context, maxAge time.Duration) ([]string, error) {
	rows, err := p.pool.Query(ctx, `select a.email from people a where `+passkeySweepDueSQL+` order by a.email`, maxAge.Seconds())
	if err != nil {
		return nil, fmt.Errorf("read the passkey accounts due for a check: %w", err)
	}
	emails, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the passkey accounts due for a check: %w", err)
	}
	return emails, nil
}

const passkeySweepDueSQL = `a.passkey_handle is not null
	and (a.passkey_confirmed_at is null or a.passkey_confirmed_at <= now() - make_interval(secs => $1))
	and exists (select 1 from passkeys k where k.email = a.email)`

// LockAccountDueForSweepTx locks the account before rechecking the sweep's selection. A deletion
// or renewal since the selection makes this a miss, so no ended account's invitation is read.
func (p *PgPasskeys) LockAccountDueForSweepTx(ctx context.Context, tx pgx.Tx, email string, maxAge time.Duration) (bool, error) {
	_, found, err := p.LockAccountTx(ctx, tx, email)
	if err != nil || !found {
		return false, err
	}
	var due bool
	err = tx.QueryRow(ctx, `select `+passkeySweepDueSQL+` from people a where a.email = $2`,
		maxAge.Seconds(), fold.Login(email)).Scan(&due)
	if err != nil {
		return false, fmt.Errorf("check whether the passkey account is still due: %w", err)
	}
	return due, nil
}

// ConfirmLockedTx renews an invited account that still holds a credential. Its caller holds
// LockAccountTx and has checked either the request's existing confirmation or the sweep's due
// predicate, then read the invitation in tx. Only the sweep may renew a null confirmation.
func (p *PgPasskeys) ConfirmLockedTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	updated, err := tx.Exec(ctx, `update people set passkey_confirmed_at = now()
		where email = $1 and passkey_handle is not null and exists (select 1 from passkeys where email = $1)`, fold.Login(email))
	if err != nil {
		return false, fmt.Errorf("confirm the passkey sign-in: %w", err)
	}
	return updated.RowsAffected() > 0, nil
}

// DeletePasskeysTx locks the account, deletes every passkey, clears its confirmation and, when
// either existed, revokes the email's browser sessions in the same transaction. It keeps the
// stable handle for re-enrollment, leaves unused links alone, and never writes Google's people
// columns. It reports whether any key or confirmation was cleared.
func DeletePasskeysTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	return deletePasskeysTx(ctx, tx, email, false)
}

// EndPasskeySignInTx does what DeletePasskeysTx does and also ends the email's unused links. Its
// result also reports whether an unused link was ended.
func EndPasskeySignInTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	return deletePasskeysTx(ctx, tx, email, true)
}

func deletePasskeysTx(ctx context.Context, tx pgx.Tx, email string, endLinks bool) (bool, error) {
	login := fold.Login(email)
	account, _, err := lockPasskeyAccountTx(ctx, tx, login)
	if err != nil {
		return false, err
	}
	keys, err := tx.Exec(ctx, `delete from passkeys where email = $1`, login)
	if err != nil {
		return false, fmt.Errorf("delete the person's passkeys: %w", err)
	}
	if account.Confirmed {
		if _, err := tx.Exec(ctx, `update people set passkey_confirmed_at = null where email = $1`, login); err != nil {
			return false, fmt.Errorf("end the passkey confirmation: %w", err)
		}
	}
	var endedLinks int64
	if endLinks {
		links, err := tx.Exec(ctx, `delete from passkey_links where email = $1 and used_at is null`, login)
		if err != nil {
			return false, fmt.Errorf("end the person's unused passkey links: %w", err)
		}
		endedLinks = links.RowsAffected()
	}
	revoked := keys.RowsAffected() > 0 || account.Confirmed
	if revoked {
		if err := RevokeBrowserSessionsIn(ctx, tx, login); err != nil {
			return false, fmt.Errorf("end the person's sessions: %w", err)
		}
	}
	return revoked || endedLinks > 0, nil
}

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
