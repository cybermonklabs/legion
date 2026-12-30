package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	titleCheckTitles = []string{
		"Harbour crane calibration rollout review",
		"Glacier survey logistics · second pass",
		`Fix the "cache" (v2) path C:\tmp [stage] + retry?`,
	}
	titleCheckDirs = []string{
		"/home/alice/work/harbour-crane-calibration",
		"/srv/checkouts/glacier.survey+logistics(v2)",
		"/Users/bob/Projects/violin bridge repair",
	}
)

const (
	titleCheckLegionTitle = "Legion implementer · ABC-1"
	titleCheckCopyID      = "title-check"
)

func titleCheckPlanted() []string {
	return append(append([]string{titleCheckLegionTitle}, titleCheckTitles...), titleCheckDirs...)
}

func writeTitleCheckSource(t *testing.T, database *store.Store, kind string) {
	t.Helper()
	ctx := context.Background()
	writeSmallCopySource(t, database, "TCHK", 1)
	t.Run("write as titled sessions", func(t *testing.T) {
		send := copyProtocolWriter(t, database, "TCHK", false)
		origins := []model.ActorOrigin{{SessionTitle: titleCheckLegionTitle, Cwd: titleCheckDirs[0]}}
		for i, title := range titleCheckTitles {
			origins = append(origins, model.ActorOrigin{SessionTitle: title, Cwd: titleCheckDirs[i], Host: "box"})
		}
		for _, origin := range origins {
			send(http.MethodPost, "/api/v1/issues/TCHK-1/comments", map[string]any{
				"body": "A comment by a titled session.", "actor": model.Actor{Kind: "session", ID: "ses_loadgen_replay", Origin: &origin},
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	var title string
	if err := database.Pool.QueryRow(ctx, `select title from session_titles where session_id = 'ses_loadgen_replay'`).Scan(&title); err != nil || title != titleCheckTitles[2] {
		t.Fatalf("the session's stored title is %q (%v), want the last one written", title, err)
	}
	if kind == copySourceSeed {
		return
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	now := time.Now().UTC()
	recordRestoreSource(t, conn.Conn(), restoreRecord{copySource: copySource{Kind: kind, SnapshotTime: now.Add(-time.Minute), BuildStartedAt: now}})
}

func titleCheckOptions(t *testing.T, multiple int, seed bool) copyOptions {
	t.Helper()
	opts := copyOptions{CopyID: titleCheckCopyID, Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, OutDir: t.TempDir()}
	if seed {
		opts.RecoveryPoint = time.Now().UTC()
	} else {
		opts.PublicProjects = publicProjectsFile(t, time.Now(), "TCHK")
	}
	return opts
}

func copyWithLog(t *testing.T, database *store.Store, opts copyOptions) (*copyRecord, string, error) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	rec, copyErr := func() (*copyRecord, error) {
		stderr := os.Stderr
		os.Stderr = f
		defer func() { os.Stderr = stderr }()
		return copyDatabase(context.Background(), newStoreTestCopyTarget(t, database), opts)
	}()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	logged, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return rec, string(logged), copyErr
}

func withoutOriginScrub(t *testing.T, table string) func() {
	t.Helper()
	kept := copyOriginTexts[table]
	delete(copyOriginTexts, table)
	restore := func() { copyOriginTexts[table] = kept }
	t.Cleanup(restore)
	return restore
}

func readTitleCheck(t *testing.T, database *store.Store) copyTitleCheckResult {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = '' and replica = 0`, titleCheckCopyID, copyStepTitleCheck).Scan(&raw); err != nil {
		t.Fatalf("read the title check's progress record: %v", err)
	}
	var result copyTitleCheckResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func copyReplicateSteps(t *testing.T, database *store.Store) int {
	t.Helper()
	var n int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from public.loadtest_copy_progress where copy_id = $1 and step = $2`,
		titleCheckCopyID, copyStepReplicate).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func requireNoPlantedValue(t *testing.T, where, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, value := range titleCheckPlanted() {
		escaped, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		for _, form := range []string{value, strings.Trim(string(escaped), `"`)} {
			if strings.Contains(lower, strings.ToLower(form)) {
				t.Errorf("%s holds the planted value %q", where, value)
			}
		}
	}
}

func requireNoPlantedValueInRecords(t *testing.T, database *store.Store, outDir string) {
	t.Helper()
	var progress string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(string_agg(record::text, E'\n'), '') from public.loadtest_copy_progress`).Scan(&progress); err != nil {
		t.Fatal(err)
	}
	requireNoPlantedValue(t, "public.loadtest_copy_progress", progress)
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(outDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		requireNoPlantedValue(t, entry.Name(), string(raw))
	}
}

// TestTheTitleCheckSamplesTheSourcesTitlesAndFindsNoneAfterTheScrub copies, at multiple 1 and at
// multiple 2, a restored source whose session wrote three long titles and three long directories
// and one Legion role title. The check samples the three titles and the three directories, not the
// Legion one, counts no row of any column holding one after the shift and the copy finishes, the
// check's step done after every step of the shift and before the first replica. Neither the copy's
// log, nor a file of its output directory, nor any record of public.loadtest_copy_progress holds a
// planted value, and an independent scan of every row finds none either.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport, and the test reads the copy's log on os.Stderr.
func TestTheTitleCheckSamplesTheSourcesTitlesAndFindsNoneAfterTheScrub(t *testing.T) {
	for _, multiple := range []int{1, 2} {
		t.Run(fmt.Sprintf("multiple %d", multiple), func(t *testing.T) {
			database := storetest.Open(t)
			writeTitleCheckSource(t, database, copySourceDump)
			opts := titleCheckOptions(t, multiple, false)
			rec, logged, err := copyWithLog(t, database, opts)
			if err != nil {
				t.Fatalf("the copy: %v\n%s", err, logged)
			}
			result := readTitleCheck(t, database)
			if result.Titles != 3 || result.Directories != 3 || len(result.Held) != 0 || result.Skipped != "" || result.Columns == 0 || result.Tables == 0 {
				t.Errorf("the title check recorded %+v, want 3 titles, 3 directories, columns counted and none holding a sampled value", result)
			}
			if rec.TitleCheck == nil || rec.TitleCheck.Titles != 3 || len(rec.TitleCheck.Held) != 0 {
				t.Errorf("copy.json's title check is %+v, want the recorded result", rec.TitleCheck)
			}
			for _, want := range []string{"3 session titles and 3 origin directories", "no column holds a sampled", "left out the schema loadtest_copy", "the schema loadtest_copy is gone"} {
				if !strings.Contains(logged, want) {
					t.Errorf("the copy's log says nothing of %q:\n%s", want, logged)
				}
			}
			if multiple == 2 {
				var after, before bool
				if err := database.Pool.QueryRow(context.Background(), `select
						max(done_at) filter (where step = $2) > max(done_at) filter (where step = $3),
						max(done_at) filter (where step = $2) < min(done_at) filter (where step = $4)
					from public.loadtest_copy_progress where copy_id = $1`, titleCheckCopyID, copyStepTitleCheck, copyStepShift, copyStepReplicate).Scan(&after, &before); err != nil {
					t.Fatal(err)
				}
				if !after || !before {
					t.Errorf("the title check's step is done after the shift: %t, before the first replica: %t; want both", after, before)
				}
			}
			requireNoPlantedValue(t, "the copy's log", logged)
			requireNoPlantedValueInRecords(t, database, opts.OutDir)
			for _, value := range titleCheckPlanted() {
				if !strings.ContainsAny(value, `"\`) {
					if held := copyMarkerRows(t, context.Background(), database.Pool, value); len(held) > 0 {
						t.Errorf("after the copy, rows hold %q: %v", value, held)
					}
				}
			}
		})
	}
}

