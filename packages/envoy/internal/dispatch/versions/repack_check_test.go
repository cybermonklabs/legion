package versions_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
// artifact_version_forms before the pass, and rewrites each after it.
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
		conn, err := pgx.Connect(ctx, scratch.Pool.Config().ConnString())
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
			return pgx.ConnectConfig(ctx, config)
		}
		for _, limit := range repackScratchLimits {
			if before := sessionLimit(t, conn, limit.name, "on the scratch session before RepackCheck"); before != limit.set {
				t.Fatalf("%s = %s on the scratch session before RepackCheck, want %s, which the role in the scratch database sets, or this test reads nothing", limit.name, before, limit.set)
			}
		}
		report, err := versions.RepackCheck(ctx, connect, conn, options, pass(scratch))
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
				return versions.Pass(ctx, scratch.Pool, noGate, versions.PassLimits{Documents: 1, Rows: 3, TextBytes: 1 << 20}, logger)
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

	t.Run("task run starts count toward each source copy batch", func(t *testing.T) {
		t.Parallel()
		mapped := storetest.Open(t)
		document := seedDocument(t, mapped, "MAP", "MAP-1", 1, "mapped")
		for number := 1; number <= 3; number++ {
			insertWholeVersion(t, mapped, document, number, "", 1)
		}
		recordTaskRuns(t, mapped, document)
		facts := readFacts(t, mapped.Pool, document)
		for number := 1; number <= 3; number++ {
			if got, want := deref(facts[number].taskRunStarts), fmt.Sprintf(`{"review": 1, "verify": %d}`, number); got != want {
				t.Fatalf("source version %d task run starts = %s, want %s", number, got, want)
			}
		}
		var rowBytes, largestRow, withoutMaps int64
		if err := mapped.Pool.QueryRow(ctx, `
			select min(pg_column_size(f.task_run_starts)::bigint + coalesce(pg_column_size(v.search)::bigint, 0)),
			       max(pg_column_size(f.task_run_starts)::bigint + coalesce(pg_column_size(v.search)::bigint, 0)),
			       sum(coalesce(pg_column_size(v.search)::bigint, 0))
			  from artifact_versions v join artifact_version_forms f on f.version_id = v.id
			 where v.artifact_id = $1::uuid`, document).Scan(&rowBytes, &largestRow, &withoutMaps); err != nil {
			t.Fatalf("measure stored bytes of the empty versions and their task maps: %v", err)
		}
		if rowBytes != largestRow || rowBytes <= 1 || withoutMaps >= rowBytes-1 {
			t.Fatalf("stored row bytes range from %d to %d, with %d bytes across all rows without maps; want equal row sizes above the unmapped total", rowBytes, largestRow, withoutMaps)
		}
		for _, batch := range []struct {
			name  string
			bytes int64
			want  [][2]int
		}{
			{"one row fits exactly", rowBytes, [][2]int{{1, 1}, {2, 2}, {3, 3}}},
			{"one oversized row still copies", rowBytes - 1, [][2]int{{1, 1}, {2, 2}, {3, 3}}},
			{"two rows fit exactly", 2 * rowBytes, [][2]int{{1, 2}, {3, 3}}},
		} {
			t.Run(batch.name, func(t *testing.T) {
				bounded := options
				bounded.MinVersions, bounded.BatchBytes = 3, batch.bytes
				var windows [][2]int
				tracer := &beforeSourceRead{marker: "t.number between", observe: func(data pgx.TraceQueryStartData) {
					if len(data.Args) != 3 || data.Args[0] != document {
						t.Fatalf("source copy batch arguments = %v, want the mapped document and two version bounds", data.Args)
					}
					start, startOK := data.Args[1].(int)
					last, lastOK := data.Args[2].(int)
					if !startOK || !lastOK {
						t.Fatalf("source copy batch bounds = %v, want integer version numbers", data.Args[1:])
					}
					windows = append(windows, [2]int{start, last})
				}}
				read := false
				report, err := checkTraced(t, mapped, bounded, tracer, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
					return func(ctx context.Context) (versions.PassReport, error) {
						read = true
						requireFacts(t, scratch.Pool, document, facts)
						result, err := versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
						requireFacts(t, scratch.Pool, document, facts)
						return result, err
					}
				})
				if err != nil {
					t.Fatalf("RepackCheck: %v", err)
				}
				if fmt.Sprint(windows) != fmt.Sprint(batch.want) {
					t.Errorf("source copy windows with BatchBytes %d = %v, want %v including stored task map bytes", batch.bytes, windows, batch.want)
				}
				if !read || report.Documents != 1 || report.Versions != 3 || len(report.Differing) != 0 {
					t.Errorf("copy read %t, documents %d, versions %d, differing %v; want all three mapped versions copied and preserved", read, report.Documents, report.Versions, report.Differing)
				}
			})
		}
		t.Run("a source without task run starts still copies", func(t *testing.T) {
			if _, err := mapped.Pool.Exec(ctx, `alter table artifact_version_forms drop column task_run_starts`); err != nil {
				t.Fatalf("remove task run starts from the source schema: %v", err)
			}
			legacyFacts := map[int]versionFacts{}
			for number, fact := range facts {
				fact.taskRunStarts = nil
				legacyFacts[number] = fact
			}
			bounded := options
			bounded.MinVersions, bounded.BatchBytes = 3, rowBytes
			read := false
			report, err := check(t, mapped, bounded, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
				return func(ctx context.Context) (versions.PassReport, error) {
					read = true
					requireFacts(t, scratch.Pool, document, legacyFacts)
					return versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
				}
			})
			if err != nil {
				t.Fatalf("RepackCheck of a source without task run starts: %v", err)
			}
			if !read || report.Versions != 3 || len(report.Differing) != 0 {
				t.Errorf("legacy copy read %t, versions %d, differing %v; want three preserved versions", read, report.Versions, report.Differing)
			}
		})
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
				return versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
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
				result, err := versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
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
				return versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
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
				return versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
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
				return versions.Pass(ctx, scratch.Pool, noGate, versions.DefaultPassLimits, logger)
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
