package pmdoc

import "sync/atomic"

// markdownReads is how many times this process has read markdown with goldmark. Every read goes
// through readSource (lines.go), the package's one goldmark read, which raises it:
// markdownReader.read, the way into the parses of parse.go and display.go, and parse.go's own
// inline parses reach it through parseSource, and decision_card.go calls it itself.
// CountTasksMarkdown walks the tree of a read already counted (tasks.go), so it raises none of
// its own.
var markdownReads atomic.Uint64

// MarkdownReads is how many goldmark reads of markdown this process has made (markdownReads). It
// counts the whole process, not one call, so a test that brackets a stage with two reads of it
// states what that stage read only while nothing else in the process reads markdown beside it: a
// test that reads it runs alone (docs/testing.md).
//
// A write of a document's whole text renders the markdown it stores from the tree it parsed, and
// hands that tree to the stage that records the version (docs.Stored), which therefore reads the
// markdown no second time: the two reads of a bracket around that stage are equal, and a stage
// that parsed the stored markdown again would make the second one more.
func MarkdownReads() uint64 {
	return markdownReads.Load()
}
