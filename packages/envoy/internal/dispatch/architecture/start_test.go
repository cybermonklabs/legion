package architecture

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAStartPassSyncsEverySourceNoReadReachedAndGoesOnPastAFailure(t *testing.T) {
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

	syncAll(ctx, importer)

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
		t.Fatalf("sources after one pass = %#v\nwant %#v", got, want)
	}
}

var writeStatement = regexp.MustCompile(`(?is)^\s*(insert|update|delete)\b`)

var transactionStatement = regexp.MustCompile(`(?is)^\s*(begin|commit|rollback)\b`)

var touchStatement = regexp.MustCompile(`(?is)^\s*update\s+architecture_sources\s+set\s+last_sync_at\s*=\s*now\(\),\s*last_commit\s*=\s*\$5\b`)

var mapReadStatement = regexp.MustCompile(`(?is)^\s*update\s+ci_check_map_heads\b`)

// A start pass after pushes no import covered, because a process stopped, finds heads that have
// not moved, so it must stay cheap: it fetches no tree and no blob, appends no event, and writes
// each source's freshness stamp once (touch) and its repository's CI checks map read once, in one
// transaction, and nothing else - here over three sources of two projects, each of its own
// repository, read through a pool of its own whose every statement is recorded.
func TestAStartPassOverUnchangedHeadsFetchesNothingAndTouchesEachSourceOnce(t *testing.T) {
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
	syncAll(ctx, importer)
	var imported int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_sources where last_commit is not null and last_error is null`).Scan(&imported); err != nil || imported != 3 {
		t.Fatalf("%d of 3 sources imported by the first pass (err %v); the pass under test needs every source current", imported, err)
	}
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set succeeded_at = null`); err != nil {
		t.Fatalf("mark every source as a push does: %v", err)
	}
	trees, blobs := fake.reads()
	eventsBefore := projectEvents(t, database)
	var lastSync time.Time
	if err := database.Pool.QueryRow(ctx, `select max(last_sync_at) from architecture_sources`).Scan(&lastSync); err != nil {
		t.Fatalf("read last_sync_at: %v", err)
	}

	recorder := &storetest.StatementRecorder{}
	syncAll(ctx, NewImporter(&store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}, importer.github, events.NewBroker()))

	if gotTrees, gotBlobs := fake.reads(); gotTrees != trees || gotBlobs != blobs {
		t.Fatalf("the pass over unchanged heads read %d trees and %d blobs; want none", gotTrees-trees, gotBlobs-blobs)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, eventsBefore) {
		t.Fatalf("the pass over unchanged heads appended events: %v -> %v", eventsBefore, got)
	}
	var fresh int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_sources where last_sync_at > $1`, lastSync).Scan(&fresh); err != nil || fresh != 3 {
		t.Fatalf("%d of 3 sources carry a freshness stamp from the pass over unchanged heads (err %v); want every one", fresh, err)
	}
	touches, mapReads, framing := 0, 0, 0
	for _, sql := range recorder.Statements() {
		switch {
		case touchStatement.MatchString(sql):
			touches++
		case mapReadStatement.MatchString(sql):
			mapReads++
		case transactionStatement.MatchString(sql):
			framing++
		case writeStatement.MatchString(sql):
			t.Errorf("the pass over unchanged heads ran a write other than the freshness stamp and the map read: %s", strings.TrimSpace(sql))
		}
	}
	if touches != 3 || mapReads != 3 {
		t.Fatalf("the pass over unchanged heads stamped freshness %d times and wrote %d map reads over 3 sources; want one of each for each", touches, mapReads)
	}
	if framing != 2*touches {
		t.Fatalf("the pass over unchanged heads ran %d transaction statements around %d freshness stamps; want each stamp's own begin and commit and no other transaction", framing, touches)
	}
}

func pushImport(t *testing.T, importer *Importer) {
	t.Helper()
	if err := importer.Pushed(context.Background(), archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)
}

func ageSync(t *testing.T, database *store.Store, age string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = last_sync_at - $1::interval, succeeded_at = succeeded_at - $1::interval,
		    failed_tree_at = failed_tree_at - $1::interval
	`, age); err != nil {
		t.Fatalf("age the sources' syncs by %s: %v", age, err)
	}
}

