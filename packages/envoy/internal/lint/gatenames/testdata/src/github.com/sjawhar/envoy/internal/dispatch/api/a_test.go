package api

func refuseTestOnly() bool { return true }

// refuseTestOnly is declared in a test file of api. // allowed: a test file's citation of a test file's check
// withinDepth and refuseOwnCheck are reached by api's test build. // allowed: a test file's citation of the build's checks
// refuseGoneFromTests is declared nowhere. // want `^gatenames: a comment of package api cites refuse[G]oneFromTests, a check that no package api's test build reaches declares and no \.ts or \.tsx file of gatenames\.TSGateNames does: name the check the code runs now, or delete the citation$`
// refuseContentSniffing is cmd/dispatch's, which api's test build does not reach. // want `^gatenames: a comment of package api cites refuse[C]ontentSniffing, a check that no package api's test build reaches`
