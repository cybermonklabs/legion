package architecture

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reSaveSource runs the settings PUT's own upsert (api/architecture_source.go's
// putArchitectureSource) for CORE's legion/arch source on its unchanged branch: the person saves
// the same repository and branch again, which clears last_sync_at, last_commit, last_tree_sha,
// last_error, succeeded_at and the recorded failure.
func reSaveSource(t *testing.T, process *Importer) {
	t.Helper()
	if _, err := process.store.Pool.Exec(context.Background(), reSave, reSaveArgs...); err != nil {
		t.Fatalf("re-save the source as the settings PUT does: %v", err)
	}
}

// reSave and reSaveArgs are the settings PUT's upsert of CORE's source on its unchanged branch.
const reSave = `
	insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by, read_owed_at, read_marks)
	values ($1, $2, $3, true, $4, $5, now(), 1)
	on conflict (project_key, repo) do update set
		branch = excluded.branch,
		enabled = true,
		installation_id = excluded.installation_id,
		created_by = excluded.created_by,
		last_sync_at = null,
		last_commit = null,
		last_tree_sha = null,
		last_error = null,
		succeeded_at = null,
		failed_tree_sha = null,
		failed_tree_kind = null,
		failed_tree_build = null,
		failed_tree_at = null,
		read_owed_at = coalesce(architecture_sources.read_owed_at, now()),
		read_marks = architecture_sources.read_marks + 1,
		read_retry_at = null,
		settings_saves = architecture_sources.settings_saves + 1
`

var reSaveArgs = []any{"CORE", archRepo, "main", int64(11), `{"kind":"user","id":"alice"}`}

// A process loads a freshly saved source (last_sync_at null) and is held in its blob reads at the
// older head until its claim lapses, as a stopped process's does; another process claims the source
// and imports the newer head; the person then re-saves the same repository and branch, which sets
// last_sync_at back to null and marks the source owed. Once released, the held process must record
// nothing (its claim is gone), and the read the save owes records the newer head: the row, the
// components and the events must stay at the newer head.
func TestASettingsReSaveDuringTwoSyncsNeverLeavesTheEarlierHead(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	held := syncInBackground(a)
	branch.waitHeld(t)
	if _, err := database.Pool.Exec(context.Background(), `update architecture_sources set read_claim_until = now() - interval '1 second'`); err != nil {
		t.Fatalf("let the held process's claim lapse: %v", err)
	}
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	reSaveSource(t, b)
	branch.releaseHeld()

	answer := testwait.Receive(t, "the held sync to end once released", held)
	if !errors.Is(answer.err, errFenced) {
		t.Fatalf("the held sync answered %v; want errFenced: another process took its lapsed claim", answer.err)
	}
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)

	var lastCommit *string
	if err := database.Pool.QueryRow(context.Background(),
		`select last_commit from architecture_sources where project_key = 'CORE'`).Scan(&lastCommit); err != nil {
		t.Fatalf("read the source row: %v", err)
	}
	if lastCommit == nil || *lastCommit != commitTwo {
		got := "<nil>"
		if lastCommit != nil {
			got = *lastCommit
		}
		t.Errorf("the row records commit %s, want %s: the held sync recorded the older head it read "+
			"after another process took its claim and imported %s", got, commitTwo, commitTwo)
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, infraComponents) {
		t.Errorf("components = %#v\nwant the newer head's %#v: the held sync projected the older head over it", got, infraComponents)
	}
	got := projectEvents(t, database)
	newer := slices.Index(got, "architecture.synced "+commitTwo)
	if newer < 0 {
		t.Fatalf("events = %#v, want an architecture.synced for %s", got, commitTwo)
	}
	if slices.Contains(got[newer+1:], "architecture.synced "+commitOne) {
		t.Errorf("events = %#v: architecture.synced for the older head %s was emitted after the newer head %s's",
			got, commitOne, commitTwo)
	}
}

// A save in Settings during a read leaves the read's claim in place, so no other process claims the
// source beside it; the read, which read the settings the save replaced, stores nothing, and the read
// the save owes stores the moved head once the first read ends. A save that gave the claim back
// would let the other process's claim start a second read during the first.
func TestASettingsSaveDuringAReadStartsNoReadBesideItAndTheReadStoresNothing(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	held := syncInBackground(a)
	branch.waitHeld(t)
	reSaveSource(t, b)
	if claim, err := b.claimOwed(context.Background()); err != nil || claim != nil {
		t.Fatalf("another process's claim after the save took %+v (err %v); want none: the held read still holds the source", claim, err)
	}
	branch.moveHead(commitTwo)
	branch.releaseHeld()

	answer := testwait.Receive(t, "the held sync to end once released", held)
	if !errors.Is(answer.err, errFenced) {
		t.Fatalf("the held sync answered %v; want errFenced: a save in Settings came after its claim", answer.err)
	}
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the save's read the source holds %s; want the moved head %s", got, commitTwo)
	}
}

// A source whose every sync is held by a GitHub rate limit recorded in github_rate_limits fails
// the same way each time; the importer's rule is that the same failure over and over emits one
// architecture.sync_failed event, not one per sync. The second sync runs after a minute has passed
// on the database's clock (the recorded limit's end moved one minute closer), as a later tick does.
func TestAHeldGitHubRateLimitEmitsOneSyncFailedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	_, database := newImporterFixture(t, fake)

	limits := ratelimit.New(database.Pool)
	pemText, err := fixtureKeyPEM()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}, server.URL, githubapp.WithLimits(limits))
	if err != nil {
		t.Fatalf("new github client: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())

	if _, err := limits.Record(ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record the App's rate limit: %v", err)
	}

	first, err := importer.Sync(ctx, "CORE", archRepo)
	var limited *githubapp.RateLimitError
	if !errors.As(err, &limited) || !limited.Held {
		t.Fatalf("first sync: err = %v, want the held rate limit", err)
	}
	if _, err := database.Pool.Exec(ctx, `update github_rate_limits set until = until - interval '1 minute'`); err != nil {
		t.Fatalf("pass a minute on the recorded limit: %v", err)
	}
	second, err := importer.Sync(ctx, "CORE", archRepo)
	if !errors.As(err, &limited) || !limited.Held {
		t.Fatalf("second sync: err = %v, want the held rate limit", err)
	}

	var failed []string
	for _, event := range projectEvents(t, database) {
		if strings.HasPrefix(event, "architecture.sync_failed ") {
			failed = append(failed, event)
		}
	}
	if len(failed) != 1 {
		text := func(value *string) string {
			if value == nil {
				return "<nil>"
			}
			return *value
		}
		t.Errorf("one held rate limit over two syncs emitted %d architecture.sync_failed events, want 1: "+
			"the failure text carries the limit's remaining wait, so every sync records a \"changed\" error "+
			"(last_error %q then %q)\nevents: %#v", len(failed), text(first.LastError), text(second.LastError), failed)
	}
}
