package store

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storeDocumentWords(t *testing.T, database *Store, document string, number int) bool {
	t.Helper()
	stored, err := database.StoreDocumentWords(t.Context(), DocumentWithoutWordRows{ArtifactID: document, Number: number})
	if err != nil {
		t.Fatalf("StoreDocumentWords: %v", err)
	}
	return stored
}

func requireWordRows(t *testing.T, database *Store, document string, version int, when string) {
	t.Helper()
	var rows, others, longest int
	var wordsVersion *int
	var same, found, newest bool
	if err := database.Pool.QueryRow(t.Context(), `
		with words as (select array_agg(u.lexeme) as of_version, v.search from artifact_versions v left join lateral unnest(v.search) u on true
		                where v.artifact_id = $1::uuid and v.number = $2 group by v.search),
		in_rows as (select string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || '''' || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector as search
		              from document_words w join document_search d on d.words_no = w.no where d.artifact_id = $1::uuid)
		select (select count(*) from document_words w join document_search d on d.words_no = w.no where d.artifact_id = $1::uuid),
		       (select count(*) from document_words w where not exists (select from document_search d where d.words_no = w.no)),
		       (select coalesce(max(array_length(string_to_array(places, ','), 1)), 0) from document_words),
		       (select words_version from document_search where artifact_id = $1::uuid),
		       coalesce((select in_rows.search = words.search from words, in_rows), false),
		       coalesce((select f.search = words.search from words, dispatch_document_words(words.of_version) f where f.artifact_id = $1::uuid), false),
		       coalesce((select number = $2 from document_search where artifact_id = $1::uuid), false)`,
		document, version).Scan(&rows, &others, &longest, &wordsVersion, &same, &found, &newest); err != nil {
		t.Fatalf("read the rows of document_words: %v", err)
	}
	if others != 0 {
		t.Errorf("%s, %d rows of document_words belong to no document", when, others)
	}
	if version == 0 {
		if rows != 0 || wordsVersion != nil {
			t.Errorf("%s, %d rows count for the document, as those of version %v, want none", when, rows, wordsVersion)
		}
		return
	}
	if rows == 0 || wordsVersion == nil || *wordsVersion != version || longest > 64 {
		t.Errorf("%s, the document has %d rows, with at most %d places each, as those of version %v, want those of version %d", when, rows, longest, wordsVersion, version)
	}
	if !same {
		t.Errorf("%s, the rows hold other words or places than version %d", when, version)
	}
	if found != newest {
		t.Errorf("%s, a search finds the words and the places of version %d in the rows: %t, and it is the newest version: %t", when, version, found, newest)
	}
}

func TestTheRowsOfADocumentHoldTheWordsOfItsNewestVersionAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "# Rigging\n\nThe marlinspike lies aft, and the sextant lies aft.\n")
	if !storeDocumentWords(t, database, document, 1) {
		t.Fatal("the words of version 1 are not stored in rows")
	}
	requireWordRows(t, database, document, 1, "after the first save")
	if storeDocumentWords(t, database, document, 1) {
		t.Error("a second step stores the same version again")
	}
	insertDocumentVersion(t, database, document, 2, "# Rigging\n\nThe belaying pin lies aft.\n")
	if storeDocumentWords(t, database, document, 1) {
		t.Error("the words of version 1 are stored while version 2 is the newest")
	}
	if !storeDocumentWords(t, database, document, 2) {
		t.Fatal("the words of version 2 are not stored in rows")
	}
	requireWordRows(t, database, document, 2, "one version later")
	for number := 3; number <= 6; number++ {
		insertDocumentVersion(t, database, document, number, fmt.Sprintf("# Rigging %d\n\nSail %d lies forward.\n", number, number))
	}
	if !storeDocumentWords(t, database, document, 6) {
		t.Fatal("the words of version 6 are not stored in rows")
	}
	requireWordRows(t, database, document, 6, "four versions later")
}

