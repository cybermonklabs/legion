// Package modeltest makes the actors that tests write as, for a test that builds without testhooks.
package modeltest

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

var browserCredential = &model.Credential{Scopes: model.Scopes}

// BrowserActor is the caller a person's signed-in browser is: the person, with the cookie's
// credential.
func BrowserActor(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: browserCredential}
}
