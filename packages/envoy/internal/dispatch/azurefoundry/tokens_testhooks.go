//go:build testhooks

package azurefoundry

import "context"

// TokensForTest is a TokenSource for tests: each sign-in answers Value, or fails with Err where Err
// is set.
type TokensForTest struct {
	Value string
	Err   error
}

func (t TokensForTest) Token(context.Context) (string, error) { return t.Value, t.Err }