func TestAStepWritesOnlyTheRowsOfTheWordsThatChanged(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	masts := func(places int, before, after string) string {
		return before + strings.Repeat("mast ", places) + after
	}
	const first = "The sextant lies aft. "
	document := seedPrimaryDocument(t, database, "DEM-1", masts(64, first, "anchor"))
	if !storeDocumentWords(t, database, document, 1) {
		t.Fatal("the words of version 1 are not stored in rows")
	}
	requireWordRows(t, database, document, 1, "after the first save")
	type row struct{ Word, Places, At string }
	read := func() map[row]bool {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `select word, places, ctid::text || ' ' || xmin::text || ' ' || no::text from document_words`)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
		if err != nil {
			t.Fatal(err)
		}
		set := map[row]bool{}
		for _, each := range stored {
			set[each] = true
		}
		return set
	}
	before := read()
	for number, version := range []struct {
		name, text    string
		gone, written []string
	}{
		{"a word goes and another one comes", masts(64, first, "belay"), []string{"anchor"}, []string{"belay"}},
		{"a word grows from 64 places to 65, and the one behind it moves", masts(65, first, "belay"), []string{"belay", "mast"}, []string{"belay", "mast", "mast"}},
		{"it shrinks to 64 again", masts(64, first, "belay"), []string{"belay", "mast", "mast"}, []string{"belay", "mast"}},
		{"two words change their places", masts(64, "The aft lies sextant. ", "belay"), []string{"aft", "sextant"}, []string{"aft", "sextant"}},
		{"a text of the same words", masts(64, "The aft lies sextant! ", "belay"), nil, nil},
	} {
		number += 2
		insertDocumentVersion(t, database, document, number, version.text)
		if !storeDocumentWords(t, database, document, number) {
			t.Fatalf("%s: the words are not stored in rows", version.name)
		}
		requireWordRows(t, database, document, number, version.name)
		after := read()
		var gone, written []string
		for each := range before {
			if !after[each] {
				gone = append(gone, each.Word)
			}
		}
		for each := range after {
			if !before[each] {
				written = append(written, each.Word)
			}
		}
		slices.Sort(gone)
		slices.Sort(written)
		if !slices.Equal(gone, version.gone) || !slices.Equal(written, version.written) {
			t.Errorf("%s: the step deletes the rows of %q and writes those of %q, want %q and %q", version.name, gone, written, version.gone, version.written)
		}
		before = after
	}
	var numbers int
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct no) from document_words`).Scan(&numbers); err != nil {
		t.Fatal(err)
	}
	if numbers != 1 {
		t.Errorf("the rows of one document have %d numbers, want one", numbers)
	}
}

func TestTheRowsHoldEachWordThatATextCanHave(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	const longest = `(select left(string_agg(md5(i::text), ''), 2046) from generate_series(1, 64) i)`
	for _, table := range []string{"artifact_versions", "document_search"} {
		asReplica(t, database, `update `+table+` set search = (`+longest+`
			|| ':' || (select string_agg((16383 - i)::text || 'A', ',') from generate_series(0, 254) i)
			|| ' sixtyfive:' || (select string_agg(i::text || case when i % 2 = 0 then 'B' else '' end, ',') from generate_series(1, 65) i)
			|| E' ''a''''b'':3C ''c\\\\d'':4 ''e:f,g'':5 ''without places''')::tsvector
			where artifact_id = $1::uuid`, document)
	}
	if !storeDocumentWords(t, database, document, 1) {
		t.Fatal("the words are not stored in rows")
	}
	requireWordRows(t, database, document, 1, "with a word of 2,046 bytes at 255 places")
	var words []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(left(word, 20) || ' ' || rows order by word)
		from (select word, count(*) as rows from document_words group by word) w`).Scan(&words); err != nil {
		t.Fatal(err)
	}
	if want := []string{`a'b 1`, `c4ca4238a0b923820dcc 4`, `c\d 1`, `e:f,g 1`, `sixtyfive 2`, `without places 1`}; !slices.Equal(words, want) {
		t.Errorf("the words have the rows %q, want %q", words, want)
	}
}

func holdWordRows(t *testing.T, database *Store) (release func()) {
	t.Helper()
	execFixture(t, t.Context(), database, "hold each step at its rows", fmt.Sprintf(`
		create function public.hold_word_rows() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(%d); return null; end $$;
		create trigger hold_word_rows after insert on public.document_words for each statement execute function public.hold_word_rows()`, heldWordsLock))
	return holdWordsGate(t, database)
}

