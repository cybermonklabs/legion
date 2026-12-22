package api_test // want package:`^\{package api_test \(\S+\) declares refuseBlockPointers, refuseEmpty, refuseExternalOnly, refuseIgnoredExternalOnly, refuseInAnotherFile, refuseInThisFile, refuseLarge, refuseOwnCheck, refuseShape, refuseStale, refuseTestOnly, withinBudget, withinDepth, withinLimit\}$`

import "github.com/sjawhar/envoy/internal/dispatch/api"

func refuseExternalOnly() bool { return api.Serve() }

// refuseExternalOnly is declared in an external test file of api. // allowed: an external test file's citation of its own package's check
// refuseTestOnly, refuseOwnCheck and withinDepth are reached through api's test build. // allowed: an external test file's citation of the checks of api's test build, which it imports
// refuseGoneFromXTest is declared nowhere. // want `^gatenames: a comment of package api cites refuse[G]oneFromXTest, a check that no package api_test reaches declares and no \.ts or \.tsx file of gatenames\.TSGateNames does: name the check the code runs now, or delete the citation$`
// refuseContentSniffing is cmd/dispatch's, which api_test does not reach. // want `^gatenames: a comment of package api cites refuse[C]ontentSniffing, a check that no package api_test reaches`