// TestTheTitleCheckStopsACopyThatKeepsASessionTitleUntilItsColumnIsAccepted copies the same source
// at multiple 2 with the shift's scrub of session_titles left out. The check counts the session's
// stored title in session_titles.title, 1 row, and the copy stops before any replica with an error
// naming that column and its count and holding no planted value, nor does its log. Resumed with
// -title-check-accept naming another column, it stops again without counting again; resumed with
// session_titles.title accepted, it finishes, recording and logging that column with its count as
// accepted.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport, the test reads the copy's log on os.Stderr, and it changes copyOriginTexts.
func TestTheTitleCheckStopsACopyThatKeepsASessionTitleUntilItsColumnIsAccepted(t *testing.T) {
	database := storetest.Open(t)
	writeTitleCheckSource(t, database, copySourceDump)
	opts := titleCheckOptions(t, 2, false)
	scrub := withoutOriginScrub(t, "session_titles")
	_, logged, err := copyWithLog(t, database, opts)
	scrub()
	if err == nil || !strings.Contains(err.Error(), "session_titles.title 1 row") {
		t.Fatalf("the copy without the scrub of session_titles ended with %v, want a stop naming session_titles.title 1 row\n%s", err, logged)
	}
	if n := copyReplicateSteps(t, database); n != 0 {
		t.Errorf("the stopped copy wrote %d replicate steps, want none", n)
	}
	requireNoPlantedValue(t, "the stop's error", err.Error())
	requireNoPlantedValue(t, "the stopped copy's log", logged)
	if result := readTitleCheck(t, database); !slices.Equal(result.Held, []copyTitleHeld{{Column: "session_titles.title", Rows: 1}}) || len(result.Accepted) != 0 {
		t.Errorf("the title check recorded %+v, want session_titles.title holding 1 row and nothing accepted", result)
	}

	opts.TitleCheckAccept = []string{"comments.body"}
	_, logged, err = copyWithLog(t, database, opts)
	if err == nil || !strings.Contains(err.Error(), "session_titles.title 1 row") {
		t.Fatalf("the copy resumed accepting comments.body ended with %v, want the same stop", err)
	}
	if strings.Contains(logged, "title check: sampled") || strings.Contains(logged, "title check: counted") || copyReplicateSteps(t, database) != 0 {
		t.Errorf("the resumed copy sampled or counted again, or wrote replicas:\n%s", logged)
	}

	opts.TitleCheckAccept = []string{"session_titles.title"}
	rec, logged, err := copyWithLog(t, database, opts)
	if err != nil {
		t.Fatalf("the copy resumed accepting session_titles.title: %v\n%s", err, logged)
	}
	accepted := []copyTitleHeld{{Column: "session_titles.title", Rows: 1}}
	if result := readTitleCheck(t, database); !slices.Equal(result.Accepted, accepted) {
		t.Errorf("the title check recorded %+v accepted, want %v", result.Accepted, accepted)
	}
	if rec.TitleCheck == nil || !slices.Equal(rec.TitleCheck.Accepted, accepted) {
		t.Errorf("copy.json's title check is %+v, want %v accepted", rec.TitleCheck, accepted)
	}
	if !strings.Contains(logged, "session_titles.title 1 row (accepted)") {
		t.Errorf("the finished copy's log does not list session_titles.title with its count as accepted:\n%s", logged)
	}
	if copyReplicateSteps(t, database) == 0 {
		t.Error("the copy resumed with the column accepted wrote no replica")
	}
	requireNoPlantedValue(t, "the finished copy's log", logged)
}

