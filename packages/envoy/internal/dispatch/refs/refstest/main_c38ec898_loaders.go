package refstest

import (
	"embed"
	"strings"
	"testing"
)

//go:embed main-c38ec898-loaders/*.sql
var mainC38ec898Loaders embed.FS

// MainC38ec898LoaderStatements is the statement that each node loader of refs sent at main
// c38ec89851cb for a read that names no text's document, as that build rendered it. The artifact
// loader's are those of a read by ref_key.
type MainC38ec898LoaderStatements struct {
	ArtifactOne, ArtifactMany           string
	Issue, Comment, Message, Ask        string
	BlockOne, BlockKept, BlockDescribed string
}

// MainC38ec898Loaders answers the frozen statements. It fails t where a file is missing.
func MainC38ec898Loaders(t testing.TB) MainC38ec898LoaderStatements {
	t.Helper()
	read := func(name string) string {
		text, err := mainC38ec898Loaders.ReadFile("main-c38ec898-loaders/" + name + ".sql")
		if err != nil {
			t.Fatalf("read the frozen statement %s: %v", name, err)
		}
		return strings.TrimSuffix(string(text), "\n")
	}
	return MainC38ec898LoaderStatements{
		ArtifactOne: read("artifact-one"), ArtifactMany: read("artifact-many"),
		Issue: read("issue"), Comment: read("comment"), Message: read("message"), Ask: read("ask"),
		BlockOne: read("block-one"), BlockKept: read("block-kept"), BlockDescribed: read("block-described"),
	}
}
