package refstest

import (
	"embed"
	"strings"
	"testing"
)

//go:embed main-2847aebb-closure/*.sql
var main2847aebbClosure embed.FS

// Main2847aebbClosureStatements is each statement of main2847aebbClosure, by its role in the read:
// the out and in statements, and the loader of every node kind main 2847aebb's registry resolved.
type Main2847aebbClosureStatements struct {
	Out, In                              string
	ArtifactOne, ArtifactMany            string
	ArtifactOneID, ArtifactManyID        string
	Issue, Comment, Message, Ask         string
	BlockOne, BlockKept, BlockDescribed  string
	Component, Result, Store             string
	CommentBlock, AskBlock, MessageBlock string
	LensKind, Constraint, Interaction    string
	Lens, LensBlock, Risk                string
}

// Main2847aebbUnresolvedKinds lists main's registry kinds with no loader to freeze.
// A comparison that reaches one of these kinds is refused rather than counted as a main comparison.
var Main2847aebbUnresolvedKinds = [...]string{"attribute", "supertag"}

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
		ArtifactOneID: read("load-artifact-one-id"), ArtifactManyID: read("load-artifact-many-id"),
		Issue: read("load-issue"), Comment: read("load-comment"), Message: read("load-message"), Ask: read("load-ask"),
		BlockOne: read("load-block-one"), BlockKept: read("load-block-kept"), BlockDescribed: read("load-block-described"),
		Component: read("load-component"), Result: read("load-result"), Store: read("load-store"),
		CommentBlock: read("load-comment-block"), AskBlock: read("load-ask-block"), MessageBlock: read("load-message-block"),
		LensKind: read("load-lens-kind"), Constraint: read("load-constraint"), Interaction: read("load-interaction"),
		Lens: read("load-lens"), LensBlock: read("load-lens-block"), Risk: read("load-risk"),
	}
}
