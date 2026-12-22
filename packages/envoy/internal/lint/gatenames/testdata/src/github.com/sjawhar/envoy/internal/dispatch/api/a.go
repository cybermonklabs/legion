package api // want package:`declares .*refuseBlockPointers, refuseEmpty, (?:refuseInAnotherFile, refuseInThisFile, )?refuseLarge, refuseOwnCheck, refuseShape, refuseStale, .*withinBudget, withinDepth, withinLimit\}$` package:`^\{package api \(\S+\) cites refuseOwnCheck at internal/dispatch/api/a\.go:5:4, refuseBlockPointers at internal/dispatch/api/a\.go:6:4, withinBudget at internal/dispatch/api/a\.go:6:25, `

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// refuseOwnCheck is api's own check. // allowed: a check of api's own
// refuseBlockPointers, withinBudget, refuseLarge, refuseEmpty and withinLimit are docs'. // allowed: the checks of a package api imports, each kind of declaration
// refuseShape is a type of docs. // allowed: a type's declaration
// withinDepth is pmdoc's, which api reaches through docs. // allowed: a check of a package api reaches through another
// refuseContentSniffing is cmd/dispatch's own. // allowed: a check of the program that judges api's non-test comments
// refuseStale is named by the start of a declaration of docs. // allowed: a declared name that runs on past the cited one
// refuseall, Refuses, withinThe_box and refuse are no names of a check. // allowed: words that are no refuse… or within… name
// refusePlantedMissingGate is the plant: a check the code declares nowhere. // want `^gatenames: a comment of package api cites refuse[P]lantedMissingGate, a check that no package cmd/dispatch reaches declares and no \.ts or \.tsx file of gatenames\.TSGateNames does: name the check the code runs now, or delete the citation$`
// refuseTestOnly is declared only in a test file of api, which cmd/dispatch does not build. // want `^gatenames: a comment of package api cites refuse[T]estOnly, a check that no package cmd/dispatch reaches`
// refuseInThisFile is declared only in an ignored test file, not in cmd/dispatch's build. // want `^gatenames: a comment of package api cites refuse[I]nThisFile, a check that no package cmd/dispatch reaches`

func refuseOwnCheck() bool { return docs.Check() }

// Serve is what cmd/dispatch runs.
func Serve() bool {
	return refuseOwnCheck() // refuseTrailingComment // allowed: a comment after code is no comment line
}

/* refuseInABlockComment */ // allowed: a line that does not start with // is no comment line
