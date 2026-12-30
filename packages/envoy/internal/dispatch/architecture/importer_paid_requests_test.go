package architecture

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	lastingToken = time.Hour
	endingToken  = time.Minute

	changedNote = "---\ntitle: Server\n---\nThe server, changed.\n"
)

func newCountedFixture(t *testing.T, fake *fakeSource, tokenLife time.Duration) (*Importer, *store.Store, *githubtest.ETags) {
	t.Helper()
	_, database := newImporterFixture(t, fake)
	github := &githubtest.ETags{Next: fake.handler()}
	return countedImporter(t, database, github, tokenLife), database, github
}

func countedImporter(t *testing.T, database *store.Store, github *githubtest.ETags, tokenLife time.Duration, options ...githubapp.Option) *Importer {
	t.Helper()
	var minted atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"token": fmt.Sprintf("ghs_counted_%d", minted.Add(1)), "expires_at": time.Now().Add(tokenLife).Format(time.RFC3339),
		}); err != nil {
			t.Errorf("encode token: %v", err)
		}
	})
	mux.Handle("/", github)
	importer := NewImporter(database, newGitHubClient(t, mux, options...), events.NewBroker())
	importer.PushIntakeHold = delivery.PushIntakeHold()
	t.Cleanup(importer.Close)
	return importer
}

func paidPaths(answered []githubtest.Answered) []string {
	var paid []string
	for _, request := range answered {
		if request.Paid() {
			paid = append(paid, request.Path)
		}
	}
	return paid
}

func headRequests(answered []githubtest.Answered) []githubtest.Answered {
	var heads []githubtest.Answered
	for _, request := range answered {
		if strings.HasSuffix(request.Path, "/commits/main") {
			heads = append(heads, request)
		}
	}
	return heads
}

func firstImport(t *testing.T, importer *Importer, github *githubtest.ETags) {
	t.Helper()
	if first := syncCore(t.Context(), importer); first.err != nil {
		t.Fatalf("the first import: %v", first.err)
	}
	github.Take()
}

func pushCommit(t *testing.T, importer *Importer, commit string) {
	t.Helper()
	if err := importer.Pushed(t.Context(), archRepo, "main", commit); err != nil {
		t.Fatalf("Pushed of %q answered %v; want nil", commit, err)
	}
	waitForPushWorkers(t, importer)
}

