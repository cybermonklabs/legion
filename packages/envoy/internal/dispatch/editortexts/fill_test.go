package editortexts_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/editortexts"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const beforeEach = "00000000-0000-0000-0000-000000000000"

func seeded(t *testing.T, database *store.Store, texts ...[]string) []string {
	t.Helper()
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run(`insert into projects (key, name, default_assignee) values ('ZOO', 'Zoo', 'alice')`)
	run(`insert into issues (key, project_key, number, title, status, created_by, rank) values ('ZOO-1', 'ZOO', 1, 'zebra', 'todo', '{"kind":"user","id":"alice"}', 'U')`)
	ids := make([]string, len(texts))
	for index, versions := range texts {
		ids[index] = fmt.Sprintf("00000000-0000-0000-0000-%012d", index+1)
		kind := "doc"
		if len(versions) == 0 {
			kind = "file"
		}
		run(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values ($1, 'ZOO-1', 'ZOO', $2, $2, $3, '{"kind":"user","id":"alice"}')`, ids[index], fmt.Sprintf("text-%d", index), kind)
		for number, markdown := range versions {
			run(`insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)`, ids[index], number+1, markdown)
		}
	}
	return ids
}

func editorsCode() doctexttest.Codec {
	return doctexttest.Codec{WriterNumber: doctext.EditorWriter, ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := doctext.Go().Read(ctx, pieces)
		for index := range readings {
			reading := &readings[index]
			if strings.Contains(pieces[index].Markdown, "unreadable") {
				*reading = doctext.Reading{Refused: errors.New("refused")}
			} else if reading.Written != nil {
				reading.Written.Markdown = strings.ReplaceAll(reading.Written.Markdown, " [ ", " \\[ ")
			}
		}
		return readings, err
	}}
}

func fill(database *store.Store) editortexts.Fill {
	return editortexts.Fill{
		Codec: editorsCode(), Begin: database.Pool.Begin,
		Pages: &pagedread.Reader{Begin: database.Pool.Begin, Clock: clock.Real(), Rest: 1},
	}
}

func run(t *testing.T, f editortexts.Fill, after string) (last editortexts.Filled) {
	t.Helper()
	if err := f.Run(t.Context(), after, func(filled editortexts.Filled) error { last = filled; return nil }); err != nil {
		t.Fatal(err)
	}
	return last
}

func kept(t *testing.T, database *store.Store) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select artifact_id::text || ' ' || array(select sum from unnest(written) known (sum) order by sum)::text || ' ' || alike::text from document_editor_texts order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func row(id string, texts ...string) string {
	sums := make([]string, len(texts))
	for index, text := range texts {
		sums[index] = fmt.Sprintf(`"\\x%x"`, blockcut.Sum(text))
	}
	return fmt.Sprintf("%s {%s} {}", id, strings.Join(sums, ","))
}

func TestFillKeepsTheLongTextsThatTheEditorsCodeWritesAsTheyStand(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	long := func(words string) string {
		return "The " + strings.Repeat(words+" ", blockcut.Large/len(words)) + "end."
	}
	bare := long("zebra") + " And a [ that stands bare."
	ids := seeded(t, database,
		[]string{"Before.\n\n" + long("quokka") + "\n\n- short\n- " + long("zebra") + "\n"},
		[]string{long("okapi") + "\n\n" + bare + "\n"},
		[]string{"Short.\n"},
		nil,
		[]string{long("lemur") + "\n", "Short now.\n"},
		[]string{long("unreadable") + "\n"},
	)
	want := row(ids[0], sorted(long("quokka"), "- "+long("zebra"))...) + "\n" + row(ids[1], long("okapi"))

	got := run(t, fill(database), beforeEach)
	if want := (editortexts.Filled{Documents: 6, Long: 3, Texts: 3, Kept: 2, Refused: 1, After: ids[5]}); got != want {
		t.Errorf("it did %+v, want %+v", got, want)
	}
	if got := kept(t, database); got != want {
		t.Errorf("the table holds\n%s\nwant\n%s", got, want)
	}
	var versions int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions`).Scan(&versions); err != nil || versions != 6 {
		t.Errorf("there are %d versions (%v), want the 6 of before", versions, err)
	}

	run(t, fill(database), beforeEach)
	if got := kept(t, database); got != want {
		t.Errorf("after a second run the table holds\n%s\nwant\n%s", got, want)
	}
}

func sorted(one, other string) []string {
	if string(blockcut.Sum(one)) > string(blockcut.Sum(other)) {
		return []string{other, one}
	}
	return []string{one, other}
}

func TestFillGoesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	long := func(word string) string { return strings.Repeat(word+" ", blockcut.Large/4) + "end." }
	ids := seeded(t, database, []string{long("one") + "\n"}, []string{long("two") + "\n"}, []string{long("six") + "\n"})
	first := fill(database)
	first.Limit = 1
	got := run(t, first, beforeEach)
	if got.Documents != 1 || got.After != ids[0] || kept(t, database) != row(ids[0], long("one")) {
		t.Fatalf("one document: %+v, and the table holds %s", got, kept(t, database))
	}
	if got = run(t, fill(database), got.After); got.Documents != 2 || got.After != ids[2] {
		t.Errorf("the rest: %+v", got)
	}
	if want := row(ids[0], long("one")) + "\n" + row(ids[1], long("two")) + "\n" + row(ids[2], long("six")); kept(t, database) != want {
		t.Errorf("the table holds\n%s\nwant\n%s", kept(t, database), want)
	}
}

func TestFillLeavesWhatASaveKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	long := strings.Repeat("one ", blockcut.Large/4) + "end."
	ids := seeded(t, database, []string{long + "\n"})
	earlier := blockcut.Sum("an earlier text")
	if _, err := database.Pool.Exec(t.Context(), `insert into document_editor_texts (artifact_id, written, alike) values ($1, $2, $3)`, ids[0], [][]byte{earlier}, [][]byte{{1}}); err != nil {
		t.Fatal(err)
	}
	run(t, fill(database), beforeEach)
	var written, alike [][]byte
	if err := database.Pool.QueryRow(t.Context(), `select written, alike from document_editor_texts`).Scan(&written, &alike); err != nil {
		t.Fatal(err)
	}
	if held := fmt.Sprintf("%x", written); len(written) != 2 || !strings.Contains(held, fmt.Sprintf("%x", earlier)) || !strings.Contains(held, fmt.Sprintf("%x", blockcut.Sum(long))) || len(alike) != 1 {
		t.Errorf("the row holds %s and %x, want the earlier sum, the one of the text and the part of an upload", held, alike)
	}
}
