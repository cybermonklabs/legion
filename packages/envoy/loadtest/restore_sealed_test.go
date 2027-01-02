package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	sealedTestJobs  = 3
	sealedTestNotes = "TABLE DATA public sealed_notes"
	sealedTestFacts = `
		select format('sequence %s.%s', schemaname, sequencename), coalesce(last_value::text, 'unused') from pg_sequences
		union all select format('index %s.%s', schemaname, indexname), indexdef from pg_indexes where schemaname <> 'pg_catalog'
		union all select format('constraint %s.%s', conrelid::regclass, conname), format('%s %s', pg_get_constraintdef(oid), convalidated) from pg_constraint where conrelid <> 0
		union all select format('trigger %s.%s', tgrelid::regclass, tgname), format('%s %s', pg_get_triggerdef(oid), tgenabled) from pg_trigger where not tgisinternal`
)

func restoreSealedTest(t *testing.T, sealed *sealedOptions, log io.Writer) (string, error) {
	t.Helper()
	target := restoreTestTarget(t)
	_, err := sealed.restore(t.Context(), target, restoreOptions{DumpPrefix: sealedTestPrefix, Start: time.Now().UTC(), Jobs: sealedTestJobs, OutputDir: t.TempDir()}, newLogger("restore-test", log))
	return target, err
}

func sealedTestSource(t *testing.T, dsn string) (copySource, bool) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	source, recorded, err := readRestoreSource(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	return source, recorded
}

