package refstest

import (
	"embed"
	"strings"
	"testing"
)

// main2847aebbClosure is every statement refs.Closure sent at main 2847aebb64af of
// cybermonklabs/legion, as that build rendered it, one file for each: the out statement
// (linksOutQuery), the in statement (linksInQuery), and the loader of each node kind whose
// statement the references repair of that build's successor changed - an artifact read by its
// ref_key, over one address and over an array of them, an issue, a comment, a message and an
// ask, each over an array, and a block in each of the three forms that build chose by the number
// of blocks (blockNodesAddressed): one block, two to 100 with each array read once before the
// read, and more than 100 bound under QueryExecModeDescribeExec. They are the oracle refs' frozen
// read (main2847aebbClosure) sends, so a change of those statements is held to the answer this
// build gave. A file is never edited: a change that means the read to answer otherwise freezes a
// new build's statements beside these.
//
//go:embed main-2847aebb-closure/*.sql
var main2847aebbClosure embed.FS

// Main2847aebbClosureStatements is each statement of main2847aebbClosure, by its role in the read.
type Main2847aebbClosureStatements struct {
	Out, In                             string
	ArtifactOne, ArtifactMany           string
	Issue, Comment, Message, Ask        string
	BlockOne, BlockKept, BlockDescribed string
}

// Main2847aebbClosure answers main2847aebbClosure's statements, each without its file's final
// newline, as the build sent it. It fails t where a file is missing.
func Main2847aebbClosure(t testing.TB) Main2847aebbClosureStatements {
	t.Helper()
	read := func(name string) string {
		text, err := main2847aebbClosure.ReadFile("main-2847aebb-closure/" + name + ".sql")
		if err != nil {
			t.Fatalf("read the frozen statement %s: %v", name, err)
		}
		return strings.TrimSuffix(string(text), "\n")
	}
	return Main2847aebbClosureStatements{
		Out: read("out"), In: read("in"),
		ArtifactOne: read("load-artifact-one"), ArtifactMany: read("load-artifact-many"),
		Issue: read("load-issue"), Comment: read("load-comment"), Message: read("load-message"), Ask: read("load-ask"),
		BlockOne: read("load-block-one"), BlockKept: read("load-block-kept"), BlockDescribed: read("load-block-described"),
	}
}