// TestTheTitleCheckCannotRunOnACopyWhoseShiftScrubbedItsSample copies the restored source, then
// takes the title check's record away, as a copy that stopped after its shift and before the
// check's record would leave it. Resumed, with no flag or with -title-check-accept naming a column,
// the copy stops: its every sampled source is scrubbed, so the check cannot run, and no flag passes
// that.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport, and the test reads the copy's log on os.Stderr.
func TestTheTitleCheckCannotRunOnACopyWhoseShiftScrubbedItsSample(t *testing.T) {
	database := storetest.Open(t)
	writeTitleCheckSource(t, database, copySourceDump)
	opts := titleCheckOptions(t, 1, false)
	if _, logged, err := copyWithLog(t, database, opts); err != nil {
		t.Fatalf("the copy: %v\n%s", err, logged)
	}
	if _, err := database.Pool.Exec(context.Background(), `delete from public.loadtest_copy_progress where copy_id = $1 and step = $2`, titleCheckCopyID, copyStepTitleCheck); err != nil {
		t.Fatal(err)
	}
	for _, accept := range [][]string{nil, {"session_titles.title"}} {
		opts.TitleCheckAccept = accept
		_, logged, err := copyWithLog(t, database, opts)
		if err == nil || !strings.Contains(err.Error(), "could not run on this copy") || !strings.Contains(err.Error(), "no -title-check-accept passes it") {
			t.Errorf("the copy resumed after its shift with no title check recorded, accepting %v, ended with %v; want a stop saying the check could not run and no flag passes it\n%s", accept, err, logged)
		}
	}
}

