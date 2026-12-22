//go:build ignore

package api_test

// refuseExternalOnly is declared in an external test file of api, which api's test build does not reach. // allowed: an external test file the build leaves out is judged in api_test's pass
// refuseInAnIgnoredExternalTest is cited in an external test file no build of this run compiles. // want `^gatenames: a comment of package api cites refuse[I]nAnIgnoredExternalTest, a check that no package api_test reaches`

// refuseIgnoredExternalOnly is declared in this ignored external test.
func refuseIgnoredExternalOnly() {}
