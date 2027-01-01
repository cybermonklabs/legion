package identity

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
)

// The ceremony's refusals beside store's link, credential and replay refusals.
var (
	ErrPasskeyRefused         = errors.New("the passkey ceremony's answer did not verify")
	ErrPasskeyCeremonyExpired = errors.New("the passkey ceremony expired; start it again")
	ErrWorkspaceAddress       = errors.New("a Workspace address signs in with Google alone")
	ErrNotInvited             = errors.New("nothing invites this email: no access list names it, directly or through a group, and no admin registered it")
	ErrInvitationsUnreadable  = errors.New("project access could not be read")
	ErrPasskeyMemberOwns      = errors.New("transfer the projects or access groups you own before enrolling a passkey")
	// ErrPasskeyFullMember refuses the passkey of a full member whom no admin registered, whom the
	// invited sign-in would make restricted (access.ErrFullMemberStays).
	ErrPasskeyFullMember = errors.New("a sign-in by invitation makes no full member a limited member; ask an administrator to register this email as a full member")
)

// PasskeyCeremonyTimeout bounds both WebAuthn ceremonies and their signed cookies.
const PasskeyCeremonyTimeout = 5 * time.Minute

const passkeyUserHandleBytes = 16

// PasskeySignIns settles an invited member and writes their passkey in the same transaction.
// app.Invitations implements it without making identity depend on the application layer. lock,
// where it is not nil, runs inside the settlement once the person's row is locked and before any
// write of their kind (access.PrepareInvitedMember); write runs after the settlement.
type PasskeySignIns interface {
	SignInPasskey(ctx context.Context, email string, lock func(context.Context, pgx.Tx) error, write func(tx pgx.Tx) error) error
}

// PasskeyCeremony is what a finish needs from its begin, carried in a signed cookie so another
// process can complete it. LinkHash, Email and UserHandle belong only to enrollments.
type PasskeyCeremony struct {
	Origin     string               `json:"origin"`
	Enrollment bool                 `json:"enrollment"`
	Session    webauthn.SessionData `json:"session"`
	LinkHash   []byte               `json:"link_hash,omitempty"`
	Email      string               `json:"email,omitempty"`
	UserHandle []byte               `json:"user_handle,omitempty"`
}

// Expired reports whether the ceremony lapsed at now.
func (c PasskeyCeremony) Expired(now time.Time) bool {
	return c.Session.Expires.IsZero() || !now.Before(c.Session.Expires)
}

func (c PasskeyCeremony) used() store.UsedCeremony {
	return store.UsedCeremony{Challenge: c.Session.Challenge, Expires: c.Session.Expires}
}

// Passkeys runs discoverable, user-verified ceremonies and confirms their invitations. Each
// served origin has its own relying party; no credential is accepted at another served address.
type Passkeys struct {
	relyingParties map[string]passkeyRelyingParty
	pool           *store.Pool
	store          *store.PgPasskeys
	signIns        PasskeySignIns
	Cache          *Cache
	rule           SignInRule
	invited        func(context.Context, store.Queryer, string) (bool, error)
}

type passkeyRelyingParty struct {
	party   *webauthn.WebAuthn
	refusal error
}

// NewPasskeys builds the ceremonies for the canonical and served origins, over the system store
// and the invited-member settlement. The sign-in rule identifies Workspace addresses only.
// With no configured origin, each call builds an RP for the router's request-resolved origin.
// It caches no request host, and the signed ceremony still binds its finish to that exact origin.
func NewPasskeys(origins []string, pool *store.Pool, signIns PasskeySignIns, rule SignInRule) (*Passkeys, error) {
	parties := make(map[string]passkeyRelyingParty, len(origins))
	for _, origin := range origins {
		if origin == "" {
			continue
		}
		party, err := newRelyingParty(origin)
		if err != nil && !errors.Is(err, ErrPasskeyRefused) {
			return nil, err
		}
		parties[origin] = passkeyRelyingParty{party: party, refusal: err}
	}
	return &Passkeys{relyingParties: parties, pool: pool, store: store.NewPgPasskeys(pool), signIns: signIns, rule: rule, invited: access.Invited}, nil
}

