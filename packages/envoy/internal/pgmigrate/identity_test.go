package pgmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
)

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestLoadReadsEachFilesIdentityAndItsReplacesLines(t *testing.T) {
	t.Parallel()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	text := "-- replaces: 0002_second.up.sql sha256:" + a + "\n" +
		"create table second (id integer);\n" +
		"-- replaces: 0002_old_name.up.sql sha256:" + b + "\n" +
		"select 'see -- replaces: 0002_in_a_literal.up.sql sha256:" + a + "';\n"
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  file("create table first (id integer)"),
		"migrations/0002_second.up.sql": file(text),
	}
	got, err := Load(set, "migrations")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got[0].Checksum != sha256Hex("create table first (id integer)") || got[0].Replaces != nil {
		t.Errorf("0001 = checksum %s, replaces %v; want the sha256 of its text and no replaces line (control)", got[0].Checksum, got[0].Replaces)
	}
	if got[1].Checksum != sha256Hex(text) {
		t.Errorf("0002's checksum = %s, want %s, the sha256 of its whole text", got[1].Checksum, sha256Hex(text))
	}
	want := []Identity{{Name: "0002_second.up.sql", Checksum: a}, {Name: "0002_old_name.up.sql", Checksum: b}}
	if !reflect.DeepEqual(got[1].Replaces, want) {
		t.Errorf("0002's replaces = %+v, want %+v: the two comment lines, not the literal's text", got[1].Replaces, want)
	}
	if id := got[1].Identity(); id.Name != "0002_second.up.sql" || id.Checksum != sha256Hex(text) {
		t.Errorf("Identity() = %+v", id)
	}
}

func TestLoadReadsAReplacesLineOfAFileWithCRLFLineEndings(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 64)
	text := "create table second (id integer);\r\n-- replaces: 0002_second.up.sql sha256:" + a + "\r\nselect 1;\r\n"
	got, err := Load(fstest.MapFS{"migrations/0002_second.up.sql": file(text)}, "migrations")
	if err != nil {
		t.Fatalf("Load refused a CRLF file: %v", err)
	}
	if want := []Identity{{Name: "0002_second.up.sql", Checksum: a}}; !reflect.DeepEqual(got[0].Replaces, want) {
		t.Errorf("replaces = %+v, want %+v", got[0].Replaces, want)
	}
	stray := strings.Replace(text, a+"\r\n", a+"x\r\n", 1)
	if _, err := Load(fstest.MapFS{"migrations/0002_second.up.sql": file(stray)}, "migrations"); err == nil || !strings.Contains(err.Error(), "is not a replaces line") {
		t.Errorf("control: Load = %v; want the line with a stray character refused", err)
	}
}

func TestLoadRefusesAReplacesLinePostgresReadsAsPartOfALiteral(t *testing.T) {
	t.Parallel()
	line := "-- replaces: 0002_second.up.sql sha256:" + strings.Repeat("0", 64)
	for name, text := range map[string]string{
		"inside a string":             "select '\n" + line + "\n';\n",
		"inside a dollar-quoted body": "create function f() returns int language sql as $$\n" + line + "\nselect 1 $$;\n",
		"inside a continued string":   "select 'a'\n" + line + "\n'b';\n",
		"indented inside a string":    "select '\n  " + line + "\n';\n",
	} {
		t.Run(name, func(t *testing.T) {
			migrations, err := Load(fstest.MapFS{"migrations/0002_second.up.sql": file(text)}, "migrations")
			if err == nil {
				t.Fatalf("Load accepted %q: %+v", text, migrations)
			}
			if !strings.Contains(err.Error(), "migration 0002_second.up.sql line 2 reads as a replaces line, but Postgres reads it as part of") {
				t.Errorf("Load = %v, want it to name the file, line 2 and the literal", err)
			}
		})
	}
	t.Run("control: the same line outside the literal", func(t *testing.T) {
		got, err := Load(fstest.MapFS{"migrations/0002_second.up.sql": file("select 'a'\n'b';\n" + line + "\n")}, "migrations")
		if err != nil {
			t.Fatalf("Load refused the line outside the literal: %v", err)
		}
		if len(got[0].Replaces) != 1 {
			t.Errorf("replaces = %+v, want the one line", got[0].Replaces)
		}
	})
}