func readSealedTestFacts(t *testing.T, dsn string) map[string]string {
	t.Helper()
	facts := map[string]string{}
	for table, digest := range restoreTestTableDigests(t, dsn, false) {
		facts["table "+table] = digest
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	rows, err := conn.Query(t.Context(), sealedTestFacts)
	if err != nil {
		t.Fatal(err)
	}
	var name, fact string
	if _, err := pgx.ForEachRow(rows, []any{&name, &fact}, func() error {
		facts[name] = fact
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return facts
}

// TestASealedDumpRestoresTheSameDatabaseAsItsDirectory restores one dump of a Dispatch database from
// its directory and from its sealed objects, each of whose ranges breaks once, and compares the two
// databases: each table's row count and the checksum of its whole rows, and each sequence, index,
// constraint and trigger. The sealed restore brings the largest table's rows over more than one session,
// and a small table's over one. Each keeps the source's projects, a private one too, in the form that
// -public-projects takes, and neither a later shift of their times nor a second write changes them.
func TestASealedDumpRestoresTheSameDatabaseAsItsDirectory(t *testing.T) {
	t.Parallel()
	source := storetest.Open(t)
	seedRestoreTestSource(t, source)
	for _, statement := range append(sealedTestTables(),
		`insert into projects (key, name, default_assignee, visibility) values ('RZ', 'Closed', 'alice', 'private'), ('R9', 'Open', 'alice', 'public')`,
		`update projects set created_at = timestamptz '2026-01-02 03:04:05.0001+00' + ascii(right(key, 1)) * interval '1 day'`,
	) {
		if _, err := source.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	snapshot := restoreRecentSnapshot()
	dump := dumpRestoreTestSource(t, source, snapshot)
	args := []string{"--compress=zstd:1"}
	for _, column := range restoreMaskedColumns {
		table, _, _ := strings.Cut(column, ".")
		args = append(args, "--exclude-table=public."+table)
	}
	replaceSealedTestPart(t, dump.dir, sealedTestArchive, pipeSealedTestDump(t, dump.srcDSN, args...))

	plain := restoreTestTarget(t)
	if _, err := restoreDump(t.Context(), plain, restoreOptions{Dir: dump.dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: sealedTestJobs, OutputDir: t.TempDir()}, newLogger("restore-test", io.Discard)); err != nil {
		t.Fatalf("restore the directory: %v", err)
	}
	g := newFakeGoogle(t)
	sealed := g.seal(t, dump.dir)
	g.failures, g.firstTokenUses = 1, 40
	broken := map[string]bool{}
	g.cut = func(name string, from, last int) int {
		if at := name + " " + strconv.Itoa(last); !broken[at] {
			broken[at] = true
			return (last - from + 1) / 2
		}
		return last - from + 1
	}
	target, err := restoreSealedTest(t, sealed, io.Discard)
	if err != nil {
		t.Fatalf("restore the sealed objects: %v", err)
	}

	want, got := readSealedTestFacts(t, plain), readSealedTestFacts(t, target)
	for _, name := range sortedKeys(want) {
		if got[name] != want[name] {
			t.Errorf("%s: the sealed dump gives %q, its directory %q", name, got[name], want[name])
		}
	}
	for _, name := range sortedKeys(got) {
		if _, held := want[name]; !held {
			t.Errorf("%s: the sealed dump gives it, its directory does not", name)
		}
	}
	for name, start := range map[string]string{
		"table sealed_notes": "4000 rows", "table sealed_nothing": "0 rows", "table sealed_small_5": "6 rows",
		"sequence public.sealed_notes_id_seq": "4000", "index public.sealed_notes_of_an_author": "CREATE INDEX",
		"constraint sealed_notes.sealed_notes_author_fkey": "FOREIGN KEY", "trigger sealed_notes.sealed_note_stamped": "CREATE TRIGGER",
	} {
		if !strings.HasPrefix(got[name], start) {
			t.Errorf("%s is %q, want it to start with %q", name, got[name], start)
		}
	}
	conn, err := pgx.Connect(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	var large, small int
	if err := conn.QueryRow(t.Context(), `select (select count(distinct xmin::text) from sealed_notes), (select count(distinct xmin::text) from sealed_small_5)`).Scan(&large, &small); err != nil {
		t.Fatal(err)
	}
	if large < 2 || small != 1 {
		t.Errorf("the rows of sealed_notes came over %d sessions and those of sealed_small_5 over %d, want more than one and one", large, small)
	}
	record, recorded := sealedTestSource(t, target)
	if !recorded || record.Kind != copySourceDump || record.DumpPrefix != sealedTestPrefix || record.ManifestSHA256 != sealed.ManifestSHA256 {
		t.Errorf("the source record is %+v (recorded %t), want the dump of %s", record, recorded, sealedTestPrefix)
	}
	if _, tokens := g.counted(""); tokens != 2 {
		t.Errorf("the restore asked for %d tokens, want 2: the first is refused after some reads", tokens)
	}

	projects := restoreTestProjectsOf(t, source.Pool, snapshot)
	if !slices.Equal(projects.Keys, []string{"R9", "RST", "RZ"}) {
		t.Fatalf("premise: the source holds the projects %v", projects.Keys)
	}
	for _, form := range []struct{ name, dsn string }{{"its directory", plain}, {"the sealed objects", target}} {
		t.Run("the projects of "+form.name, func(t *testing.T) {
			conn, err := pgx.Connect(t.Context(), form.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(t.Context()) }()
			kept, raw := keptRestoreTestProjects(t, conn)
			if !reflect.DeepEqual(kept, projects) {
				t.Errorf("the restore kept %+v, want the source's %+v", kept, projects)
			}
			if _, err := readPublicProjects(credentialFileAt(t, "projects", raw), time.Now()); err != nil {
				t.Errorf("-public-projects takes what the restore kept with %v", err)
			}
			if _, err := conn.Exec(t.Context(), `update projects set created_at = created_at + interval '1 hour'`); err != nil {
				t.Fatal(err)
			}
			requireRestoreProjectsWrittenOnce(t, conn, projects, snapshot)
		})
	}
}

// TestALargeTableOfADirectorysArchiveIsLoadedOverSeveralSessions restores with 8 jobs a directory whose archive
// pg_dump wrote to a file, as loadgen dump does, and compares it with its restore by one job, which splits no table.
// The places that the archive's contents name are those at which a reading of the whole archive finds the blocks.
func TestALargeTableOfADirectorysArchiveIsLoadedOverSeveralSessions(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), sealedTestArchive)
	pipeSealedTestDump(t, makeSealedTestSource(t), "--compress=zstd:1", "--file="+file)
	archive, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	index, err := readArchive(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if places, err := readArchivePlaces(file); err != nil || !slices.Equal(places, index.blocks) {
		t.Errorf("the archive's contents name the blocks %v (%v), and its bytes hold %v", places, err, index.blocks)
	}
	dir := writeSealedTestDumpOf(t, archive)
	restore := func(jobs int) (string, string) {
		t.Helper()
		target := restoreTestTarget(t)
		var log bytes.Buffer
		if _, err := restoreDump(t.Context(), target, restoreOptions{Dir: dir, DumpPrefix: "dumps/test/", Start: time.Now().UTC(), Jobs: jobs, OutputDir: t.TempDir()}, newLogger("restore-test", &log)); err != nil {
			t.Fatalf("restore with %d jobs: %v; it logged:\n%s", jobs, err, log.String())
		}
		return target, log.String()
	}
	one, oneLog := restore(1)
	eight, eightLog := restore(8)
	if line := sealedTestNotes + ": 4000 rows over 6 sessions"; strings.Count(eightLog, " sessions in ") != 1 || !strings.Contains(eightLog, line) {
		t.Errorf("with 8 jobs the log lacks %q, or names another table too:\n%s", line, eightLog)
	}
	if strings.Contains(oneLog, " sessions in ") {
		t.Errorf("one job loaded a table over several sessions:\n%s", oneLog)
	}
	want, got := readSealedTestFacts(t, one), readSealedTestFacts(t, eight)
	if !reflect.DeepEqual(got, want) || !strings.HasPrefix(got["table sealed_notes"], "4000 rows") {
		t.Errorf("with 8 jobs the database holds %v, with one %v", got, want)
	}
}

// TestASplitTableIsTakenWholeOrTheRestoreEnds gives copySplit the text that pg_restore writes for one table. A text
// that ends early, a pg_restore that fails after its last row and a row that the server refuses leave no row
// behind, and a row that the server leaves out is counted.
func TestASplitTableIsTakenWholeOrTheRestoreEnds(t *testing.T) {
	t.Parallel()
	conn, err := pgx.Connect(t.Context(), restoreTestTarget(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	for _, statement := range []string{
		`create table split_rows (id integer, title text)`,
		`create function split_leaves_out() returns trigger language plpgsql as 'begin if new.id = 7 then return null; end if; return new; end'`,
		`create trigger split_left_out before insert on split_rows for each row execute function split_leaves_out()`,
	} {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		settings = "--\n-- PostgreSQL database dump\n--\n\n\\restrict token\n\nSET row_security = off;\nSELECT pg_catalog.set_config('search_path', '', false);\n\n"
		start    = settings + "COPY public.split_rows (id, title) FROM stdin;\n"
		end      = "\\.\n\n\n\\unrestrict token\n\n"
	)
	for _, tc := range []struct {
		name, text string
		fails      error
		want       string
		kept       int
	}{
		{"a whole text", start + "1\tone\n2\t\\N\n3\ttwo\\nlines\n" + end, nil, "", 3},
		{"no COPY", settings, nil, "pg_restore's text ends before its rows", 0},
		{"no end mark", start + "1\tone\n2\ttwo\n", nil, "pg_restore's text ends within its rows", 0},
		{"pg_restore fails after its last row", start + "1\tone\n" + end, errors.New("exit status 1"), "exit status 1", 0},
		{"a row that the server refuses", start + "1\tone\n" + sealedTestRow + "\ttwo\n" + end, nil, "database error (SQLSTATE 22P02) at COPY split_rows, line 2, column id", 0},
		{"a row that the server leaves out", start + "1\tone\n7\tseven\n" + end, nil, "pg_restore gave 2 rows, and the target took 1", 1},
	} {
		text := io.Reader(strings.NewReader(tc.text))
		if tc.fails != nil {
			text = io.MultiReader(text, iotest.ErrReader(tc.fails))
		}
		given, err := copySplit(t.Context(), conn.Config(), text)
		if (err == nil) != (tc.want == "") || !strings.Contains(fmt.Sprint(err), tc.want) || strings.Contains(fmt.Sprint(err), sealedTestRow) {
			t.Errorf("%s gives %v, want %q and no text of a row", tc.name, err, tc.want)
		}
		var kept int
		if err := conn.QueryRow(t.Context(), `with gone as (delete from split_rows returning 1) select count(*) from gone`).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		if kept != tc.kept || err == nil && given != int64(tc.kept) {
			t.Errorf("%s leaves %d rows and counts %d, want %d", tc.name, kept, given, tc.kept)
		}
	}
}

func sealedTestBlock(t *testing.T, archive []byte) archiveBlock {
	t.Helper()
	index, err := readArchive(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(index.blocks, func(b archiveBlock) bool { return b.name == sealedTestNotes })
	if at < 0 {
		t.Fatalf("the archive holds no block of %s", sealedTestNotes)
	}
	return index.blocks[at]
}

// TestASealedTableCutShortEndsTheRestoreAndIsNamed cuts the block of one table in the archive, whose
// manifest lists the cut archive's own checksum, and in the transfer that loads it. The restore
// fails each time, names the table and records no source; a cut in the archive loads nothing.
func TestASealedTableCutShortEndsTheRestoreAndIsNamed(t *testing.T) {
	t.Parallel()
	dir := writeSealedTestDump(t)
	whole, err := os.ReadFile(filepath.Join(dir, sealedTestArchive))
	if err != nil {
		t.Fatal(err)
	}
	block := sealedTestBlock(t, whole)
	const kindAndID, terminator = 6, 5
	chunks := bufio.NewReader(bytes.NewReader(whole[block.start+kindAndID : block.end]))
	rows, err := io.ReadAll(&archiveChunks{r: &archiveReader{in: chunks, src: chunks}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		archive []byte
	}{
		{"its end is missing", slices.Concat(whole[:block.end-terminator], whole[block.end:])},
		{"the archive ends in it", whole[:(block.start+block.end)/2]},
		{"its rows are cut, its chunks are whole", slices.Concat(whole[:block.start], archiveTestBlock(archiveRows, block.id, rows[:len(rows)/2]), whole[block.end:])},
	} {
		replaceSealedTestPart(t, dir, sealedTestArchive, tc.archive)
		g := newFakeGoogle(t)
		sealed := g.seal(t, dir)
		target, err := restoreSealedTest(t, sealed, io.Discard)
		if want := "the block of " + sealedTestNotes + " is not whole"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: the restore gives %v, want %q", tc.name, err, want)
		}
		if n := restoreTestPublicTables(t, target); n != 0 {
			t.Errorf("%s: the refused restore made %d tables", tc.name, n)
		}
	}

	replaceSealedTestPart(t, dir, sealedTestArchive, whole)
	g := newFakeGoogle(t)
	sealed := g.seal(t, dir)
	g.cut = func(name string, from, last int) int {
		checked := g.objects[name].served >= len(g.objects[name].data)
		if name == sealedTestPrefix+sealedTestArchive && checked && int64(from) > block.start && int64(from) < block.end {
			return 0
		}
		return last - from + 1
	}
	target, err := restoreSealedTest(t, sealed, io.Discard)
	if err == nil || !strings.Contains(err.Error(), sealedTestNotes+": ") || !strings.Contains(err.Error(), "the transfer broke at byte") {
		t.Errorf("a transfer that breaks for good gives %v, want %s and the byte", err, sealedTestNotes)
	}
	if _, recorded := sealedTestSource(t, target); recorded {
		t.Error("a restore without the rows of one table recorded its source")
	}
}

// TestASealedDumpThatIsNotTheManifestsLoadsNothing changes one thing in the bucket, in the key or in
// the manifest's checksum. The restore says which and makes no table. The unchanged dump loads.
func TestASealedDumpThatIsNotTheManifestsLoadsNothing(t *testing.T) {
	t.Parallel()
	dir := writeSealedTestDump(t)
	const part = sealedTestPrefix + "loose.copy"
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *fakeGoogle, *sealedOptions)
		want   string
	}{
		{"nothing", func(*testing.T, *fakeGoogle, *sealedOptions) {}, ""},
		{"a byte of a .copy part", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) { g.objects[part].data[0] ^= 1 }, "part loose.copy: its SHA-256 is"},
		{"a byte of a table's rows", func(t *testing.T, g *fakeGoogle, _ *sealedOptions) {
			archive := g.objects[sealedTestPrefix+sealedTestArchive].data
			archive[sealedTestBlock(t, archive).start+40] ^= 1
		}, "part " + sealedTestArchive + ": its SHA-256 is"},
		{"a shorter part", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) {
			g.objects[part].data = g.objects[part].data[1:]
		}, "part loose.copy holds"},
		{"a missing part", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) { delete(g.objects, part) }, "part loose.copy: the dump's prefix holds no such object"},
		{"a missing manifest", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) {
			delete(g.objects, sealedTestPrefix+restoreManifestFile)
		}, "this is an unfinished dump"},
		{"an extra object", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) {
			g.objects[sealedTestPrefix+"extra.sql"] = &fakeSealedObject{data: []byte("select 1;\n"), key: g.key, generation: 1}
		}, `holds "extra.sql", which the manifest does not list`},
		{"another key", func(t *testing.T, g *fakeGoogle, _ *sealedOptions) { g.key = newSealedTestKey(t) }, "it is sealed with another key than the one given"},
		{"a part that needs no key", func(_ *testing.T, g *fakeGoogle, _ *sealedOptions) { g.objects[part].key = nil }, "loose.copy: the answer is 400 Bad Request: the bucket lists no customer's key for it"},
		{"another manifest", func(_ *testing.T, _ *fakeGoogle, sealed *sealedOptions) {
			sealed.ManifestSHA256 = strings.Repeat("0", 64)
		}, "so another dump stands there"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newFakeGoogle(t)
			sealed := g.seal(t, dir)
			tc.change(t, g, sealed)
			target, err := restoreSealedTest(t, sealed, io.Discard)
			if tc.want == "" {
				if _, recorded := sealedTestSource(t, target); err != nil || !recorded {
					t.Fatalf("the unchanged dump gives %v (source recorded %t)", err, recorded)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the restore gives %v, want %q", err, tc.want)
			}
			if n := restoreTestPublicTables(t, target); n != 0 {
				t.Errorf("the refused restore made %d tables", n)
			}
		})
	}
}

