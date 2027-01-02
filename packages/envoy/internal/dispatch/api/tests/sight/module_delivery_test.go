//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/covered-repositories":                      "a service caller's alone: every person, the control viewer among them, is refused 403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/internal/merge-bot/first-readiness":           "the merge bot's first readiness of pull requests, which the walk's server does not record; TestMergeBotFirstReadinessPreservesTheFirstRankAndExpiredHistory holds that bob, who does not see PRIV, reads no rank of PRIV's issue",
	"GET /api/internal/merge-bot/state":                     "the merge bot's proposal and stagings at a report start, which the walk's server does not record; TestMergeBotFirstReadinessPreservesTheFirstRankAndExpiredHistory holds that bob, who does not see PRIV, reads no rank of PRIV's issue in the proposal",
	"GET /api/internal/merge-bot/groups":                    "the merge bot's queue of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/internal/merge-bot/journal":                   "the merge bot's journal of the units it landed, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/internal/merge-bot/shadow":                    "the merge bot's shadow queue of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/internal/merge-bot/target-reports":            "the merge bot's test results and staged pull request heads, which the walk's server does not record; TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInTheTargetReports holds it",
	"GET /api/internal/merge-bot/staging":                   "the merge bot's stagings of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/groups":                          "the merge bot's queue of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/journal":                         "the merge bot's journal of the units it landed, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/shadow":                          "the merge bot's shadow queue of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/v2/merge-bot/staging":                         "the merge bot's stagings of pull requests, which the walk's server does not record; TestAnOutsiderFindsNoWordOfAPrivateProjectInTheMergeBotsPages holds it",
	"GET /api/internal/merge-window/labels":                 "the merge window's writes of its held label: numbers and heads of pull requests, no issue and no title",
	"GET /api/v2/merge-window/labels":                       "the merge window's writes of its held label: numbers and heads of pull requests, no issue and no title",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v1/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
	"GET /api/v2/settings/delivery": "the delivery settings, whose last error can name an issue and whose last writer can be an agent, both of which the walk's server leaves empty; " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutes holds the error and " +
		"TestAnOutsiderFindsNoWordOfAPrivateProjectOnTheQuietDeliveryRoutesThroughItsAgent the writer",
	"GET /api/v2/merge-bot/target-reports": "the merge bot's test results and staged pull request heads, which the walk's server does not record; TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInTheTargetReports holds it",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/ci-verification",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/internal/merge-bot/first-readiness",
	"GET /api/internal/merge-bot/state",
	"GET /api/internal/merge-bot/groups",
	"GET /api/internal/merge-bot/journal",
	"GET /api/internal/merge-bot/shadow: configured repository",
	"GET /api/internal/merge-bot/shadow: unserved repository",
	"GET /api/internal/merge-bot/staging",
	"GET /api/internal/merge-bot/target-reports",
	"GET /api/v2/covered-repositories",
	"GET /api/v2/merge-bot/groups",
	"GET /api/v2/merge-bot/journal",
	"GET /api/v2/merge-bot/shadow: configured repository",
	"GET /api/v2/merge-bot/shadow: unserved repository",
	"GET /api/v2/merge-bot/staging",
	"GET /api/v2/merge-bot/target-reports",
	"GET /api/internal/merge-window/decisions",
	"GET /api/internal/merge-window/labels",
	"GET /api/v2/merge-window/decisions",
	"GET /api/v2/merge-window/labels",
	"GET /api/v2/merge-window/tail",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
})