func requireImported(t *testing.T, database *store.Store, commit string, files map[string]string) {
	t.Helper()
	if recorded := recordedImport(t, database); recorded != commit {
		t.Fatalf("the source records %s; want %s, the branch's head", recorded, commit)
	}
	var succeeded bool
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(succeeded_at = last_sync_at, false) from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&succeeded); err != nil || !succeeded {
		t.Fatalf("the source's last sync succeeded: %t (%v); want it recorded in succeeded_at", succeeded, err)
	}
	var got []string
	for _, row := range componentRows(t, database) {
		id, _, _ := strings.Cut(row, "|")
		got = append(got, id+".md")
	}
	if want := slices.Sorted(maps.Keys(files)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Fatalf("the model holds the components of %v; want those of %v", got, want)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushThatChangesNothingUnderDispatchPaysForNoRequest(t *testing.T) {
	for _, row := range []struct {
		name           string
		pushes, digits int
	}{
		{"one push", 1, 40},
		{"ten pushes", 10, 40},
		{"one push of a SHA-256 repository", 1, 64},
	} {
		t.Run(row.name, func(t *testing.T) {
			commit := func(n int) string { return fmt.Sprintf("%0*x", row.digits, n+1) }
			fake := &fakeSource{t: t, files: validFiles(), commit: commit(0), ciChecks: new("app_id: 15368\n")}
			importer, database, github := newCountedFixture(t, fake, lastingToken)
			firstImport(t, importer, github)
			components, written := componentRows(t, database), projectEvents(t, database)
			logged := capturePushLogs(t)

			var paid []string
			for n := range row.pushes {
				fake.commit = commit(n + 1)
				pushCommit(t, importer, fake.commit)
				requireImported(t, database, fake.commit, fake.files)
				paid = append(paid, paidPaths(github.Take())...)
			}
			t.Logf("%d pushes paid for %d requests: %q", row.pushes, len(paid), paid)
			if len(paid) != 0 {
				t.Errorf("%d pushes that changed nothing under .dispatch paid for %q; want no request", row.pushes, paid)
			}
			if got := componentRows(t, database); !reflect.DeepEqual(got, components) {
				t.Errorf("the pushes changed the model to %v; want %v", got, components)
			}
			if got := projectEvents(t, database); !reflect.DeepEqual(got, written) {
				t.Errorf("the pushes left the events %v; want %v", got, written)
			}
			versions := ciChecksMapRows(t, database)
			if len(versions) != 1 {
				t.Fatalf("the pushes left %d versions of the checks map; want 1", len(versions))
			}
			requireCIChecksMapHead(t, database, archRepo, versions[0].id, fake.commit)
			var imports []string
			for _, line := range logtest.JSONLines(t, logged.String()) {
				if line["msg"] == importedAfterPushMessage {
					imports = append(imports, fmt.Sprintf("%v %v", line["commit"], line["pushes"]))
				}
			}
			var want []string
			for n := range row.pushes {
				want = append(want, commit(n+1)+" 1")
			}
			if !slices.Equal(imports, want) {
				t.Errorf("the log names the imports %q; want %q", imports, want)
			}
		})
	}
}

func TestAPushThatChangesANoteReadsThatNote(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	firstImport(t, importer, github)
	fake.takeNoteQueries()

	files := validFiles()
	files["server.md"] = changedNote
	fake.commit, fake.files = commitTwo, files
	pushCommit(t, importer, commitTwo)

	requireImported(t, database, commitTwo, files)
	requireSnapshot(t, database, commitTwo, files)
	repo := "/repos/" + archRepo
	want := []string{
		repo + "/git/trees/" + commitTwo + ":" + dispatchDir,
		repo + "/git/trees/" + commitTwo + ":" + SourceDir,
		"/graphql",
	}
	if paid := paidPaths(github.Take()); !slices.Equal(paid, want) {
		t.Fatalf("the push of a changed note paid for %q; want %q", paid, want)
	}
	if asked := noteIDs(fake.takeNoteQueries()...); !slices.Equal(asked, []string{githubtest.BlobID(changedNote)}) {
		t.Fatalf("the push of a changed note asked for the notes %q; want that note alone", asked)
	}
}

func TestAListIsAskedAgainOnlyWithAComputedETag(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	github.FixETags("one for every listing")
	firstImport(t, importer, github)

	files := validFiles()
	files["server.md"] = changedNote
	fake.commit, fake.files = commitTwo, files
	pushCommit(t, importer, commitTwo)
	requireImported(t, database, commitTwo, files)
	requireSnapshot(t, database, commitTwo, files)
}

func TestAPushImportsTheHeadThatGitHubHoldsWhateverItsEventNames(t *testing.T) {
	t.Parallel()
	files := map[string]map[string]string{
		commitOne: validFiles(), commitTwo: infraFiles(), commitThree: {"server.md": "---\ntitle: Server\n---\nAlone.\n"},
	}
	for _, row := range []struct {
		name     string
		imported []string
		head     string
		events   []string
		together bool
	}{
		{"the older of two pushes is announced last", []string{commitOne}, commitThree, []string{commitThree, commitTwo}, false},
		{"one import answers both of them", []string{commitOne}, commitThree, []string{commitThree, commitTwo}, true},
		{"a forced push goes back to an older commit", []string{commitOne, commitTwo}, commitOne, []string{commitOne}, false},
		{"the pushed commit is no longer the head", []string{commitOne}, commitThree, []string{commitTwo}, false},
		{"the last imported commit is announced again", []string{commitOne, commitTwo}, commitThree, []string{commitTwo}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t}
			fake.commit, fake.files = row.imported[0], files[row.imported[0]]
			importer, database, github := newCountedFixture(t, fake, lastingToken)
			for _, commit := range row.imported {
				fake.commit, fake.files = commit, files[commit]
				firstImport(t, importer, github)
			}
			fake.commit, fake.files, fake.holdInstallations = row.head, files[row.head], row.together
			for n, commit := range row.events {
				if err := importer.Pushed(t.Context(), archRepo, "main", commit); err != nil {
					t.Fatalf("Pushed of %s answered %v; want nil", commit, err)
				}
				switch {
				case !row.together:
					waitForPushWorkers(t, importer)
				case n == 0:
					fake.installations.waitHeld(t)
				}
			}
			if row.together {
				fake.installations.releaseHeld(t)
				waitForPushWorkers(t, importer)
			}
			requireImported(t, database, row.head, files[row.head])
			heads := headRequests(github.Take())
			t.Logf("GitHub was asked for the head: %+v", heads)
			newest := row.events[len(row.events)-1]
			if row.together && (len(heads) == 0 || heads[0].IfNoneMatch != `"`+newest+`"`) {
				t.Errorf("GitHub was asked for the head %+v while both pushes waited; want the commit of the newest event, %s, sent", heads, newest)
			}
		})
	}
}

