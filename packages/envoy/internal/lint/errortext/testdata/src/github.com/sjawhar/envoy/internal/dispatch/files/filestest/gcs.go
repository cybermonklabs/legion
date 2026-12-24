package filestest

import "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

func fixtureError(err error) {
	apirefusal.Render(1, "X", err.Error()) // allowed: test helper protocol and never production
}
