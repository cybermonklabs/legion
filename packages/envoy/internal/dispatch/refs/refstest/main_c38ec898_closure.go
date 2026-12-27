package refstest

import (
	"embed"
	"strings"
	"testing"
)

//go:embed main-c38ec898-closure/*.sql
var mainC38ec898Closure embed.FS

// MainC38ec898ClosureStatements is each statement refs.Closure sent at main c38ec89851cb, as that
// build rendered it: the out and in statements and the loader of each node kind they name. Each
// Unscoped one is its loader as a read that names no text's document sends it (noScopes).
type MainC38ec898ClosureStatements struct {
	Out, In                             string
	ArtifactOne, ArtifactMany           string
	Issue, Comment, Message, Ask        string
	BlockOne, BlockKept, BlockDescribed string
	CommentUnscoped, MessageUnscoped    string
	AskUnscoped                         string
}

// MainC38ec898Closure answers the frozen statements, each as the build sent it. It fails t where a
// file is missing.
func MainC38ec898Closure(t testing.TB) MainC38ec898ClosureStatements {
	t.Helper()
	read := func(name string) string {
		text, err := mainC38ec898Closure.ReadFile("main-c38ec898-closure/" + name + ".sql")
		if err != nil {
			t.Fatalf("read the frozen statement %s: %v", name, err)
		}
		return strings.TrimSuffix(string(text), "\n")
	}
	return MainC38ec898ClosureStatements{
		Out: read("out"), In: read("in"),
		ArtifactOne: read("load-artifact-one"), ArtifactMany: read("load-artifact-many"),
		Issue: read("load-issue"), Comment: read("load-comment"), Message: read("load-message"), Ask: read("load-ask"),
		BlockOne: read("load-block-one"), BlockKept: read("load-block-kept"), BlockDescribed: read("load-block-described"),
		CommentUnscoped: read("load-comment-unscoped"), MessageUnscoped: read("load-message-unscoped"),
		AskUnscoped: read("load-ask-unscoped"),
	}
}