func TestLoadRefusesAMalformedReplacesLine(t *testing.T) {
	t.Parallel()
	good := "-- replaces: 0002_second.up.sql sha256:" + strings.Repeat("0", 64)
	for name, line := range map[string]string{
		"upper-case hex":               "-- replaces: 0002_second.up.sql sha256:" + strings.Repeat("A", 64),
		"a short checksum":             "-- replaces: 0002_second.up.sql sha256:" + strings.Repeat("0", 63),
		"no sha256: prefix":            "-- replaces: 0002_second.up.sql " + strings.Repeat("0", 64),
		"no name":                      "-- replaces: sha256:" + strings.Repeat("0", 64),
		"a name with a directory":      "-- replaces: migrations/0002_second.up.sql sha256:" + strings.Repeat("0", 64),
		"a capital marker":             "-- Replaces: 0002_second.up.sql sha256:" + strings.Repeat("0", 64),
		"no space after the dashes":    "--replaces: 0002_second.up.sql sha256:" + strings.Repeat("0", 64),
		"trailing words":               good + " because",
		"after a statement":            "select 1; " + good,
		"a file of another version":    "-- replaces: 0003_third.up.sql sha256:" + strings.Repeat("0", 64),
		"a name that is not a .up.sql": "-- replaces: 0002_second.down.sql sha256:" + strings.Repeat("0", 64),
	} {
		t.Run(name, func(t *testing.T) {
			set := fstest.MapFS{"migrations/0002_second.up.sql": file("create table second (id integer);\n" + line + "\n")}
			migrations, err := Load(set, "migrations")
			if err == nil {
				t.Fatalf("Load accepted %q: %+v", line, migrations)
			}
			if !strings.Contains(err.Error(), "migration 0002_second.up.sql line 2") {
				t.Errorf("Load = %v, want it to name the file and line 2", err)
			}
		})
	}
	t.Run("control: the well-formed line", func(t *testing.T) {
		set := fstest.MapFS{"migrations/0002_second.up.sql": file("create table second (id integer);\n" + good + "\n")}
		if _, err := Load(set, "migrations"); err != nil {
			t.Fatalf("Load refused the well-formed line: %v", err)
		}
	})
}

