//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v2/merge-bot/groups": "the merge bot's queue of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/shadow": "the merge bot's shadow queue of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/staging": "the merge bot's stagings of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/journal": "the merge bot's journal of the units it landed, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/tree-checks": "the merge bot's tested-tree checks of pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-window/labels": "the merge window's writes of its held label on pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v2/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v2/merge-window/tail": "the merge queue's entries by number and commit, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeWindowsTail holds it",
	"GET /api/v2/merge-window/decisions": "the merge window's decisions on pull requests, which the walk's server does not record; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds it",
	"GET /api/v1/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
	"GET /api/v2/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
})