func holdPushIntake(t *testing.T, database *store.Store, lapsed bool) {
	t.Helper()
	expires := "now() + interval '1 minute'"
	if lapsed {
		expires = "now() - interval '1 second'"
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into duty_holds (name, holder, expires_at) values ($1, gen_random_uuid(), `+expires+`)
	`, delivery.PushIntakeHold()); err != nil {
		t.Fatalf("write the delivery intake's hold: %v", err)
	}
}

// The start pass reads a source no read has reached since it was saved or since its last push,
// whatever the delivery intake's hold, and no other: neither one read since, however long ago, nor
// one whose last read failed.
func TestAStartPassReadsOnlyASourceNoReadReachedSinceItsSaveOrItsLastPush(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		intake  string
		arrange func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store)
		read    bool
	}{{
		name: "a source the pass imported 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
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
		name: "a source a push imported 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			pushImport(t, importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source a push of its unchanged head found 10 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			pushImport(t, importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name: "a source the pass imported 61 minutes ago",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			ageSync(t, database, "61 minutes")
		},
	}, {
		name: "a source whose latest import failed",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			syncAll(context.Background(), importer)
			fake.branchMissing = true
			pushImport(t, importer)
		},
	}, {
		name: "a source whose first sync, at the pass before, refused its notes",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			fake.files = unparsableFiles()
			syncAll(context.Background(), importer)
		},
	}, {
		name: "a source that synced, then refused its notes at a push",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			syncAll(context.Background(), importer)
			fake.commit, fake.files = commitBroken, unparsableFiles()
			pushImport(t, importer)
		},
	}, {
		name: "a source whose notes failed to parse 61 minutes ago",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			fake.files = unparsableFiles()
			syncAll(context.Background(), importer)
			ageSync(t, database, "61 minutes")
		},
	}, {
		name: "a source whose notes a process of the build before refused",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			fake.files = unparsableFiles()
			importer.ServesBuild(commitOne)
			syncAll(context.Background(), importer)
			importer.ServesBuild(commitTwo)
		},
	}, {
		name: "a source whose notes failed to parse, after a push an importer stopped before importing",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store) {
			fake.files = unparsableFiles()
			syncAll(context.Background(), importer)
			handOverToAStoppedImporter(t, database)
		},
		read: true,
	}, {
		name: "a source the pass imported 10 minutes ago, after a push an importer stopped before importing",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			ageSync(t, database, "10 minutes")
			handOverToAStoppedImporter(t, database)
		},
		read: true,
	}, {
		name:   "a source whose notes failed to parse at the pass before, with no delivery intake's hold ever taken",
		intake: "none",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			fake.files = unparsableFiles()
			syncAll(context.Background(), importer)
		},
	}, {
		name: "a source a person saved again after a sync",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, _ *store.Store) {
			syncAll(context.Background(), importer)
			reSaveSource(t, importer)
		},
		read: true,
	}, {
		name:    "a source never synced",
		arrange: func(*testing.T, *fakeSource, *Importer, *store.Store) {},
		read:    true,
	}, {
		name:   "a source the pass imported 10 minutes ago, with no delivery intake's hold ever taken",
		intake: "none",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			ageSync(t, database, "10 minutes")
		},
	}, {
		name:   "a source the pass imported 10 minutes ago, after the delivery intake's hold lapsed",
		intake: "lapsed",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			ageSync(t, database, "10 minutes")
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if row.intake != "none" {
				holdPushIntake(t, database, row.intake == "lapsed")
			}
			row.arrange(t, fake, importer, database)
			installations, heads := fake.lookups()

			syncAll(context.Background(), importer)

			moreInstallations, moreHeads := fake.lookups()
			want := 0
			if row.read {
				want = 1
			}
			if moreInstallations-installations != want || moreHeads-heads != want {
				t.Fatalf("the start pass looked up %d installations and %d heads; want %d of each",
					moreInstallations-installations, moreHeads-heads, want)
			}
		})
	}
}

// A source whose notes do not parse is read once; no later start pass sends GitHub anything for it,
// in the process that recorded the failure or in one of another build started after it, and each
// pass logs the sources it read.
func TestAStartPassSendsNothingForARecordedFailureOfTheNotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	importer.PassLog = slog.New(slog.NewJSONHandler(logged, nil))

	syncAll(ctx, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the first pass the source records %s; want the parse failure", recorded)
	}
	for range 3 {
		requirePassSendsNothing(t, fake, importer, "a later pass")
	}
	ageSync(t, database, "2 hours")
	next := restartedImporter(t, importer).ServesBuild(commitTwo)
	next.PassLog = importer.PassLog
	requirePassSendsNothing(t, fake, next, "a pass of a process of another build, 2 hours after the failure")

	var lines, passes []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		switch line["msg"] {
		case "dispatch architecture: start pass source":
			lines = append(lines, line)
		case "dispatch architecture: start pass finished":
			passes = append(passes, line)
		}
	}
	if len(lines) != 1 || lines[0]["repo"] != archRepo || lines[0]["github_requests"] == float64(0) {
		t.Fatalf("start pass source lines = %v, want one, for the never-read source the first pass read", lines)
	}
	if len(passes) != 5 || passes[0]["sources"] != float64(1) {
		t.Fatalf("start pass lines = %v, want 5, the first over 1 source", passes)
	}
	for _, line := range passes[1:] {
		if line["sources"] != float64(0) {
			t.Fatalf("a later pass's line = %v, want no source", line)
		}
	}
}

func TestALeasedStartPassLogsGitHubRequestsForEachSourceItReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, installationStatus: http.StatusServiceUnavailable}
	importer, database := newImporterFixture(t, fake)
	importer.PassLog = slog.New(slog.NewJSONHandler(logged, nil))
	if _, err := database.Pool.Exec(ctx, `
		insert into architecture_sources
			(project_key, repo, branch, installation_id, created_by, last_sync_at, succeeded_at, enabled)
		values ('CORE', 'acme/covered', 'main', 11, '{"kind":"user","id":"alice"}', now(), now(), true),
		       ('CORE', 'acme/disabled', 'main', 11, '{"kind":"user","id":"alice"}', null, null, false)
	`); err != nil {
		t.Fatalf("seed read and disabled sources: %v", err)
	}
	pass, _ := leasedImports(t, importer, database)
	pass()

	if installations, heads := fake.lookups(); installations != 1 || heads != 0 {
		t.Fatalf("GitHub saw %d installation requests and %d head requests, want one failed installation request", installations, heads)
	}
	var lines, passes []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		switch line["msg"] {
		case "dispatch architecture: start pass source":
			lines = append(lines, line)
		case "dispatch architecture: start pass finished":
			passes = append(passes, line)
		}
	}
	if len(lines) != 1 || lines[0]["project"] != "CORE" || lines[0]["repo"] != archRepo || lines[0]["github_requests"] != float64(1) {
		t.Fatalf("start pass source lines = %v, want one for CORE %s with 1 GitHub request", lines, archRepo)
	}
	if len(passes) != 1 || passes[0]["sources"] != float64(1) || passes[0]["pass_at"] == nil || lines[0]["pass_at"] != passes[0]["pass_at"] {
		t.Fatalf("start pass lines = %v, source lines = %v; want a finished pass covering the one source it read", passes, lines)
	}
}

type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	cause     string
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, cause string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, cause: cause})
	return nil
}

func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

func leasedImports(t *testing.T, importer *Importer, database *store.Store) (pass func(), reads *readRecorder) {
	t.Helper()
	leases := architectureLeases(t, database)
	reads = &readRecorder{}
	importer.GitHubReads = reads.record
	due := time.Now()
	return func() {
		syncAllLeased(context.Background(), importer, leases, due)
		due = due.Add(startPassPeriod)
	}, reads
}

func TestEachLeasedImportPassRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusServiceUnavailable}
	importer, database := newImporterFixture(t, fake)
	pass, reads := leasedImports(t, importer, database)

	pass()
	installation := "/repos/" + archRepo + "/installation"
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.ArchitectureImport || got[0].succeeded ||
		!strings.Contains(got[0].cause, installation) || !strings.Contains(got[0].cause, "status 503") {
		t.Fatalf("the pass GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.ArchitectureImport)
	}

	fake.installationStatus = 0
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set succeeded_at = null`); err != nil {
		t.Fatalf("mark the source as a push does: %v", err)
	}
	pass()
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.ArchitectureImport || !got[0].succeeded || got[0].cause != "" {
		t.Fatalf("the pass GitHub answered recorded %+v, want one succeeded %s attempt with no cause", got, githubreads.ArchitectureImport)
	}
	if rows := componentRows(t, database); len(rows) == 0 {
		t.Fatal("the pass GitHub answered imported no component")
	}

	if _, err := database.Pool.Exec(ctx, `update architecture_sources set enabled = false`); err != nil {
		t.Fatalf("disable the source: %v", err)
	}
	installations, heads := fake.lookups()
	pass()
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("a pass with no enabled source recorded %+v, want nothing", got)
	}
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("the pass with no enabled source looked up %d installations and %d heads, want none",
			moreInstallations-installations, moreHeads-heads)
	}
}

func TestALeasedImportPassRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		arrange      func(fake *fakeSource)
		succeeded    bool
		causeHas     []string
		lastError    bool
		lastErrorHas string
	}{{
		name:      "a source whose repository the App is not installed on",
		arrange:   func(fake *fakeSource) { fake.installationStatus = http.StatusNotFound },
		causeHas:  []string{"not installed", archRepo},
		lastError: true,
	}, {
		name:      "a source whose installation lacks Contents read",
		arrange:   func(fake *fakeSource) { fake.contents = "none" },
		causeHas:  []string{"lacks Contents: read", archRepo},
		lastError: true,
	}, {
		name:      "a source whose branch GitHub does not have",
		arrange:   func(fake *fakeSource) { fake.branchMissing = true },
		causeHas:  []string{"branch does not exist", archRepo},
		lastError: true,
	}, {
		name:      "a source whose directory read GitHub answers 422",
		arrange:   func(fake *fakeSource) { fake.treeStatus = http.StatusUnprocessableEntity },
		causeHas:  []string{"/repos/" + archRepo + "/git/trees/", "status 422"},
		lastError: true,
	}, {
		name:      "a source whose file read GitHub answers 422",
		arrange:   func(fake *fakeSource) { fake.blobStatus = http.StatusUnprocessableEntity },
		causeHas:  []string{"/repos/" + archRepo + "/git/blobs/", "status 422"},
		lastError: true,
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
			pass, reads := leasedImports(t, importer, database)

			pass()

			var lastError string
			if err := database.Pool.QueryRow(context.Background(),
				`select coalesce(last_error, '') from architecture_sources where project_key = 'CORE'`).Scan(&lastError); err != nil {
				t.Fatalf("read the source's last_error: %v", err)
			}
			if (lastError != "") != row.lastError {
				t.Fatalf("the source's last_error after the pass = %q, want one recorded: %t", lastError, row.lastError)
			}
			if !strings.Contains(lastError, row.lastErrorHas) {
				t.Fatalf("the source's last_error after the pass = %q, want it to name %q", lastError, row.lastErrorHas)
			}
			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.ArchitectureImport {
				t.Fatalf("the pass recorded %+v, want one %s attempt", got, githubreads.ArchitectureImport)
			}
			if row.succeeded {
				if !got[0].succeeded || got[0].cause != "" {
					t.Fatalf("the pass recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatalf("the pass recorded succeeded, want failed (last_error %q)", lastError)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].cause, text)
				}
			}
		})
	}
}