func TestReconcileJudgesEachRecordedRowAgainstItsFile(t *testing.T) {
	t.Parallel()
	own := Identity{Name: "0002_second.up.sql", Checksum: strings.Repeat("1", 64)}
	earlier := Identity{Name: "0002_second.up.sql", Checksum: strings.Repeat("2", 64)}
	other := Identity{Name: "0002_other.up.sql", Checksum: strings.Repeat("1", 64)}
	another := strings.Repeat("4", 64)
	set := []Migration{{Version: 2, Name: own.Name, Checksum: own.Checksum, Replaces: []Identity{earlier}}}
	original := []Migration{{Version: 2, Name: earlier.Name, Checksum: earlier.Checksum}}
	for name, tc := range map[string]struct {
		set     []Migration
		row     Recorded
		fixes   []Fix
		refused []string
	}{
		"its own identity": {row: Recorded{Version: 2, Identity: own}},
		"a null name, filled with the first identity the file declares": {row: Recorded{Version: 2, Unnamed: true}, fixes: []Fix{{Version: 2, To: earlier}}},
		"an empty name that is not null":                                {row: Recorded{Version: 2, Identity: Identity{Checksum: own.Checksum}}, refused: []string{`version 2 is recorded as "" sha256 "` + own.Checksum + `"`, "need not keep its data, reset it (drop it, create it empty and let the server migrate it)", "no replaces line can name what this row records"}},
		"a name and a null checksum":                                    {row: Recorded{Version: 2, Identity: Identity{Name: own.Name}}, refused: []string{`version 2 is recorded as "0002_second.up.sql" sha256 ""`, "need not keep its data, reset it (drop it, create it empty and let the server migrate it)", "no replaces line can name what this row records"}},
		"a replaced identity":                                           {row: Recorded{Version: 2, Identity: earlier}},
		"a version with no file":                                        {row: Recorded{Version: 7, Identity: other}},
		"another name": {row: Recorded{Version: 2, Identity: other}, refused: []string{"version 2 is recorded as " + other.String(), "file of version 2 is " + own.String(), "after the replaces lines it has", "-- replaces: " + other.String(),
			"or an edited schema migration, and need not keep its data, reset it", "safe only when the edit changes no schema", "otherwise put the landed file back"}},
		"the replaced name, other text":                                 {row: Recorded{Version: 2, Identity: Identity{Name: own.Name, Checksum: strings.Repeat("3", 64)}}, refused: []string{"whose replaces lines name only " + earlier.String()}},
		"the first identity, applied from the file's own text":          {row: Recorded{Version: 2, Identity: earlier, Applied: own.Checksum}},
		"the first identity, applied from a text a replaces line names": {row: Recorded{Version: 2, Identity: earlier, Applied: earlier.Checksum}},
		"the first identity, applied from a text the file does not name": {row: Recorded{Version: 2, Identity: earlier, Applied: another},
			refused: []string{"the text applied under it has sha256 " + another + ", which neither that file nor its replaces lines name", "otherwise start again the release that last ran on it, unless a migration was applied since", "add this line to 0002_second.up.sql, after its replaces lines: -- replaces: 0002_second.up.sql sha256:" + another,
				"safe only when the edit changes no schema"}},
		"an original file, applied from a later edit's text": {set: original, row: Recorded{Version: 2, Identity: earlier, Applied: own.Checksum},
			refused: []string{"the text applied under it has sha256 " + own.Checksum, "add these two lines to 0002_second.up.sql, in this order: -- replaces: " + earlier.String() + " and -- replaces: 0002_second.up.sql sha256:" + own.Checksum}},
		"an original file, applied from its own text": {set: original, row: Recorded{Version: 2, Identity: earlier, Applied: earlier.Checksum}},
		"a null applied text, as a filled row has":    {set: original, row: Recorded{Version: 2, Identity: earlier}},
	} {
		t.Run(name, func(t *testing.T) {
			set := set
			if tc.set != nil {
				set = tc.set
			}
			fixes, err := Reconcile(set, []Recorded{tc.row})
			if len(tc.refused) == 0 {
				if err != nil || !reflect.DeepEqual(fixes, tc.fixes) {
					t.Errorf("Reconcile = %+v, %v; want %+v and no refusal", fixes, err, tc.fixes)
				}
				return
			}
			if err == nil || fixes != nil {
				t.Fatalf("Reconcile = %+v, %v; want a refusal and no fix", fixes, err)
			}
			for _, want := range tc.refused {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %q, want it to say %q", err, want)
				}
			}
			if !IsRefusal(err) {
				t.Errorf("IsRefusal(%v) = false; a refusal must be told from a failed read or write", err)
			}
			if offered := offeredLines.FindAllString(err.Error(), -1); len(offered) > 0 {
				set := fstest.MapFS{"migrations/" + own.Name: file("select 1;\n" + strings.Join(offered, "\n") + "\n")}
				if _, err := Load(set, "migrations"); err != nil {
					t.Errorf("the refusal offers %q, which Load refuses: %v", offered, err)
				}
			}
		})
	}
	fixes, err := Reconcile(set, []Recorded{{Version: 2, Unnamed: true}, {Version: 2, Identity: other}})
	if err == nil || fixes != nil {
		t.Errorf("Reconcile of a row to fill beside a refused one = %+v, %v; want the refusal and no fix", fixes, err)
	}
}

