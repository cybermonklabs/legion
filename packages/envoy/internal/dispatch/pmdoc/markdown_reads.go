package pmdoc

import "sync/atomic"

// markdownReads is how many times this process has read markdown with goldmark. Every read goes
// through markdownReader.read (lines.go), the one way into the parses of parse.go and display.go,
// which raises it; CountTasksMarkdown walks the tree of that same read (tasks.go), so its count is
// raised there and it raises none of its own.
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