func holdWordsGate(t *testing.T, database *Store) (release func()) {
	t.Helper()
	ctx := t.Context()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = gate.Rollback(context.WithoutCancel(ctx)) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, heldWordsLock); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func untilWaitingForLock(t *testing.T, database *Store, what string, objid, classid int64) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		var waits bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_locks where locktype = 'advisory' and not granted
			and ($1::bigint = 0 or objid::bigint = $1) and classid::bigint = $2 and database = (select oid from pg_database where datname = current_database()))`, objid, classid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
}

func startStep(t *testing.T, database *Store, document DocumentWithoutWordRows) <-chan error {
	t.Helper()
	ctx := t.Context()
	ended := make(chan error, 1)
	go func() {
		stored, err := database.StoreDocumentWords(ctx, document)
		if err == nil && !stored {
			err = errNotStored
		}
		ended <- err
	}()
	untilWaitingForLock(t, database, "the step to have written its rows", heldWordsLock, 0)
	return ended
}

var errNotStored = fmt.Errorf("the words are not stored")

func TestASaveDoesNotWaitForTheStepThatStoresTheRowsOfTheVersionBefore(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.", "The sextant lies aft.")
	if !storeDocumentWords(t, database, document, 2) {
		t.Fatal("the words of version 2 are not stored in rows")
	}
	insertDocumentVersion(t, database, document, 3, "The belaying pin lies aft.")
	release := holdWordRows(t, database)
	step := startStep(t, database, DocumentWithoutWordRows{ArtifactID: document, Number: 3})
	if storeDocumentWords(t, database, document, 3) {
		t.Error("a second step stores the rows of a document that another one works on")
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local lock_timeout = '1s'`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 4, 'The anchor lies forward.', '[]')`, document)
		return err
	}); err != nil {
		t.Errorf("the next save, while the rows of the version before it are stored: %v", err)
	}
	release()
	if err := testwait.Receive(t, "the step", step); err != errNotStored {
		t.Errorf("the step whose document was saved meanwhile ends with %v, want %v", err, errNotStored)
	}
	requireWordRows(t, database, document, 2, "after a save beside the step")
	if !storeDocumentWords(t, database, document, 4) {
		t.Fatal("the words of version 4 are not stored in rows")
	}
	requireWordRows(t, database, document, 4, "after the next step")
}

func TestARemovedDocumentLeavesNoRows(t *testing.T) {
	t.Parallel()
	remove := func(ctx context.Context, database *Store, document string) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			for _, table := range []string{"artifact_versions", "document_search"} {
				if _, err := tx.Exec(ctx, `delete from `+table+` where artifact_id = $1::uuid`, document); err != nil {
					return fmt.Errorf("remove the document from %s: %w", table, err)
				}
			}
			return nil
		})
	}
	t.Run("with the rows of an older version", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.", "The sextant lies aft.")
		if !storeDocumentWords(t, database, document, 2) {
			t.Fatal("the words are not stored in rows")
		}
		insertDocumentVersion(t, database, document, 3, "The belaying pin lies aft.")
		if err := remove(t.Context(), database, document); err != nil {
			t.Fatal(err)
		}
		requireWordRows(t, database, document, 0, "once the document is removed")
	})
	t.Run("while a step stores its rows", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database := openTestStore(t)
		document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
		release := holdWordRows(t, database)
		step := startStep(t, database, DocumentWithoutWordRows{ArtifactID: document, Number: 1, First: true})
		removal := make(chan error, 1)
		go func() { removal <- remove(ctx, database, document) }()
		untilWaitingForLock(t, database, "the removal to wait for the step", 0, int64(advisorystore.DocumentWordsNamespace))
		release()
		for what, ended := range map[string]<-chan error{"the step": step, "the removal": removal} {
			if err := testwait.Receive(t, what, ended); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		requireWordRows(t, database, document, 0, "once the document is removed")
	})
	t.Run("its newest version alone", func(t *testing.T) {
		t.Parallel()
		database := openTestStore(t)
		document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.", "The sextant lies aft.")
		if !storeDocumentWords(t, database, document, 2) {
			t.Fatal("the words are not stored in rows")
		}
		execFixture(t, t.Context(), database, "remove version 2", `delete from artifact_versions where artifact_id = $1::uuid and number = 2`, document)
		requireWordRows(t, database, document, 0, "once the version is removed")
		insertDocumentVersion(t, database, document, 2, "The belaying pin lies aft.")
		if !storeDocumentWords(t, database, document, 2) {
			t.Fatal("the words of the next version are not stored in rows")
		}
		requireWordRows(t, database, document, 2, "once the document has a newest version again")
	})
}

func TestAVersionWhoseWordsChangeLeavesNoRows(t *testing.T) {
	t.Parallel()
	change := func(ctx context.Context, database *Store, document, text string) error {
		_, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, document, text)
		return err
	}
	t.Run("its text alone is written", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database := openTestStore(t)
		document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
		if !storeDocumentWords(t, database, document, 1) {
			t.Fatal("the words are not stored in rows")
		}
		if err := change(ctx, database, document, "The marlinspike lies aft!"); err != nil {
			t.Fatal(err)
		}
		requireWordRows(t, database, document, 1, "after a change that leaves the words as they were")
		if err := change(ctx, database, document, "The belaying pin lies forward."); err != nil {
			t.Fatal(err)
		}
		requireWordRows(t, database, document, 0, "after a change of the words")
		if !storeDocumentWords(t, database, document, 1) {
			t.Fatal("the new words are not stored in rows")
		}
		requireWordRows(t, database, document, 1, "after the next step")
	})
	t.Run("while a step stores its rows", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database := openTestStore(t)
		document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
		release := holdWordRows(t, database)
		step := startStep(t, database, DocumentWithoutWordRows{ArtifactID: document, Number: 1, First: true})
		changed := make(chan error, 1)
		go func() { changed <- change(ctx, database, document, "The belaying pin lies forward.") }()
		untilWaitingForLock(t, database, "the change to wait for the step", 0, int64(advisorystore.DocumentWordsNamespace))
		release()
		for what, ended := range map[string]<-chan error{"the step": step, "the change": changed} {
			if err := testwait.Receive(t, what, ended); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		requireWordRows(t, database, document, 0, "once the words changed")
	})
}

func TestAStepThatCannotReadTheOldWordsWritesEveryRowUnderANewNumber(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]string{
		"the version is gone":         `delete from artifact_versions where artifact_id = $1::uuid and number = 1`,
		"the version has no words":    `update artifact_versions set search = null where artifact_id = $1::uuid and number = 1`,
		"the version has other words": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
			if !storeDocumentWords(t, database, document, 1) {
				t.Fatal("the words of version 1 are not stored in rows")
			}
			insertDocumentVersion(t, database, document, 2, "The sextant lies aft.")
			number := func() (no int) {
				t.Helper()
				if err := database.Pool.QueryRow(t.Context(), `select words_no from document_search where artifact_id = $1::uuid`, document).Scan(&no); err != nil {
					t.Fatal(err)
				}
				return no
			}
			before := number()
			if lose != "" {
				asReplica(t, database, lose, document)
			}
			if !storeDocumentWords(t, database, document, 2) {
				t.Fatal("the words of version 2 are not stored in rows")
			}
			if kept := number() == before; kept != (lose == "") {
				t.Errorf("the document keeps the number of its rows: %t", kept)
			}
			var words []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(w.word || ':' || w.places order by w.word)
				from document_words w join document_search d on d.words_no = w.no where d.artifact_id = $1::uuid`, document).Scan(&words); err != nil {
				t.Fatal(err)
			}
			if want := []string{"aft:4", "lie:3", "sextant:2"}; !slices.Equal(words, want) {
				t.Errorf("the document has the rows %q, want %q", words, want)
			}
		})
	}
}