func newRelyingParty(origin string) (*webauthn.WebAuthn, error) {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("passkeys: origin %q names no host", origin)
	}
	party, err := webauthn.New(&webauthn.Config{
		RPID:                  parsed.Hostname(),
		RPDisplayName:         "Dispatch",
		RPOrigins:             []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyCeremonyTimeout, TimeoutUVD: PasskeyCeremonyTimeout},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyCeremonyTimeout, TimeoutUVD: PasskeyCeremonyTimeout},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPasskeyRefused, err)
	}
	return party, nil
}

func (p *Passkeys) relyingParty(origin string) (*webauthn.WebAuthn, error) {
	if len(p.relyingParties) == 0 {
		return newRelyingParty(origin)
	}
	party, ok := p.relyingParties[origin]
	if !ok {
		return nil, fmt.Errorf("%w: the origin serves no ceremony", ErrPasskeyRefused)
	}
	return party.party, party.refusal
}

// SessionStands reports whether the finished ceremony's session can still be issued.
func (p *Passkeys) SessionStands(ctx context.Context, email string, generation int64) (bool, error) {
	return p.store.SessionStands(ctx, email, generation)
}

// WorkspaceAddress reports whether the domain rule admits email only through Workspace Google
// sign-in: an address on the rule's domain, on one of its Workspace domains or on a subdomain of
// either, as oidc.OnWorkspaceDomain reads an address. Under any other rule no address is the
// Workspace's.
func WorkspaceAddress(rule SignInRule, email string) bool {
	domain, ok := rule.(DomainRule)
	_, addressDomain, hasDomain := strings.Cut(fold.Login(email), "@")
	return ok && hasDomain && addressDomain == domain.workspace()[0] && oidc.OnWorkspaceDomain(addressDomain, domain.workspace()) // CONTROL: only the sign-in domain itself is the Workspace's
}

// WorkspaceAddress is WorkspaceAddress under the ceremonies' sign-in rule: the ceremonies, the
// recheck and the sweep call it. The admin link route calls the function on the router's rule.
func (p *Passkeys) WorkspaceAddress(email string) bool { return WorkspaceAddress(p.rule, email) }

// LinkHash is the SHA-256 of the link token's 32 random bytes. Only unpadded base64url tokens
// name a link, with no whitespace or alternate encoding of their final byte.
func LinkHash(token string) ([32]byte, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return [32]byte{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(raw), true
}

// NewLinkToken makes 32 random bytes in unpadded base64url, and the hash the store keeps.
func NewLinkToken() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", [32]byte{}, fmt.Errorf("make the enrollment link's token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), sha256.Sum256(raw[:]), nil
}

type passkeyUser struct {
	handle      []byte
	email       string
	credentials []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return u.handle }
func (u passkeyUser) WebAuthnName() string                       { return u.email }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.email }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

// EnrollmentOptions names the invited email beside navigator.credentials.create's publicKey.
type EnrollmentOptions struct {
	*protocol.CredentialCreation
	Email string `json:"email"`
}

