package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyHoldsTheTextOfUploadedFiles copies, at multiple 2, a text file of a public project, one of
// a private project, one that only its author may read and one of an agent session that works in the
// private project. The server writes no row of file_text for the last. The test plants one, so that the
// rule alone hides its text, and the join on projects alone keeps the file out of search_items, as in the
// server's own source.
func TestTheCopyHoldsTheTextOfUploadedFiles(t *testing.T) {
	t.Parallel()
	if copyReservedKindsHere(t) {
		return
	}
	database := storetest.Open(t)
	ctx := t.Context()
	const (
		publicText  = "The gorsebeck weir stands beside OPEN-1.\n"
		privateText = "The dunsterhithe weir leaks at noon.\n"
		authorText  = "The elvermarsh weir is sold already.\n"
		sessionText = "The farrowgill weir is older still.\n"
	)
	writeSmallCopySource(t, database, "OPEN", 2)
	writeSmallCopySource(t, database, "SHUT", 1)
	var authors, sessions string
	t.Run("upload the files", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		uploadTextFile(t, handler, "/api/v1/issues/OPEN-1/artifacts", "weir.sql", publicText)
		uploadTextFile(t, handler, "/api/v1/issues/SHUT-1/artifacts", "weir.sql", privateText)
		authors = uploadTextFile(t, handler, "/api/v1/issues/OPEN-2/artifacts", "weir.sql", authorText)
		sessions = uploadTextFile(t, handler, "/api/v1/agents/ses-tidewrack/artifacts", "weir.sql", sessionText)
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `insert into session_projects (session_id, project_key) values ('ses-tidewrack', 'SHUT') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		sql  string
		args []any
	}{
		{`update projects set visibility = 'private' where key = 'SHUT'`, nil},
		{`update graph_nodes set visibility = 'author' where kind = 'artifact' and id = (select ref_key from artifacts where id = $1::uuid)`, []any{authors}},
		{`insert into file_text (artifact_id, number, state, text) values ($1::uuid, 1, 'text', $2)`, []any{sessions, sessionText}},
	} {
		if tag, err := database.Pool.Exec(ctx, change.sql, change.args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v", change.sql, tag.RowsAffected(), err)
		}
	}
	copyReservedKinds(t, database, reservedKindsCopy{Multiple: 2, PrivateProjects: []string{}, StoredKeys: copyStoredKeysCarry})

	read := func(t *testing.T, issue string) (text, item string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select f.text, coalesce(s.text, '') from artifacts a join file_text f on f.artifact_id = a.id
			left join search_items s on s.kind = 'document' and s.id = a.id::text
			where a.issue_key = $1 and a.kind = 'file' and f.state = 'text'`, issue).Scan(&text, &item); err != nil {
			t.Fatalf("read the text file of %s: %v", issue, err)
		}
		if item == "" {
			t.Errorf("the text file of %s has no row of search_items", issue)
		}
		return text, item
	}
	replaced := func(t *testing.T, source, word string, issues ...string) {
		t.Helper()
		for _, issue := range issues {
			text, item := read(t, issue)
			if len(text) != len(source) || strings.Contains(text, word) || strings.Contains(item, word) {
				t.Errorf("the copy holds the text file of %s as %q and its search text as %q, want %d made-up bytes in place of %q", issue, text, item, len(source), source)
			}
		}
	}
	t.Run("a public file", func(t *testing.T) {
		for _, issue := range []string{"OPEN-1", replicaKey(t, "OPEN-1", 2, 1)} {
			text, item := read(t, issue)
			if want := strings.ReplaceAll(publicText, "OPEN-1", issue); text != want || !strings.Contains(item, "gorsebeck") {
				t.Errorf("the copy holds the text file of %s as %q and its search text as %q, want %q in both", issue, text, item, want)
			}
		}
	})
	t.Run("a private project's file", func(t *testing.T) {
		var key string
		if err := database.Pool.QueryRow(ctx, `select key from projects where visibility = 'private'`).Scan(&key); err != nil {
			t.Fatalf("read the key that the scrub gave SHUT: %v", err)
		}
		replaced(t, privateText, "dunsterhithe", key+"-1", replicaKey(t, key+"-1", 1, 1))
	})
	t.Run("a file that only its author may read", func(t *testing.T) {
		replaced(t, authorText, "elvermarsh", "OPEN-2", replicaKey(t, "OPEN-2", 2, 1))
	})
	t.Run("a session's file", func(t *testing.T) {
		var texts, items, told int
		if err := database.Pool.QueryRow(ctx, `select count(*), count(s.id), (select count(*) from file_text where text like '%farrowgill%')
			from artifacts a join file_text f on f.artifact_id = a.id
			left join search_items s on s.kind = 'document' and s.id = a.id::text where a.session_id is not null`).Scan(&texts, &items, &told); err != nil {
			t.Fatal(err)
		}
		if texts != 2 || items != 0 {
			t.Errorf("the copy holds %d planted texts of session files and %d rows of search_items for them, want 2 and none", texts, items)
		}
		if told != 0 {
			t.Errorf("%d rows of file_text hold the words of the private session's file, want made-up words in both", told)
		}
	})
	t.Run("no text file without its search row", func(t *testing.T) {
		if files, err := copyTextFiles(ctx, database.Pool, nil); err != nil || files.Texts != 6 || files.Unsearched != 0 {
			t.Errorf("the copy's text files: %+v, %v, want 6 and each with its row of search_items", files, err)
		}
	})
}