var offeredLines = regexp.MustCompile(`-- replaces: \S+\.up\.sql sha256:[0-9a-f]{64}`)

func TestReconcileRefusesAnotherEditsTextUnderTheSameFirstIdentity(t *testing.T) {
	t.Parallel()
	const original = "create table a (id int)"
	first := Identity{Name: "0002_a.up.sql", Checksum: sha256Hex(original)}
	line := "\n-- replaces: " + first.String() + "\n"
	x := "create table a (id int, x text)" + line
	y := "create table a (id bigint, y jsonb)" + line
	load := func(t *testing.T, text string) []Migration {
		t.Helper()
		set, err := Load(fstest.MapFS{"migrations/0002_a.up.sql": file(text)}, "migrations")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		return set
	}
	xSet := load(t, x)
	if xSet[0].RecordedIdentity() != load(t, y)[0].RecordedIdentity() {
		t.Fatal("the two edits record different identities; the case needs the same one")
	}
	row := Recorded{Version: 2, Identity: xSet[0].RecordedIdentity(), Applied: xSet[0].Checksum}
	for name, tc := range map[string]struct {
		text    string
		refused bool
	}{
		"branch Y's edit":              {text: y, refused: true},
		"the original file":            {text: original, refused: true},
		"control: branch X's own file": {text: x},
		"control: a later edit of X's": {text: "create table a (id int, x text, z text)" + line + "-- replaces: 0002_a.up.sql sha256:" + sha256Hex(x) + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			fixes, err := Reconcile(load(t, tc.text), []Recorded{row})
			if !tc.refused {
				if err != nil || len(fixes) != 0 {
					t.Errorf("Reconcile = %+v, %v; want the row accepted as it is", fixes, err)
				}
				return
			}
			if err == nil || !IsRefusal(err) || !strings.Contains(err.Error(), "the text applied under it has sha256 "+sha256Hex(x)) {
				t.Errorf("Reconcile = %+v, %v; want a refusal naming branch X's applied text", fixes, err)
			}
		})
	}
}