func stopTitleCheckCopyAt(t *testing.T, database *store.Store, opts copyOptions, step, table string) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		copyProgressDDL,
		`create function title_check_stop() returns trigger language plpgsql as $$ begin raise exception 'stopped by the test'; end $$`,
		fmt.Sprintf(`create trigger title_check_stop before insert on public.loadtest_copy_progress for each row
			when (new.step = '%s' and new.table_name = '%s') execute function title_check_stop()`, step, table),
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, logged, err := copyWithLog(t, database, opts)
	if err == nil || !strings.Contains(err.Error(), "stopped by the test") {
		t.Fatalf("the copy stopped at step %s %s ended with %v\n%s", step, table, err, logged)
	}
	requireNoPlantedValue(t, "the stopped copy's log", logged)
	if _, err := database.Pool.Exec(ctx, `drop trigger title_check_stop on public.loadtest_copy_progress; drop function title_check_stop()`); err != nil {
		t.Fatal(err)
	}
	progress := copyProgress{pool: database.Pool, copyID: titleCheckCopyID}
	for source, want := range map[string]bool{"events": true, "session_titles": table != "session_titles"} {
		if shifted, err := progress.done(ctx, copyStepShift, source, 0); err != nil || shifted != want {
			t.Fatalf("the copy stopped at step %s %s has shifted %s: %t (%v), want %t", step, table, source, shifted, err, want)
		}
	}
}

// TestTheTitleCheckGoesOnWithTheSampleFromBeforeTheShift stops a copy whose comment quotes a sampled
// title, once after both sources of the sample have shifted and once between the two. Resumed, each
// counts the sample of the copy that never stopped: the same sizes and the same held columns. Its
// stored sample goes with the check's record, and with those columns accepted the copy finishes. With
// one source shifted and the stored sample gone, the resumed copy refuses.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport, and the test reads the copy's log on os.Stderr.
func TestTheTitleCheckGoesOnWithTheSampleFromBeforeTheShift(t *testing.T) {
	ctx := context.Background()
	source := func(t *testing.T) (*store.Store, copyOptions) {
		t.Helper()
		database := storetest.Open(t)
		writeTitleCheckSource(t, database, copySourceDump)
		t.Run("quote a title", func(t *testing.T) {
			copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/TCHK-1/comments", `{"body":"The session `+titleCheckTitles[0]+` wrote this."}`)
		})
		opts := titleCheckOptions(t, 2, false)
		opts.WriteWorkers = 1
		return database, opts
	}
	counted := func(t *testing.T, database *store.Store, opts copyOptions) (copyTitleCheckResult, string) {
		t.Helper()
		_, logged, err := copyWithLog(t, database, opts)
		if err == nil || !strings.Contains(err.Error(), "comments.body 1 row") {
			t.Fatalf("the copy ended with %v, want a stop naming comments.body 1 row\n%s", err, logged)
		}
		requireNoPlantedValue(t, "the copy's log", logged)
		var held *string
		if err := database.Pool.QueryRow(ctx, `select to_regclass($1)::text`, copyTitleSampleTable).Scan(&held); err != nil || held != nil {
			t.Errorf("the stored sample is still there once the check is recorded (%v)", err)
		}
		return readTitleCheck(t, database), logged
	}
	database, opts := source(t)
	want, _ := counted(t, database, opts)
	if want.Titles != 3 || want.Directories != 3 {
		t.Fatalf("the copy that never stopped recorded %+v, want 3 titles and 3 directories", want)
	}
	for _, stop := range []struct{ name, step, table string }{
		{"after both sources shifted", copyStepTitleCheck, ""},
		{"between the two sources", copyStepShift, "session_titles"},
	} {
		t.Run(stop.name, func(t *testing.T) {
			database, opts := source(t)
			stopTitleCheckCopyAt(t, database, opts, stop.step, stop.table)
			got, logged := counted(t, database, opts)
			if got.Titles != want.Titles || got.Directories != want.Directories || !slices.Equal(got.Held, want.Held) {
				t.Errorf("the resumed copy recorded %+v, want the sizes and columns of the copy that never stopped, %+v", got, want)
			}
			if !strings.Contains(logged, "going on with the sample of 3 session titles and 3 origin directories") {
				t.Errorf("the resumed copy's log does not say that it goes on with the stored sample:\n%s", logged)
			}
			for _, held := range got.Held {
				opts.TitleCheckAccept = append(opts.TitleCheckAccept, held.Column)
			}
			if _, logged, err := copyWithLog(t, database, opts); err != nil {
				t.Errorf("the copy resumed with its held columns accepted: %v\n%s", err, logged)
			}
		})
	}
	t.Run("without the stored sample", func(t *testing.T) {
		database, opts := source(t)
		stopTitleCheckCopyAt(t, database, opts, copyStepShift, "session_titles")
		if _, err := database.Pool.Exec(ctx, "drop table "+copyTitleSampleTable); err != nil {
			t.Fatal(err)
		}
		if _, logged, err := copyWithLog(t, database, opts); err == nil || !strings.Contains(err.Error(), "the shift has scrubbed events, and loadtest_copy.title_sample holds no sample from before it") {
			t.Errorf("the copy resumed without its stored sample ended with %v, want a refusal\n%s", err, logged)
		}
	})
}

