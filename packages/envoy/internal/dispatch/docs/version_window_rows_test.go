package docs

import (
	"context"
	"crypto/sha256"
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func versionAfter(artifactID string, number int, before versions.TextBefore, markdown string) versions.InsertParams {
	sum := sha256.Sum256([]byte(markdown))
	return versions.InsertParams{
		Columns:       "artifact_id, number, authors, created_at",
		Values:        "$1::uuid, $2, '[]', '2027-01-02T00:00:00Z'",
		Returning:     "markdown is not null",
		Args:          []any{artifactID, number},
		Markdown:      markdown,
		SchemaVersion: 1,
		TaskRunStarts: map[string]int{},
		Before:        before,
		TextSHA256:    sum[:],
	}
}

func sentTextBytes(args []any) int {
	sent := 0
	for _, arg := range args {
		switch value := arg.(type) {
		case string:
			sent += len(value)
		case []byte:
			sent += len(value)
		}
	}
	return sent
}

func storeVersionFrom(t *testing.T, db *store.Store, params versions.InsertParams) (holdsText bool, sent int) {
	t.Helper()
	statement, args, err := versions.Insert(params)
	if err != nil {
		t.Fatalf("versions.Insert: %v", err)
	}
	if err := db.Pool.QueryRow(context.Background(), statement, args...).Scan(&holdsText); err != nil {
		t.Fatalf("store the version: %v", err)
	}
	return holdsText, sentTextBytes(args)
}

func documentHolding(t *testing.T, db *store.Store, issue int, text string) string {
	t.Helper()
	artifactID := createIssueDocument(t, db, issue, "First")
	storeVersionFrom(t, db, versionAfter(artifactID, 2, versions.TextBefore{}, text))
	storetest.MakeVersionWords(t, db)
	return artifactID
}

func storedVersionRow(t *testing.T, db *store.Store, artifactID string, number int) map[string]any {
	t.Helper()
	var row map[string]any
	if err := db.Pool.QueryRow(context.Background(), `
		select (to_jsonb(v) - '{id,artifact_id}'::text[]) || jsonb_build_object('form', to_jsonb(f) - 'version_id',
			'sha256', encode(sha256(convert_to(v.markdown, 'UTF8')), 'hex'), 'stored size', pg_column_size(v.markdown))
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1::uuid and v.number = $2`, artifactID, number).Scan(&row); err != nil {
		t.Fatalf("read the row of version %d: %v", number, err)
	}
	return row
}

func editedAtRandom(random *rand.Rand, text string) string {
	palette := []string{"ä", "ö", "Ünder", "🚀", "🚁", "e\u0301", "日本", "\r\n", "\n", "word ", "", "| a | b |\r\n"}
	runes := []rune(text)
	at := random.IntN(len(runes) + 1)
	removed := min(random.IntN(4)*random.IntN(40), len(runes)-at)
	var added strings.Builder
	for range random.IntN(4) {
		added.WriteString(palette[random.IntN(len(palette))])
	}
	return string(runes[:at]) + added.String() + string(runes[at+removed:])
}

func TestAVersionSentAsAChangedWindowIsStoredAsTheWholeTextIs(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	random := rand.New(rand.NewPCG(7430, 1))
	paragraph := "Grüße aus Köln, 🚀 and 日本語.\r\nA second line of the paragraph.\n\n"
	text := strings.Repeat(paragraph, 200)
	windowed, whole := documentHolding(t, db, 1, text), documentHolding(t, db, 1, text)

	edits := []func(string) string{
		func(text string) string { return strings.Replace(text, "Grüße", "Größe", 1) },
		func(text string) string { return strings.Replace(text, "🚀", "🚁", 1) },
		func(text string) string { return "ä" + text },
		func(text string) string { return text + "ö" },
		func(text string) string { return text },
		func(text string) string {
			at := strings.Index(text[len(text)/2:], "A second") + len(text)/2
			return text[:at] + text[at+len("A second"):]
		},
		func(text string) string { return strings.TrimPrefix(text, "äG") },
		func(text string) string {
			return strings.Replace(strings.Replace(text, "Köln", "Bonn", 1), "second", "other", 20)
		},
	}
	for range 60 {
		edits = append(edits, func(text string) string { return editedAtRandom(random, text) })
	}
	edits = append(edits, func(string) string { return "" })
	for index, edit := range edits {
		number, before := index+3, text
		text = edit(text)
		holdsText, sent := storeVersionFrom(t, db, versionAfter(windowed, number, versions.TextBefore{ArtifactID: windowed, Number: number - 1, Text: before}, text))
		if !holdsText {
			t.Fatalf("version %d was stored without a text", number)
		}
		if sent > 2<<10 {
			t.Errorf("version %d of %d bytes sent %d bytes, want its changed window", number, len(text), sent)
		}
		storeVersionFrom(t, db, versionAfter(whole, number, versions.TextBefore{}, text))
	}
	storetest.MakeVersionWords(t, db)
	for number := 3; number < len(edits)+3; number++ {
		got, want := storedVersionRow(t, db, windowed, number), storedVersionRow(t, db, whole, number)
		for column := range want {
			if !reflect.DeepEqual(got[column], want[column]) {
				t.Errorf("version %d: %s is %.200v from a window and %.200v from the whole text", number, column, got[column], want[column])
			}
		}
	}
	if stored, err := versions.Text(t.Context(), db.Pool, windowed, len(edits)+1); err != nil || stored.Text == "" {
		t.Errorf("the last version before the empty one reads %d bytes (%v), want its text", len(stored.Text), err)
	}
}

func TestAWindowOnAnotherTextThanTheStoredOneStoresNoText(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const stored = "one two three four five six seven\n"
	otherText := strings.Replace(stored, "six", "SIX", 1)
	artifactID, other := documentHolding(t, db, 1, stored), documentHolding(t, db, 2, otherText)
	for index, row := range []struct {
		name       string
		artifactID string
		number     int
		text       string
		otherSum   bool
		holds      bool
	}{
		{name: "the stored text", artifactID: artifactID, number: 2, text: stored, holds: true},
		{name: "a text of the same length", artifactID: artifactID, number: 2, text: otherText},
		{name: "the text of another document", artifactID: other, number: 2, text: stored},
		{name: "a version that is not stored", artifactID: artifactID, number: 99, text: stored},
		{name: "the digest of another text", artifactID: artifactID, number: 2, text: stored, otherSum: true},
	} {
		params := versionAfter(artifactID, index+3, versions.TextBefore{ArtifactID: row.artifactID, Number: row.number, Text: row.text}, strings.Replace(row.text, "two", "2", 1))
		if row.otherSum {
			sum := sha256.Sum256([]byte(row.text))
			params.TextSHA256 = sum[:]
		}
		if holds, _ := storeVersionFrom(t, db, params); holds != row.holds {
			t.Errorf("%s: the row holds a text: %t, want %t", row.name, holds, row.holds)
		}
	}
}

func TestAWindowIsSplicedIntoAVersionStoredAsADelta(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	first, second := strings.Repeat("Erste Zeile, ä.\n", 20), strings.Repeat("Erste Zeile, ö.\n", 20)
	artifactID := documentHolding(t, db, 1, first)
	storeVersionFrom(t, db, versionAfter(artifactID, 3, versions.TextBefore{}, second))
	turnIntoDelta(t, db, artifactID, 2)
	third := first + "Ende.\n"
	if holds, _ := storeVersionFrom(t, db, versionAfter(artifactID, 4, versions.TextBefore{ArtifactID: artifactID, Number: 2, Text: first}, third)); !holds {
		t.Fatal("version 4 was stored without a text")
	}
	if stored, err := versions.Text(t.Context(), db.Pool, artifactID, 4); err != nil || stored.Text != third {
		t.Errorf("version 4 reads %q (%v), want %q", stored.Text, err, third)
	}
}

func TestATextThatTheDatabaseRefusesIsRefusedInAWindowToo(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	stored := strings.Repeat("A line.\n", 20)
	artifactID := documentHolding(t, db, 1, stored)
	for name, bad := range map[string]string{"a NUL byte": "\x00", "a cut character": "\xc3", "no character": "\xff"} {
		var refusals []string
		for _, before := range []versions.TextBefore{{}, {ArtifactID: artifactID, Number: 2, Text: stored}} {
			statement, args, err := versions.Insert(versionAfter(artifactID, 3, before, stored+bad+"end\n"))
			if err != nil {
				t.Fatalf("%s: versions.Insert: %v", name, err)
			}
			_, err = db.Pool.Exec(t.Context(), statement, args...)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != pgerrcode.CharacterNotInRepertoire {
				t.Fatalf("%s: the write answered %v, want SQLSTATE %s", name, err, pgerrcode.CharacterNotInRepertoire)
			}
			refusals = append(refusals, refused.Message)
		}
		if refusals[0] != refusals[1] {
			t.Errorf("%s: the whole text is refused with %q and the window with %q", name, refusals[0], refusals[1])
		}
	}
}