func TestCheckVersionsSaysNotOKForEachFaultAloneAndForNothingChecked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	set := []Migration{
		{Version: 1, Name: "0001_a.up.sql", Checksum: sha256Hex("a")},
		{Version: 2, Name: "0002_b.up.sql", Checksum: sha256Hex("b")},
		{Version: 3, Name: "0003_c.up.sql", Checksum: sha256Hex("c2"), Replaces: []Identity{{Name: "0003_c.up.sql", Checksum: sha256Hex("c")}}},
	}
	const table = "versions_check"
	create := "create table " + table + " (version bigint primary key, applied_at timestamptz not null default now(), " + IdentityColumns + ")"
	both := "insert into " + table + " (version, name, checksum, applied_checksum) values (1, '0001_a.up.sql', '" + sha256Hex("a") + "', '" + sha256Hex("a") + "'), (2, '0002_b.up.sql', '" + sha256Hex("b") + "', '" + sha256Hex("b") + "'), (3, '0003_c.up.sql', '" + sha256Hex("c") + "', '" + sha256Hex("c2") + "')"
	for name, tc := range map[string]struct {
		setup      []string
		ok         bool
		refusals   int
		noFile     int
		nothing    bool
		matching   int
		reportLine string
	}{
		"control: every row as this build's runner records it": {setup: []string{create, both}, ok: true, matching: 3, reportLine: "versions: ok"},
		"a refused row alone": {setup: []string{create, both, "update " + table + " set name = '0002_other.up.sql' where version = 2"},
			refusals: 1, matching: 2, reportLine: "versions: REFUSED version 2 is recorded as 0002_other.up.sql"},
		"a text the file does not name alone": {setup: []string{create, both, "update " + table + " set applied_checksum = '" + sha256Hex("other") + "' where version = 2"},
			refusals: 1, matching: 2, reportLine: "versions: REFUSED version 2 is recorded as 0002_b.up.sql sha256:" + sha256Hex("b") + ", which this build's file of version 2"},
		"a version with no file alone": {setup: []string{create, both, "insert into " + table + " (version) values (4)"},
			noFile: 1, matching: 3, reportLine: "versions: NO FILE version 4"},
		"an empty table":  {setup: []string{create}, nothing: true, reportLine: "versions: NOTHING CHECKED: " + table + " records no version"},
		"an absent table": {nothing: true, reportLine: "versions: NOTHING CHECKED: " + table + " records no version"},
	} {
		t.Run(name, func(t *testing.T) {
			conn := connect(t, ctx, testpg.URL(t))
			for _, statement := range tc.setup {
				if _, err := conn.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			check, err := CheckVersions(ctx, conn, set, table)
			if err != nil {
				t.Fatalf("CheckVersions: %v", err)
			}
			var report strings.Builder
			check.Write(&report)
			t.Logf("report:\n%s", report.String())
			if check.OK() != tc.ok || len(check.Refusals) != tc.refusals || len(check.NoFile) != tc.noFile || (check.Recorded == 0) != tc.nothing || check.Matching != tc.matching {
				t.Errorf("ok %v, refusals %d, no file %v, recorded %d, matching %d; want ok %v, refusals %d, no file %d, nothing recorded %v, matching %d",
					check.OK(), len(check.Refusals), check.NoFile, check.Recorded, check.Matching, tc.ok, tc.refusals, tc.noFile, tc.nothing, tc.matching)
			}
			if !strings.Contains(report.String(), tc.reportLine) {
				t.Errorf("report = %q, want it to say %q", report.String(), tc.reportLine)
			}
			if wantVerdict := map[bool]string{true: "versions: ok\n", false: "versions: NOT OK\n"}[tc.ok]; !strings.HasSuffix(report.String(), wantVerdict) {
				t.Errorf("report ends %q, want %q", report.String(), wantVerdict)
			}
		})
	}
	t.Run("a search_path that names no schema", func(t *testing.T) {
		url := testpg.URL(t)
		config, err := pgx.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}
		config.RuntimeParams["search_path"] = "no_such_schema_4520"
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		check, err := CheckVersions(ctx, conn, set, table)
		if err == nil || !strings.Contains(err.Error(), "current_schema() is null") {
			t.Fatalf("CheckVersions = %+v, %v; want a refusal naming the null current_schema()", check, err)
		}
	})
}

const judgedTable = "versions_judged"

func judgedSet() []Migration {
	set := make([]Migration, 5)
	for i := range set {
		version := i + 1
		set[i] = Migration{Version: version, Name: fmt.Sprintf("%04d_judged.up.sql", version), Checksum: sha256Hex(fmt.Sprintf("create table judged_%d (id int)", version))}
	}
	return set
}

func openJudgedTable(t *testing.T, ctx context.Context) (run, other *pgx.Conn, set []Migration) {
	t.Helper()
	url := testpg.URL(t)
	run, other, set = connect(t, ctx, url), connect(t, ctx, url), judgedSet()
	if _, err := run.Exec(ctx, "create table "+judgedTable+" (version bigint primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
		t.Fatalf("create %s: %v", judgedTable, err)
	}
	for _, migration := range set[:2] {
		if err := Record(ctx, run, judgedTable, migration); err != nil {
			t.Fatal(err)
		}
	}
	return run, other, set
}

func applyJudged(t *testing.T, ctx context.Context, q versionTable, set []Migration, migration Migration, judged *Judged) []Fix {
	t.Helper()
	applied, fixes, err := RecheckRecordedSince(ctx, q, judgedTable, set, migration, judged)
	if err != nil || applied {
		t.Fatalf("recheck %s before it is applied = %v, %v; want it unrecorded and no refusal", migration.Name, applied, err)
	}
	if err := Record(ctx, q, judgedTable, migration); err != nil {
		t.Fatal(err)
	}
	judged.Recorded(migration)
	return fixes
}

