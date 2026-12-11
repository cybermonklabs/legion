package identity

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// chromiumPasskeyFixture holds the browser's answer and the fixed options it was made under.
// e2e/tools/capture-passkey-answers.ts in packages/dispatch captures both ceremonies on one
// virtual authenticator, so the assertion verifies against the credential registration produces.
type chromiumPasskeyFixture struct {
	Origin  string          `json:"origin"`
	Answer  json.RawMessage `json:"answer"`
	Options struct {
		PublicKey struct {
			Challenge  string                         `json:"challenge"`
			Parameters []protocol.CredentialParameter `json:"pubKeyCredParams"`
			User       struct {
				ID          protocol.URLEncodedBase64 `json:"id"`
				Name        string                    `json:"name"`
				DisplayName string                    `json:"displayName"`
			} `json:"user"`
		} `json:"publicKey"`
	} `json:"options"`
}

type chromiumPasskeyUser struct {
	handle      []byte
	name        string
	displayName string
	credentials []webauthn.Credential
}

func (u chromiumPasskeyUser) WebAuthnID() []byte                         { return u.handle }
func (u chromiumPasskeyUser) WebAuthnName() string                       { return u.name }
func (u chromiumPasskeyUser) WebAuthnDisplayName() string                { return u.displayName }
func (u chromiumPasskeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func TestChromiumPasskeyAnswersParse(t *testing.T) {
	t.Parallel()
	read := func(kind string) chromiumPasskeyFixture {
		t.Helper()
		path := "../../../../contracts/fixtures/chromium-passkey-" + kind + ".json"
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture chromiumPasskeyFixture
		if err := json.Unmarshal(data, &fixture); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return fixture
	}
	creation, assertion := read("create"), read("get")
	if creation.Origin != assertion.Origin {
		t.Fatalf("ceremony origins differ: %q and %q", creation.Origin, assertion.Origin)
	}
	userOptions := creation.Options.PublicKey.User
	user := chromiumPasskeyUser{handle: userOptions.ID, name: userOptions.Name, displayName: userOptions.DisplayName}
	registrationSession := webauthn.SessionData{
		Challenge:        creation.Options.PublicKey.Challenge,
		UserID:           user.handle,
		UserVerification: protocol.VerificationRequired,
		CredParams:       creation.Options.PublicKey.Parameters,
		Expires:          time.Now().Add(time.Hour),
	}

	if !t.Run("create", func(t *testing.T) {
		parsed, err := protocol.ParseCredentialCreationResponseBytes(creation.Answer)
		if err != nil {
			t.Fatalf("parse Chromium's registration: %v", err)
		}
		assertChromiumPasskeyBindings(t, creation.Origin, parsed.Response.CollectedClientData, parsed.Response.AttestationObject.AuthData)
		verify := func(party *webauthn.WebAuthn, session webauthn.SessionData) (*webauthn.Credential, error) {
			return party.CreateCredential(user, session, parsed)
		}
		credential, err := verify(chromiumFixtureRelyingParty(t, creation.Origin), registrationSession)
		if err != nil {
			t.Fatalf("verify Chromium's registration: %v", err)
		}
		if !bytes.Equal(credential.ID, parsed.RawID) || len(credential.PublicKey) == 0 || !credential.Flags.UserVerified {
			t.Fatalf("registration produced the wrong credential: %+v", credential)
		}
		user.credentials = []webauthn.Credential{*credential}
		checkChromiumPasskeyRefusals(t, creation.Origin, registrationSession, verify)
	}) {
		return
	}

	t.Run("get", func(t *testing.T) {
		parsed, err := protocol.ParseCredentialRequestResponseBytes(assertion.Answer)
		if err != nil {
			t.Fatalf("parse Chromium's assertion: %v", err)
		}
		assertChromiumPasskeyBindings(t, assertion.Origin, parsed.Response.CollectedClientData, parsed.Response.AuthenticatorData)
		session := webauthn.SessionData{
			Challenge:        assertion.Options.PublicKey.Challenge,
			UserVerification: protocol.VerificationRequired,
			Expires:          time.Now().Add(time.Hour),
		}
		lookup := func(rawID, userHandle []byte) (webauthn.User, error) {
			if !bytes.Equal(rawID, user.credentials[0].ID) || !bytes.Equal(userHandle, user.handle) {
				return nil, errors.New("Chromium's assertion does not name the registered credential and user")
			}
			return user, nil
		}
		verify := func(party *webauthn.WebAuthn, session webauthn.SessionData) (*webauthn.Credential, error) {
			return party.ValidateDiscoverableLogin(lookup, session, parsed)
		}
		credential, err := verify(chromiumFixtureRelyingParty(t, assertion.Origin), session)
		if err != nil {
			t.Fatalf("verify Chromium's discoverable assertion and signature: %v", err)
		}
		if !bytes.Equal(credential.ID, user.credentials[0].ID) || !bytes.Equal(credential.PublicKey, user.credentials[0].PublicKey) || !credential.Flags.UserVerified || credential.Authenticator.CloneWarning {
			t.Fatalf("assertion produced the wrong credential: %+v", credential)
		}
		if credential.Authenticator.SignCount != parsed.Response.AuthenticatorData.Counter || credential.Authenticator.SignCount <= user.credentials[0].Authenticator.SignCount {
			t.Fatalf("assertion counter = %d, registered = %d, answered = %d", credential.Authenticator.SignCount, user.credentials[0].Authenticator.SignCount, parsed.Response.AuthenticatorData.Counter)
		}
		checkChromiumPasskeyRefusals(t, assertion.Origin, session, verify)
	})
}

func chromiumFixtureRelyingParty(t *testing.T, origin string) *webauthn.WebAuthn {
	t.Helper()
	party, err := newRelyingParty(origin)
	if err != nil {
		t.Fatalf("relying party for %s: %v", origin, err)
	}
	config := party.Config
	if config.RPID != "localhost" || !slices.Equal(config.RPOrigins, []string{origin}) {
		t.Fatalf("relying party = %q, origins = %v; want localhost and [%s]", config.RPID, config.RPOrigins, origin)
	}
	selection := config.AuthenticatorSelection
	if selection.ResidentKey != protocol.ResidentKeyRequirementRequired || selection.UserVerification != protocol.VerificationRequired || config.AttestationPreference != protocol.PreferNoAttestation {
		t.Fatalf("relying party must require a discoverable, user-verified credential with no attestation: %+v", config)
	}
	if !config.Timeouts.Registration.Enforce || !config.Timeouts.Login.Enforce {
		t.Fatal("relying party must enforce both ceremony timeouts")
	}
	return party
}

func assertChromiumPasskeyBindings(t *testing.T, origin string, client protocol.CollectedClientData, auth protocol.AuthenticatorData) {
	t.Helper()
	expectedHash := sha256.Sum256([]byte("localhost"))
	if client.Origin != origin || !bytes.Equal(auth.RPIDHash, expectedHash[:]) || !auth.Flags.UserVerified() {
		t.Fatalf("Chromium's bindings: origin = %q, RP hash = %x, flags = %08b; want %q, SHA-256(localhost), and UV set", client.Origin, auth.RPIDHash, auth.Flags, origin)
	}
}

// Each refusal changes one expectation, not the captured answer, and the same answer verifies
// under the unchanged expectations first, so the one change is what the relying party refuses.
// In particular the RP-id row keeps the captured origin allowed, so an origin refusal cannot hide
// a missing RP-hash check. A refusal is the library's verification error, judged by its type and
// never by its wording.
func checkChromiumPasskeyRefusals(t *testing.T, origin string, session webauthn.SessionData, verify func(*webauthn.WebAuthn, webauthn.SessionData) (*webauthn.Credential, error)) {
	t.Helper()
	for _, row := range []struct {
		name      string
		origin    string
		rpID      string
		challenge string
	}{
		{name: "another_origin", origin: "http://localhost:1"},
		{name: "another_rp_id", origin: origin, rpID: "other.localhost"},
		{name: "another_challenge", origin: origin, challenge: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	} {
		t.Run(row.name, func(t *testing.T) {
			party := chromiumFixtureRelyingParty(t, row.origin)
			if row.rpID != "" {
				party.Config.RPID = row.rpID
			}
			wrongSession := session
			if row.challenge != "" {
				wrongSession.Challenge = row.challenge
			}
			credential, err := verify(party, wrongSession)
			var refusal *protocol.Error
			if credential != nil || !errors.As(err, &refusal) || refusal.Type != protocol.ErrVerification.Type {
				t.Fatalf("verify answered a credential: %t, error: %v; want no credential and a WebAuthn refusal of type %q", credential != nil, err, protocol.ErrVerification.Type)
			}
		})
	}
}
