package oauth

import (
	"context"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

const formRequestedTokenType = "requested_token_type"

const ApproveGrantMaxLifetime = 15 * time.Minute

const (
	ApproveName = "DISPATCH_APPROVE_TOKEN"
	ApproveWord = "approve"
)

type ApproveSettings struct {
	EntryDigest string
	ProxyURL    string
	ProxyRoots  func() string
	Host        string
}

func (s *ApproveSettings) proxyRoots() string {
	if s.ProxyRoots == nil {
		return ""
	}
	return s.ProxyRoots()
}

func (p *Provider) approveGrantLifetime() time.Duration {
	if p.accessLifetime > 0 && p.accessLifetime < ApproveGrantMaxLifetime {
		return p.accessLifetime
	}
	return ApproveGrantMaxLifetime
}

func (p *Provider) approvesFor(subjectTokenType string) bool {
	return p.signIn(subjectTokenType) && p.approve != nil
}

func approveTradeRefusal() error {
	return oauth2.ErrInvalidRequest.WithHint("Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it.")
}

func approveClaims(claims oauthwire.Claims) oauthwire.Claims {
	claims.Projects = nil
	return claims
}

func (p *Provider) grantApprove(ctx context.Context, session *oauthstore.ExchangeSession, claims oauthwire.Claims, subjectTokenType, credentialID string) (map[string]any, error) {
	if !p.approvesFor(subjectTokenType) || credentialID == "" {
		return nil, approveTradeRefusal()
	}
	held, err := placeholder.Mint(placeholder.MintedPrefix(ApproveWord))
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, now.Add(p.approveGrantLifetime()))
	expires := session.GetExpiresAt(oauth2.AccessToken).Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, expires)
	grant, err := p.store.CreateApproveGrant(ctx, oauthstore.MintedGrant{
		ID: uuid.NewString(), Subject: session.Subject, Session: claims.Session, Principal: session.Principal,
		Scopes: []string{oauthwire.ScopeApprove}, Claims: approveClaims(claims), ExpiresAt: expires, EntryDigest: p.approve.EntryDigest,
	}, credentialID, held)
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return map[string]any{
		"access_token":         held,
		"issued_token_type":    oauthwire.TokenTypeProxyPlaceholder,
		"token_type":           "N_A",
		"expires_in":           int64(max(0, expires.Sub(now)) / time.Second),
		oauthwire.ExtraGrantID: ApproveWord + ":" + grant.ID,
		oauthwire.ExtraProxy: oauthwire.AirlockRelease{
			ProxyURL: p.approve.ProxyURL, CACertificate: p.approve.proxyRoots(), ProxyPassword: held,
			Names: map[string]oauthwire.AirlockName{ApproveName: {Value: held, Slots: map[string]string{"value": held}, Hosts: []string{p.approve.Host}}},
		},
	}, nil
}