type wholeReads struct {
	*pgx.Conn
	reads int
}

func (w *wholeReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.HasPrefix(sql, "select version, name, checksum, applied_checksum from "+pgx.Identifier{judgedTable}.Sanitize()) {
		w.reads++
	}
	return w.Conn.Query(ctx, sql, args...)
}

// TestRecheckRecordedSinceJudgesEveryRowAgainWhenAnotherSessionChangedTheTable is the guarantee a
// run that frees its key between migrations keeps (RecheckRecorded): a version another
// session records, or a recorded row it rewrites, between two of the run's migrations is judged
// before the next one applies, also where the table holds as many rows, up to the same version, as
// the run last judged.
func TestRecheckRecordedSinceJudgesEveryRowAgainWhenAnotherSessionChangedTheTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	other := Identity{Name: "0005_other.up.sql", Checksum: strings.Repeat("0", 64)}
	for name, tc := range map[string]struct {
		change  string
		refusal string
		fixed   bool
	}{
		"control: nothing changed": {},
		"another session records a version under another file": {
			change:  "insert into " + judgedTable + " (version, name, checksum) values (5, '" + other.Name + "', '" + other.Checksum + "')",
			refusal: "version 5 is recorded as " + other.String(),
		},
		"another session renames a recorded version in place": {
			change:  "update " + judgedTable + " set name = '0001_other.up.sql' where version = 1",
			refusal: "version 1 is recorded as 0001_other.up.sql",
		},
		"another session records another text under a recorded version in place": {
			change:  "update " + judgedTable + " set applied_checksum = repeat('f', 64) where version = 2",
			refusal: "the text applied under it has sha256 " + strings.Repeat("f", 64),
		},
		"another session records a version with no identity": {
			change: "insert into " + judgedTable + " (version) values (5)",
			fixed:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, otherSession, set := openJudgedTable(t, ctx)
			judged := &Judged{}
			applyJudged(t, ctx, run, set, set[2], judged)
			if tc.change != "" {
				if _, err := otherSession.Exec(ctx, tc.change); err != nil {
					t.Fatalf("%s: %v", tc.change, err)
				}
			}
			applied, fixes, err := RecheckRecordedSince(ctx, run, judgedTable, set, set[3], judged)
			switch {
			case tc.refusal != "":
				if !IsRefusal(err) || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("the recheck of %s = %v, %v, %v; want a refusal that says %q", set[3].Name, applied, fixes, err, tc.refusal)
				}
			case tc.fixed:
				if want := []Fix{{Version: 5, To: set[4].RecordedIdentity()}}; err != nil || applied || !reflect.DeepEqual(fixes, want) {
					t.Errorf("the recheck of %s = %v, %v, %v; want version 5's identity recorded: %v", set[3].Name, applied, fixes, err, want)
				}
				var recorded string
				if err := otherSession.QueryRow(ctx, "select coalesce(name, '') from "+judgedTable+" where version = 5").Scan(&recorded); err != nil || recorded != set[4].Name {
					t.Errorf("version 5 is recorded as %q (%v); want %s", recorded, err, set[4].Name)
				}
			default:
				if err != nil || applied || len(fixes) != 0 {
					t.Errorf("the recheck of %s = %v, %v, %v; want it unrecorded, with nothing to fix and no refusal", set[3].Name, applied, fixes, err)
				}
			}
		})
	}
}

