package refstest

import (
	_ "embed"
	"strings"
)

// base5bab0fb4IssueOne is the issue's own count's statement over one address as
// refs.backlinkCountSQL("issue", nil, true) printed it at 5bab0fb40448 of cybermonklabs/legion
// (main after #7503, which carries #4193's arm of the part_of of each constraint and lens placed
// under the issue), the base the count kept in the background stands on: the statement its worker
// counts with.
//
//go:embed base-5bab0fb4-backlink-count/issue-one.sql
var base5bab0fb4IssueOne string

// Base5bab0fb4BacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (base5bab0fb4IssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Base5bab0fb4BacklinkCountSQL() string {
	return strings.TrimSuffix(base5bab0fb4IssueOne, "\n")
}
