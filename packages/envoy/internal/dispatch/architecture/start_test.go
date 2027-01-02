package architecture

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startReads makes the mark a process makes as it starts (markStale) and waits for the reads it
// wakes.
func startReads(t *testing.T, importer *Importer) {
	t.Helper()
	importer.markStale(context.Background())
	drainOwed(t, importer)
}

func TestTheStartMarkReadsEverySourceNoAnswerReachedAndGoesOnPastAFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), repos: map[string]*fakeRepo{
		"acme/broken": {commit: commitAcmeBroken, branchMissing: true},
		"legion/ops":  {commit: commitOps, files: map[string]string{"ops.md": "---\ntitle: Operations\n---\nRunbooks.\n"}},
	}}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'acme/broken', 'main', 11, '{"kind":"user","id":"alice"}'),
			('OPS', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed sources: %v", err)
	}

	startReads(t, importer)

	rows, err := database.Pool.Query(ctx, `
		select concat_ws(' ', project_key, repo, coalesce(last_commit, '-'), case when last_error is null then 'ok' else 'failed' end,
		                 (select count(*) from components c where c.project_key = s.project_key and c.source_id = s.id))
		from architecture_sources s order by project_key, id
	`)
	if err != nil {
		t.Fatalf("read sources: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read sources: %v", err)
	}
	want := []string{
		"CORE legion/arch " + commitOne + " ok 3",
		"CORE acme/broken - failed 0",
		"OPS legion/ops " + commitOps + " ok 1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after the start mark's reads = %#v\nwant %#v", got, want)
	}
	requireNothingOwed(t, database, "the start mark's reads")
}

func TestRunWakesOwedReadsAtTheNextUTCBoundary(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	importer, _, database, heads := countedProcesses(t, branch)
	startReads(t, importer)
	if got := heads.heads.Load(); got != 1 {
		t.Fatalf("the first import made %d head reads; want 1", got)
	}

	boundary := time.Date(2026, time.December, 30, 12, 5, 0, 0, time.UTC)
	ticks := clocktest.New(boundary.Add(-15 * time.Second))
	importer.Clock = ticks
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, importer)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	armed := ticks.AwaitArmed(t, "Run's startup timers", 2)
	if !slices.ContainsFunc(armed, boundary.Equal) {
		t.Fatalf("Run armed timers at %v; want an owed-read wake at UTC boundary %s", armed, boundary.Format(time.RFC3339))
	}
	waitForPushWorkers(t, importer)

	branch.moveHead(commitTwo)
	if _, err := database.Pool.Exec(t.Context(), `
		update architecture_sources set read_owed_at = now(), read_retry_at = now(), read_marks = read_marks + 1
		where project_key = 'CORE' and repo = $1
	`, archRepo); err != nil {
		t.Fatalf("make the source due when the fake worker clock reaches the boundary: %v", err)
	}
	ticks.Set(boundary)
	testwait.Until(t, "the boundary wake to read the source", func() (int64, bool) {
		got := heads.heads.Load()
		return got, got >= 2
	})
	waitForPushWorkers(t, importer)
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("after the boundary wake there were %d head reads, want 2, the import and one wake", got)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the boundary wake stored %q, want %q", got, commitTwo)
	}
	requireNothingOwed(t, database, "the boundary wake")
}

var writeStatement = regexp.MustCompile(`(?is)^\s*(insert|update|delete)\b`)

var transactionStatement = regexp.MustCompile(`(?is)^\s*(begin|commit|rollback)\b`)

var touchStatement = regexp.MustCompile(`(?is)^\s*update\s+architecture_sources\s+set\s+last_sync_at\s*=\s*now\(\),\s*last_commit\s*=\s*\$5\b`)

var mapReadStatement = regexp.MustCompile(`(?is)^\s*update\s+ci_check_map_heads\b`)

var claimStatement = regexp.MustCompile(`(?is)^\s*update\s+architecture_sources\s+s\s+set\s+read_claim\s*=`)

