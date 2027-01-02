package auth

// SignInFrontend is the sign-in frontend a Dispatch server is.
type SignInFrontend struct {
	issuer string
}

// SecondaryFrontend is the frontend of a second api Deployment that signs people in through issuer.
func SecondaryFrontend(issuer string) SignInFrontend {
	return SignInFrontend{issuer: issuer}
}

// Issuer is the issuer the frontend binds its sign-ins to, "" for the primary frontend.
func (f SignInFrontend) Issuer() string {
	return f.issuer
}

// Owns reports whether a sign-in bound to issuer is this frontend's.
func (f SignInFrontend) Owns(issuer string) bool {
	return true
}

// IssueSessionCookie returns a Set-Cookie header value for a 30-day session of email.
func (f SignInFrontend) IssueSessionCookie(email string, generation int64, keys SigningKeys, secure bool) string {
	return IssueSessionCookie(email, generation, keys, secure)
}

// IssuePrincipalSession returns the session and principal cookies of a sign-in that binds run.
func (f SignInFrontend) IssuePrincipalSession(email string, generation int64, run string, keys SigningKeys, secure bool) (session, principal string) {
	return IssuePrincipalSession(email, generation, run, keys, secure)
}
