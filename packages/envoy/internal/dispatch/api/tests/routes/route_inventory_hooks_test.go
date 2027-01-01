//go:build testhooks

package routes_test

import (
	"testing"
)

// The TestV2RouteTour<Family>PartN tests tour every composed /api/v2 route: each runs one part of one
// family of the tour's checks (v2RouteTourPart, v2TourFamilies).

func TestV2RouteTourContractPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 1)
}

func TestV2RouteTourContractPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 2)
}

func TestV2RouteTourContractPart3(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 3)
}

func TestV2RouteTourContractPart4(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 4)
}

func TestV2RouteTourContractPart5(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 5)
}

func TestV2RouteTourContractPart6(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "contract", 6)
}

func TestV2RouteTourUnknownKeysPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unknown-keys", 1)
}

func TestV2RouteTourUnknownKeysPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unknown-keys", 2)
}

func TestV2RouteTourUnknownKeysPart3(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unknown-keys", 3)
}

func TestV2RouteTourUnknownKeysPart4(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unknown-keys", 4)
}

func TestV2RouteTourUndeclaredMembersPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "undeclared-members", 1)
}

func TestV2RouteTourUndeclaredMembersPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "undeclared-members", 2)
}

func TestV2RouteTourMissingObjectsPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "missing-objects", 1)
}

func TestV2RouteTourMissingObjectsPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "missing-objects", 2)
}

func TestV2RouteTourMissingObjectsPart3(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "missing-objects", 3)
}

func TestV2RouteTourRefusedWriterOnAKeyOfNoIssuePart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "refused-writer-on-a-key-of-no-issue", 1)
}

func TestV2RouteTourUnauthenticatedPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unauthenticated", 1)
}

func TestV2RouteTourUnauthenticatedPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unauthenticated", 2)
}

func TestV2RouteTourUnauthenticatedPart3(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "unauthenticated", 3)
}

func TestV2RouteTourReplaysPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "replays", 1)
}

func TestV2RouteTourReplaysPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "replays", 2)
}

func TestV2RouteTourCommandSignInReplaysPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "command-sign-in-replays", 1)
}

func TestV2RouteTourConditionalReadsPart1(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "conditional-reads", 1)
}

func TestV2RouteTourConditionalReadsPart2(t *testing.T) {
	t.Parallel()
	V2RouteTourPart(t, composed(t), "conditional-reads", 2)
}

// TestV2RouteTourRefusalsAreListedOnTheirOperations sends the tour's refusals to the composed
// routes (v2RouteTourRefusalsAreListedOnTheirOperations).
func TestV2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T) {
	t.Parallel()
	V2RouteTourRefusalsAreListedOnTheirOperations(t, composed(t))
}

// TestV2Refusals holds the composed /api/v2 routes to their refusals (v2Refusals).
func TestV2Refusals(t *testing.T) {
	t.Parallel()
	V2Refusals(t, composed(t))
}

// TestEveryResolvingIDRouteAnswersTheNotFoundItNames drives every composed route that resolves an
// id (everyResolvingIDRouteAnswersTheNotFoundItNames).
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	EveryResolvingIDRouteAnswersTheNotFoundItNames(t, composed(t))
}
