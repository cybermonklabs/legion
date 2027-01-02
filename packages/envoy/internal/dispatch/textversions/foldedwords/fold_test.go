package foldedwords_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func foldLogger(t *testing.T) *slog.Logger { return slog.New(slog.NewTextHandler(t.Output(), nil)) }

func tryRoom(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
	return advisorystore.LockDocumentRoom(artifactID, advisorystore.Tried, advisorystore.Transaction).Try(ctx, tx)
}

func lockRoom(ctx context.Context, tx pgx.Tx, artifactID string) error {
	_, err := advisorystore.LockDocumentRoom(artifactID, advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, tx)
	return err
}

func seedDocument(t *testing.T, db *store.Store, slug string) (id string) {
	t.Helper()
	for _, write := range []string{
		`insert into projects (key, name, default_assignee) values ('FLD', 'FLD', 'alice@d.example') on conflict (key) do nothing`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('FLD-1', 'FLD', 1, 'Doc', '{"kind":"user","id":"alice"}', 'U') on conflict (key) do nothing`,
	} {
		if _, err := db.Pool.Exec(t.Context(), write); err != nil {
			t.Fatalf("seed the issue of %s: %v", slug, err)
		}
	}
	if err := db.Pool.QueryRow(t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('FLD-1', 'FLD', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}') returning id::text`, slug).Scan(&id); err != nil {
		t.Fatalf("seed document %s: %v", slug, err)
	}
	return id
}

func writeVersions(t *testing.T, db *store.Store, artifactID string, texts []string) {
	t.Helper()
	for i, text := range texts {
		stmt, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Args: []any{artifactID, i + 1}, Markdown: text, SchemaVersion: 1,
		})
		if err != nil {
			t.Fatalf("versions.Insert: %v", err)
		}
		if _, err := db.Pool.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatalf("insert version %d: %v", i+1, err)
		}
	}
	storetest.MakeVersionWords(t, db)
}

func noSpecs(context.Context, pgx.Tx, string, []int) (func(context.Context) error, error) {
	return func(context.Context) error { return nil }, nil
}

func foldOnce(t *testing.T, db *store.Store, limits versions.FoldLimits) versions.FoldReport {
	t.Helper()
	report, err := versions.Fold(t.Context(), db.Pool, tryRoom, noSpecs, limits, foldLogger(t))
	if err != nil {
		t.Fatalf("versions.Fold: %v", err)
	}
	return report
}

func foldToTheEnd(t *testing.T, db *store.Store) {
	t.Helper()
	for range 1000 {
		report := foldOnce(t, db, versions.DefaultFoldLimits)
		if report.Failed > 0 {
			t.Fatalf("a fold failed: %+v", report)
		}
		if report.Left == 0 {
			return
		}
	}
	t.Fatal("the fold still has versions to look at after 1000 calls")
}

func wordsRead(t *testing.T, db *store.Store, artifactID, search string) map[int]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select v.number, coalesce((`+search+`)::text, 'null') from artifact_versions v where v.artifact_id = $1::uuid`, artifactID)
	if err != nil {
		t.Fatalf("read the words of each version: %v", err)
	}
	read := map[int]string{}
	var number int
	var words string
	if _, err := pgx.ForEachRow(rows, []any{&number, &words}, func() error { read[number] = words; return nil }); err != nil {
		t.Fatalf("read the words of each version: %v", err)
	}
	return read
}

func foldedNumbers(t *testing.T, db *store.Store, artifactID string) []int {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select v.number from artifact_versions v where v.artifact_id = $1::uuid and `+versions.IsFolded("v")+` order by v.number`, artifactID)
	if err != nil {
		t.Fatalf("read which versions are folded: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read which versions are folded: %v", err)
	}
	return numbers
}

func upTo(last int) []int {
	var numbers []int
	for number := 1; number <= last; number++ {
		numbers = append(numbers, number)
	}
	return numbers
}

func requireSameWords(t *testing.T, before, after map[int]string) {
	t.Helper()
	for _, number := range slices.Sorted(maps.Keys(before)) {
		if before[number] != after[number] {
			t.Errorf("version %d reads the words %.300q, want the stored %.300q", number, after[number], before[number])
		}
	}
}