// Reads of owed sources whose heads have not moved, as after pushes a stopped process never read,
// must stay cheap: they fetch no tree and no blob, append no event, and write each source's
// freshness stamp once (touch) and its repository's CI checks map read once, besides the claims
// that take each source, each claim and each stamp in a transaction of its own, and nothing else -
// here over three sources of two projects, each of its own repository, read through a pool of its
// own whose every statement is recorded.
func TestReadsOverUnchangedHeadsFetchNothingAndTouchEachSourceOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), repos: map[string]*fakeRepo{
		"acme/infra": {commit: commitInfraOne, files: map[string]string{"infra.md": "---\ntitle: Infrastructure\n---\nClusters.\n"}},
		"legion/ops": {commit: commitOps, files: map[string]string{"ops.md": "---\ntitle: Operations\n---\nRunbooks.\n"}},
	}}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'acme/infra', 'main', 11, '{"kind":"user","id":"alice"}'),
			('OPS', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed sources: %v", err)
	}
	startReads(t, importer)
	var imported int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_sources where last_commit is not null and last_error is null`).Scan(&imported); err != nil || imported != 3 {
		t.Fatalf("%d of 3 sources imported by the first reads (err %v); the reads under test need every source current", imported, err)
	}
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_owed_at = now(), read_marks = read_marks + 1`); err != nil {
		t.Fatalf("mark every source as a push does: %v", err)
	}
	trees, blobs := fake.reads()
	eventsBefore := projectEvents(t, database)
	var lastSync string
	if err := database.Pool.QueryRow(ctx, `select max(last_sync_at)::text from architecture_sources`).Scan(&lastSync); err != nil {
		t.Fatalf("read last_sync_at: %v", err)
	}

	recorder := &storetest.StatementRecorder{}
	traced := NewImporter(&store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}, importer.github, events.NewBroker())
	t.Cleanup(traced.Close)
	drainOwed(t, traced)

	if gotTrees, gotBlobs := fake.reads(); gotTrees != trees || gotBlobs != blobs {
		t.Fatalf("the reads over unchanged heads read %d trees and %d blobs; want none", gotTrees-trees, gotBlobs-blobs)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, eventsBefore) {
		t.Fatalf("the reads over unchanged heads appended events: %v -> %v", eventsBefore, got)
	}
	var fresh int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_sources where last_sync_at > $1::timestamptz`, lastSync).Scan(&fresh); err != nil || fresh != 3 {
		t.Fatalf("%d of 3 sources carry a freshness stamp from the reads over unchanged heads (err %v); want every one", fresh, err)
	}
	requireNothingOwed(t, database, "the reads over unchanged heads")
	touches, mapReads, claims, framing := 0, 0, 0, 0
	for _, sql := range recorder.Statements() {
		switch {
		case touchStatement.MatchString(sql):
			touches++
		case mapReadStatement.MatchString(sql):
			mapReads++
		case claimStatement.MatchString(sql):
			claims++
		case transactionStatement.MatchString(sql):
			framing++
		case writeStatement.MatchString(sql):
			t.Errorf("the reads over unchanged heads ran a write other than a claim, the freshness stamp and the map read: %s", strings.TrimSpace(sql))
		}
	}
	if touches != 3 || mapReads != 3 || claims < 3 {
		t.Fatalf("the reads over unchanged heads stamped freshness %d times, wrote %d map reads and ran %d claims over 3 sources; want 3, 3 and at least 3", touches, mapReads, claims)
	}
	if framing != 2*(touches+claims) {
		t.Fatalf("the reads over unchanged heads ran %d transaction statements around %d freshness stamps and %d claims; want each one's own begin and commit and no other transaction", framing, touches, claims)
	}
}

// agedSyncedAt moves the copy of last_sync_at that kept parts carry back with last_sync_at ($1), so
// a read that aged stays the read that kept the parts.
const agedSyncedAt = `read_parts = case when read_parts->>'synced_at' is null then read_parts
	else jsonb_set(read_parts, '{synced_at}', to_jsonb((read_parts->>'synced_at')::timestamptz - $1::interval)) end`

func ageSync(t *testing.T, database *store.Store, age string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = last_sync_at - $1::interval, succeeded_at = succeeded_at - $1::interval,
		    failed_tree_at = failed_tree_at - $1::interval, answered_at = answered_at - $1::interval,
		    `+agedSyncedAt+`
	`, age); err != nil {
		t.Fatalf("age the sources' syncs by %s: %v", age, err)
	}
}