// TestASealedObjectReplacedAfterItsCheckEndsTheRestore gives the archive another generation once the
// restore has read it whole, so the first read that loads it is refused.
func TestASealedObjectReplacedAfterItsCheckEndsTheRestore(t *testing.T) {
	t.Parallel()
	g := newFakeGoogle(t)
	sealed := g.seal(t, writeSealedTestDump(t))
	g.exchange(sealedTestPrefix + sealedTestArchive)
	target, err := restoreSealedTest(t, sealed, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "so it is not the object that the restore checked") {
		t.Errorf("the restore gives %v, want the changed generation", err)
	}
	if _, recorded := sealedTestSource(t, target); recorded {
		t.Error("a restore of a replaced object recorded its source")
	}
}

// TestASealedPartThatTheTargetRefusesIsNamedWithoutItsRow: a script and rows that arrive as a stream
// fail with the same words as from a file, and the log and the error hold no text of a row.
func TestASealedPartThatTheTargetRefusesIsNamedWithoutItsRow(t *testing.T) {
	t.Parallel()
	dir := writeSealedTestDump(t)
	for _, tc := range []struct {
		part, body, log, err string
	}{
		{"loose.copy", sealedTestRow + "\tone\n", "", "load step 3 (loose.copy): database error (SQLSTATE 22P02) at COPY loose, line 1, column id"},
		{"loose.sql", "select 1;\nselect '" + sealedTestRow + "'::integer;\n", "at line 2 of the script (SQLSTATE 22P02)", "load step 1 (loose.sql)"},
	} {
		replaceSealedTestPart(t, dir, tc.part, []byte(tc.body))
		g := newFakeGoogle(t)
		sealed := g.seal(t, dir)
		var log bytes.Buffer
		_, err := restoreSealedTest(t, sealed, &log)
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Fatalf("%s: the restore gives %v, want %q", tc.part, err, tc.err)
		}
		if !strings.Contains(log.String(), tc.log) {
			t.Errorf("%s: the log lacks %q:\n%s", tc.part, tc.log, log.String())
		}
		if strings.Contains(log.String()+err.Error(), sealedTestRow) {
			t.Errorf("%s: the log or the error holds the row:\n%s\n%v", tc.part, log.String(), err)
		}
	}
}

