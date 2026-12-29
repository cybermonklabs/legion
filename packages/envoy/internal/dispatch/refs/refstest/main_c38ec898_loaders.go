package refstest

import (
	"embed"
	"strings"
	"testing"
)

//go:embed main-c38ec898-loaders/*.sql
var mainC38ec898Loaders embed.FS

// MainC38ec898LoaderStatements holds the five node-loader queries from main c38ec89851cb, with
// storage relations adapted so the old and current loader shapes can share a database fixture.
// The artifact loader's queries read by ref_key.
type MainC38ec898LoaderStatements struct {
	ArtifactOne, ArtifactMany    string
	Issue, Comment, Message, Ask string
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
	}
}