// TestTheTitleCheckSkipsOnlyASeedCopyWhoseSampleIsEmpty runs the check on a copy by the source
// kind its record names and by what its sample holds. A copy whose restore record names no kind,
// holding the titled session, samples its 3 titles and 3 directories and counts. A seed copy (no
// restore record) holding them samples and counts as well, and with the shift's scrub of
// session_titles left out it stops on session_titles.title. A seed copy of untitled writes samples
// nothing and records the skip, in its log, its progress record and copy.json, and finishes.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport, the test reads the copy's log on os.Stderr, and it changes copyOriginTexts.
func TestTheTitleCheckSkipsOnlyASeedCopyWhoseSampleIsEmpty(t *testing.T) {
	t.Run("a restore record naming no kind", func(t *testing.T) {
		database := storetest.Open(t)
		writeTitleCheckSource(t, database, "")
		if _, logged, err := copyWithLog(t, database, titleCheckOptions(t, 1, false)); err != nil {
			t.Fatalf("the copy: %v\n%s", err, logged)
		}
		if result := readTitleCheck(t, database); result.Skipped != "" || result.Titles != 3 || result.Directories != 3 || result.Columns == 0 {
			t.Errorf("the title check recorded %+v, want it run on 3 titles and 3 directories", result)
		}
	})
	t.Run("a seed holding the titled session", func(t *testing.T) {
		database := storetest.Open(t)
		writeTitleCheckSource(t, database, copySourceSeed)
		if _, logged, err := copyWithLog(t, database, titleCheckOptions(t, 1, true)); err != nil {
			t.Fatalf("the copy: %v\n%s", err, logged)
		}
		if result := readTitleCheck(t, database); result.Skipped != "" || result.Titles != 3 || result.Directories != 3 || len(result.Held) != 0 {
			t.Errorf("the title check recorded %+v, want it run on 3 titles and 3 directories, finding none", result)
		}
	})
	t.Run("a seed holding the titled session, without the scrub of session_titles", func(t *testing.T) {
		database := storetest.Open(t)
		writeTitleCheckSource(t, database, copySourceSeed)
		withoutOriginScrub(t, "session_titles")
		_, logged, err := copyWithLog(t, database, titleCheckOptions(t, 1, true))
		if err == nil || !strings.Contains(err.Error(), "session_titles.title 1 row") {
			t.Fatalf("the seed copy without the scrub of session_titles ended with %v, want a stop naming session_titles.title 1 row\n%s", err, logged)
		}
	})
	t.Run("a seed of untitled writes", func(t *testing.T) {
		database := storetest.Open(t)
		writeSmallCopySource(t, database, "SEED", 1)
		opts := titleCheckOptions(t, 1, true)
		rec, logged, err := copyWithLog(t, database, opts)
		if err != nil {
			t.Fatalf("the copy: %v\n%s", err, logged)
		}
		const why = "seed copy: the sample is empty, as dispatch-seed writes only Legion titles and no cwd"
		if result := readTitleCheck(t, database); result.Skipped != why || result.Columns != 0 {
			t.Errorf("the title check recorded %+v, want it skipped saying %q", result, why)
		}
		if rec.TitleCheck == nil || rec.TitleCheck.Skipped != why {
			t.Errorf("copy.json's title check is %+v, want it skipped saying %q", rec.TitleCheck, why)
		}
		if !strings.Contains(logged, why) {
			t.Errorf("the copy's log does not say %q:\n%s", why, logged)
		}
	})
}