func seedOldVersions(t *testing.T, db *store.Store, slug string, old int) string {
	t.Helper()
	id := seedDocument(t, db, slug)
	var knots strings.Builder
	for i := range 300 {
		fmt.Fprintf(&knots, "knot%d ", i)
	}
	texts := make([]string, old+1)
	for i := range texts {
		texts[i] = fmt.Sprintf("# Rope\n\nThe %s rope holds version%d fast.\n\n%s\n\n%s\n\nIt ends after %d turns.\n",
			slug, i, strings.Repeat("Coil it down by the mast. ", 40), knots.String(), i/3)
	}
	writeVersions(t, db, id, texts)
	return id
}

func TestAFoldedDocumentGivesEachVersionsWordsBack(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	type document struct {
		old, folded int
		id          string
		before      map[int]string
	}
	documents := []*document{{old: 0}, {old: 20}, {old: 99}, {old: 100, folded: 100}, {old: 101, folded: 100}, {old: 119, folded: 100}, {old: 120, folded: 120}, {old: 250, folded: 240}}
	for _, document := range documents {
		document.id = seedOldVersions(t, db, fmt.Sprintf("old-%d", document.old), document.old)
		document.before = wordsRead(t, db, document.id, "v.search")
	}
	foldToTheEnd(t, db)
	for _, document := range documents {
		if folded := foldedNumbers(t, db, document.id); !slices.Equal(folded, upTo(document.folded)) {
			t.Errorf("of a document with %d old versions these are folded: %v, want 1 to %d", document.old, folded, document.folded)
		}
		requireSameWords(t, document.before, wordsRead(t, db, document.id, versions.SearchOf("v")))
	}

	longest := documents[len(documents)-1]
	storetest.PastTheTriggers(t, db, "move one place of one word", fmt.Sprintf(`update artifact_version_sections set places[1] = places[1] + 1 where artifact_id = '%s' and section = 21 and word = ''`, longest.id))
	if maps.Equal(longest.before, wordsRead(t, db, longest.id, versions.SearchOf("v"))) {
		t.Error("control: once one place of one word is moved in a section, each version still reads its stored words")
	}
}

func TestAFoldKeepsEachKindOfList(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "kinds", 120)
	lists := []string{
		`''`,
		`'''rope'':1'`,
		`'''folded'':1'`,
		`'''folded'':1 ''rope'':2'`,
		`'''rope'':1A,2B,3C,4D ''sail'':2A,3A'`,
		`'''last'':16383 ''rope'':16382'`,
		`'''last'':16383A ''other'':16383B ''rope'':1'`,
		`'''it''''s'':1 ''back\\slash'':2 ''sp ace'':3 ''colon:1,2'':4 ''"quoted"'':5 ''комната'':6 ''* & | !'':7'`,
		`(select string_agg('''w' || i || ''':' || least(6 * i, 16383) || (array['A', 'B', 'C', 'D'])[1 + i % 4], ' ')::tsvector from generate_series(1, 3000) i)`,
		`(select ('''often'':' || string_agg(i::text, ','))::tsvector from generate_series(1, 256) i)`,
	}
	var writes []string
	for number := 1; number <= 120; number++ {
		list := lists[number%len(lists)]
		if strings.HasPrefix(list, "'") {
			list += "::tsvector"
		}
		writes = append(writes, fmt.Sprintf(`update artifact_versions set search = %s where artifact_id = '%s' and number = %d`, list, id, number))
	}
	storetest.PastTheTriggers(t, db, "store each kind of list", writes...)
	before := wordsRead(t, db, id, "v.search")
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	foldToTheEnd(t, db)
	withWords := slices.DeleteFunc(upTo(120), func(number int) bool { return number%len(lists) == 0 })
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, withWords) {
		t.Errorf("these versions are folded: %v, want each from 1 to 120 whose list is not empty", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	requireSameAnswers(t, db, id, `'rope'`, `'rope' <-> 'sail'`, `'rope' <2> 'sail'`, `'rope' & !'sail'`, `!'rope'`, `'rope' | 'last'`,
		`'rope' <-> 'last'`, `'rope' & 'other'`, `'last' & 'other'`, `'folded'`, `'fold':*`, `'ro':* & !'sail'`, `'rope':A`, `'rope' <-> ('last' | 'sail')`,
		`'it''s' <-> 'back\\slash'`, `'комната' & '* & | !'`, `'sp ace' | 'barnacle'`, `'w2731'`, `'w2730' <3> 'w2731'`, `'often' <-> 'often'`)
}

func TestAnUnfoldedVersionsWordsAreReadWithoutACall(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	rows, err := db.Pool.Query(t.Context(), `explain (verbose, costs off) select `+versions.SearchOf("v")+` from artifact_versions v`)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	t.Log(plan)
	if !strings.Contains(plan, "CASE WHEN") || strings.Contains(plan, "artifact_version_search(") {
		t.Errorf("the plan calls artifact_version_search for each version, want its expression in place:\n%s", plan)
	}
}

func TestAWordWithManyPlacesInEachVersionStaysInOneRow(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "many", 100)
	var writes []string
	for number := 1; number <= 100; number++ {
		writes = append(writes, fmt.Sprintf(`update artifact_versions set search =
			(select string_agg('''rope'':' || i * 40 + %[2]d * (i %% 7), ' ') || ' ''anchor'':1 ''sail'':2' from generate_series(1, 250) i)::tsvector
			where artifact_id = '%[1]s' and number = %[2]d`, id, number))
	}
	storetest.PastTheTriggers(t, db, "give one word other places in each version", writes...)
	before := wordsRead(t, db, id, "v.search")
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(100)) {
		t.Fatalf("these versions are folded: %v, want 1 to 100", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	requireSameAnswers(t, db, id, `'rope'`, `'anchor' <-> 'sail'`, `'anchor' & 'rope'`)
}

func storeAsDelta(t *testing.T, db *store.Store, artifactID string, number int, delta []byte) {
	t.Helper()
	tag, err := db.Pool.Exec(t.Context(), `
		with form as (
		  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		  select v.id, 2, v.number + 1, $3::jsonb, sha256(convert_to(v.markdown, 'UTF8')), octet_length(v.markdown)
		    from artifact_versions v
		   where v.artifact_id = $1::uuid and v.number = $2
		  on conflict (version_id) do update
		     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
		         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
		  returning f.version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id`, artifactID, number, string(delta))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version %d as a delta: %d rows, %v", number, tag.RowsAffected(), err)
	}
}