// BeginEnrollment reads a usable link and its invitation, excluding existing credentials. It
// writes nothing: only a verified finish records the user handle and spends the link.
func (p *Passkeys) BeginEnrollment(ctx context.Context, origin, token string) (EnrollmentOptions, PasskeyCeremony, error) {
	party, err := p.relyingParty(origin)
	if err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, err
	}
	hash, ok := LinkHash(token)
	if !ok {
		return EnrollmentOptions{}, PasskeyCeremony{}, store.ErrInvitationUnknown
	}
	link, err := p.store.Link(ctx, hash)
	if err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, err
	}
	if err := link.Refusal(); err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, err
	}
	if p.WorkspaceAddress(link.Email) {
		return EnrollmentOptions{}, PasskeyCeremony{}, ErrWorkspaceAddress
	}
	listed, err := p.readListing(ctx, p.pool, link.Email)
	if err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, err
	}
	if !listed {
		return EnrollmentOptions{}, PasskeyCeremony{}, ErrNotInvited
	}
	account, err := p.store.Account(ctx, link.Email)
	if err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, err
	}
	handle := account.UserHandle
	if len(handle) == 0 {
		handle = make([]byte, passkeyUserHandleBytes)
		if _, err := rand.Read(handle); err != nil {
			return EnrollmentOptions{}, PasskeyCeremony{}, fmt.Errorf("make the passkey user handle: %w", err)
		}
	}
	excluded := make([]protocol.CredentialDescriptor, 0, len(account.Credentials))
	for _, id := range account.Credentials {
		excluded = append(excluded, protocol.CredentialDescriptor{Type: protocol.PublicKeyCredentialType, CredentialID: id})
	}
	creation, session, err := party.BeginRegistration(passkeyUser{handle: handle, email: link.Email}, webauthn.WithExclusions(excluded))
	if err != nil {
		return EnrollmentOptions{}, PasskeyCeremony{}, fmt.Errorf("begin the passkey enrollment: %w", err)
	}
	return EnrollmentOptions{CredentialCreation: creation, Email: link.Email}, PasskeyCeremony{
		Origin: origin, Enrollment: true, Session: *session, LinkHash: hash[:], Email: link.Email, UserHandle: handle,
	}, nil
}

// FinishEnrollment consumes the ceremony before verification, then verifies the browser's answer,
// settles the invited member, spends the link, stores the credential and captures the session
// generation in one transaction.
func (p *Passkeys) FinishEnrollment(ctx context.Context, origin string, ceremony PasskeyCeremony, body io.Reader) (string, int64, error) {
	if !ceremony.Enrollment || ceremony.Expired(time.Now()) || len(ceremony.LinkHash) != sha256.Size || len(ceremony.UserHandle) != passkeyUserHandleBytes {
		return "", 0, ErrPasskeyCeremonyExpired
	}
	party, err := p.relyingParty(origin)
	if err != nil {
		return "", 0, err
	}
	if err := p.store.UseCeremony(ctx, ceremony.used()); err != nil {
		return "", 0, err
	}
	if ceremony.Origin != origin {
		return "", 0, ErrPasskeyRefused
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(body)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrPasskeyRefused, err)
	}
	user := passkeyUser{handle: ceremony.UserHandle, email: ceremony.Email}
	credential, err := party.CreateCredential(user, ceremony.Session, parsed)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrPasskeyRefused, err)
	}
	if p.WorkspaceAddress(ceremony.Email) {
		return "", 0, ErrWorkspaceAddress
	}
	var hash [32]byte
	copy(hash[:], ceremony.LinkHash)
	var generation int64
	// The settlement takes the link's row before it writes the person's kind and takes their
	// sessions' lock, the order an access write that withdraws the link takes them in.
	lockLink := func(ctx context.Context, tx pgx.Tx) error { return store.LockPasskeyLink(ctx, tx, hash) }
	err = p.signIns.SignInPasskey(ctx, ceremony.Email, lockLink, func(tx pgx.Tx) error {
		var err error
		generation, err = p.store.EnrollTx(ctx, tx, hash, ceremony.Email, storedCredential(*credential, user.handle))
		return err
	})
	if err != nil {
		return "", 0, err
	}
	return ceremony.Email, generation, nil
}

// BeginSignIn names no email or credential and writes nothing. Its cookie supplies the finish.
func (p *Passkeys) BeginSignIn(origin string) (*protocol.CredentialAssertion, PasskeyCeremony, error) {
	party, err := p.relyingParty(origin)
	if err != nil {
		return nil, PasskeyCeremony{}, err
	}
	assertion, session, err := party.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, PasskeyCeremony{}, fmt.Errorf("begin the passkey sign-in: %w", err)
	}
	return assertion, PasskeyCeremony{Origin: origin, Session: *session}, nil
}