// The start mark reads a source no answer of GitHub reached for a day, one the release before
// marked, and one owed a read since its save or a push; no other: neither one answered within the
// day, however its answer went, nor one GitHub answered with a refusal, nor, while the push
// intake's hold is live, one whose last read refused its notes, however old that read is. With no
// live hold it reads that one once its last answer is a day old, as main reads it at each pass. A
// source whose last read the App's access refused is read once that answer is a day old, the hold
// live or not: a grant that never arrived then costs one read a day, where main reads it at each
// pass.
func TestTheStartMarkReadsOnlyASourceNoAnswerReachedForADayOrOneOwedARead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		arrange func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store)
		read    bool
	}{{
		name: "a source read 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source whose unchanged head a Refresh found 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			if _, err := importer.Sync(context.Background(), "CORE", archRepo); err != nil {
				t.Fatalf("import the source: %v", err)
			}
			if results, err := importer.SyncProject(context.Background(), "CORE"); err != nil || len(results) != 1 || results[0].Err != nil {
				t.Fatalf("refresh the source: %+v, %v", results, err)
			}
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source a push read 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			pushImport(t, importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source a push of its unchanged head found 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			pushImport(t, importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source read 23 hours ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			ageSync(t, database, "23 hours")
		},
	}, {
		name: "a source whose latest read GitHub answered with no branch",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			startReads(t, importer)
			fake.branchMissing = true
			pushImport(t, importer)
		},
	}, {
		name: "a source whose first read refused its notes",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			fake.files = unparsableFiles()
			startReads(t, importer)
		},
	}, {
		name: "a source that synced, then refused its notes at a push",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			startReads(t, importer)
			fake.commit, fake.files = commitBroken, unparsableFiles()
			pushImport(t, importer)
		},
	}, {
		name: "a source whose notes a process of the build before refused",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			fake.files = unparsableFiles()
			importer.ServesBuild(commitOne)
			startReads(t, importer)
			importer.ServesBuild(commitTwo)
		},
	}, {
		name: "a source read 25 hours ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			ageSync(t, database, "25 hours")
		},
		read: true,
	}, {
		name: "a source whose notes failed to parse 25 hours ago, while the push intake's hold is live",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			holdPushIntake(t, importer, database)
			fake.files = unparsableFiles()
			startReads(t, importer)
			ageSync(t, database, "25 hours")
		},
	}, {
		name: "a source whose notes failed to parse 25 hours ago, with no live hold",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			fake.files = unparsableFiles()
			startReads(t, importer)
			ageSync(t, database, "25 hours")
		},
		read: true,
	}, {
		name: "a source whose last read the App's access refused 25 hours ago, while the push intake's hold is live",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			holdPushIntake(t, importer, database)
			startReads(t, importer)
			fake.contents = "none"
			pushImport(t, importer)
			var kind string
			if err := database.Pool.QueryRow(context.Background(),
				`select coalesce(failed_tree_kind, '-') from architecture_sources where project_key = 'CORE'`).Scan(&kind); err != nil || kind != failedAuthority {
				t.Fatalf("the push's read recorded %q (err %v); want %q, a refusal of the App's access", kind, err, failedAuthority)
			}
			fake.contents = ""
			ageSync(t, database, "25 hours")
		},
		read: true,
	}, {
		name: "a source a push of the release before marked",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			if _, err := database.Pool.Exec(context.Background(), `update architecture_sources set succeeded_at = null`); err != nil {
				t.Fatalf("mark the source as the release before does: %v", err)
			}
		},
		read: true,
	}, {
		name: "a source whose notes failed to parse, after a push an importer stopped before importing",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			fake.files = unparsableFiles()
			startReads(t, importer)
			handOverToAStoppedImporter(t, database)
		},
		read: true,
	}, {
		name: "a source read 10 minutes ago, after a push an importer stopped before importing",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			startReads(t, importer)
			ageSync(t, database, "10 minutes")
			handOverToAStoppedImporter(t, database)
		},
		read: true,
	}, {
		name:    "a source never synced",
		arrange: func(*testing.T, *fakeSource, *Importer, *store.Store) {},
		read:    true,
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			row.arrange(t, fake, importer, database)
			installations, heads := fake.lookups()

			startReads(t, importer)

			moreInstallations, moreHeads := fake.lookups()
			want := 0
			if row.read {
				want = 1
			}
			if moreInstallations-installations != want || moreHeads-heads != want {
				t.Fatalf("the start mark's reads looked up %d installations and %d heads; want %d of each",
					moreInstallations-installations, moreHeads-heads, want)
			}
		})
	}
}