// TestASearchReadsTheRowsAsItsStatementFindsTheDocument: a statement finds a document whose rows are those of an older
// version, and a step stores the newest ones before the statement reads the rows. The function of the rows takes the
// snapshot of its statement, so one of the two ways answers the document. The control makes the function volatile: it
// then reads what the step committed, and both ways answer.
func TestASearchReadsTheRowsAsItsStatementFindsTheDocument(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	waysToTheDocument := func(issue string) []string {
		t.Helper()
		document := seedPrimaryDocument(t, database, issue, "The marlinspike lies aft.")
		if !storeDocumentWords(t, database, document, 1) {
			t.Fatal("the words of version 1 are not stored in rows")
		}
		insertDocumentVersion(t, database, document, 2, "The marlinspike lies forward.")
		release := holdWordsGate(t, database)
		type answer struct {
			ways []string
			err  error
		}
		answered := make(chan answer, 1)
		go func() {
			var a answer
			a.err = database.Pool.QueryRow(ctx, `
				select coalesce(array_agg(found.way order by found.way), '{}')
				  from (select pg_advisory_xact_lock($1)::text as held offset 0) gate
				 cross join lateral (
				       select 'rows' as way from dispatch_document_words(case when gate.held is not null then '{marlinspik}'::text[] end) w where w.artifact_id = $2::uuid
				        union all
				       select 'stored words' from document_search d
				        where gate.held is not null and d.artifact_id = $2::uuid and d.words_version is distinct from d.number) found`,
				heldWordsLock, document).Scan(&a.ways)
			answered <- a
		}()
		untilWaitingForLock(t, database, "the search to have begun", heldWordsLock, 0)
		if !storeDocumentWords(t, database, document, 2) {
			t.Fatal("the words of version 2 are not stored in rows")
		}
		release()
		a := testwait.Receive(t, "the search", answered)
		if a.err != nil {
			t.Fatal(a.err)
		}
		return a.ways
	}
	if ways := waysToTheDocument("DEM-1"); !slices.Equal(ways, []string{"stored words"}) {
		t.Errorf("a search beside a step finds the document by %q, want its stored words alone", ways)
	}
	execFixture(t, ctx, database, "the control", `alter function public.dispatch_document_words(text[]) volatile`)
	if ways := waysToTheDocument("DEM-2"); !slices.Equal(ways, []string{"rows", "stored words"}) {
		t.Errorf("with a volatile function a search beside a step finds the document by %q, want it found twice, or this test shows nothing", ways)
	}
}