// FinishSignIn consumes the ceremony before verification, then verifies the credential, handle,
// signature and counter. Settlement rereads the invitation and locks the account before updating
// the counter and capturing the generation. A withdrawn invitation or Workspace address ends
// the passkey sign-in; an unreadable invitation ends nothing.
func (p *Passkeys) FinishSignIn(ctx context.Context, origin string, ceremony PasskeyCeremony, body io.Reader) (string, int64, error) {
	if ceremony.Enrollment || ceremony.Expired(time.Now()) {
		return "", 0, ErrPasskeyCeremonyExpired
	}
	party, err := p.relyingParty(origin)
	if err != nil {
		return "", 0, err
	}
	if err := p.store.UseCeremony(ctx, ceremony.used()); err != nil {
		return "", 0, err
	}
	if ceremony.Origin != origin {
		return "", 0, ErrPasskeyRefused
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(body)
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrPasskeyRefused, err)
	}
	var stored store.StoredPasskey
	var lookup error
	credential, err := party.ValidateDiscoverableLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		stored, lookup = p.store.Passkey(ctx, rawID)
		if lookup != nil {
			return nil, lookup
		}
		if !bytes.Equal(stored.UserHandle, userHandle) {
			lookup = fmt.Errorf("%w: the answer's user handle is not the passkey's", ErrPasskeyRefused)
			return nil, lookup
		}
		return passkeyUser{handle: stored.UserHandle, email: stored.Email, credentials: []webauthn.Credential{webauthnCredential(stored.PasskeyCredential)}}, nil
	}, ceremony.Session, parsed)
	if lookup != nil {
		return "", 0, lookup
	}
	if err != nil {
		return "", 0, fmt.Errorf("%w: %w", ErrPasskeyRefused, err)
	}
	count := credential.Authenticator.SignCount
	if credential.Authenticator.CloneWarning || ((stored.SignCount != 0 || count != 0) && count <= stored.SignCount) {
		slog.Warn("dispatch: a passkey sign-in was refused: its signature counter did not advance", "email", stored.Email,
			"stored_count", stored.SignCount, "answered_count", parsed.Response.AuthenticatorData.Counter)
		return "", 0, store.ErrPasskeySignCount
	}
	var generation int64
	if p.WorkspaceAddress(stored.Email) {
		err = ErrWorkspaceAddress
	} else {
		err = p.signIns.SignInPasskey(ctx, stored.Email, nil, func(tx pgx.Tx) error {
			var err error
			generation, err = p.store.SignInTx(ctx, tx, stored, count, credential.Flags.MsgpByte())
			return err
		})
	}
	if err != nil {
		if errors.Is(err, ErrNotInvited) || errors.Is(err, ErrWorkspaceAddress) {
			if endErr := p.end(ctx, stored.Email); endErr != nil {
				return "", 0, endErr
			}
		}
		return "", 0, err
	}
	return fold.Login(stored.Email), generation, nil
}

func storedCredential(credential webauthn.Credential, handle []byte) store.PasskeyCredential {
	transports := make([]string, 0, len(credential.Transport))
	for _, transport := range credential.Transport {
		transports = append(transports, string(transport))
	}
	return store.PasskeyCredential{
		ID: credential.ID, UserHandle: handle, PublicKey: credential.PublicKey,
		SignCount: credential.Authenticator.SignCount, AAGUID: credential.Authenticator.AAGUID,
		Transports: transports, Flags: credential.Flags.MsgpByte(),
	}
}

func webauthnCredential(stored store.PasskeyCredential) webauthn.Credential {
	transports := make([]protocol.AuthenticatorTransport, 0, len(stored.Transports))
	for _, transport := range stored.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(transport))
	}
	return webauthn.Credential{
		ID: stored.ID, PublicKey: stored.PublicKey, AttestationType: "none", AttestationFormat: "none",
		Transport: transports, Flags: webauthn.CredentialFlagsFromMsgpByte(stored.Flags),
		Authenticator: webauthn.Authenticator{AAGUID: stored.AAGUID, SignCount: stored.SignCount},
	}
}