// TestASealedDumpsRestoreRecordsTheAcceptedProjects restores a sealed dump that holds the project RST
// by the command's own arguments, with RST listed. As for a dump's directory, the source's record says
// how many projects are listed and why.
//
//nolint:paralleltest // it replaces the package variable sealedGoogle.
func TestASealedDumpsRestoreRecordsTheAcceptedProjects(t *testing.T) {
	const reason = "a test keeps it"
	g := newFakeGoogle(t)
	sealed := g.seal(t, writeRestoreTestDump(t, restoreRecentSnapshot()).dir)
	was := sealedGoogle
	sealedGoogle = g.services()
	t.Cleanup(func() { sealedGoogle = was })
	target := restoreTestTarget(t)
	if err := runRestore([]string{
		"-dump-bucket", sealedTestBucket, "-dump-prefix", sealedTestPrefix, "-dump-key-secret", sealedTestSecret,
		"-dump-manifest-sha256", sealed.ManifestSHA256, "-dsn-file", credentialFileAt(t, "dsn", target),
		"-accept-private-projects", credentialFileAt(t, "accepted", "RST\n"), "-accept-private-reason", reason,
	}); err != nil {
		t.Fatalf("the restore of a sealed dump with its own project listed ended with %v", err)
	}
	source, recorded := sealedTestSource(t, target)
	if !recorded || source.DumpPrefix != sealedTestPrefix {
		t.Errorf("the source's record is %+v (recorded %t), want the dump of %s", source, recorded, sealedTestPrefix)
	}
	if got := source.AcceptedPrivateProjects; got == nil || got.Listed != 1 || got.NotPublic != nil || got.Reason != reason {
		t.Errorf("the source's record holds %+v of the listed projects, want 1 listed, the reason, and no count of those not public", got)
	}
}