// A source whose notes do not parse is read once; no later hourly mark sends GitHub anything for
// it, in the process that recorded the failure or in one of another build started after it, and
// each mark logs the sources it marked.
func TestTheHourlyMarkSendsNothingForARecordedFailureOfTheNotes(t *testing.T) {
	t.Parallel()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	importer.PassLog = slog.New(slog.NewJSONHandler(logged, nil))

	startReads(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the first read the source records %s; want the parse failure", recorded)
	}
	for range 3 {
		requirePassSendsNothing(t, fake, importer, "a later hourly mark")
	}
	ageSync(t, database, "2 hours")
	next := restartedImporter(t, importer).ServesBuild(commitTwo)
	next.PassLog = importer.PassLog
	requirePassSendsNothing(t, fake, next, "the mark of a process of another build, 2 hours after the failure")

	var reads, marks []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		switch line["msg"] {
		case readMessage:
			reads = append(reads, line)
		case staleMarkedMessage:
			marks = append(marks, line)
		}
	}
	if len(reads) != 1 || reads[0]["repo"] != archRepo || reads[0]["github_requests"] == float64(0) {
		t.Fatalf("read lines = %v, want one, for the never-read source the first mark woke", reads)
	}
	if len(marks) != 5 || marks[0]["sources"] != float64(1) {
		t.Fatalf("mark lines = %v, want 5, the first over 1 source", marks)
	}
	for _, line := range marks[1:] {
		if line["sources"] != float64(0) {
			t.Fatalf("a later mark's line = %v, want no source", line)
		}
	}
}

func TestEachReadLogsItsGitHubRequests(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, installationStatus: http.StatusServiceUnavailable}
	importer, database := newImporterFixture(t, fake)
	importer.PassLog = slog.New(slog.NewJSONHandler(logged, nil))
	if _, err := database.Pool.Exec(ctx, `
		insert into architecture_sources
			(project_key, repo, branch, installation_id, created_by, last_sync_at, succeeded_at, answered_at, enabled)
		values ('CORE', 'acme/covered', 'main', 11, '{"kind":"user","id":"alice"}', now(), now(), now(), true),
		       ('CORE', 'acme/disabled', 'main', 11, '{"kind":"user","id":"alice"}', null, null, null, false)
	`); err != nil {
		t.Fatalf("seed read and disabled sources: %v", err)
	}
	startReads(t, importer)

	if installations, heads := fake.lookups(); installations != 1 || heads != 0 {
		t.Fatalf("GitHub saw %d installation requests and %d head requests, want one failed installation request", installations, heads)
	}
	var reads, marks []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		switch line["msg"] {
		case readMessage:
			reads = append(reads, line)
		case staleMarkedMessage:
			marks = append(marks, line)
		}
	}
	if len(reads) != 1 || reads[0]["project"] != "CORE" || reads[0]["repo"] != archRepo || reads[0]["github_requests"] != float64(1) {
		t.Fatalf("read lines = %v, want one for CORE %s with 1 GitHub request", reads, archRepo)
	}
	if len(marks) != 1 || marks[0]["sources"] != float64(1) {
		t.Fatalf("mark lines = %v; want one, over the one source no answer reached", marks)
	}
}

