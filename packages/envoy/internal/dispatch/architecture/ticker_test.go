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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestAnImportPassSyncsEverySourceAndGoesOnPastAFailure(t *testing.T) {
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

func TestAnImportPassOverUnchangedHeadsFetchesNothingAndTouchesEachSourceOnce(t *testing.T) {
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
	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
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

func TestAnImportPassReadsASourceHourlyAfterASuccessAndNotAfterARefusalOfItsNotes(t *testing.T) {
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
		read: true,
	}, {
		name: "a source whose latest import failed",
		arrange: func(t *testing.T, fake *fakeSource, importer *Importer, _ *store.Store) {
			syncAll(context.Background(), importer)
			fake.branchMissing = true
			pushImport(t, importer)
		},
		read: true,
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
		read: true,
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
		read: true,
	}, {
		name:   "a source the pass imported 10 minutes ago, after the delivery intake's hold lapsed",
		intake: "lapsed",
		arrange: func(t *testing.T, _ *fakeSource, importer *Importer, database *store.Store) {
			syncAll(context.Background(), importer)
			ageSync(t, database, "10 minutes")
		},
		read: true,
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
				t.Fatalf("the pass looked up %d installations and %d heads; want %d of each",
					moreInstallations-installations, moreHeads-heads, want)
			}
		})
	}
}

// While the delivery intake holds its durable, a push imports a source whose notes do not parse,
// so the pass sends GitHub nothing for it however long ago that failure was recorded, in the
// process that recorded it and in one of another build started after it.
func TestAnImportPassSendsNothingForARecordedFailureOfTheNotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	importer.ScheduledLog = slog.New(slog.NewJSONHandler(logged, nil))
	holdPushIntake(t, database, false)

	syncAll(ctx, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the first pass the source records %s; want the parse failure", recorded)
	}
	for range 3 {
		requirePassSendsNothing(t, fake, importer, "a later pass")
	}
	ageSync(t, database, "2 hours")
	next := restartedImporter(t, importer).ServesBuild(commitTwo)
	next.ScheduledLog = importer.ScheduledLog
	requirePassSendsNothing(t, fake, next, "a pass of a process of another build, 2 hours after the failure")

	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "dispatch architecture: scheduled source" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 5 {
		t.Fatalf("scheduled source lines = %v, want one for each of 5 passes", lines)
	}
	if lines[0]["due"] != true || lines[0]["github_requests"] == float64(0) {
		t.Fatalf("the first pass's line = %v, want the never-synced source due and read", lines[0])
	}
	for _, line := range lines[1:] {
		if line["due"] != false || line["github_requests"] != float64(0) {
			t.Fatalf("a later pass's line = %v, want the source not due and no GitHub request", line)
		}
	}
}

func TestALeasedImportPassLogsGitHubRequestsForEveryEnabledSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	logged := &logtest.Buffer{}
	fake := &fakeSource{t: t, installationStatus: http.StatusServiceUnavailable}
	importer, database := newImporterFixture(t, fake)
	importer.ScheduledLog = slog.New(slog.NewJSONHandler(logged, nil))
	holdPushIntake(t, database, false)
	if _, err := database.Pool.Exec(ctx, `
		insert into architecture_sources
			(project_key, repo, branch, installation_id, created_by, last_sync_at, succeeded_at, enabled)
		values ('CORE', 'acme/covered', 'main', 11, '{"kind":"user","id":"alice"}', now(), now(), true),
		       ('CORE', 'acme/disabled', 'main', 11, '{"kind":"user","id":"alice"}', now(), now(), false)
	`); err != nil {
		t.Fatalf("seed covered and disabled sources: %v", err)
	}
	pass, _ := leasedImports(t, importer, database)
	pass()

	if installations, heads := fake.lookups(); installations != 1 || heads != 0 {
		t.Fatalf("GitHub saw %d installation requests and %d head requests, want one failed installation request", installations, heads)
	}
	var lines, passes []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		switch line["msg"] {
		case "dispatch architecture: scheduled source":
			lines = append(lines, line)
		case "dispatch architecture: scheduled pass finished":
			passes = append(passes, line)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("scheduled source lines = %v, want two enabled sources", lines)
	}
	for i, want := range []struct {
		repo string
		due  bool
		sent float64
	}{{archRepo, true, 1}, {"acme/covered", false, 0}} {
		line := lines[i]
		if line["project"] != "CORE" || line["repo"] != want.repo || line["due"] != want.due || line["github_requests"] != want.sent {
			t.Errorf("scheduled source line = %v, want CORE %s, due %t, %g GitHub requests", line, want.repo, want.due, want.sent)
		}
	}
	if len(passes) != 1 || passes[0]["sources"] != float64(2) || passes[0]["pass_at"] == nil ||
		lines[0]["pass_at"] != passes[0]["pass_at"] || lines[1]["pass_at"] != passes[0]["pass_at"] {
		t.Fatalf("scheduled pass lines = %v, source lines = %v; want a finished pass covering both sources", passes, lines)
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

func leasedImports(t *testing.T, importer *Importer, database *store.Store) (pass func(), reads *readRecorder) {
	t.Helper()
	leases := architectureLeases(t, database)
	reads = &readRecorder{}
	importer.GitHubReads = reads.record
	due := time.Now()
	return func() {
		syncAllLeased(context.Background(), importer, leases, due, SyncInterval)
		due = due.Add(SyncInterval)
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
		!strings.Contains(got[0].failure.Cause, installation) || !strings.Contains(got[0].failure.Cause, "status 503") {
		t.Fatalf("the pass GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is that 503", got, githubreads.ArchitectureImport)
	}

	fake.installationStatus = 0
	pass()
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.ArchitectureImport || !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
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
				if !got[0].succeeded || got[0].failure != (githubreads.Failure{}) {
					t.Fatalf("the pass recorded %+v, want succeeded with no cause", got[0])
				}
				return
			}
			if got[0].succeeded {
				t.Fatalf("the pass recorded succeeded, want failed (last_error %q)", lastError)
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