func TestASectionThatIsNotWholeRaisesUntilItIsUnfolded(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "lost", 140)
	text := func(number int) (markdown string) {
		if err := db.Pool.QueryRow(t.Context(), `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`, id, number).Scan(&markdown); err != nil {
			t.Fatalf("read the text of version %d: %v", number, err)
		}
		return markdown
	}
	storeAsDelta(t, db, id, 24, versions.Encode(text(25), text(24)))
	before := wordsRead(t, db, id, "v.search")
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(140)) {
		t.Fatalf("these versions are folded: %v, want 1 to 140", folded)
	}
	const (
		rows   = `delete from artifact_version_sections s where s.artifact_id = $1::uuid and s.section = $2`
		pieces = ` from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid and v.number = $2 + 3 returning 'rope'`
	)
	for i, lost := range []struct{ what, statement string }{
		{"each row", rows + ` returning s.words[1]`},
		{"its first row", rows + ` and s.word = '' returning s.words[1]`},
		{"its second row", rows + ` and s.ends is not null and s.word = (select f.ends from artifact_version_sections f where f.artifact_id = $1::uuid and f.section = $2 and f.word = '') returning s.words[1]`},
		{"its last row", rows + ` and s.ends is null and s.word <> '' returning s.words[1]`},
		{"a version's pieces", `update artifact_version_forms f set word_pieces = null, word_starts = null` + pieces},
		{"a version's row of pieces", strings.Replace(`delete from artifact_version_forms f`+pieces, " from artifact_versions", " using artifact_versions", 1)},
	} {
		section := 20*i + 1
		var word string
		if err := db.Pool.QueryRow(t.Context(), lost.statement, id, section).Scan(&word); err != nil {
			t.Fatalf("take %s from section %d: %v", lost.what, section, err)
		}
		for read, words := range map[string]string{
			"whole": versions.SearchOf("v"), "for a query": versions.SearchForQuery("v", foldedQuery), "for a part of a query": versions.WordsForQuery("v", foldedQuery),
		} {
			var held *string
			err := db.Pool.QueryRow(t.Context(), `with q as materialized (select $3::text::tsquery as tsq)
				select (`+words+`)::text from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2 + 3`, id, section, "'"+word+"'").Scan(&held)
			if !sqlstate.Read(err).Is(pgerrcode.DataCorrupted) || !strings.Contains(err.Error(), fmt.Sprintf("document %s are not whole in section %d ", id, section)) {
				t.Errorf("without %s, version %d read %s for %q gives %v, want an error that names the document and section %d", lost.what, section+3, read, word, err, section)
			}
		}
		var unfolded int
		if err := db.Pool.QueryRow(t.Context(), `select artifact_version_unfold($1::uuid, $2)`, id, section).Scan(&unfolded); err != nil || unfolded != 20 {
			t.Errorf("without %s, artifact_version_unfold answers %d, %v; want the 20 versions of section %d", lost.what, unfolded, err, section)
		}
	}
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(140)[120:]) {
		t.Errorf("these versions are folded: %v, want those of the one section that lost nothing, 121 to 140", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

var foldedQuery = versions.Query{From: "q", Words: "q.tsq"}

func requireSameAnswers(t *testing.T, db *store.Store, artifactID string, queries ...string) {
	t.Helper()
	for _, query := range queries {
		var matches, search, part int
		if err := db.Pool.QueryRow(t.Context(), `
			with q as materialized (select $2::text::tsquery as tsq)
			select count(*) filter (where w.whole @@ q.tsq),
			       count(*) filter (where w.whole @@ q.tsq is distinct from coalesce(w.search @@ q.tsq, false)
			                           or w.whole @@ q.tsq and ts_rank_cd(w.whole, q.tsq, 32) is distinct from ts_rank_cd(w.search, q.tsq, 32)),
			       count(*) filter (where w.whole @@ q.tsq is distinct from (w.part @@ q.tsq)
			                           or ts_rank_cd(w.whole, q.tsq, 32) is distinct from ts_rank_cd(w.part, q.tsq, 32))
			  from q cross join artifact_versions v
			 cross join lateral (select `+versions.SearchOf("v")+` as whole, `+versions.SearchForQuery("v", foldedQuery)+` as search,
			                            `+versions.WordsForQuery("v", foldedQuery)+` as part offset 0) w
			 where v.artifact_id = $1::uuid`, artifactID, query).Scan(&matches, &search, &part); err != nil {
			t.Fatalf("ask the versions for %s: %v", query, err)
		}
		if matches == 0 {
			t.Errorf("no version matches %s, so it compares little", query)
		}
		if search != 0 || part != 0 {
			t.Errorf("for %s, %d versions answer otherwise than by their whole words with SearchForQuery, and %d with WordsForQuery; want none", query, search, part)
		}
	}
}

func TestASectionThatCannotFoldStaysAsItWas(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "strip", 100)
	storetest.PastTheTriggers(t, db, "store a list without places", fmt.Sprintf(`update artifact_versions set search = strip(search) where artifact_id = '%s' and number = 47`, id))
	before := wordsRead(t, db, id, "v.search")
	report := foldOnce(t, db, versions.DefaultFoldLimits)
	if report.Failed != 1 || report.Versions != 80 || report.Left != 0 {
		t.Errorf("the fold did %+v, want the document counted as failed, the 80 versions of its other sections folded and none left", report)
	}
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, slices.Concat(upTo(100)[:40], upTo(100)[60:])) {
		t.Errorf("these versions are folded: %v, want all but 41 to 60", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	var failed []int
	if err := db.Pool.QueryRow(t.Context(), `select failed from artifact_version_folds where artifact_id = $1::uuid`, id).Scan(&failed); err != nil || !slices.Equal(failed, []int{41}) {
		t.Errorf("the failed sections are %v, %v; want 41", failed, err)
	}
	if report := foldOnce(t, db, versions.DefaultFoldLimits); report.Documents != 0 || report.Failed != 0 {
		t.Errorf("the next call did %+v, want nothing", report)
	}
}

func TestASectionThatRunsIntoATimeLimitIsTriedAgain(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "slow", 100)
	before := wordsRead(t, db, id, "v.search")
	slow := func(ctx context.Context, tx pgx.Tx, _ string, _ []int) (func(context.Context) error, error) {
		_, err := tx.Exec(ctx, `set local statement_timeout = '10ms'; select pg_sleep(10)`)
		return nil, err
	}
	report, err := versions.Fold(t.Context(), db.Pool, tryRoom, slow, versions.DefaultFoldLimits, foldLogger(t))
	if err != nil || report.Failed != 1 || report.Versions != 0 || report.Left != 100 {
		t.Errorf("the fold past its time did %+v, %v; want the document counted as failed and its 100 old versions left", report, err)
	}
	var failed []int
	if err := db.Pool.QueryRow(t.Context(), `update artifact_version_folds set claimed_until = null where artifact_id = $1::uuid returning failed`, id).Scan(&failed); err != nil || len(failed) != 0 {
		t.Errorf("the sections %v are given up, %v; want none", failed, err)
	}
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(100)) {
		t.Errorf("these versions are folded: %v, want 1 to 100", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

func TestASectionWithAVersionThatWaitsForItsWordsIsFoldedLater(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "waits", 100)
	before := wordsRead(t, db, id, "v.search")
	storetest.PastTheTriggers(t, db, "take a version's words away", fmt.Sprintf(`update artifact_versions set search = null where artifact_id = '%s' and number = 47`, id))
	if report := foldOnce(t, db, versions.DefaultFoldLimits); report.Versions != 40 || report.Failed != 0 {
		t.Errorf("the fold did %+v, want the 40 versions before the section that waits", report)
	}
	storetest.PastTheTriggers(t, db, "give the version its words", fmt.Sprintf(`update artifact_versions set search = document_version_words(markdown) where artifact_id = '%s' and number = 47`, id))
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(100)) {
		t.Errorf("these versions are folded: %v, want 1 to 100", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

// TestASessionsOwnDocumentIsNotFolded: each version of such a document has the keys of its writer's project, and a section
// would have only the document's.
func TestASessionsOwnDocumentIsNotFolded(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	beside := seedOldVersions(t, db, "beside", 100)
	var id string
	if err := db.Pool.QueryRow(t.Context(), `insert into artifacts (session_id, slug, name, kind, created_by)
		values ('conversation', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`).Scan(&id); err != nil {
		t.Fatalf("store a session's document: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('FLE', 'FLE', 'alice')`); err != nil {
		t.Fatalf("store a second project: %v", err)
	}
	if _, err := db.Pool.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select $1::uuid, turn, 'Turn ' || turn || ' of the rope.',
		       jsonb_build_array(jsonb_build_object('kind', 'user', 'id', 'alice', 'project', case when turn % 2 = 0 then 'FLD' else 'FLE' end))
		  from generate_series(1, 101) turn`, id); err != nil {
		t.Fatalf("store the document's versions: %v", err)
	}
	if report, want := foldOnce(t, db, versions.DefaultFoldLimits), (versions.FoldReport{Documents: 1, Sections: 5, Versions: 100}); report != want {
		t.Errorf("the fold did %+v, want %+v: the project's document alone", report, want)
	}
	if folded := foldedNumbers(t, db, id); len(folded) > 0 {
		t.Errorf("versions %v of the session's document are folded", folded)
	}
	if folded := foldedNumbers(t, db, beside); len(folded) != 100 {
		t.Errorf("%d versions of the project's document are folded, want 100", len(folded))
	}
}

func TestAFoldWaitsForNobody(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "held", 100)
	for what, hold := range map[string]func(tx pgx.Tx) error{
		"the document's room": func(tx pgx.Tx) error { return lockRoom(t.Context(), tx, id) },
		"the document's row": func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `select from artifacts where id = $1::uuid for update`, id)
			return err
		},
		"one of its first versions": func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `select from artifact_versions where artifact_id = $1::uuid and number = 7 for update`, id)
			return err
		},
	} {
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := hold(tx); err != nil {
			t.Fatalf("hold %s: %v", what, err)
		}
		if report := foldOnce(t, db, versions.DefaultFoldLimits); report.Versions != 0 || report.Failed != 0 || report.Left != 100 {
			t.Errorf("while another transaction holds %s the fold did %+v, want its 100 old versions left for later", what, report)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if report := foldOnce(t, db, versions.DefaultFoldLimits); report.Versions != 100 {
		t.Errorf("once nobody holds the document the fold did %+v, want its 100 old versions folded", report)
	}
}

func TestUnfoldingASectionGivesTheListsBackAndKeepsNoOldWord(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "secret", 100)
	before := wordsRead(t, db, id, "v.search")
	foldToTheEnd(t, db)
	const replaced = 25
	storetest.PastTheTriggers(t, db, "replace a version's text", fmt.Sprintf(`update artifact_versions set markdown = 'Gone.', search = document_version_words('Gone.') where artifact_id = '%s' and number = %d`, id, replaced))
	before[replaced] = "'gone':1"
	held := func() (rows int) {
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from artifact_version_sections where artifact_id = $1::uuid and section = 21 and 'version24' = any (words)`, id).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if held() == 0 {
		t.Fatal("the section does not hold the words of the version that is replaced")
	}
	var unfolded int
	if err := db.Pool.QueryRow(t.Context(), `select artifact_version_unfold($1::uuid, 21)`, id).Scan(&unfolded); err != nil || unfolded != 19 {
		t.Errorf("artifact_version_unfold answers %d, %v; want the 19 versions that were folded", unfolded, err)
	}
	if rows := held(); rows != 0 {
		t.Errorf("%d rows of the section still hold a word of the replaced text", rows)
	}
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, slices.Concat(upTo(100)[:20], upTo(100)[40:])) {
		t.Errorf("these versions are folded: %v, want all but 21 to 40", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

func TestAnUnfoldWaitsForTheFoldOfItsSection(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "beside", 100)
	before := wordsRead(t, db, id, "v.search")
	type answer struct {
		versions int
		err      error
	}
	unfolded := make(chan answer, 1)
	unfoldBeside := func(_ context.Context, tx pgx.Tx, _ string, numbers []int) (func(context.Context) error, error) {
		return func(ctx context.Context) error {
			if !slices.Contains(numbers, 21) {
				return nil
			}
			go func() {
				var got answer
				got.err = db.Pool.QueryRow(t.Context(), `select artifact_version_unfold($1::uuid, 21)`, id).Scan(&got.versions)
				unfolded <- got
			}()
			var waiting int
			var err error
			testwait.Until(t, "the unfold to wait for the fold, or to end", func() (int, bool) {
				waiting, err = storetest.LockWaiters(ctx, tx)
				return waiting, err != nil || waiting > 0 || len(unfolded) > 0
			})
			return err
		}, nil
	}
	if _, err := versions.Fold(t.Context(), db.Pool, tryRoom, unfoldBeside, versions.DefaultFoldLimits, foldLogger(t)); err != nil {
		t.Fatalf("versions.Fold: %v", err)
	}
	if got := testwait.Receive(t, "the unfold beside the fold to end", unfolded); got.err != nil || got.versions != 20 {
		t.Errorf("artifact_version_unfold beside the fold of its section answers %d, %v; want its 20 versions", got.versions, got.err)
	}
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, slices.Concat(upTo(100)[:20], upTo(100)[40:])) {
		t.Errorf("these versions are folded: %v, want all but 21 to 40", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

func TestDeletingADocumentDeletesItsSections(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "deleted", 100)
	foldToTheEnd(t, db)
	rows := func() (sections, folds int) {
		if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from artifact_version_sections where artifact_id = $1::uuid), (select count(*) from artifact_version_folds where artifact_id = $1::uuid)`, id).Scan(&sections, &folds); err != nil {
			t.Fatal(err)
		}
		return sections, folds
	}
	if sections, folds := rows(); sections == 0 || folds != 1 {
		t.Fatalf("the folded document has %d rows of sections and %d of progress", sections, folds)
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), versions.DeleteVersionsOf, id); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `delete from artifacts where id = $1::uuid`, id)
		return err
	}); err != nil {
		t.Fatalf("delete the document: %v", err)
	}
	if sections, folds := rows(); sections != 0 || folds != 0 {
		t.Errorf("the deleted document leaves %d rows of sections and %d of progress, want none", sections, folds)
	}
}

func TestSavesAndSearchesGoOnWhileOldVersionsAreFolded(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "busy", 100)
	before := wordsRead(t, db, id, "v.search")
	group, ctx := errgroup.WithContext(t.Context())
	group.Go(func() error {
		for number := 102; number <= 181; number++ {
			if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				if err := lockRoom(ctx, tx, id); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, $2, $3, '[]')`, id, number, fmt.Sprintf("The rope of turn%d.", number))
				return err
			}); err != nil {
				return fmt.Errorf("save version %d: %w", number, err)
			}
		}
		return nil
	})
	group.Go(func() error {
		for range 40 {
			var found int
			if err := db.Pool.QueryRow(ctx, `with q as materialized (select 'rope'::tsquery as tsq)
				select count(*) from q cross join artifact_versions v where v.artifact_id = $1::uuid and v.number <= 100 and (`+versions.SearchForQuery("v", foldedQuery)+`) @@ q.tsq`, id).Scan(&found); err != nil {
				return fmt.Errorf("search the versions: %w", err)
			}
			if found != 100 {
				return fmt.Errorf("a search finds the word in %d of the 100 versions that hold it", found)
			}
		}
		return nil
	})
	group.Go(func() error {
		for range 40 {
			if _, err := db.FillVersionWords(ctx); err != nil {
				return fmt.Errorf("make the words of the saved versions: %w", err)
			}
		}
		return nil
	})
	group.Go(func() error {
		for range 40 {
			report, err := versions.Fold(ctx, db.Pool, tryRoom, noSpecs, versions.DefaultFoldLimits, foldLogger(t))
			if err != nil || report.Failed > 0 {
				return fmt.Errorf("fold: %+v, %w", report, err)
			}
		}
		return nil
	})
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	storetest.MakeVersionWords(t, db)
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(180)) {
		t.Errorf("these versions are folded: %v, want 1 to 180", folded)
	}
	after := wordsRead(t, db, id, versions.SearchOf("v"))
	requireSameWords(t, before, after)
	if after[150] != "'rope':2 'turn150':4" {
		t.Errorf("version 150, saved beside the fold, reads the words %q", after[150])
	}
}