type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	failure   githubreads.Failure
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, failure githubreads.Failure) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, failure: failure})
	return nil
}

func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

func recordedReads(importer *Importer) *readRecorder {
	reads := &readRecorder{}
	importer.GitHubReads = reads.record
	return reads
}

func TestEachReadRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusServiceUnavailable}
	importer, database := newImporterFixture(t, fake)
	reads := recordedReads(importer)

	startReads(t, importer)
	installation := "/repos/" + archRepo + "/installation"
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.ArchitectureImport || got[0].succeeded ||
		!strings.Contains(got[0].failure.Cause, installation) || !strings.Contains(got[0].failure.Cause, "status 503") {
		t.Fatalf("the read GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.ArchitectureImport)
	}

	fake.installationStatus = 0
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = null`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, importer)
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.ArchitectureImport || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
		t.Fatalf("the read GitHub answered recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.ArchitectureImport)
	}
	if rows := componentRows(t, database); len(rows) == 0 {
		t.Fatal("the read GitHub answered imported no component")
	}

	if _, err := database.Pool.Exec(ctx, `update architecture_sources set enabled = false, answered_at = null`); err != nil {
		t.Fatalf("disable the source: %v", err)
	}
	installations, heads := fake.lookups()
	startReads(t, importer)
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("a mark with no enabled source recorded %+v, want nothing", got)
	}
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("the mark with no enabled source looked up %d installations and %d heads, want none",
			moreInstallations-installations, moreHeads-heads)
	}
}

func TestAReadRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		arrange      func(fake *fakeSource)
		succeeded    bool
		causeHas     []string
		kind         githubreads.Kind
		lastError    bool
		lastErrorHas string
	}{{
		name:      "a source whose repository the App is not installed on",
		arrange:   func(fake *fakeSource) { fake.installationStatus = http.StatusNotFound },
		causeHas:  []string{"not installed", archRepo},
		kind:      githubreads.Refused,
		lastError: true,
	}, {
		name:      "a source whose installation lacks Contents read",
		arrange:   func(fake *fakeSource) { fake.contents = "none" },
		causeHas:  []string{"lacks Contents: read", archRepo},
		kind:      githubreads.Refused,
		lastError: true,
	}, {
		name:      "a source whose branch GitHub does not have",
		arrange:   func(fake *fakeSource) { fake.branchMissing = true },
		causeHas:  []string{"branch does not exist", archRepo},
		kind:      githubreads.NotFound,
		lastError: true,
	}, {
		name:      "a source whose directory read GitHub answers 422",
		arrange:   func(fake *fakeSource) { fake.treeStatus = http.StatusUnprocessableEntity },
		causeHas:  []string{"/repos/" + archRepo + "/git/trees/", "status 422"},
		kind:      githubreads.Refused,
		lastError: true,
	}, {
		name: "a source whose file read GitHub answers 422",
		arrange: func(fake *fakeSource) {
			fake.blobStatus, fake.files = http.StatusUnprocessableEntity, map[string]string{"zebra-plan.md": "# Zebra\n"}
		},
		causeHas:     []string{"/repos/" + archRepo + "/git/blobs/", "status 422"},
		kind:         githubreads.Refused,
		lastError:    true,
		lastErrorHas: "/zebra-plan.md)",
	}, {
		name:      "a source whose directory GitHub answers 404 for",
		arrange:   func(fake *fakeSource) { fake.treeStatus = http.StatusNotFound },
		succeeded: true,
	}, {
		name:      "a source whose listing names a note over the size limit",
		arrange:   func(fake *fakeSource) { fake.files["big.md"] = strings.Repeat("a", notes.MaxFileSize+1) },
		succeeded: true,
		lastError: true,
	}, {
		name: "a source whose listing names more notes than a set holds",
		arrange: func(fake *fakeSource) {
			for i := range notes.MaxFiles {
				fake.files[fmt.Sprintf("extra-%04d.md", i)] = "# Extra\n"
			}
		},
		succeeded:    true,
		lastError:    true,
		lastErrorHas: notes.ErrSetTooLarge.Error(),
	}, {
		name: "a source whose notes do not parse",
		arrange: func(fake *fakeSource) {
			fake.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
		},
		succeeded: true,
		lastError: true,
	}} {
		t.Run(row.name, func(t *testing.T) {
			fake := &fakeSource{t: t, files: validFiles()}
			row.arrange(fake)
			importer, database := newImporterFixture(t, fake)
			reads := recordedReads(importer)

			startReads(t, importer)

			var lastError string
			if err := database.Pool.QueryRow(context.Background(),
				`select coalesce(last_error, '') from architecture_sources where project_key = 'CORE'`).Scan(&lastError); err != nil {
				t.Fatalf("read the source's last_error: %v", err)
			}
			if (lastError != "") != row.lastError {
				t.Fatalf("the source's last_error after the read = %q, want one recorded: %t", lastError, row.lastError)
			}
			if !strings.Contains(lastError, row.lastErrorHas) {
				t.Fatalf("the source's last_error after the read = %q, want it to name %q", lastError, row.lastErrorHas)
			}
			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.ArchitectureImport {
				t.Fatalf("the read recorded %+v, want one %s attempt", got, githubreads.ArchitectureImport)
			}
			if row.succeeded {
				if !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
					t.Fatalf("the read recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatalf("the read recorded succeeded, want failed (last_error %q)", lastError)
			}
			if got[0].failure.Kind != row.kind {
				t.Errorf("the failure %q is recorded as %q, want %q", got[0].failure.Cause, got[0].failure.Kind, row.kind)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].failure.Cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].failure.Cause, text)
				}
			}
			if cause := strings.ReplaceAll(got[0].failure.Cause, "blob-zebra-plan.md", "{sha}"); strings.Contains(cause, "zebra") {
				t.Errorf("the recorded cause %q, which goes to the log, names the file", cause)
			}
		})
	}
}

func TestARetryProbeRefusalRecordsNoNoteFilename(t *testing.T) {
	t.Parallel()
	source := newPartsSource(t, twoNotes())
	source.failedRead(t, storeBlob)
	attempts := recordedReads(source.importer)
	source.fail(storeBlob, http.StatusUnprocessableEntity)

	probed := source.readsOf(func() { retryNow(t, source.importer, source.database) })
	if len(probed) != 1 || !strings.HasSuffix(probed[0], storeBlob) {
		t.Fatalf("the retry probed %v, want only the failed blob %s", probed, storeBlob)
	}
	if stored := recordedImport(t, source.database); !strings.Contains(stored, "/store.md)") {
		t.Fatalf("the source records %q, want the failed file path", stored)
	}
	got := attempts.take()
	if len(got) != 1 || got[0].read != githubreads.ArchitectureImport || got[0].succeeded ||
		got[0].failure.Kind != githubreads.Refused || !strings.Contains(got[0].failure.Cause, "status 422") {
		t.Fatalf("the probe recorded %+v, want one refused architecture read with status 422", got)
	}
	if cause := strings.ReplaceAll(got[0].failure.Cause, storeBlob, "{blob}"); strings.Contains(cause, "store.md") {
		t.Errorf("the recorded retry cause names the note file: %q", got[0].failure.Cause)
	}
}

// A source a push read is read by no hourly mark within the day after.
func TestASourceReadOnceIsReadByNoMarkWithinTheDay(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitOne) {
		t.Fatalf("the push recorded %s; want an import of %s", recorded, commitOne)
	}
	requireNoDayMarkReads(t, fake, importer, database, "a push's read")
}

// A push of a new tree reads the source once: as many calls as a first import of that tree makes
// in a process that never read the source, and no more.
func TestAPushOfANewTreeReadsTheSourceOnceAndNoMarkReadsItWithinTheDay(t *testing.T) {
	t.Parallel()
	changed := validFiles()
	changed["server.md"] = "---\ntitle: Server\n---\nThe server, changed.\n"

	fresh := &fakeSource{t: t, files: changed, commit: commitTwo}
	control, _ := newImporterFixture(t, fresh)
	pushImport(t, control)
	firstImport := countsOf(fresh)

	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	before := countsOf(fake)
	fake.commit, fake.files = commitTwo, changed
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitTwo) {
		t.Fatalf("the push of the new tree recorded %s; want an import of %s", recorded, commitTwo)
	}
	if made := countsOf(fake).since(before); made.heads != 1 || made.trees != firstImport.trees || made.blobs > firstImport.blobs {
		t.Fatalf("the push of the new tree made %+v GitHub calls; want 1 head, %d trees and at most %d blobs, the reads of a first import of that tree",
			made, firstImport.trees, firstImport.blobs)
	}
	requireNoDayMarkReads(t, fake, importer, database, "the push of the new tree")
}

// A source whose read GitHub failed with a 5xx stays owed: no wake reads it before its retry time,
// and the first wake after reads it once.
func TestASourceWhoseReadGitHubFailedIsReadAgainAtItsRetryAndNotBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync over a tree GitHub does not serve answered %+v; want its failure", answer)
	}
	fake.treeStatus = 0
	before := countsOf(fake)
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("a wake before the retry time made %+v GitHub calls; want none", made)
	}

	if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the wake after the retry time made %+v GitHub calls; want 1 head lookup", made)
	}
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitOne) {
		t.Fatalf("the read after the retry time recorded %s; want an import of %s", recorded, commitOne)
	}
	requireNothingOwed(t, database, "the read after the retry time")
}

// A new process's start mark reads a source no answer reached, and neither one answered before
// nor one GitHub answered with no branch.
func TestARestartedProcessReadsOnlyTheSourcesNoAnswerReached(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), repos: map[string]*fakeRepo{
		"acme/broken": {commit: commitAcmeBroken, branchMissing: true},
		"legion/ops":  {commit: commitOps, files: map[string]string{"ops.md": "---\ntitle: Operations\n---\nRunbooks.\n"}},
	}}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'acme/broken', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed the failing source: %v", err)
	}
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := importer.Sync(ctx, "CORE", "acme/broken"); err == nil {
		t.Fatal("the sync of a branch GitHub does not have answered nil; want its failure")
	}
	importer.Close()
	if _, err := database.Pool.Exec(ctx, `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('OPS', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed the source no read reached: %v", err)
	}
	ageSync(t, database, "3 hours")
	syncs := func() map[string]string {
		rows, err := database.Pool.Query(ctx, `select repo, coalesce(last_sync_at::text, '') from architecture_sources`)
		if err != nil {
			t.Fatalf("read the sources' syncs: %v", err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Repo, At string }])
		if err != nil {
			t.Fatalf("read the sources' syncs: %v", err)
		}
		at := map[string]string{}
		for _, row := range read {
			at[row.Repo] = row.At
		}
		return at
	}
	before, calls := syncs(), countsOf(fake)

	startReads(t, restartedImporter(t, importer))

	after := syncs()
	var read []string
	for repo, at := range after {
		if at != before[repo] {
			read = append(read, repo)
		}
	}
	if made := countsOf(fake).since(calls); len(read) != 1 || read[0] != "legion/ops" || made.heads != 1 {
		t.Fatalf("the new process's start mark read %v with %+v GitHub calls; want legion/ops alone, with 1 head lookup", read, made)
	}
}
