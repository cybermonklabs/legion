package ownerlocks_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

<<<<<<< 05a4f6ee
var testTriggerLocks = map[string]map[string][]string{
	"internal/dispatch/store/trigger_text.go": {
		"revisionsFunctionSQL": {"function public.artifacts_revisions("},
		"pairFunctionsSQL":     {"function public.recompute_pair(", "function public.pair_inserted("},
		"TriggerSQL":           {"function public.artifacts_revisions("},
		"partlyListed":         {"function public.listed("},
		"strongerLock":         {"function public.stronger("},
		"shareLock":            {"function public.shared("},
		"sentTrigger":          {"function public.sent("},
		"renamedFunction":      {"function public.old_name("},
		"ordinaryStatement":    {"for key share"},
		"twoFunctionsNamed":    {"for key share"},
		"goneFunction":         {"function public.gone("}},
	"internal/dispatch/store/generated.go": {
		"classes.propagateSQL":         {"function public.%s_propagate("},
		"classes.upgradeInsideTheTest": {"function public.%s_inside("},
		"upgradeOnAnyChange":           {"function public.%s_any("},
		"upgradeOnAnyChangeBesideAKey": {"function public.%s_beside("},
		"upgradeWithNoTest":            {"function public.%s_untested("},
		"upgradeAheadOfTheTest":        {"function public.%s_ahead("},
		"upgradeBesideTheTest":         {"function public.%s_other_arm("},
		"upgradeAfterATestThatGoesOn":  {"function public.%s_goes_on("},
		"upgradeOnATitle":              {"function public.%s_title("},
		"upgradeOnAJoinAlone":          {"function public.%s_join("},
		"upgradeWithAHiddenLock":       {"function public.%s_hidden("},
		"upgradeWithALaterKeyTest":     {"function public.%s_later("},
		"stampLocks":                   {"perform 1 from public.%s p where %s for key share"},
		"stampLocksOnAnyUpdate":        {"perform 1 from public.%s p where %s for key share"},
		"stampLocksOnAnAnsweredUpdate": {"perform 1 from public.%s p where %s for key share"},
		"stampLocksAlways":             {"perform 1 from public.%s p where %s for key share"}},
	"internal/dispatch/store/row_security_document_revisions.go": TriggerLocks["internal/dispatch/store/row_security_document_revisions.go"],
	"internal/dispatch/store/row_security_issue_sessions.go":     TriggerLocks["internal/dispatch/store/row_security_issue_sessions.go"],
}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
var testTriggerLocks = map[string]map[string][]string{
	"internal/dispatch/store/trigger_text.go": {
		"revisionsFunctionSQL": {"function public.artifacts_revisions("},
		"pairFunctionsSQL":     {"function public.recompute_pair(", "function public.pair_inserted("},
		"TriggerSQL":           {"function public.artifacts_revisions("},
		"partlyListed":         {"function public.listed("},
		"strongerLock":         {"function public.stronger("},
		"shareLock":            {"function public.shared("},
		"sentTrigger":          {"function public.sent("},
		"renamedFunction":      {"function public.old_name("},
		"ordinaryStatement":    {"for key share"},
		"twoFunctionsNamed":    {"for key share"},
		"goneFunction":         {"function public.gone("}},
	"internal/dispatch/store/generated.go": {
		"classes.propagateSQL":         {"function public.%s_propagate("},
		"classes.upgradeInsideTheTest": {"function public.%s_inside("},
		"upgradeOnAnyChange":           {"function public.%s_any("},
		"upgradeOnAnyChangeBesideAKey": {"function public.%s_beside("},
		"upgradeWithNoTest":            {"function public.%s_untested("},
		"upgradeAheadOfTheTest":        {"function public.%s_ahead("},
		"upgradeBesideTheTest":         {"function public.%s_other_arm("},
		"upgradeAfterATestThatGoesOn":  {"function public.%s_goes_on("},
		"upgradeOnATitle":              {"function public.%s_title("},
		"upgradeOnAJoinAlone":          {"function public.%s_join("},
		"upgradeWithAHiddenLock":       {"function public.%s_hidden("},
		"upgradeWithALaterKeyTest":     {"function public.%s_later("},
		"stampLocks":                   {"perform 1 from public.%s p where %s for key share"},
		"stampLocksOnAnyUpdate":        {"perform 1 from public.%s p where %s for key share"},
		"stampLocksOnAnAnsweredUpdate": {"perform 1 from public.%s p where %s for key share"},
		"stampLocksAlways":             {"perform 1 from public.%s p where %s for key share"}},
}
=======
	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
)
>>>>>>> origin/legion/i19-e812

// If this test fails because it is brittle, delete it.
func TestARefusedLockOfAnOwnerRowIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), ownerlocks.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/events",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/lint/lockrule",
		"github.com/sjawhar/envoy/internal/linter")
}
