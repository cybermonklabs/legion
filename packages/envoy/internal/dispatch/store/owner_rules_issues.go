package store

// OwnerWalksIssueTree checks whole issue paths for cycles, depth, status and inherited priority,
// and removes held blocker links when a write replaces or removes them. Hidden rows must not
// shorten a path, let a refused write through or leave a removed link behind.
const OwnerWalksIssueTree OwnerRule = "check the whole issue tree"

// OwnerRecordsIssueWrites reads the complete issue and changed edges for its write's event.
// The stored record must not lose a hidden ancestor or link because its writer cannot read it.
const OwnerRecordsIssueWrites OwnerRule = "record an issue write in full"

// OwnerDerivesIssueEvents appends a visible issue's child and inherited-priority events on every
// affected issue. A hidden parent's or descendant's policy must not prevent that bookkeeping.
const OwnerDerivesIssueEvents OwnerRule = "append the issue events a write derives"

// OwnerRepairsIssueTree reopens closed ancestors and restores their documents and asks when a
// child reopens. The repair must reach an ancestor even when the caller cannot read its project.
const OwnerRepairsIssueTree OwnerRule = "reopen the closed issues above a child"

// OwnerJudgesSpecForm reads approved definitions and their precedence across a spec's tree.
// A hidden source must still govern a visible document's approval; answers withhold that source.
const OwnerJudgesSpecForm OwnerRule = "judge the whole spec's approved definitions"

// OwnerFiltersIssueKeys reads issue and project existence to judge keys against the viewer.
// Hidden rows must not disappear from that check and expose their keys in a caller's answer.
const OwnerFiltersIssueKeys OwnerRule = "withhold the issue keys a caller cannot see"
