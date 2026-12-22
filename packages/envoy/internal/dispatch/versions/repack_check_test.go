package versions_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// repackMarker is a word every version text of the repack check's source holds, so a report or an
// error that printed a text would show it.
const repackMarker = "zanzibar"

// repackText is version n of the document named name: about 2 KB of lines, of which only the
// heading changes with n, so a whole text weighs far more than a delta between two of them.
func repackText(name string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s %s %d\n\n", name, repackMarker, n)
	for line := range 40 {
		fmt.Fprintf(&b, "Line %d of %s holds the words %x and %x.\n", line, name, line*7919, line*104729)
	}
	return b.String()
}

// passDone is whether the version pass owes the scratch database nothing: no owed mark is left and
// its sweep has finished.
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

// TestTheRepackCheckNamesWhatAPassBreaks: RepackCheck copies the documents with the most versions
// from a source, read in one read-only transaction, into a scratch database, records a manifest
// of every version, runs the pass it is given, stopping after StopAfterCalls calls and starting
// again, and compares the manifest after. With versions.Pass, cut to 3 rows a call so the stop
// falls mid-way, every old-form row is changed and none is left, and the manifests agree. A pass
// that writes nothing leaves old-form rows, which OldFormAfter counts,
// and the stalled loop is an error; a pass that deletes a version is named in Differing by its
// artifact and number. A selection of fewer versions than MinVersions is refused before any pass.
// No report or error holds a version's text.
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

	// check runs RepackCheck from source into a scratch database of its own with pass, which it
	// makes from the scratch database's store.
	check := func(t *testing.T, options versions.RepackCheckOptions, pass func(scratch *store.Store) func(context.Context) (versions.PassReport, error)) (versions.RepackCheckReport, error) {
		t.Helper()
		scratch := storetest.Open(t)
		conn, err := pgx.Connect(ctx, scratch.Pool.Config().ConnString())
		if err != nil {
			t.Fatalf("connect to the scratch database: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		tx, err := source.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatalf("begin the source's read-only transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		report, err := versions.RepackCheck(ctx, tx, conn, options, pass(scratch))
		printed := fmt.Sprintf("%+v; error: %v", report, err)
		if strings.Contains(printed, repackMarker) {
			t.Errorf("the report or the error holds a version's text: %s", printed)
		}
		t.Logf("RepackCheck: %s", printed)
		return report, err
	}
	options := versions.RepackCheckOptions{Documents: 10, MinVersions: 36, MaxTextBytes: 1 << 30, StopAfterCalls: 2}

	t.Run("versions.Pass changes every old-form row and keeps every version", func(t *testing.T) {
		t.Parallel()
		calls := 0
		stoppedMidway := false
		report, err := check(t, options, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
			return func(ctx context.Context) (versions.PassReport, error) {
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
		if report.Documents != 2 || report.Versions != 36 {
			t.Errorf("the check copied %d documents of %d versions, want 2 of 36", report.Documents, report.Versions)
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
	})

	t.Run("a pass that writes nothing leaves old-form rows and is an error", func(t *testing.T) {
		t.Parallel()
		report, err := check(t, options, func(*store.Store) func(context.Context) (versions.PassReport, error) {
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
		report, err := check(t, options, func(scratch *store.Store) func(context.Context) (versions.PassReport, error) {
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
		_, err := check(t, short, func(*store.Store) func(context.Context) (versions.PassReport, error) {
			return func(context.Context) (versions.PassReport, error) {
				called = true
				return versions.PassReport{}, nil
			}
		})
		if err == nil || called {
			t.Fatalf("RepackCheck of 36 versions with MinVersions 37 answered %v, with the pass called: %t; want a refusal before any pass", err, called)
		}
	})
}