func TestALargeDocumentsSmallEditsCostLittle(t *testing.T) {
	t.Parallel()
	const old, mostBytesAVersion = 100, 30_000
	db := storetest.Open(t)
	id := seedDocument(t, db, "large")
	random := rand.New(rand.NewPCG(1, 2))
	word := func() string { return fmt.Sprintf("word%d", int(random.ExpFloat64()*1500)) }
	var text []string
	for size := 0; size < 1<<18; {
		next := word()
		text, size = append(text, next), size+len(next)+1
	}
	for number := 1; number <= old+1; number++ {
		text[random.IntN(16_000)] = word()
		storetest.PastTheTriggersWithoutTimeout(t, db, `insert into artifact_versions (artifact_id, number, markdown, authors, search)
			select $1::uuid, $2, $3, '[]', document_version_words($3)`, id, number, strings.Join(text, " "))
	}
	if _, err := db.Pool.Exec(t.Context(), `insert into artifact_version_counts (artifact_id, version_count) values ($1::uuid, $2)
		on conflict (artifact_id) do update set version_count = excluded.version_count`, id, old+1); err != nil {
		t.Fatal(err)
	}
	cost := func(what string) (bytes int) {
		if err := db.Pool.QueryRow(t.Context(), `
			select ((select sum(pg_column_size(v.search)) from artifact_versions v where v.artifact_id = $1::uuid and v.number <= $2)
			  + (select coalesce(sum(pg_column_size(s.*)), 0) from artifact_version_sections s where s.artifact_id = $1::uuid)
			  + (select coalesce(sum(pg_column_size(f.word_pieces) + pg_column_size(f.word_starts)), 0)
			       from artifact_version_forms f join artifact_versions v on v.id = f.version_id where v.artifact_id = $1::uuid)) / $2`, id, old).Scan(&bytes); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s the words of an old version take %d bytes", what, bytes)
		return bytes
	}
	before := wordsRead(t, db, id, "v.search")
	if bytes := cost("before the fold"); bytes <= mostBytesAVersion {
		t.Errorf("without the fold the words of an old version take %d bytes, so the limit of %d shows nothing", bytes, mostBytesAVersion)
	}
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(old)) {
		t.Errorf("these versions are folded: %v, want 1 to %d", folded, old)
	}
	if bytes := cost("after the fold"); bytes > mostBytesAVersion {
		t.Errorf("folded, the words of an old version take %d bytes, want at most %d", bytes, mostBytesAVersion)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	requireSameAnswers(t, db, id, `'word0'`, `'word1' & 'word900'`, `'word3' & !'barnacle'`)
}
