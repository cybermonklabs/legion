package model

import (
	"time"
)

// Scopes is every OAuth scope a person's own credential can hold (ScopeLegionStatus is not one),
// in the order a credential holding all of them carries them: the whole set a person's browser
// sign-in holds. A personal token holds the set its row names, which may leave any of them out.
// Read it, never write it — every such credential shares this one slice, as every surface shares
// DISPATCH_SCOPES in @legion/contracts.
var Scopes = []string{ScopePerson, ScopeApprove, ScopeP0, ScopeSettings, ScopeIssueCreate}

var browserCredential = &Credential{Scopes: Scopes}

// BrowserActor is the caller a person's signed-in browser is: the person, with the cookie's
// credential, so access.Resolve, which reads the credential, reads it as the browser it is. A later
// slice builds the caller of every reader of a cookie here: api's OptionalActor, the GitHub proxy
// and the document socket.
func BrowserActor(login string) Actor {
	return Actor{Kind: "user", ID: login, Credential: browserCredential}
}

// AgentToken is the safely displayable metadata for a human-owned agent token. Scopes is the
// OAuth scopes the token holds, the set its bearer may act within, and Projects the projects it
// lists, sorted and [] for none (access.CredentialCovers says what a list decides). RevokedBy is
// the person whose revoke set RevokedAt, and nil on a token that is not revoked or that a build
// without the column revoked. ExpiresAt is the moment the token stops working: from then on every
// request with it is refused 401 TOKEN_EXPIRED.
type AgentToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	Projects   []string   `json:"projects"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	RevokedBy  *string    `json:"revoked_by"`
	ExpiresAt  time.Time  `json:"expires_at"`
}
