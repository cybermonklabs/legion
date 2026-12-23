package versions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// mapInsertsIn runs versions.MapInserts on artifactIDs in a transaction it commits, and answers
// MapInserts' error, rolling the transaction back on one.
func mapInsertsIn(t *testing.T, db *store.Store, artifactIDs []string, insert func(string) string) error {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := versions.MapInserts(ctx, tx, artifactIDs, insert); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

// deltaElements decodes a stored delta into its elements, each copy and insert as JSON.
func deltaElements(t *testing.T, delta string) []json.RawMessage {
	t.Helper()
	var elements []json.RawMessage
	if err := json.Unmarshal([]byte(delta), &elements); err != nil {
		t.Fatalf("decode the delta %s: %v", delta, err)
	}
	return elements
}

// mappedElements is before's elements with each insert mapped through insert and each copy as it
// is.
func mappedElements(t *testing.T, before string, insert func(string) string) []string {
	t.Helper()
	var want []string
	for _, element := range deltaElements(t, before) {
		var text string
		if json.Unmarshal(element, &text) != nil {
			want = append(want, string(element))
			continue
		}
		mapped, err := json.Marshal(insert(text))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, string(mapped))
	}
	return want
}

func elementStrings(t *testing.T, delta string) []string {
	t.Helper()
	var out []string
	for _, element := range deltaElements(t, delta) {
		out = append(out, string(element))
	}
	return out
}

// Version 2 is a delta against whole version 3 that inserts a line, and version 1 a delta against
// version 2 that copies that line and inserts another. MapInserts rewrites each insert, keeps every
// copy, and records the SHA-256 of the text each rewritten delta builds, so version 2 reads its
// mapped insert and version 1 reads version 2's mapped line through its copy beside its own mapped
// insert, each at its recorded length and SHA-256. Another document's deltas, not named, stay.
func TestMapInsertsRewritesTheInsertsAndRecordsTheTextTheyBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	const (
		third  = "# Plan\n\nThe opening line.\n\nThe closing line.\n"
		second = "# Plan\n\nThe secret line.\n\nThe closing line.\n"
		first  = "# Plan\n\nThe secret line.\n\nAnother secret line.\n\nThe closing line.\n"
	)
	mapped := map[int]string{
		2: "# Plan\n\nThe public line.\n\nThe closing line.\n",
		1: "# Plan\n\nThe public line.\n\nAnother public line.\n\nThe closing line.\n",
	}
	insert := func(s string) string { return strings.ReplaceAll(s, "secret", "public") }
	artifactID := seedDocument(t, db, "MAP", "MAP-1", 1, "plan")
	other := seedDocument(t, db, "MAP", "MAP-1", 1, "other")
	for _, document := range []string{artifactID, other} {
		for index, text := range []string{first, second, third} {
			insertWholeVersion(t, db, document, index+1, text, 1)
		}
		convertToDelta(t, db, document, 2, third, second)
		convertToDelta(t, db, document, 1, second, first)
	}
	before := map[int]formRow{1: formRowsOf(t, db, artifactID, 1)[0], 2: formRowsOf(t, db, artifactID, 2)[0]}
	for number, form := range before {
		if !strings.Contains(*form.delta, "secret") {
			t.Fatalf("version %d's delta %s inserts no \"secret\", so the test maps nothing", number, *form.delta)
		}
	}

	if err := mapInsertsIn(t, db, []string{artifactID}, insert); err != nil {
		t.Fatalf("MapInserts: %v", err)
	}

	for number, want := range mapped {
		stored, err := versions.Text(ctx, db.Pool, artifactID, number)
		if err != nil || stored.Text != want {
			t.Errorf("version %d reads (%q, %v) after MapInserts, want %q", number, stored.Text, err, want)
		}
		form := formRowsOf(t, db, artifactID, number)[0]
		sum := sha256.Sum256([]byte(want))
		if form.textLength == nil || *form.textLength != len(want) || !bytes.Equal(form.textSHA256, sum[:]) {
			t.Errorf("version %d's form row records length %s and SHA-256 %x, want %d and %x", number, pointed(form.textLength), form.textSHA256, len(want), sum)
		}
		if got, wantElements := elementStrings(t, *form.delta), mappedElements(t, *before[number].delta, insert); strings.Join(got, ",") != strings.Join(wantElements, ",") {
			t.Errorf("version %d's delta is %v after MapInserts, want its copies kept and its inserts mapped: %v", number, got, wantElements)
		}
	}
	if matched, _, err := versions.Match(ctx, db.Pool, artifactID, mapped[1]); err != nil || matched == nil || *matched != 1 {
		t.Errorf("Match of version 1's mapped text = (%s, %v), want version 1", pointed(matched), err)
	}
	for number, want := range map[int]string{1: first, 2: second} {
		if stored, err := versions.Text(ctx, db.Pool, other, number); err != nil || stored.Text != want {
			t.Errorf("version %d of the document not named reads (%q, %v), want %q", number, stored.Text, err, want)
		}
	}
}