func TestAPushWithNoUsableCommitIsImported(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, commit string }{
		{"no commit", ""},
		{"a deleted branch's zeros", strings.Repeat("0", 40)},
		{"a deleted branch's zeros in a SHA-256 repository", strings.Repeat("0", 64)},
		{"an abbreviated commit", commitTwo[:12]},
		{"a commit with a line end", commitTwo + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database, github := newCountedFixture(t, fake, lastingToken)
			firstImport(t, importer, github)
			fake.commit, fake.files = commitTwo, infraFiles()
			pushCommit(t, importer, row.commit)
			requireImported(t, database, commitTwo, fake.files)
			heads := headRequests(github.Take())
			if len(heads) != 1 || strings.TrimPrefix(heads[0].IfNoneMatch, "W/") != `"`+commitOne+`"` {
				t.Fatalf("GitHub was asked for the head %+v; want once, with the last imported commit %s", heads, commitOne)
			}
		})
	}
}

func TestAPushAfterANewTokenPaysForNoRequest(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, endingToken)
	firstImport(t, importer, github)
	tokens := map[string]bool{}
	for _, commit := range []string{commitTwo, commitThree} {
		fake.commit = commit
		pushCommit(t, importer, commit)
		requireImported(t, database, commit, fake.files)
		answered := github.Take()
		for _, head := range headRequests(answered) {
			tokens[head.Authorization] = true
		}
		if paid := paidPaths(answered); len(paid) != 0 {
			t.Errorf("the push of %s after a new token paid for %q; want no request", commit, paid)
		}
	}
	if len(tokens) != 2 {
		t.Fatalf("the two imports used %d tokens; want one each", len(tokens))
	}
}

func TestAScheduledImportAsksWithTheLastImportedCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	firstImport(t, importer, github)

	next := countedImporter(t, database, github, lastingToken)
	syncAll(ctx, next)
	requireImported(t, database, commitOne, fake.files)
	if heads := headRequests(github.Take()); len(heads) != 1 || heads[0].Paid() {
		t.Fatalf("the first pass of a new process asked for the unmoved head %+v; want once, unpaid", heads)
	}

	fake.commit, fake.files = commitTwo, infraFiles()
	syncAll(ctx, next)
	requireImported(t, database, commitTwo, fake.files)
}

func TestAScheduledImportOfARefusedHeadPaysForItOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database, github := newCountedFixture(t, fake, lastingToken)
	firstImport(t, importer, github)
	fake.commit, fake.files = commitBroken, unparsableFiles()
	pushCommit(t, importer, commitBroken)
	if recorded := recordedImport(t, database); !strings.HasPrefix(recorded, commitOne+" failed: ") {
		t.Fatalf("after the push of notes that do not parse the source records %s; want %s and the failure", recorded, commitOne)
	}

	const passes = 4
	for range passes {
		syncAll(ctx, importer)
	}
	heads := headRequests(github.Take())
	if paid := paidPaths(heads); len(heads) != 1+passes || len(paid) > 1 {
		t.Fatalf("the push and %d passes asked for the head %+v; want each asked and at most one paid", passes, heads)
	}
}
