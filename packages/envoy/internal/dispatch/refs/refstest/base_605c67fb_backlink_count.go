package refstest

import (
	_ "embed"
	"strings"
)

// base605c67fbIssueOne is the issue's own count's statement over one address as
// refs.backlinkCountSQL("issue", nil, true) emitted it at main commit
// 605c67fb7612b3a945ad2430da92443a65069e6e of cybermonklabs/legion.
// The worker counts with this statement, and the stored counts are held to it.
//
//go:embed base-605c67fb-backlink-count/issue-one.sql
var base605c67fbIssueOne string

// Base605c67fbBacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (base605c67fbIssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Base605c67fbBacklinkCountSQL() string {
	return strings.TrimSuffix(base605c67fbIssueOne, "\n")
}