// A delta that does not build from the version above it, here one whose successor is missing, has
// its inserts mapped and keeps the SHA-256 it records, so it reads as corrupt as it did. An insert
// answered at another byte length, or as text that is not valid UTF-8, is refused there too.
func TestMapInsertsLeavesADeltaThatDoesNotBuildCorrupt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "MAPC", "MAPC-1", 1, "plan")
	insertWholeVersion(t, db, artifactID, 1, "secret\n", 1)
	sum := sha256.Sum256([]byte("secret\n"))
	plantDelta(t, db, artifactID, 1, 2, `["secret\n"]`, sum[:], 7)

	for name, refused := range map[string]func(string) string{
		"an insert of another length":       func(s string) string { return s + "!" },
		"an insert that is not valid UTF-8": func(s string) string { return strings.Repeat("\xff", len(s)) },
	} {
		if err := mapInsertsIn(t, db, []string{artifactID}, refused); err == nil || !strings.Contains(err.Error(), "version 1 of document "+artifactID) {
			t.Errorf("%s: MapInserts = %v, want a refusal naming version 1 of document %s", name, err, artifactID)
		}
	}
	if err := mapInsertsIn(t, db, []string{artifactID}, func(s string) string { return strings.ReplaceAll(s, "secret", "public") }); err != nil {
		t.Fatalf("MapInserts: %v", err)
	}

	form := formRowsOf(t, db, artifactID, 1)[0]
	if got := strings.Join(elementStrings(t, *form.delta), ","); got != `"public\n"` || !bytes.Equal(form.textSHA256, sum[:]) {
		t.Errorf("the delta is %s with SHA-256 %x after MapInserts, want its insert mapped and its SHA-256 %x kept", got, form.textSHA256, sum)
	}
	if stored, err := versions.Text(ctx, db.Pool, artifactID, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Errorf("versions.Text = (%+v, %v) after MapInserts, want ErrCorruptVersion", stored, err)
	}
}

// MapInserts refuses, naming the document and the version, an insert answered at another byte
// length, an insert answered as text that is not valid UTF-8, and inserts that build a version
// whose text a copy of the version below then cuts inside a character: version 2 inserts two lines,
// version 1 copies the first of them, and the mapped insert puts a two-byte character across that
// copy's end, which version 2's own text holds whole.
func TestMapInsertsRefusesAnInsertThatBreaksTheTextBelow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	const (
		third  = "# Plan\n\nThe closing line.\n"
		second = "# Plan\n\nLine one.\nLine two.\n\nThe closing line.\n"
		first  = "# Plan\n\nLine one.\n\nThe closing line.\n"
	)
	for index, refused := range []struct {
		name    string
		insert  func(string) string
		version int
	}{
		{"an insert of another length", func(s string) string { return s + "!" }, 2},
		{"an insert that is not valid UTF-8", func(s string) string { return strings.Repeat("\xff", len(s)) }, 2},
		{"a character across the end of a copy below", func(s string) string { return strings.Replace(s, "\nL", "é", 1) }, 1},
	} {
		artifactID := seedDocument(t, db, "MAPR", "MAPR-1", 1, "plan-"+string(rune('a'+index)))
		for number, text := range []string{first, second, third} {
			insertWholeVersion(t, db, artifactID, number+1, text, 1)
		}
		convertToDelta(t, db, artifactID, 2, third, second)
		convertToDelta(t, db, artifactID, 1, second, first)

		err := mapInsertsIn(t, db, []string{artifactID}, refused.insert)
		if named := fmt.Sprintf("version %d of document %s", refused.version, artifactID); err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("%s: MapInserts = %v, want a refusal naming %s", refused.name, err, named)
		}
		for number, want := range map[int]string{1: first, 2: second} {
			if stored, err := versions.Text(ctx, db.Pool, artifactID, number); err != nil || stored.Text != want {
				t.Errorf("%s: version %d reads (%q, %v) after the refusal, want %q", refused.name, number, stored.Text, err, want)
			}
		}
	}
}
