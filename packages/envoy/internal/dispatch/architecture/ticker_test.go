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

// One import pass imports every enabled source, two of one project included, and a source whose
// import fails - here the second of CORE's, before OPS's - records its failure and leaves the
// sources after it to import.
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

// writeStatement is a statement that writes rows.
var writeStatement = regexp.MustCompile(`(?is)^\s*(insert|update|delete)\b`)

// transactionStatement frames a transaction instead of writing anything itself. Every write the
// importer makes runs in a transaction of its own (Importer.inTransaction), so the freshness stamp
// carries one begin and one commit; what a frame carries is recorded too, so a write other than the
// stamp is still caught, and counting the frames still catches a second transaction (a row lock,
// say) the unchanged-head pass has no business opening.
var transactionStatement = regexp.MustCompile(`(?is)^\s*(begin|commit|rollback)\b`)

// touchStatement is the unchanged-head short-circuit's write of the source row (Importer.touch).
var touchStatement = regexp.MustCompile(`(?is)^\s*update\s+architecture_sources\s+set\s+last_sync_at\s*=\s*now\(\),\s*last_commit\s*=\s*\$5\b`)

// mapReadStatement is its write of the repository's CI checks map head (writeCIChecksMap), which
// records the read's place in the order of reads (read_seq) in the same transaction; the row is
// there already, so the write is an update of it and no insert.
var mapReadStatement = regexp.MustCompile(`(?is)^\s*update\s+ci_check_map_heads\b`)

// The import timer stays, because it repairs a push that never arrived, and most of its passes
// find heads that have not moved, so such a pass must stay cheap: it fetches no tree and no blob,
// appends no event, and writes each source's freshness stamp once (touch) and its repository's CI
// checks map read once, in one transaction, and nothing else - here over three sources of two
// projects, each of its own repository, read through a pool of its own whose every statement is
// recorded.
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

// pushImport hands importer a push of CORE's source's branch, as the delivery intake does, and
// returns once the import it started has answered.
func pushImport(t *testing.T, importer *Importer) {
	t.Helper()
	if err := importer.Pushed(context.Background(), archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)
}

// ageSync moves every source's last sync, and the success recorded with it, back by age, a
// PostgreSQL interval: each source then reads as synced that long ago.
func ageSync(t *testing.T, database *store.Store, age string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = last_sync_at - $1::interval, succeeded_at = succeeded_at - $1::interval
	`, age); err != nil {
		t.Fatalf("age the sources' syncs by %s: %v", age, err)
	}
}

// holdPushIntake writes the delivery intake's hold (delivery.PushIntakeHold) as the process that
// delivers from the intake's durable keeps it, live for a minute, or, where lapsed, as a stopped or
// dead holder leaves it, lapsed a second ago.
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

// A pass sends GitHub nothing for a source whose last sync succeeded 10 minutes ago, whatever
// started it - the pass itself, a Refresh that found the head unchanged, or a push - while a
// process's delivery intake holds its durable, since a push of the branch would have imported it
// since. It reads as before a source synced 61 minutes ago, one whose latest import failed, one a
// person saved again since its sync, and one never synced, and a source synced 10 minutes ago
// where no intake holds its durable live, which no push then reaches: none ever took the hold, or
// its holder stopped and the hold lapsed. Each row has a database and a fake GitHub of its own,
// and counts the pass's requests at the fake's installation and head lookups, the two a sync sends
// first.
func TestAnImportPassReadsASourceAtMostHourlyAfterASuccessfulSync(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// intake is the delivery intake's hold the row leaves: held live where empty, "lapsed", or
		// "none" where no process ever took it.
		intake string
		// arrange leaves CORE's source as the row names it.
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
			// No request to the fake is in flight once the pass has returned.
			fake.branchMissing = true
			pushImport(t, importer)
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

// readRecorder is a githubreads.Recorder that keeps each attempt it is handed, in the order the
// passes recorded them, so a test reads what a pass gave GET /healthz to answer.
type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

// recordedRead is one attempt a readRecorder was handed.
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

// take answers the attempts recorded since the last take, and forgets them.
func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

// leasedImports answers the pass the import's loop runs under its lease (syncAllLeased) over
// importer, each call due one SyncInterval after the one before so the lease's record of the last
// period served never skips it, and the recorder importer records each pass's attempt at reading
// GitHub into.
func leasedImports(t *testing.T, importer *Importer, database *store.Store) (pass func(), reads *readRecorder) {
	t.Helper()
	leases := architectureLeases(t, database)
	reads = &readRecorder{}
	importer.GitHubReads = reads.record
	due := time.Now()
	return func() {
		syncAllLeased(context.Background(), importer, leases, due)
		due = due.Add(SyncInterval)
	}, reads
}

// Each leased import pass records its attempt at reading GitHub, which GET /healthz answers: a
// pass whose first request GitHub answered 503 records failed, with that answer as its cause; the
// next pass, which GitHub answered, records succeeded; and a pass with no enabled source, which
// asks GitHub nothing, records nothing at all.
func TestEachLeasedImportPassRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The first request of a sync looks the installation of the source's repository up.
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

// A leased import pass records failed when a source's sync gives up a read of GitHub on an answer
// the client leaves to its caller and notes nothing of -- a 404 on the installation lookup, a
// missing Contents permission, a 422 for the branch's head, the directory or a file -- so in each
// failed row only the sync's own note can make the record say so, and its cause names what
// failed. A directory GitHub answers 404 for is an empty model (Dir), and notes that do not parse,
// a note over notes.MaxFileSize and a listing over notes.MaxFiles, which DirFiles refuses by the
// listing before any blob read, are the source's content, which last_error records: none is a
// read of GitHub that failed, and each records succeeded, the pass having sent the installation,
// token, head and directory reads.
func TestALeasedImportPassRecordsAReadOfGitHubItGaveUpAsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// arrange sets GitHub's answers before the pass.
		arrange   func(fake *fakeSource)
		succeeded bool
		// causeHas is what the cause of a failed attempt must name.
		causeHas []string
		// lastError is whether the sync records a failure on the source row: every row but the
		// empty directory's, since notes that do not parse fail the sync without failing a read.
		lastError bool
		// lastErrorHas is what a recorded last_error must name, where the row names one.
		lastErrorHas string
	}{{
		name: "a source whose repository the App is not installed on",
		// GitHub answers the installation lookup of a repository the App is not installed on 404.
		arrange:   func(fake *fakeSource) { fake.installationStatus = http.StatusNotFound },
		causeHas:  []string{"not installed", archRepo},
		lastError: true,
	}, {
		name:      "a source whose installation lacks Contents read",
		arrange:   func(fake *fakeSource) { fake.contents = "none" },
		causeHas:  []string{"lacks Contents: read", archRepo},
		lastError: true,
	}, {
		name: "a source whose branch GitHub does not have",
		// GitHub answers the head of a branch it does not have 422 (writeNoCommit).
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
