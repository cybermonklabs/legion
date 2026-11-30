package refstest

import (
	_ "embed"
	"strings"
)

// base63ade0deIssueOne is the issue's own count's statement over one address as
// refs.backlinkCountSQL("issue", nil, true) printed it at 63ade0de7ec2 of cybermonklabs/legion,
// the base the count kept in the background stands on: the statement its worker counts with.
//
//go:embed base-63ade0de-backlink-count/issue-one.sql
var base63ade0deIssueOne string

// Base63ade0deBacklinkCountSQL is the oracle the count kept in the background is held to: the
// base's statement of an issue's own count (base63ade0deIssueOne), which binds $1 the issue's key,
// $2 the node kinds (BacklinkKinds) and $3 the reader's credential (refs.VisibilityArg), so a
// test reads Q(a), the base's count of the issue for reader a, by binding it. refs's
// TestTheOracleIsTheBaseStatement holds it equal to the statement refs sends, so a change of the
// statement fails there before any stored count is held to it.
func Base63ade0deBacklinkCountSQL() string {
	return strings.TrimSuffix(base63ade0deIssueOne, "\n")
}
