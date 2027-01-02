package versions_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestMeasureAFoldAndAChangeOfKeys measures and asserts nothing. It is not part of the change.
func TestMeasureAFoldAndAChangeOfKeys(t *testing.T) {
	const old, words = 3900, 2500
	db := storetest.Open(t)
	var id string
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('FLD', 'FLD', 'alice'), ('FLE', 'FLE', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(t.Context(), `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('FLD', 'largest', 'largest.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewPCG(1, 2))
	word := func() string { return fmt.Sprintf("w%d", int(random.ExpFloat64()*900)) }
	text := make([]string, words)
	for i := range text {
		text[i] = word()
	}
	for first := 1; first <= old+1; first += 100 {
		var texts, numbers []string
		for number := first; number < first+100 && number <= old+1; number++ {
			at := random.IntN(len(text) - 20)
			for i := range 8 {
				text[at+i] = word()
			}
			if number%3 == 0 {
				text = slices.Insert(text, at, word())
			}
			numbers, texts = append(numbers, fmt.Sprint(number)), append(texts, strings.Join(text, " "))
		}
		if err := storetest.WithoutStatementTimeout(t.Context(), db.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
				select $1::uuid, number::integer, text, '[]' from unnest($2::text[], $3::text[]) saved (number, text)
				on conflict (artifact_id, number) do nothing`, id, numbers, texts)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	bytes := func(what string) {
		var column, sections, pieces, rows int64
		if err := db.Pool.QueryRow(t.Context(), `select (select sum(pg_column_size(search)) from artifact_versions where artifact_id = $1::uuid),
			coalesce((select sum(pg_column_size(s.*)) from artifact_version_sections s where artifact_id = $1::uuid), 0), (select count(*) from artifact_version_sections where artifact_id = $1::uuid),
			coalesce((select sum(pg_column_size(word_pieces) + pg_column_size(word_starts)) from artifact_version_forms f join artifact_versions v on v.id = f.version_id where v.artifact_id = $1::uuid), 0)`, id).
			Scan(&column, &sections, &rows, &pieces); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURED %s: %d bytes in the column, %d in %d rows of sections, %d in the pieces", what, column, sections, rows, pieces)
	}
	move := func(what, project string) {
		began := time.Now()
		if err := storetest.WithoutStatementTimeout(t.Context(), db.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `update artifacts set project_key = $2 where id = $1::uuid`, id, project)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURED a change of the document's project %s takes %v", what, time.Since(began))
	}
	bytes("before the fold")
	for _, project := range []string{"FLE", "FLD", "FLE", "FLD"} {
		move("before the fold", project)
	}
	limits := versions.DefaultFoldLimits
	limits.Sections = 1
	var took []time.Duration
	for {
		began := time.Now()
		report := foldOnce(t, db, limits)
		took = append(took, time.Since(began))
		if report.Left == 0 {
			break
		}
	}
	slices.Sort(took)
	t.Logf("MEASURED a call that folds one section: median %v, lowest %v, highest %v of %d", took[len(took)/2], took[0], took[len(took)-1], len(took))
	bytes("after the fold")
	for _, project := range []string{"FLE", "FLD", "FLE", "FLD"} {
		move("after the fold", project)
	}
	for _, number := range []int{1, 1950, 3900} {
		began := time.Now()
		if _, err := db.Pool.Exec(t.Context(), `select `+versions.SearchOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2`, id, number); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURED version %d read whole takes %v", number, time.Since(began))
	}
}
