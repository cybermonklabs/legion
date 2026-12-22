//go:build ignore

package api

func refuseInAnotherFile() {}

// withinMissingIgnoredGate is not declared in any file. // want `^gatenames: a comment of package api cites within[M]issingIgnoredGate, a check that no package api's test build reaches`