type gitHubCounts struct{ installations, heads, trees, blobs int }

func countsOf(fake *fakeSource) gitHubCounts {
	installations, heads := fake.lookups()
	trees, blobs := fake.reads()
	return gitHubCounts{installations, heads, trees, blobs}
}

func (c gitHubCounts) since(before gitHubCounts) gitHubCounts {
	return gitHubCounts{c.installations - before.installations, c.heads - before.heads, c.trees - before.trees, c.blobs - before.blobs}
}

// passesOver runs every pass a process makes in the given hours with no push, one every five
// minutes, each after the sources' clocks move five minutes back, and answers the GitHub calls
// they made.
func passesOver(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store, hours int) gitHubCounts {
	t.Helper()
	before := countsOf(fake)
	for range hours * 12 {
		ageSync(t, database, "5 minutes")
		syncAll(context.Background(), importer)
	}
	return countsOf(fake).since(before)
}

func requireNoPassReads(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store, what string) {
	t.Helper()
	if made := passesOver(t, fake, importer, database, 3); made != (gitHubCounts{}) {
		t.Fatalf("3 hours of passes after %s made %+v GitHub calls; want none", what, made)
	}
}

func TestASourceReadOnceIsReadByNoPassOverThreeHoursWhileTheIntakeHoldsItsDurable(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitOne) {
		t.Fatalf("the push recorded %s; want an import of %s", recorded, commitOne)
	}
	requireNoPassReads(t, fake, importer, database, "a push's import")
}