func sealedTestLeaks(t *testing.T, planted map[string]string, dirs ...string) []string {
	t.Helper()
	var leaks []string
	for _, dir := range dirs {
		if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, name := range sortedKeys(planted) {
				if strings.Contains(path+"\n"+string(raw), planted[name]) {
					leaks = append(leaks, name+" in "+path)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return leaks
}

// TestASealedRestoreShowsNeitherItsKeyNorARow puts a script before pg_restore and psql that records
// the arguments and the environment of each and copies the temporary directory. Then it searches
// these, what the restore printed and the files beside -dsn-file, for a restore that succeeds and for
// one that a server refuses with an answer that quotes the request. The search is seen to find each
// planted text in an argument and in a temporary file.
//
//nolint:paralleltest // it replaces the package variable sealedGoogle, os.Stderr and the environment.
func TestASealedRestoreShowsNeitherItsKeyNorARow(t *testing.T) {
	dir := writeSealedTestDump(t)
	g := newFakeGoogle(t)
	sealed := g.seal(t, dir)
	was := sealedGoogle
	sealedGoogle = g.services()
	t.Cleanup(func() { sealedGoogle = was })
	digest := base64OfSum(g.key)
	sum, err := base64.StdEncoding.DecodeString(digest)
	if err != nil {
		t.Fatal(err)
	}
	planted := map[string]string{
		"the key": string(g.key), "the key in base64": base64.StdEncoding.EncodeToString(g.key), "the key in hex": hex.EncodeToString(g.key),
		"the key's hash": string(sum), "the key's hash in base64": digest, "the key's hash in hex": hex.EncodeToString(sum),
		"a token": sealedTestToken, "a row": sealedTestRow,
	}
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, g.key, 0o600); err != nil {
		t.Fatal(err)
	}
	programs, seen, temporary := t.TempDir(), t.TempDir(), t.TempDir()
	for _, program := range []string{"pg_restore", "psql"} {
		binary, err := exec.LookPath(program)
		if err != nil {
			t.Fatal(err)
		}
		script := fmt.Sprintf("#!/bin/sh\nrecord=$(mktemp -d '%s/%s-XXXXXX')\n{ printf '%%s\\n' \"$@\"; env; } >\"$record/arguments\"\ncp -R \"$TMPDIR\" \"$record/temporary\"\nexec '%s' \"$@\"\n", seen, program, binary)
		if err := os.WriteFile(filepath.Join(programs, program), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", programs+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", temporary)

	args := []string{"-dump-bucket", sealedTestBucket, "-dump-prefix", sealedTestPrefix, "-dump-manifest-sha256", sealed.ManifestSHA256}
	for _, tc := range []struct {
		name, exchanged, want string
		key                   []string
	}{
		{"a restore that succeeds", "", "", []string{"-dump-key-secret", sealedTestSecret}},
		{"a restore that the server refuses", sealedTestPrefix + sealedTestArchive, "412 Precondition Failed", []string{"-dump-key-file", keyFile}},
	} {
		g.exchange(tc.exchanged)
		printed, err, work := runRestoreOutputWith(t, slices.Concat(args, tc.key)...)
		if (err == nil) != (tc.want == "") || !strings.Contains(fmt.Sprint(err), tc.want) {
			t.Fatalf("%s gives %v, want %q", tc.name, err, tc.want)
		}
		if err := os.WriteFile(filepath.Join(work, "printed"), []byte(printed+fmt.Sprint(err)), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, leak := range sealedTestLeaks(t, planted, work, seen, temporary) {
			t.Errorf("%s shows %s", tc.name, leak)
		}
		if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
			t.Errorf("%s leaves %v in the temporary directory (%v)", tc.name, left, err)
		}
	}
	for _, program := range []string{"pg_restore", "psql"} {
		records, err := filepath.Glob(filepath.Join(seen, program+"-*", "arguments"))
		if err != nil || len(records) < 2 {
			t.Fatalf("%d runs of %s were recorded (%v), want at least 2", len(records), program, err)
		}
	}

	for _, name := range sortedKeys(planted) {
		if strings.ContainsRune(planted[name], 0) {
			continue
		}
		if err := os.RemoveAll(seen); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(seen, 0o700); err != nil {
			t.Fatal(err)
		}
		left := filepath.Join(temporary, "left")
		if err := os.WriteFile(left, []byte("before "+planted[name]+" after"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "pg_restore", "--version", planted[name]).CombinedOutput(); err != nil {
			t.Fatalf("pg_restore --version: %v: %s", err, out)
		}
		if err := os.Remove(left); err != nil {
			t.Fatal(err)
		}
		found := strings.Join(sealedTestLeaks(t, map[string]string{name: planted[name]}, seen, temporary), "\n")
		if !strings.Contains(found, "/arguments") || !strings.Contains(found, "/temporary/left") {
			t.Errorf("the search for %s finds %q, want it in the arguments and in the temporary directory", name, found)
		}
	}
}
