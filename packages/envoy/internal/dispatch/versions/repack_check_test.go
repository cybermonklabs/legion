package versions_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const repackMarker = "zanzibar"

func repackText(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s %s %d\n\n", name, repackMarker, n)
	for line := range 40 {
		fmt.Fprintf(&b, "Line %d of %s holds the words %x and %x.\n", line, name, line*7919, line*104729)
	}
	return b.String()
}

func passDone(t *testing.T, scratch *store.Store) bool {
	t.Helper()
	var done bool
	if err := scratch.Pool.QueryRow(context.Background(), `
		select not exists (select from artifact_version_pass_owed)
		   and (select finished_at is not null from artifact_version_pass_sweep)`).Scan(&done); err != nil {
		t.Fatalf("read whether the version pass is done: %v", err)
	}
	return done
}

var copiedTables = []string{"artifacts", "artifact_versions", "artifact_version_forms"}

func copiedTableFiles(t *testing.T, scratch *store.Store) map[string]int64 {
	t.Helper()
	files := map[string]int64{}
	for _, table := range copiedTables {
		var file int64
		if err := scratch.Pool.QueryRow(context.Background(), `select pg_relation_filenode($1::text::regclass)::bigint`, "public."+table).Scan(&file); err != nil {
			t.Fatalf("read the file of the scratch database's %s: %v", table, err)
		}
		files[table] = file
	}
	return files
}

var repackScratchLimits = []struct {
	name string
	set  time.Duration
}{{"statement_timeout", 29 * time.Second}, {"lock_timeout", 7 * time.Second}, {"idle_in_transaction_session_timeout", 9 * time.Second}}

