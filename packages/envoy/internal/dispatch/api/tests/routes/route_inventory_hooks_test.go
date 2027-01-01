//go:build testhooks

package routes_test

import (
	"testing"
)

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	EveryResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t))
}