// TestTheCopyRecordsWhetherItWroteTheRowsOfFiles copies a text file with each value of -file-search. The
// record names the value, a copy that goes on with the other is refused, and -check-complete refuses a
// text file without a row only where the copy wrote one for each.
func TestTheCopyRecordsWhetherItWroteTheRowsOfFiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		asked, recorded, other string
		written                int64
	}{
		{"", copyFileSearchAll, copyFileSearchOff, 2},
		{copyFileSearchOff, copyFileSearchOff, copyFileSearchAll, 0},
	} {
		t.Run("recorded as "+c.recorded, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "OPEN", 1)
			t.Run("upload the file", func(t *testing.T) {
				uploadTextFile(t, newCopyTestServer(t, database), "/api/v1/issues/OPEN-1/artifacts", "weir.sql", "The gorsebeck weir stands.\n")
			})
			if before, err := readCopySearchBefore(ctx, database.Pool); err != nil || before.TextFiles != 1 || before.TextFilesUnsearched != 0 {
				t.Fatalf("before the multiply: %+v, %v, want one text file with its row written or queued", before, err)
			}
			opts := copyOptions{
				CopyID: "file-search", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
				OutDir: t.TempDir(), FileSearch: c.asked,
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
				t.Fatalf("copyDatabase: %v", err)
			}
			if rec, err := readCopyRecordFile(opts.OutDir); err != nil || rec.FileSearch != c.recorded {
				t.Errorf("copy.json: %+v, %v, want file_search %q", rec, err, c.recorded)
			}
			if files, err := copyTextFiles(ctx, database.Pool, nil); err != nil || files.Texts != 2 || files.Texts-files.Unsearched != c.written {
				t.Errorf("the copy's text files: %+v, %v, want 2 of them, %d with a row of search_items", files, err, c.written)
			}
			if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
				t.Errorf("the finished copy: %v", err)
			}
			changed := opts
			changed.FileSearch = c.other
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), changed); err == nil || !strings.Contains(err.Error(), "file_search") {
				t.Errorf("the copy went on with file search %s: %v, want a refusal that names file_search", c.other, err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from search_items where kind = 'document'
				and id = (select id::text from artifacts where kind = 'file' and issue_key = 'OPEN-1')`); err != nil {
				t.Fatal(err)
			}
			err := checkCopyComplete(ctx, database, opts.CopyID, nil)
			if refused := err != nil && strings.Contains(err.Error(), "1 of its 2 text files"); refused != (c.written > 0) || err != nil && !refused {
				t.Errorf("the copy with a row of a text file taken out: %v, want a refusal that counts it: %t", err, c.written > 0)
			}
		})
	}
}

// TestTheCopyLeavesOutATextFileThatPostgreSQLRefuses copies three text files, one of which PostgreSQL
// refuses to index as its text parser refuses a text that passes its stack, and one that waits for its
// text. The refused file shares a shard with the others. The copy ends and says which files it left out,
// and -check-complete accepts those files alone.
func TestTheCopyLeavesOutATextFileThatPostgreSQLRefuses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	writeSmallCopySource(t, database, "OPEN", 1)
	var waiting string
	t.Run("upload the files", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for name, text := range map[string]string{"weir.sql": "The gorsebeck weir stands.\n", "tarn.sql": "The skerrywade tarn is deep.\n", "ford.sql": "The hollinfirth ford is dry.\n"} {
			uploadTextFile(t, handler, "/api/v1/issues/OPEN-1/artifacts", name, text)
		}
		waiting = uploadTextFile(t, handler, "/api/v1/issues/OPEN-1/artifacts", "beck.sql", "The jarrowmere beck runs.\n")
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update file_text set state = 'pending', text = null where artifact_id = $1::uuid`, waiting); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create function refuse_a_text() returns trigger language plpgsql as $$ begin
			raise exception 'stack depth limit exceeded' using errcode = '54001'; end $$;
		create trigger refuse_a_text before insert on search_items for each row when (new.text like '%skerrywade%') execute function refuse_a_text()`,
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	opts := copyOptions{
		CopyID: "refused-file", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: t.TempDir(),
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `select artifact_id::text from file_text where text like '%skerrywade%' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	refused, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(refused) != 2 {
		t.Fatalf("the copy holds the refused text in %v, %v, want the file and its replica", refused, err)
	}
	leftOut, err := copyFilesLeftOut(ctx, database.Pool, opts.CopyID)
	if err != nil || !slices.Equal(leftOut, refused) {
		t.Errorf("the copy records %v as left out, %v, want %v", leftOut, err, refused)
	}
	var told bytes.Buffer
	if err := checkCopyComplete(ctx, database, opts.CopyID, log.New(&told, "", 0)); err != nil {
		t.Errorf("the finished copy: %v", err)
	}
	if want := "each of its 6 text files has a row of search_items, except 2 that PostgreSQL refused; the texts of 2 more files are still pending"; !strings.Contains(told.String(), want) {
		t.Errorf("-check-complete says %q, want %q", told.String(), want)
	}
	if _, err := database.Pool.Exec(ctx, `delete from search_items where kind = 'document' and id = (select min(artifact_id::text) from file_text where text like '%gorsebeck%')`); err != nil {
		t.Fatal(err)
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err == nil || !strings.Contains(err.Error(), "1 of its 6 text files") {
		t.Errorf("the copy with a row of a file that PostgreSQL accepts taken out: %v, want a refusal that counts it alone", err)
	}
}

func TestOnlyALimitOfPostgreSQLLeavesOutATextFile(t *testing.T) {
	t.Parallel()
	tx, err := storetest.Open(t).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, c := range []struct {
		code string
		want []string
	}{{"54000", []string{"b"}}, {"54001", []string{"b"}}, {"22021", nil}, {"57014", nil}} {
		var written []string
		leftOut, err := writeTextFiles(t.Context(), tx, []string{"a", "b", "c"}, func(ctx context.Context, tx pgx.Tx, ids []string) error {
			if slices.Contains(ids, "b") {
				_, err := tx.Exec(ctx, `do $$ begin raise exception using errcode = '`+c.code+`'; end $$`)
				return err
			}
			written = append(written, ids...)
			return nil
		})
		if c.want == nil {
			if err == nil || len(leftOut) != 0 {
				t.Errorf("an error %s leaves out %v and answers %v, want the error and no file", c.code, leftOut, err)
			}
			continue
		}
		if err != nil || len(leftOut) != 1 || leftOut["b"] != c.code || !slices.Equal(written, []string{"a", "c"}) {
			t.Errorf("an error %s over b leaves out %v and writes %v, %v, want b left out and a and c written", c.code, leftOut, written, err)
		}
	}
}

func TestFileSearchTakesAllOrOff(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-dsn-file", file, "-target", "cloudsql", "-instance", "copy-test-1", "-instance-prefix", "copy-test-", "-prod-address", "192.0.2.1", "-check-target"}
	for _, c := range []struct {
		given []string
		want  string
	}{{nil, copyFileSearchAll}, {[]string{"-file-search", "all"}, copyFileSearchAll}, {[]string{"-file-search", "off"}, copyFileSearchOff}} {
		if _, opts, err := parseCopyCLI(append(slices.Clone(args), c.given...)); err != nil || opts.FileSearch != c.want {
			t.Errorf("%v reads as %q, %v, want %q", c.given, opts.FileSearch, err, c.want)
		}
	}
	if _, _, err := parseCopyCLI(append(slices.Clone(args), "-file-search", "uploads")); err == nil || !strings.Contains(err.Error(), "-file-search") {
		t.Errorf("-file-search uploads: %v, want a refusal that names the flag", err)
	}
}

func TestTheMultiplyPausesTheTriggerThatQueuesFileTexts(t *testing.T) {
	t.Parallel()
	rows, err := storetest.Open(t).Pool.Query(t.Context(), `select name from (`+copyQuietTriggersSQL+`) q where table_name = 'file_text'`, copyQuietTables, []string{})
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(names, []string{"file_text_search_items_queue"}) {
		t.Errorf("the multiply pauses %v of file_text, want file_text_search_items_queue: %v", names, err)
	}
}
