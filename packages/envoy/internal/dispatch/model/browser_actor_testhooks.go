//go:build testhooks

package model

var browserCredential = &Credential{Scopes: Scopes}

// BrowserActor is the caller a person's signed-in browser is: the person, with the cookie's
// credential, so access.Resolve, which reads the credential, reads it as the browser it is.
func BrowserActor(login string) Actor {
	return Actor{Kind: "user", ID: login, Credential: browserCredential}
}
