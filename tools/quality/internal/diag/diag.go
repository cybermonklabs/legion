// Package diag holds one tool's findings and compares a base side's with a head side's.
package diag

// Finding is one diagnostic of one tool, on one side.
type Finding struct {
	Tool    string // "golangci-lint", ...
	Rule    string // "errcheck", "SC2086", "AM09", "TS2322", "no-circular", "exports", "MD001", "truthy"
	Path    string // repository-relative, slash-separated
	Line    int    // 1-based; 0 when the tool names no line
	Message string
	Anchor  string // the flagged line's text with surrounding white space trimmed; for a finding with no line, the tool's own identity (a cycle, an export name)
}

// Delta is what a change did to one tool's findings. New and Unchanged carry head values;
// Fixed carries base values.
type Delta struct {
	New, Fixed, Unchanged []Finding
}