// TestRecheckRecordedSinceComparesWithPgCatalogsFunctionsWhateverTheSearchPath checks that the
// digest compare calls pg_catalog's functions by their schema: on a session whose search_path puts
// a schema ahead of pg_catalog, and whose encode there answers the digest the run kept, a version
// another session renamed in place is still refused.
func TestRecheckRecordedSinceComparesWithPgCatalogsFunctionsWhateverTheSearchPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run, otherSession, set := openJudgedTable(t, ctx)
	judged := &Judged{}
	applyJudged(t, ctx, run, set, set[2], judged)
	if _, err := otherSession.Exec(ctx, "create schema shadow; create function shadow.encode(bytea, text) returns text language sql immutable as $$select '"+judged.digest()+"'::text$$"); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Exec(ctx, "set search_path = shadow, pg_catalog, public"); err != nil {
		t.Fatal(err)
	}
	var shadowed string
	if err := run.QueryRow(ctx, `select encode('\x00'::bytea, 'hex')`).Scan(&shadowed); err != nil || shadowed != judged.digest() {
		t.Fatalf("an unqualified encode on the run's session answered %q (%v); want the shadow's %s, or this test cannot fail", shadowed, err, judged.digest())
	}
	if _, err := otherSession.Exec(ctx, "update "+judgedTable+" set name = '0001_other.up.sql' where version = 1"); err != nil {
		t.Fatal(err)
	}
	applied, fixes, err := RecheckRecordedSince(ctx, run, judgedTable, set, set[3], judged)
	if want := "version 1 is recorded as 0001_other.up.sql"; !IsRefusal(err) || !strings.Contains(err.Error(), want) {
		t.Errorf("the recheck of %s = %v, %v, %v; want a refusal that says %q", set[3].Name, applied, fixes, err, want)
	}
}

// TestRecheckRecordedSinceReadsNoRowWhileTheTableHoldsWhatItJudged is what Judged saves: after
// one recheck reads and judges every row, the rows the run records and the identities that
// recheck wrote leave nothing to read whole again, also where the run records a version below one
// it recorded before.
func TestRecheckRecordedSinceReadsNoRowWhileTheTableHoldsWhatItJudged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		judged *Judged
		order  []int
		reads  int
	}{
		"a run that keeps what it judged":                                 {judged: &Judged{}, order: []int{2, 3, 4}, reads: 1},
		"a run that keeps what it judged and records 4, then 3, then 5":   {judged: &Judged{}, order: []int{3, 2, 4}, reads: 1},
		"control: a run that keeps nothing (RecheckRecorded)":             {order: []int{2, 3, 4}, reads: 3},
		"control: a run that keeps nothing and records 4, then 3, then 5": {order: []int{3, 2, 4}, reads: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run, _, set := openJudgedTable(t, ctx)
			if _, err := run.Exec(ctx, "update "+judgedTable+" set name = null, checksum = null where version = 2"); err != nil {
				t.Fatal(err)
			}
			counted := &wholeReads{Conn: run}
			var fixed [][]Fix
			for _, at := range tc.order {
				fixed = append(fixed, applyJudged(t, ctx, counted, set, set[at], tc.judged))
			}
			if want := [][]Fix{{{Version: 2, To: set[1].RecordedIdentity()}}, nil, nil}; !reflect.DeepEqual(fixed, want) {
				t.Errorf("the three rechecks fixed %v; want %v", fixed, want)
			}
			if counted.reads != tc.reads {
				t.Errorf("the three rechecks read %s whole %d times; want %d", judgedTable, counted.reads, tc.reads)
			}
		})
	}
}