func TestTheDocumentsWithoutRowsAreReadByKind(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	saved := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	storeDocumentWords(t, database, saved, 1)
	insertDocumentVersion(t, database, saved, 2, "The marlinspike lies forward.")
	current := seedPrimaryDocument(t, database, "DEM-2", "The sextant lies aft.")
	storeDocumentWords(t, database, current, 1)
	first := seedPrimaryDocument(t, database, "DEM-3", "The belaying pin lies aft.")
	wordless := seedPrimaryDocument(t, database, "DEM-4", "The anchor lies aft.")
	takeVersionWordsOut(t, database, wordless)
	lost := seedPrimaryDocument(t, database, "DEM-5", "The orlop lies below.")
	asReplica(t, database, `delete from artifact_versions where artifact_id = $1::uuid`, lost)
	for _, read := range []struct {
		name   string
		first  bool
		beside []string
		want   []DocumentWithoutWordRows
	}{
		{"saved since", false, nil, []DocumentWithoutWordRows{{saved, 2, false}}},
		{"never stored", true, nil, []DocumentWithoutWordRows{{first, 1, true}}},
		{"never stored, beside it", true, []string{first}, nil},
	} {
		got, err := database.DocumentsWithoutWordRows(t.Context(), read.first, read.beside...)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("%s: %v, want %v", read.name, got, read.want)
		}
	}
}

func TestADocumentWithoutRowsIsFoundByTheKeyOfItsVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	asReplica(t, database, `
		with made as (
		  insert into document_search (artifact_id, number, created_at, search)
		  select gen_random_uuid(), 1, now(), 'marlinspik:1' from generate_series(1, 5000) returning artifact_id)
		insert into artifact_versions (artifact_id, number, markdown, authors, search) select artifact_id, 1, 'The marlinspike.', '[]', 'marlinspik:1' from made`)
	execFixture(t, ctx, database, "count the rows", `analyze document_search, artifact_versions`)
	for _, first := range []bool{true, false} {
		rows, err := database.Pool.Query(ctx, `explain (costs off) `+strings.NewReplacer("$1", strconv.FormatBool(first), "$2", "'{}'", "$3", strconv.Itoa(DocumentsWithoutWordRowsLimit)).Replace(documentsWithoutWordRowsQuery))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if text := strings.Join(plan, "\n"); !strings.Contains(text, "SubPlan") || strings.Contains(text, "Seq Scan on artifact_versions") || strings.Contains(text, "Join") {
			t.Errorf("the read of the documents without rows, first %t, does not look each version up by its key:\n%s", first, text)
		}
	}
}

func TestOneFirstFillGoesOnAtATime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	document := DocumentWithoutWordRows{ArtifactID: seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft."), Number: 1, First: true}
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback(context.WithoutCancel(ctx)) }()
	if held, err := duty.TryTransactionLease(ctx, other, DocumentWordsFillLease); err != nil || !held {
		t.Fatalf("take the lease of the fill: %t, %v", held, err)
	}
	if stored, err := database.StoreDocumentWords(ctx, document); err != nil || stored {
		t.Errorf("beside another fill, the words of a document without rows are stored: %t, %v", stored, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := database.StoreDocumentWords(ctx, document); err != nil || !stored {
		t.Errorf("once the other fill stopped, the words are stored: %t, %v", stored, err)
	}
}

func TestTheOldRowsAreFoundByTheirIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "The marlinspike lies aft.")
	storeDocumentWords(t, database, document, 1)
	insertDocumentVersion(t, database, document, 2, "The sextant lies aft.")
	execFixture(t, ctx, database, "other documents' rows", `insert into document_words (word, no, places)
		select 'word' || w, -n, '1' from generate_series(1, 200) w cross join generate_series(1, 200) n`)
	execFixture(t, ctx, database, "count the rows", `analyze document_words`)
	rows, err := database.Pool.Query(ctx, `explain (costs off) `+strings.NewReplacer("$1", "'"+document+"'", "$2", "2", "$3", "1").Replace(deleteDocumentWordsQuery))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.Join(plan, "\n"); !strings.Contains(text, "document_words_word") || strings.Contains(text, "Seq Scan on document_words") {
		t.Errorf("the delete of the old rows does not find them by document_words_word:\n%s", text)
	}
}
