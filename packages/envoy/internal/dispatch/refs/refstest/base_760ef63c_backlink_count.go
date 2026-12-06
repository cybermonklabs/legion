package refstest

import (
	_ "embed"
	"strings"
)

// base760ef63cIssueOne is the issue's own count's statement over one address as
// refs.backlinkCountSQL("issue", nil, true) printed it at 760ef63cb327 of cybermonklabs/legion
// (main after #4173), the base the count kept in the background stands on: the statement its
// worker counts with.
//
//go:embed base-760ef63c-backlink-count/issue-one.sql
var base760ef63cIssueOne string

// Base760ef63cBacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (base760ef63cIssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Base760ef63cBacklinkCountSQL() string {
	return strings.TrimSuffix(base760ef63cIssueOne, "\n")
}
