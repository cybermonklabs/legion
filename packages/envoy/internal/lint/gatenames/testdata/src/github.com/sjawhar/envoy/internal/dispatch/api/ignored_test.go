//go:build ignore

package api

// refuseInAnIgnoredTest is cited in a test file no build of this run compiles. // want `^gatenames: a comment of package api cites refuse[I]nAnIgnoredTest, a check that no package api's test build reaches`

// refuseInThisFile is declared in this ignored test file.
// refuseInAnotherFile is declared in a different ignored test file.
// refuseIgnoredExternalOnly belongs to package api_test, not package api. // want `^gatenames: a comment of package api cites refuse[I]gnoredExternalOnly, a check that no package api's test build reaches`
func refuseInThisFile() {}