// TestJudgedDigestEqualsARebuildOfEveryPrefixItRecords checks that the digest Judged keeps as it
// records rows equals, after the judgment and after each row it records, the digest written again
// from every row it holds and the digest the server takes of the table: through two rows recorded
// above every other and one recorded between two.
func TestJudgedDigestEqualsARebuildOfEveryPrefixItRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run, _, set := openJudgedTable(t, ctx)
	judged := &Judged{}
	if applied, _, err := RecheckRecordedSince(ctx, run, judgedTable, set, set[2], judged); err != nil || applied || !judged.holds(set) {
		t.Fatalf("the first recheck = %v, %v, holding %v; want a judgment of every row", applied, err, judged.holds(set))
	}
	check := func(after string) {
		t.Helper()
		held := make([]int, len(judged.rows))
		for i, row := range judged.rows {
			held[i] = row.version
		}
		if kept, rebuilt := judged.digest(), rebuiltJudgedDigest(judged.rows); kept != rebuilt {
			t.Errorf("after %s, holding versions %v, the kept digest is %s; a rebuild of those rows gives %s", after, held, kept, rebuilt)
		}
		var same bool
		if err := run.QueryRow(ctx, judgedDigest(judgedTable), pgx.QueryExecModeExec, judged.digest()).Scan(&same); err != nil || !same {
			t.Errorf("after %s, holding versions %v, the server's digest of %s equals the kept one: %v (%v); want true", after, held, judgedTable, same, err)
		}
	}
	check("the judgment")
	for _, migration := range []Migration{set[2], set[4], set[3]} {
		if err := Record(ctx, run, judgedTable, migration); err != nil {
			t.Fatal(err)
		}
		judged.Recorded(migration)
		if !judged.holds(set) {
			t.Fatalf("Judged forgot what it judged after recording %s", migration.Name)
		}
		check("recording " + migration.Name)
	}
}

func rebuiltJudgedDigest(rows []judgedRow) string {
	var text strings.Builder
	for _, row := range rows {
		text.WriteString(fmt.Sprint(row.version))
		for _, value := range []*string{row.name, row.checksum, row.applied} {
			text.WriteByte(',')
			if value == nil {
				text.WriteByte('-')
				continue
			}
			text.WriteString(fmt.Sprint(len(*value)))
			text.WriteByte(':')
			text.WriteString(*value)
		}
		text.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(text.String()))
	return hex.EncodeToString(sum[:])
}

// TestRecheckRecordedSinceJudgesAgainTheRowsARolledBackFixLeft is a fix written in a transaction
// that rolls back: the next recheck finds the row as it was and fixes it again.
func TestRecheckRecordedSinceJudgesAgainTheRowsARolledBackFixLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run, other, set := openJudgedTable(t, ctx)
	if _, err := run.Exec(ctx, "update "+judgedTable+" set name = null, checksum = null where version = 2"); err != nil {
		t.Fatal(err)
	}
	want := []Fix{{Version: 2, To: set[1].RecordedIdentity()}}
	judged := &Judged{}
	tx, err := run.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, fixes, err := RecheckRecordedSince(ctx, tx, judgedTable, set, set[2], judged); err != nil || !reflect.DeepEqual(fixes, want) {
		t.Fatalf("the recheck in the transaction fixed %v (%v); want %v", fixes, err, want)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, fixes, err := RecheckRecordedSince(ctx, run, judgedTable, set, set[2], judged); err != nil || !reflect.DeepEqual(fixes, want) {
		t.Errorf("the recheck after the rollback fixed %v (%v); want %v again", fixes, err, want)
	}
	var name string
	if err := other.QueryRow(ctx, "select coalesce(name, '') from "+judgedTable+" where version = 2").Scan(&name); err != nil || name != set[1].Name {
		t.Errorf("version 2 is recorded as %q (%v); want %s", name, err, set[1].Name)
	}
}

// TestRecheckRecordedSinceJudgesEveryRowAgainstAnotherSet is a Judged given another set than the
// one it judged against: the rows that set refuses are refused, though the table did not change.
func TestRecheckRecordedSinceJudgesEveryRowAgainstAnotherSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run, _, set := openJudgedTable(t, ctx)
	judged := &Judged{}
	applyJudged(t, ctx, run, set, set[2], judged)
	edited := slices.Clone(set)
	edited[0].Checksum = sha256Hex("create table judged_1 (id bigint)")
	if _, _, err := RecheckRecordedSince(ctx, run, judgedTable, edited, edited[3], judged); !IsRefusal(err) || !strings.Contains(err.Error(), "version 1 is recorded as "+set[0].Identity().String()) {
		t.Errorf("the recheck against a set that edited version 1 = %v; want a refusal of version 1", err)
	}
}