func sessionLimit(t *testing.T, conn *pgx.Conn, name, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := conn.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = $1`, name).Scan(&milliseconds); err != nil {
		t.Fatalf("read %s %s: %v", name, where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

type beforeSourceRead struct {
	marker  string
	act     func()
	observe func(pgx.TraceQueryStartData)
	ran     bool
}

func (b *beforeSourceRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.marker) {
		if b.observe != nil {
			b.observe(data)
		}
		if !b.ran {
			b.ran = true
			if b.act != nil {
				b.act()
			}
		}
	}
	return ctx
}

func (*beforeSourceRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type sourceAtScratchWrites struct {
	source *pgx.Conn
	count  int
	held   []string
}

func (*sourceAtScratchWrites) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*sourceAtScratchWrites) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sourceAtScratchWrites) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	s.count++
	source := s.source.PgConn()
	if source.IsBusy() || source.TxStatus() != 'I' {
		s.held = append(s.held, fmt.Sprintf("write %d, to %s: a statement running %t, transaction status %c", s.count, data.TableName.Sanitize(), source.IsBusy(), source.TxStatus()))
	}
	return ctx
}

func (*sourceAtScratchWrites) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {
}

func variableBytes(t *testing.T, db *store.Store, tables, rowsOfDocument, document string) string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `
		select format('%s.%I', t.alias, a.attname),
		       format('coalesce(%s(%s.%I)::bigint, 0)',
		              case when format_type(a.atttypid, null) in ('text', 'bytea') then 'octet_length' else 'pg_column_size' end,
		              t.alias, a.attname)
		  from (values `+tables+`) as t(name, alias)
		  join pg_attribute a on a.attrelid = t.name::regclass
		 where a.attnum > 0 and not a.attisdropped and a.attlen = -1`)
	if err != nil {
		t.Fatalf("read the variable-size columns of the source's %s: %v", tables, err)
	}
	var column, bytes string
	columns := map[string]string{}
	if _, err := pgx.ForEachRow(rows, []any{&column, &bytes}, func() error { columns[column] = bytes; return nil }); err != nil {
		t.Fatalf("read the variable-size columns of the source's %s: %v", tables, err)
	}
	for column := range columns {
		var holding int
		if err := db.Pool.QueryRow(t.Context(), `select count(`+column+`)`+rowsOfDocument, document).Scan(&holding); err != nil {
			t.Fatalf("count the source rows that hold %s: %v", column, err)
		}
		if holding == 0 {
			t.Fatalf("no source row holds %s, so no batch below shows whether the copy counts it", column)
		}
	}
	return strings.Join(slices.Collect(maps.Values(columns)), " + ")
}

// TestTheRepackCheckNamesWhatAPassBreaks: RepackCheck copies the documents with the most versions
// from a source, read on a connection of its own outside any transaction in batches of a few
// versions, into a scratch database, records a manifest of every version, runs the pass it is
// given, stopping after StopAfterCalls calls and starting again, and compares the manifest after.
// With versions.Pass, cut to 3 rows a call so the stop falls mid-way, every old-form row is
// changed and none is left, and the manifests agree; so they do when the source holds delta rows
// whose bases a later batch reads. A pass that writes nothing leaves old-form rows, which
// OldFormAfter counts, and the stalled loop is an error; a pass that deletes a version is named
// in Differing by its artifact and number. A selection of fewer versions than MinVersions is
// refused before any pass, and so is a copy that holds fewer, a version gone from the source after
// the selection read it, and a copy with a version it cannot read, a delta whose base the source
// wrote after the selection; a version written after the selection, before or after the read of a
// document's sizes, is left out of the copy. No report or error holds a version's text. The
// scratch session connects while the role in the scratch database sets statement_timeout,
// lock_timeout and idle_in_transaction_session_timeout, so it starts at each of them, and
// RepackCheck leaves each at none. RepackCheck rewrites none of artifacts, artifact_versions and
// artifact_version_forms before the pass, and rewrites each after it. A version row counts toward
// its batch with every variable-size column it holds, and one larger than BatchBytes is read alone.
// The sections that hold the words of folded versions are read in batches by the same rule.
// At the start of each write of a copy to scratch, the source's connection runs no statement and
// has no open transaction, so the source login's statement and idle-in-transaction timeouts bound
// no write.
func TestTheRepackCheckNamesWhatAPassBreaks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := storetest.Open(t)
	run := seedDocument(t, source, "REPACK", "REPACK-1", 1, "run")
	plain := seedDocument(t, source, "REPACK", "REPACK-2", 2, "plain")
	for n := 1; n <= 20; n++ {
		text := repackText("run", n)
		if n >= 8 && n <= 12 {
			text = repackText("run", 8)
		}
		insertWholeVersion(t, source, run, n, text, 1)
	}
	for n := 1; n <= 16; n++ {
		insertWholeVersion(t, source, plain, n, repackText("plain", n), 1)
	}
	noGate := func(context.Context, versions.Querier) ([]string, error) { return nil, nil }
	logger := slog.New(slog.DiscardHandler)

	checkTraced := func(t *testing.T, source *store.Store, options versions.RepackCheckOptions, tracer pgx.QueryTracer, pass func(scratch *store.Store) func(context.Context) (versions.PassReport, error)) (versions.RepackCheckReport, error) {
		t.Helper()
		scratch := storetest.Open(t)
		database := scratch.Pool.Config().ConnConfig.Database
		onRole := func(setting string) {
			t.Helper()
			if _, err := scratch.Pool.Exec(ctx, "alter role current_user in database "+pgx.Identifier{database}.Sanitize()+" "+setting); err != nil {
				t.Fatalf("alter role current_user in database %s %s: %v", database, setting, err)
			}
		}
		for _, limit := range repackScratchLimits {
			onRole(fmt.Sprintf("set %s = '%dms'", limit.name, limit.set.Milliseconds()))
		}
		scratchConfig, err := pgx.ParseConfig(scratch.Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("read the scratch database's connection string: %v", err)
		}
		writes := &sourceAtScratchWrites{}
		scratchConfig.Tracer = writes
		conn, err := pgx.ConnectConfig(ctx, scratchConfig)
		if err != nil {
			t.Fatalf("connect to the scratch database: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		onRole(fmt.Sprintf("set statement_timeout = '%dms'", store.RoleStatementTimeout.Milliseconds()))
		onRole("reset lock_timeout")
		onRole("reset idle_in_transaction_session_timeout")
		connect := func(ctx context.Context) (*pgx.Conn, error) {
			config, err := pgx.ParseConfig(source.Pool.Config().ConnString())
			if err != nil {
				return nil, err
			}
			config.Tracer = tracer
			writes.source, err = pgx.ConnectConfig(ctx, config)
			return writes.source, err
		}
		for _, limit := range repackScratchLimits {
			if before := sessionLimit(t, conn, limit.name, "on the scratch session before RepackCheck"); before != limit.set {
				t.Fatalf("%s = %s on the scratch session before RepackCheck, want %s, which the role in the scratch database sets, or this test reads nothing", limit.name, before, limit.set)
			}
		}
		report, err := versions.RepackCheck(ctx, connect, conn, options, pass(scratch))
		if report.Versions > 0 && writes.count == 0 {
			t.Errorf("the copy holds %d versions and no write to scratch was seen, so nothing shows what the source's connection held at one", report.Versions)
		}
		if len(writes.held) > 0 {
			t.Errorf("the source's connection was not idle at the start of %d of the copy's %d writes to scratch, want no running statement and transaction status I at each:\n%s",
				len(writes.held), writes.count, strings.Join(writes.held, "\n"))
		}
		for _, limit := range repackScratchLimits {
			if after := sessionLimit(t, conn, limit.name, "on the scratch session after RepackCheck"); after != 0 {
				t.Errorf("%s = %s on the scratch session after RepackCheck, want 0, so the role's setting cuts no statement of the copy or its VACUUM FULL", limit.name, after)
			}
		}
		printed := fmt.Sprintf("%+v; error: %v", report, err)
		if strings.Contains(printed, repackMarker) {
			t.Errorf("the report or the error holds a version's text: %s", printed)
		}
		t.Logf("RepackCheck: %s", printed)
		return report, err
	}
	check := func(t *testing.T, source *store.Store, options versions.RepackCheckOptions, pass func(scratch *store.Store) func(context.Context) (versions.PassReport, error)) (versions.RepackCheckReport, error) {
		t.Helper()
		return checkTraced(t, source, options, nil, pass)
	}
	options := versions.RepackCheckOptions{Documents: 10, MinVersions: 36, MaxTextBytes: 1 << 30, BatchBytes: 8 << 10, StopAfterCalls: 2}
	const versionBatch, sectionBatch = "t.number between", "s.section between"
	copyWindows := func(t *testing.T, source *store.Store, marker string, batchBytes int64, facts map[string]map[int]versionFacts) map[string][][2]int {
		t.Helper()
		bounded := options
		bounded.MinVersions, bounded.BatchBytes = 0, batchBytes
		for _, numbers := range facts {
			bounded.MinVersions += len(numbers)
		}
		windows := map[string][][2]int{}
		tracer := &beforeSourceRead{marker: marker, observe: func(data pgx.TraceQueryStartData) {
			if len(data.Args) != 3 {
				t.Fatalf("source copy batch arguments = %v, want a document and two bounds", data.Args)
			}
			document, documentOK := data.Args[0].(string)
			start, startOK := data.Args[1].(int)
			last, lastOK := data.Args[2].(int)
			if !documentOK || !startOK || !lastOK {
				t.Fatalf("source copy batch arguments = %v, want a document's id and two integer version numbers", data.Args)
			}
			windows[document] = append(windows[document], [2]int{start, last})
		}}
		read := false
		report, err := checkTraced(t, source, bounded, tracer, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			requireCopied := func() {
				for document, before := range facts {
					requireFacts(t, scratch.Pool, document, before)
					for number := range before {
						if got, want := storedAuthors(t, scratch, document, number), storedAuthors(t, source, document, number); got != want {
							t.Errorf("version %d of document %s has the authors %s in the copy, want the source's %s", number, document, got, want)
						}
					}
				}
			}
			return func(ctx context.Context) (versions.PassReport, error) {
				read = true
				requireCopied()
				result, err := versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
				requireCopied()
				return result, err
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if !read || report.Documents != len(facts) || report.Versions != bounded.MinVersions || len(report.Differing) != 0 {
			t.Errorf("copy read %t, documents %d, versions %d, differing %v; want all %d versions of %d documents copied and preserved",
				read, report.Documents, report.Versions, report.Differing, bounded.MinVersions, len(facts))
		}
		return windows
	}

	t.Run("versions.Pass changes every old-form row and keeps every version", func(t *testing.T) {
		t.Parallel()
		calls := 0
		stoppedMidway := false
		var copied *store.Store
		var beforeCopy, atFirstCall map[string]int64
		report, err := check(t, source, options, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			copied, beforeCopy = scratch, copiedTableFiles(t, scratch)
			return func(ctx context.Context) (versions.PassReport, error) {
				if calls == 0 {
					atFirstCall = copiedTableFiles(t, scratch)
				}
				if calls == options.StopAfterCalls {
					stoppedMidway = !passDone(t, scratch)
				}
				calls++
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.PassLimits{Documents: 1, Rows: 3, TextBytes: 1 << 20}, logger)
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if !stoppedMidway {
			t.Errorf("the pass owed nothing when the check stopped it after %d of %d calls, so the stop fell after the end", options.StopAfterCalls, calls)
		}
		if report.Documents != 2 || report.Versions != 36 || report.Candidates != 2 || report.LeftOutForSize != 0 {
			t.Errorf("the check copied %d documents of %d versions of %d candidates, leaving %d out for size; want 2 of 36 of 2, leaving none out",
				report.Documents, report.Versions, report.Candidates, report.LeftOutForSize)
		}
		if report.OldFormBefore == 0 || report.Changed != report.OldFormBefore || report.OldFormAfter != 0 {
			t.Errorf("the pass changed %d rows of %d in the old form and left %d, want every one changed and none left",
				report.Changed, report.OldFormBefore, report.OldFormAfter)
		}
		if report.LongestEqualRun != 5 {
			t.Errorf("the longest run of equal versions is %d, want 5 (versions 8 to 12 of one document)", report.LongestEqualRun)
		}
		if len(report.Differing) != 0 || report.DigestBefore == "" || report.DigestAfter != report.DigestBefore {
			t.Errorf("the manifests differ: digest %q before, %q after, differing %v", report.DigestBefore, report.DigestAfter, report.Differing)
		}
		if report.TextBytesBefore <= 0 || report.LiveTextBytesAfter >= report.LiveTextBytesBefore {
			t.Errorf("the version text took %d bytes before (%d live) and %d after (%d live), want fewer live bytes after",
				report.TextBytesBefore, report.LiveTextBytesBefore, report.TextBytesAfter, report.LiveTextBytesAfter)
		}
		if report.LongestRunReadP95 <= 0 || report.LongestRunReadMax < report.LongestRunReadP95 {
			t.Errorf("the reads of the longest run's oldest version took %v at the 95th percentile and %v at most", report.LongestRunReadP95, report.LongestRunReadMax)
		}
		if report.SourceStatements == 0 || report.LongestSourceStatement <= 0 || report.ScratchWrites <= 0 {
			t.Errorf("the copy reports %d source statements, the longest %v, and %v of scratch writes; want each above zero",
				report.SourceStatements, report.LongestSourceStatement, report.ScratchWrites)
		}
		afterCheck := copiedTableFiles(t, copied)
		for _, table := range copiedTables {
			if atFirstCall[table] != beforeCopy[table] {
				t.Errorf("%s was rewritten before the pass, from file %d to %d, which needs disk room for a second copy of it", table, beforeCopy[table], atFirstCall[table])
			}
			if afterCheck[table] == atFirstCall[table] {
				t.Errorf("%s was not rewritten after the pass (file %d at its first call and after), want the storage reading after the pass to follow a rewrite", table, afterCheck[table])
			}
		}
	})

	t.Run("every variable-size column counts toward each source copy batch", func(t *testing.T) {
		t.Parallel()
		mapped := storetest.Open(t)
		document := seedDocument(t, mapped, "MAP", "MAP-1", 1, "mapped")
		texts := []string{fileVersion, "The older text.\n", "The newest text.\n"}
		writeVersions(t, mapped, document, texts)
		convertToDelta(t, mapped, document, 2, texts[2], texts[1])
		recordTaskRuns(t, mapped, document)
		if _, err := mapped.Pool.Exec(ctx, `
			update artifact_versions
			   set summary = 'Version ' || number, doc_update_row = '7410', document_token = 'token ' || number,
			       authors = jsonb_build_array(jsonb_build_object('kind', 'user', 'id', 'author ' || number))
			 where artifact_id = $1::uuid`, document); err != nil {
			t.Fatalf("write the summary, authors and render stamp of each version: %v", err)
		}
		if err := pgx.BeginFunc(ctx, mapped.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				update artifact_versions
				   set project_key = 'MAP', owner = 'owner ' || number, parties = array['person:party ' || number],
				       writer_project = 'WRITER', writer_person = 'person ' || number, writer_origin = 'origin', recipient_project = 'RECIPIENT'
				 where artifact_id = $1::uuid`, document); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				update artifact_version_forms f
				   set project_key = 'MAP', owner = 'owner ' || v.number, parties = array['person:party ' || v.number],
				       word_pieces = array[v.number]::smallint[], word_starts = array[v.number]::smallint[]
				  from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid`, document)
			return err
		}); err != nil {
			t.Fatalf("write whose row each version and its form is and the form's pieces, past the triggers: %v", err)
		}

		const versionRows = `
			  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid`
		stored := variableBytes(t, mapped, "('artifact_versions', 'v'), ('artifact_version_forms', 'f')", versionRows, document)
		if _, err := mapped.Pool.Exec(ctx, `
			with sized as (select v.id, `+stored+` as bytes`+versionRows+`)
			update artifact_versions v
			   set summary = v.summary || repeat('s', ((select max(bytes) from sized) - sized.bytes)::integer)
			  from sized where sized.id = v.id`, document); err != nil {
			t.Fatalf("pad the summaries until each version row stores the same bytes: %v", err)
		}
		var rowBytes, largestRow int64
		if err := mapped.Pool.QueryRow(ctx, `select min(`+stored+`), max(`+stored+`)`+versionRows, document).Scan(&rowBytes, &largestRow); err != nil {
			t.Fatalf("measure the stored bytes of each version row: %v", err)
		}
		if rowBytes != largestRow {
			t.Fatalf("stored row bytes range from %d to %d, want equal row sizes", rowBytes, largestRow)
		}
		facts := readFacts(t, mapped.Pool, document)
		for number := 2; number <= 3; number++ {
			if got, want := deref(facts[number].taskRunStarts), fmt.Sprintf(`{"review": 1, "verify": %d}`, number); got != want {
				t.Fatalf("source version %d task run starts = %s, want %s", number, got, want)
			}
		}
		for _, batch := range []struct {
			name  string
			bytes int64
			want  [][2]int
		}{
			{"one row fits exactly", rowBytes, [][2]int{{1, 1}, {2, 2}, {3, 3}}},
			{"one oversized row still copies", rowBytes - 1, [][2]int{{1, 1}, {2, 2}, {3, 3}}},
			{"two rows are one byte too large", 2*rowBytes - 1, [][2]int{{1, 1}, {2, 2}, {3, 3}}},
			{"two rows fit exactly", 2 * rowBytes, [][2]int{{1, 2}, {3, 3}}},
		} {
			t.Run(batch.name, func(t *testing.T) {
				windows := copyWindows(t, mapped, versionBatch, batch.bytes, map[string]map[int]versionFacts{document: facts})[document]
				if fmt.Sprint(windows) != fmt.Sprint(batch.want) {
					t.Errorf("source copy windows with BatchBytes %d = %v, want %v for rows of %d stored bytes each", batch.bytes, windows, batch.want, rowBytes)
				}
			})
		}
		t.Run("a source whose rows do not say whose they are still copies", func(t *testing.T) {
			if _, err := mapped.Pool.Exec(ctx, `
				alter table artifact_versions drop column project_key cascade, drop column owner cascade, drop column parties cascade,
					drop column writer_project cascade, drop column writer_person cascade, drop column writer_origin cascade,
					drop column recipient_project cascade;
				alter table artifact_version_forms drop column project_key cascade, drop column owner cascade, drop column parties cascade`); err != nil {
				t.Fatalf("remove whose rows they are from the source schema: %v", err)
			}
			copyWindows(t, mapped, versionBatch, rowBytes, map[string]map[int]versionFacts{document: facts})
		})
		t.Run("a source without task run starts still copies", func(t *testing.T) {
			if _, err := mapped.Pool.Exec(ctx, `alter table artifact_version_forms drop column task_run_starts`); err != nil {
				t.Fatalf("remove task run starts from the source schema: %v", err)
			}
			legacyFacts := map[int]versionFacts{}
			for number, fact := range facts {
				fact.taskRunStarts = nil
				legacyFacts[number] = fact
			}
			copyWindows(t, mapped, versionBatch, rowBytes, map[string]map[int]versionFacts{document: legacyFacts})
		})
	})

	t.Run("a source with folded versions copies their sections in batches of the stored bytes", func(t *testing.T) {
		t.Parallel()
		sectioned := storetest.Open(t)
		document := seedDocument(t, sectioned, "FLD", "FLD-1", 1, "sections")
		var knots strings.Builder
		for i := range 300 {
			fmt.Fprintf(&knots, "knot%d ", i)
		}
		texts := distinctTexts("sections", 101)
		for i := range texts {
			texts[i] += knots.String()
		}
		writeVersions(t, sectioned, document, texts)
		storetest.MakeVersionWords(t, sectioned)
		facts := map[string]map[int]versionFacts{document: readFacts(t, sectioned.Pool, document)}
		noSpecs := func(context.Context, pgx.Tx, string, []int) (func(context.Context) error, error) {
			return func(context.Context) error { return nil }, nil
		}
		folded, err := versions.Fold(ctx, sectioned.Pool, docs.TryLockDocumentRoom, noSpecs, versions.DefaultFoldLimits, passLogger(t))
		if err != nil || folded.Versions != 100 {
			t.Fatalf("the fold of the source's 100 old versions reports %+v, %v", folded, err)
		}
		storetest.PastTheTriggers(t, sectioned, "write whose row each section is", `update artifact_version_sections set owner = 'owner', parties = array['person:party']`)
		const sectionRows = `
			  from artifact_version_sections s
			 where s.artifact_id = $1::uuid`
		stored := variableBytes(t, sectioned, "('artifact_version_sections', 's')", sectionRows, document)
		var twoSections int64
		if err := sectioned.Pool.QueryRow(ctx, `select sum(`+stored+`)::bigint`+sectionRows+` and s.section in (1, 21)`, document).Scan(&twoSections); err != nil {
			t.Fatalf("measure the stored bytes of the first two sections: %v", err)
		}
		for _, batch := range []struct {
			name  string
			bytes int64
			first [2]int
		}{
			{"two sections fit exactly", twoSections, [2]int{1, 21}},
			{"two sections are one byte too large", twoSections - 1, [2]int{1, 1}},
		} {
			t.Run(batch.name, func(t *testing.T) {
				windows := copyWindows(t, sectioned, sectionBatch, batch.bytes, facts)[document]
				if len(windows) == 0 || windows[0] != batch.first {
					t.Errorf("source copy windows of the sections with BatchBytes %d = %v, want the first to be %v for two sections of %d stored bytes", batch.bytes, windows, batch.first, twoSections)
				}
			})
		}
	})

	t.Run("large metadata splits a document into several source copy batches", func(t *testing.T) {
		t.Parallel()
		large := storetest.Open(t)
		documents := map[string]string{}
		facts := map[string]map[int]versionFacts{}
		for column, value := range map[string]string{
			"summary": `number || long.digits`,
			"authors": `jsonb_build_array(jsonb_build_object('kind', 'user', 'id', number || long.digits))`,
		} {
			document := seedDocument(t, large, "LARGE", "LARGE-1", 1, column)
			for number := 1; number <= 3; number++ {
				insertWholeVersion(t, large, document, number, "", 1)
			}
			if _, err := large.Pool.Exec(ctx, `
				update artifact_versions set `+column+` = `+value+`
				  from (select string_agg(md5(n::text), '') as digits from generate_series(1, 100) n) long
				 where artifact_id = $1::uuid`, document); err != nil {
				t.Fatalf("write a large %s on each version: %v", column, err)
			}
			documents[column], facts[document] = document, readFacts(t, large.Pool, document)
		}
		windows := copyWindows(t, large, versionBatch, 4<<10, facts)
		for column, document := range documents {
			t.Run(column, func(t *testing.T) {
				if want := [][2]int{{1, 1}, {2, 2}, {3, 3}}; fmt.Sprint(windows[document]) != fmt.Sprint(want) {
					t.Errorf("source copy windows of three versions with a large %s = %v, want %v", column, windows[document], want)
				}
			})
		}
	})

	t.Run("a document whose own text passes MaxTextBytes is left out and the next one copied", func(t *testing.T) {
		t.Parallel()
		var plainBytes int64
		if err := source.Pool.QueryRow(ctx, `select pg_catalog.sum(pg_catalog.octet_length(markdown))::bigint from artifact_versions where artifact_id = $1::uuid`, plain).Scan(&plainBytes); err != nil {
			t.Fatalf("read the text bytes of the document plain: %v", err)
		}
		bounded := options
		bounded.MaxTextBytes, bounded.MinVersions = plainBytes, 16
		report, err := check(t, source, bounded, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if report.Candidates != 2 || report.LeftOutForSize != 1 || report.Documents != 1 || report.Versions != 16 {
			t.Errorf("the check copied %d documents of %d versions of %d candidates, leaving %d out for size; want 1 of 16 of 2, leaving out run, whose 20 versions pass %d bytes of text on their own",
				report.Documents, report.Versions, report.Candidates, report.LeftOutForSize, plainBytes)
		}
	})

	t.Run("a source that holds delta rows copies each with the base a later batch reads", func(t *testing.T) {
		t.Parallel()
		packed := storetest.Open(t)
		document := seedDocument(t, packed, "PACKED", "PACKED-1", 1, "packed")
		for n := 1; n <= 30; n++ {
			insertWholeVersion(t, packed, document, n, repackText("packed", n), 1)
		}
		recordTaskRuns(t, packed, document)
		passToTheEnd(t, packed, versions.DefaultPassLimits)
		before := storedForms(t, packed.Pool, document)
		if before[1].form != "delta" || before[30].form != "whole" {
			t.Fatalf("the source's pass left version 1 %+v and version 30 %+v, want a delta and the whole top", before[1], before[30])
		}
		packedOptions := options
		packedOptions.MinVersions = 30
		numbers := make([]int, 30)
		for i := range numbers {
			numbers[i] = i + 1
		}
		facts := readFacts(t, packed.Pool, document)
		for _, number := range numbers {
			if got, want := deref(facts[number].taskRunStarts), fmt.Sprintf(`{"review": 1, "verify": %d}`, number); got != want {
				t.Fatalf("source version %d task run starts = %s, want %s", number, got, want)
			}
		}
		read := false
		report, err := check(t, packed, packedOptions, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				if !read {
					requireFacts(t, scratch.Pool, document, facts)
					read = true
					texts, err := versions.Texts(ctx, scratch.Pool, document, numbers)
					if err != nil {
						t.Errorf("read the copy's versions before any pass: %v", err)
					}
					for _, n := range numbers {
						if texts[n].Text != repackText("packed", n) {
							t.Errorf("the copy's version %d does not read as the source wrote it", n)
						}
					}
				}
				result, err := versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
				requireFacts(t, scratch.Pool, document, facts)
				return result, err
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if report.Versions != 30 || len(report.Differing) != 0 || report.DigestBefore == "" || report.DigestAfter != report.DigestBefore {
			t.Errorf("the check copied %d versions, want 30, and its manifests read %q before and %q after, differing %v",
				report.Versions, report.DigestBefore, report.DigestAfter, report.Differing)
		}
	})

	t.Run("a version without its search words in the source gets them in the copy, so the pass ends", func(t *testing.T) {
		t.Parallel()
		waiting := storetest.Open(t)
		document := seedDocument(t, waiting, "REPACK", "REPACK-1", 1, "waiting")
		for n := 1; n <= 4; n++ {
			insertWholeVersion(t, waiting, document, n, repackText("waiting", n), 1)
		}
		if _, err := waiting.Pool.Exec(ctx, `
			alter table artifact_versions disable trigger user;
			update artifact_versions set search = null where number in (2, 4);
			alter table artifact_versions enable trigger user`); err != nil {
			t.Fatalf("take the words of two versions out: %v", err)
		}
		lone := options
		lone.MinVersions = 4
		calls, without := 0, -1
		report, err := check(t, waiting, lone, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				if calls++; calls > 20 {
					return versions.PassReport{}, errors.New("the pass still owes the document after 20 calls")
				}
				if err := scratch.Pool.QueryRow(ctx, `
					select count(*) from artifact_versions
					 where markdown is not null and search is distinct from document_version_words(markdown)`).Scan(&without); err != nil {
					return versions.PassReport{}, err
				}
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if without != 0 || report.Changed == 0 || report.OldFormAfter != 0 || len(report.Differing) != 0 {
			t.Errorf("%d copied versions stand without their words, the pass changed %d rows and left %d, differing %v; want every version with its words, each old-form row changed and none left",
				without, report.Changed, report.OldFormAfter, report.Differing)
		}
	})

	t.Run("a pass that writes nothing leaves old-form rows and is an error", func(t *testing.T) {
		t.Parallel()
		report, err := check(t, source, options, func(*store.Store) func(context.Context) (versions.PassReport, error) {
			return func(context.Context) (versions.PassReport, error) { return versions.PassReport{}, nil }
		})
		if err == nil {
			t.Fatalf("RepackCheck with a pass that writes nothing answered no error: %+v", report)
		}
		if report.OldFormAfter == 0 || report.OldFormAfter != report.OldFormBefore {
			t.Errorf("a pass that writes nothing left %d rows in the old form of %d, want all of them", report.OldFormAfter, report.OldFormBefore)
		}
	})

	t.Run("a pass that deletes a version is named in Differing", func(t *testing.T) {
		t.Parallel()
		deleted := false
		report, err := check(t, source, options, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				if !deleted {
					if _, err := scratch.Pool.Exec(ctx, `
						with gone as (delete from artifact_versions where artifact_id = $1::uuid and number = 1 returning id)
						delete from artifact_version_forms f using gone where f.version_id = gone.id`, plain); err != nil {
						return versions.PassReport{}, err
					}
					deleted = true
				}
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
			}
		})
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if want := []string{plain + " 1"}; fmt.Sprint(report.Differing) != fmt.Sprint(want) {
			t.Errorf("Differing is %q, want %q, the version the pass deleted", report.Differing, want)
		}
		if report.DigestAfter == report.DigestBefore {
			t.Errorf("the digest after the deletion is the digest before, %s", report.DigestBefore)
		}
	})

	t.Run("a selection of fewer versions than MinVersions is refused", func(t *testing.T) {
		t.Parallel()
		called := false
		short := options
		short.MinVersions = 37
		_, err := check(t, source, short, func(*store.Store) func(context.Context) (versions.PassReport, error) {
			return func(context.Context) (versions.PassReport, error) {
				called = true
				return versions.PassReport{}, nil
			}
		})
		if err == nil || called {
			t.Fatalf("RepackCheck of 36 versions with MinVersions 37 answered %v, with the pass called: %t; want a refusal before any pass", err, called)
		}
	})

	t.Run("a copy that holds fewer versions than MinVersions is refused before any pass", func(t *testing.T) {
		t.Parallel()
		shrinking := storetest.Open(t)
		document := seedDocument(t, shrinking, "SHRINK", "SHRINK-1", 1, "shrink")
		for n := 1; n <= 36; n++ {
			insertWholeVersion(t, shrinking, document, n, repackText("shrink", n), 1)
		}
		deleted := &beforeSourceRead{marker: "order by v.number", act: func() {
			if _, err := shrinking.Pool.Exec(ctx, `
				with gone as (delete from artifact_versions where artifact_id = $1::uuid and number = 5 returning id)
				delete from artifact_version_forms f using gone where f.version_id = gone.id`, document); err != nil {
				t.Fatalf("delete version 5 after the selection read 36 versions: %v", err)
			}
		}}
		called := false
		_, err := checkTraced(t, shrinking, options, deleted, func(*store.Store) func(context.Context) (versions.PassReport, error) {
			return func(context.Context) (versions.PassReport, error) {
				called = true
				return versions.PassReport{}, nil
			}
		})
		if !deleted.ran {
			t.Fatal("no read of a document's version sizes ran on the source, so no version was deleted between the selection and the copy")
		}
		if err == nil || called || !strings.Contains(err.Error(), "the copy holds 35 versions") {
			t.Fatalf("RepackCheck of a copy of 35 versions, one deleted after the selection read 36, with MinVersions 36 answered %v, with the pass called: %t; want a refusal naming the 35 copied before any pass", err, called)
		}
	})

	t.Run("a version written after the copy reads a document's sizes is left out of the copy", func(t *testing.T) {
		t.Parallel()
		growing := storetest.Open(t)
		document := seedDocument(t, growing, "GROW", "GROW-1", 1, "grow")
		for n := 1; n <= 36; n++ {
			insertWholeVersion(t, growing, document, n, repackText("grow", n), 1)
		}
		added := &beforeSourceRead{marker: "t.number between", act: func() {
			insertWholeVersion(t, growing, document, 37, repackText("grow", 37), 1)
		}}
		report, err := checkTraced(t, growing, options, added, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
			}
		})
		if !added.ran {
			t.Fatal("no batch of versions was read on the source, so no version was written between the read of the sizes and the copy")
		}
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if report.Versions != 36 {
			t.Errorf("the copy holds %d versions, want the 36 the read of the sizes named, with version 37, written after that read, left out", report.Versions)
		}
	})

	t.Run("a version written after the selection, before the read of a document's sizes, is left out of the copy", func(t *testing.T) {
		t.Parallel()
		growing := storetest.Open(t)
		document := seedDocument(t, growing, "SIZE", "SIZE-1", 1, "size")
		for n := 1; n <= 36; n++ {
			insertWholeVersion(t, growing, document, n, repackText("size", n), 1)
		}
		added := &beforeSourceRead{marker: "order by v.number", act: func() {
			insertWholeVersion(t, growing, document, 37, repackText("size", 37), 1)
		}}
		report, err := checkTraced(t, growing, options, added, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
				return versions.Pass(ctx, scratch.Pool, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, logger)
			}
		})
		if !added.ran {
			t.Fatal("no read of a document's version sizes ran on the source, so no version was written between the selection and that read")
		}
		if err != nil {
			t.Fatalf("RepackCheck: %v", err)
		}
		if report.Versions != 36 {
			t.Errorf("the copy holds %d versions, want the 36 the selection read, with version 37, written after it, left out", report.Versions)
		}
	})

	t.Run("a copy with a delta whose base the copy lacks is refused before any pass", func(t *testing.T) {
		t.Parallel()
		demoted := storetest.Open(t)
		document := seedDocument(t, demoted, "DEMOTE", "DEMOTE-1", 1, "demote")
		for n := 1; n <= 36; n++ {
			insertWholeVersion(t, demoted, document, n, repackText("demote", n), 1)
		}
		turned := &beforeSourceRead{marker: "t.number between", act: func() {
			insertWholeVersion(t, demoted, document, 37, repackText("demote", 37), 1)
			convertToDelta(t, demoted, document, 36, repackText("demote", 37), repackText("demote", 36))
		}}
		called := false
		_, err := checkTraced(t, demoted, options, turned, func(*store.Store) func(context.Context) (versions.PassReport, error) {
			return func(context.Context) (versions.PassReport, error) {
				called = true
				return versions.PassReport{}, nil
			}
		})
		if !turned.ran {
			t.Fatal("no batch of versions was read on the source, so no version was turned into a delta between the selection and the copy")
		}
		if want := "the copy cannot read version " + document + " 36 before the pass"; err == nil || called || !strings.Contains(err.Error(), want) {
			t.Fatalf("RepackCheck of a copy whose version 36 is a delta against version 37, written after the selection, answered %v, with the pass called: %t; want a refusal holding %q before any pass", err, called, want)
		}
	})
}

// TestTheRepackCheckRefusesASourceWhoseRowPoliciesHoldItsRole: PostgreSQL answers a role that row
// policies hold with fewer rows and no error, so RepackCheck refuses one before any pass, naming the
// role and the table, whether the policies held it from the start or came to hold it during the
// copy. The tables' owner and a role with BYPASSRLS are held by none, and their copy has every
// version.
func TestTheRepackCheckRefusesASourceWhoseRowPoliciesHoldItsRole(t *testing.T) {
	t.Parallel()
	const rowVersions = 3
	reads := "grant select on public.artifacts, public.artifact_versions, public.artifact_version_forms, public.artifact_version_sections to %[1]s"
	owns := "alter table public.artifacts owner to %[1]s; alter table public.artifact_versions owner to %[1]s; alter table public.artifact_version_forms owner to %[1]s; alter table public.artifact_version_sections owner to %[1]s"
	const forceVersions = "alter table public.artifact_versions force row level security"
	for _, source := range []struct{ name, attribute, setup, during, heldOn string }{
		{name: "the tables' owner", attribute: "nobypassrls", setup: owns},
		{name: "a role with BYPASSRLS", attribute: "bypassrls", setup: reads},
		{name: "a role that reads under the policies", attribute: "nobypassrls", setup: reads, heldOn: "artifacts"},
		{name: "the owner of a table that forces row security on it", attribute: "nobypassrls", setup: owns + "; " + forceVersions, heldOn: "artifact_versions"},
		{name: "an owner on whom a table forces row security during the copy", attribute: "nobypassrls", setup: owns, during: forceVersions, heldOn: "artifact_versions"},
	} {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, scratch := storetest.Open(t), storetest.Open(t)
			document := seedDocument(t, database, "HELD", "HELD-1", 1, "held")
			for n := 1; n <= rowVersions; n++ {
				insertWholeVersion(t, database, document, n, repackText("held", n), 1)
			}
			execute := func(statement string) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			role := fmt.Sprintf("repack_source_%x", rand.Uint64())
			execute("create role " + role + " nologin nosuperuser " + source.attribute)
			t.Cleanup(func() {
				execute("reassign owned by " + role + " to session_user; drop owned by " + role + "; drop role " + role)
			})
			execute(fmt.Sprintf(source.setup, role))

			during := &beforeSourceRead{marker: "t.number between", act: func() {
				if source.during != "" {
					execute(source.during)
				}
			}}
			connect := func(ctx context.Context) (*pgx.Conn, error) {
				config, err := pgx.ParseConfig(database.Pool.Config().ConnString())
				if err != nil {
					return nil, err
				}
				config.RuntimeParams["role"], config.Tracer = role, during
				return pgx.ConnectConfig(ctx, config)
			}
			conn, err := pgx.Connect(ctx, scratch.Pool.Config().ConnString())
			if err != nil {
				t.Fatalf("connect to the scratch database: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			passed := false
			report, err := versions.RepackCheck(ctx, connect, conn, versions.RepackCheckOptions{
				Documents: 1, MinVersions: rowVersions, MaxTextBytes: 1 << 30, BatchBytes: 1 << 20, StopAfterCalls: 1,
			}, func(ctx context.Context) (versions.PassReport, error) {
				passed = true
				return versions.Pass(ctx, scratch.Pool, func(context.Context, versions.Querier) ([]string, error) { return nil, nil },
					store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, slog.New(slog.DiscardHandler))
			})
			if source.heldOn == "" {
				if err != nil || !passed || report.Versions != rowVersions || len(report.Differing) != 0 {
					t.Fatalf("RepackCheck copied %d versions, differing %v, with the pass called: %t, and answered %v; want all %d copied and kept", report.Versions, report.Differing, passed, err, rowVersions)
				}
				return
			}
			if during.ran != (source.during != "") {
				t.Fatalf("a batch of versions was read on the source: %t, want %t", during.ran, source.during != "")
			}
			want := "the row policies of the source's public." + source.heldOn + " hold the role " + role
			if err == nil || passed || !strings.Contains(err.Error(), want) {
				t.Fatalf("RepackCheck answered %v, with the pass called: %t; want a refusal holding %q before any pass", err, passed, want)
			}
		})
	}
}
