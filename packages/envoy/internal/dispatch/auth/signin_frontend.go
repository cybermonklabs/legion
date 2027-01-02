package auth

// SignInFrontend is the sign-in frontend a Dispatch server is: the primary frontend, the zero
// value, or a secondary frontend, a second api Deployment on the same database that signs people in
// through an issuer of its own (DISPATCH_SIGNIN_SECONDARY). A sign-in and its session cookie are
// bound to the frontend that wrote them: the primary writes them unbound, the form every earlier
// release wrote, and a secondary frontend binds them to its issuer. Each frontend admits only its
// own, so no frontend sends a refresh token to an issuer other than the one that issued it.
type SignInFrontend struct {
	issuer string
}

// SecondaryFrontend is the frontend of a second api Deployment that signs people in through issuer,
// DISPATCH_SIGNIN_ISSUER in its canonical form (oidc.CanonicalIssuer). issuer must not be empty.
func SecondaryFrontend(issuer string) SignInFrontend {
	if issuer == "" {
		panic("dispatch: a secondary sign-in frontend needs its issuer")
	}
	return SignInFrontend{issuer: issuer}
}

// Issuer is the issuer the frontend binds its sign-ins to, "" for the primary frontend.
func (f SignInFrontend) Issuer() string {
	return f.issuer
}

// Owns reports whether a sign-in or session bound to issuer ("" for unbound) is this frontend's:
// the primary owns only unbound ones, the sign-ins of every release before sign-ins were bound, and
// a secondary frontend owns only those bound to its own issuer.
func (f SignInFrontend) Owns(issuer string) bool {
	return issuer == f.issuer
}

// IssueSessionCookie returns a Set-Cookie header value for a 30-day session of email at
// generation, bound to the frontend (IssueSessionCookie, for the primary).
func (f SignInFrontend) IssueSessionCookie(email string, generation int64, keys SigningKeys, secure bool) string {
	return sessionCookieHeader(f.sessionCookieValue(email, generation, keys), secure)
}

// IssuePrincipalSession returns the session cookie of a sign-in bound to the frontend and the
// principal cookie that binds run to that session cookie's exact bytes (IssuePrincipalSession,
// for the primary).
func (f SignInFrontend) IssuePrincipalSession(email string, generation int64, run string, keys SigningKeys, secure bool) (session, principal string) {
	value := f.sessionCookieValue(email, generation, keys)
	payload := principalPayload(run, value)
	return sessionCookieHeader(value, secure), cookieHeader(PrincipalCookieName, principalFormat+"."+run+"."+keys.SignFor(principalPurpose, payload), SessionMaxAgeSeconds, secure)
}

func (f SignInFrontend) sessionCookieValue(email string, generation int64, keys SigningKeys) string {
	if f.issuer == "" {
		return sessionCookieValue(email, generation, keys)
	}
	return boundSessionCookieValue(email, generation, f.issuer, keys)
}