// TestTheTitleCountMatchesEachFormOfAValue counts, over every table, the rows holding either of two
// values, one with a JSON escape and a letter outside ASCII, one with the characters Go's JSON
// encoder writes as \u escapes. A table of another schema holds them in each form a column can:
// inside a text, the second upper-cased in a varchar, the first in a jsonb, the second in a json as
// Go writes it, the first as an element of a text array and as UTF-8 bytes of a bytea; its last
// column holds the first value with one letter changed. The count names each of the six columns
// with 1 row and no other column.
func TestTheTitleCountMatchesEachFormOfAValue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	first := `C:\Users\Zoë "release" (v2) [draft] notes+?`
	second := "release <candidate> & notes for the crane"
	goJSON, err := json.Marshal(map[string]string{"title": second})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(goJSON), `\u003c`) {
		t.Fatalf("Go wrote %s, with no \\u escape", goJSON)
	}
	for _, stmt := range []string{
		`create schema titlecount`,
		`create table titlecount.forms (id integer primary key, plain text, shout varchar(200), doc jsonb, raw json, list text[], blob bytea, near text)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into titlecount.forms values
		(1, 'before ' || $1 || ' after', null, null, null, null, null, null),
		(2, null, upper($3), null, null, null, null, null),
		(3, null, null, jsonb_build_object('title', $1::text), null, null, null, null),
		(4, null, null, null, $2::json, null, null, null),
		(5, null, null, null, null, array['other', $1], null, null),
		(6, null, null, null, null, null, convert_to($1, 'UTF8'), null),
		(7, null, null, null, null, null, null, replace($1, 'release', 'relaase'))`, first, string(goJSON), second); err != nil {
		t.Fatal(err)
	}
	want := []copyTitleHeld{
		{Column: "titlecount.forms.blob", Rows: 1}, {Column: "titlecount.forms.doc", Rows: 1}, {Column: "titlecount.forms.list", Rows: 1},
		{Column: "titlecount.forms.plain", Rows: 1}, {Column: "titlecount.forms.raw", Rows: 1}, {Column: "titlecount.forms.shout", Rows: 1},
	}
	count, err := countCopyTitles(ctx, database.Pool, []string{first, second}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(count.Held, want) {
		t.Errorf("the count holds %v, want %v", count.Held, want)
	}
}

// TestTheCopyRefusesToEndWithItsScratchSchemaLeft copies a small seed, which ends with the schema
// loadtest_copy dropped, and -check-complete passes it. With the schema and a table of it made
// again, as a rebuild that left them would, the copy run again and -check-complete each refuse,
// naming the schema and the table.
func TestTheCopyRefusesToEndWithItsScratchSchemaLeft(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SCRA", 1)
	opts := copyOptions{CopyID: "scratch", Multiple: 1, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the copy: %v", err)
	}
	if err := checkCopyComplete(ctx, database, opts.CopyID, nil); err != nil {
		t.Fatalf("-check-complete of the finished copy: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `create schema loadtest_copy; create table loadtest_copy.src_issues (key text primary key)`); err != nil {
		t.Fatal(err)
	}
	_, copyErr := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	completeErr := checkCopyComplete(ctx, database, opts.CopyID, nil)
	for name, err := range map[string]error{"the copy run again": copyErr, "-check-complete": completeErr} {
		if err == nil || !strings.Contains(err.Error(), "loadtest_copy") || !strings.Contains(err.Error(), "src_issues") {
			t.Errorf("%s with loadtest_copy.src_issues left answered %v, want a refusal naming the schema and the table", name, err)
		}
	}
}

// TestTheCopyFlagAcceptsNamedColumnsOnly parses -title-check-accept: a list of table.column and
// schema.table.column entries is taken as written; *, an empty entry, a bare name and a name of
// four parts are each refused, naming the flag.
func TestTheCopyFlagAcceptsNamedColumnsOnly(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, list string) (copyOptions, error) {
		t.Helper()
		dir := t.TempDir()
		dsn := filepath.Join(dir, "dsn")
		if err := os.WriteFile(dsn, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, opts, err := parseCopyCLI([]string{
			"--dsn-file", dsn, "--target", "cloudsql", "--instance", "loadtest-clone-1",
			"--prod-address", "192.0.2.10", "--instance-prefix", "loadtest-clone-",
			"--multiple", "1", "--out", dir, "--private-projects", "none", "--title-check-accept", list,
		})
		return opts, err
	}
	opts, err := parse(t, "session_titles.title, loadtest_restore.source.record")
	if want := []string{"session_titles.title", "loadtest_restore.source.record"}; err != nil || !slices.Equal(opts.TitleCheckAccept, want) {
		t.Errorf("-title-check-accept gave %v, %v; want %v", opts.TitleCheckAccept, err, want)
	}
	for _, list := range []string{"*", "session_titles.title,", "session_titles", "a.b.c.d", "session_titles.*"} {
		if _, err := parse(t, list); err == nil || !strings.Contains(err.Error(), "-title-check-accept") {
			t.Errorf("-title-check-accept %q answered %v, want a refusal naming the flag", list, err)
		}
	}
}