func TestASourceReadOnceIsReadByNoPassOverThreeHoursWithoutTheIntakesHold(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitOne) {
		t.Fatalf("the push recorded %s; want an import of %s", recorded, commitOne)
	}
	requireNoPassReads(t, fake, importer, database, "a push's import")
}

// A push of a new tree reads the source once: as many calls as a first import of that tree makes
// in a process that never read the source, and no more.
func TestAPushOfANewTreeReadsTheSourceOnceAndNoPassReadsItAfter(t *testing.T) {
	t.Parallel()
	changed := validFiles()
	changed["server.md"] = "---\ntitle: Server\n---\nThe server, changed.\n"

	fresh := &fakeSource{t: t, files: changed, commit: commitTwo}
	control, _ := newImporterFixture(t, fresh)
	pushImport(t, control)
	firstImport := countsOf(fresh)

	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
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
	requireNoPassReads(t, fake, importer, database, "the push of the new tree")
}

// A source whose last read failed on GitHub is read by no pass; its next push reads it once.
func TestASourceWhoseReadFailedIsReadByNoPassAndOnceByItsNextPush(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	if answer := syncCore(context.Background(), importer); answer.err == nil {
		t.Fatalf("the sync over a tree GitHub does not serve answered %+v; want its failure", answer)
	}
	fake.treeStatus = 0
	requireNoPassReads(t, fake, importer, database, "a failed read")

	before := countsOf(fake)
	pushImport(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the next push made %+v GitHub calls; want 1 head lookup", made)
	}
	if recorded := recordedImport(t, database); !strings.Contains(recorded, commitOne) {
		t.Fatalf("the next push recorded %s; want an import of %s", recorded, commitOne)
	}
}

// A new process's first pass reads a source that no read has reached, and neither one read
// before nor one whose read failed.
func TestARestartedProcessReadsOnlyTheSourcesNoReadReached(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), repos: map[string]*fakeRepo{
		"acme/broken": {commit: commitAcmeBroken, branchMissing: true},
		"legion/ops":  {commit: commitOps, files: map[string]string{"ops.md": "---\ntitle: Operations\n---\nRunbooks.\n"}},
	}}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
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

	syncAll(ctx, restartedImporter(t, importer))

	after := syncs()
	var read []string
	for repo, at := range after {
		if at != before[repo] {
			read = append(read, repo)
		}
	}
	if made := countsOf(fake).since(calls); len(read) != 1 || read[0] != "legion/ops" || made.heads != 1 {
		t.Fatalf("the new process's first pass read %v with %+v GitHub calls; want legion/ops alone, with 1 head lookup", read, made)
	}
}
