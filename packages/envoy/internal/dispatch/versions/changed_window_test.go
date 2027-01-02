package versions_test

import (
	"crypto/sha256"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTheWholeTextIsSentWhereNoWindowFits(t *testing.T) {
	t.Parallel()
	const artifactID = "00000000-0000-4000-8000-000000000001"
	kept := strings.Repeat("k", 100)
	before := versions.TextBefore{ArtifactID: artifactID, Number: 1, Text: kept}
	for _, row := range []struct {
		name     string
		before   versions.TextBefore
		markdown string
		unknown  bool
		whole    bool
	}{
		{name: "half of the text is new", before: before, markdown: kept + strings.Repeat("n", 100)},
		{name: "more than half of the text is new", before: before, markdown: kept + strings.Repeat("n", 101), whole: true},
		{name: "no version stands before", before: versions.TextBefore{}, markdown: kept + "n", whole: true},
		{name: "no version stands before an empty text", before: versions.TextBefore{}, markdown: "", whole: true},
		{name: "the digest of the text is not known", before: before, markdown: kept + "n", unknown: true, whole: true},
	} {
		sum := sha256.Sum256([]byte(row.markdown))
		params := versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Args: []any{artifactID, 2},
			Markdown: row.markdown, SchemaVersion: 1, Before: row.before, TextSHA256: sum[:],
		}
		if row.unknown {
			params.TextSHA256 = nil
		}
		statement, args, err := versions.Insert(params)
		if err != nil {
			t.Fatalf("%s: versions.Insert: %v", row.name, err)
		}
		sentWhole := slices.ContainsFunc(args, func(arg any) bool { return arg == any(row.markdown) })
		if sentWhole != row.whole {
			t.Errorf("%s: the whole text was sent: %t, want %t", row.name, sentWhole, row.whole)
		}
		params.Before, params.TextSHA256 = versions.TextBefore{}, nil
		asToday, argsToday, err := versions.Insert(params)
		if err != nil {
			t.Fatalf("%s: versions.Insert of the whole text: %v", row.name, err)
		}
		if row.whole && (statement != asToday || !reflect.DeepEqual(args, argsToday)) {
			t.Errorf("%s: the statement differs from the one that sends a whole text:\n%s\n%s", row.name, statement, asToday)
		}
	}
}
