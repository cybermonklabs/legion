package refstest

import (
	_ "embed"
	"strings"
)

//go:embed base-5b70d2ad-backlink-count/issue-one.sql
var base5b70d2adIssueOne string

// Base5b70d2adBacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (base5b70d2adIssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Base5b70d2adBacklinkCountSQL() string {
	return strings.TrimSuffix(base5b70d2adIssueOne, "\n")
}
