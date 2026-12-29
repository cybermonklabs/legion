package architecture

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (b *pushBus) publishGitHub(t *testing.T, event, delivery, id string, body map[string]any) {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: delivery, Body: body, EventID: "event-" + id, TraceID: "trace-" + id,
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("a %s delivery %s makes %d envelopes, want 1", event, delivery, len(items))
	}
	items[0].DedupeKey = "github." + id
	if err := items[0].Validate(); err != nil {
		t.Fatalf("the envelope of %s delivery %s: %v", event, delivery, err)
	}
	before := b.lastSequence(t)
	if err := b.publisher.Publish(items[0]); err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
	if after := b.lastSequence(t); after != before+1 {
		t.Fatalf("the stream's last sequence went from %d to %d after the publish of %s; want one more message", before, after, id)
	}
}

func (b *pushBus) lastSequence(t *testing.T) uint64 {
	t.Helper()
	stream, err := b.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream.State.LastSeq
}

func pushBody(t *testing.T, owner, name, ref string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(pushFixture)
	if err != nil {
		t.Fatalf("read the push fixture: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the push fixture: %v", err)
	}
	body["ref"] = ref
	body["repository"] = map[string]any{
		"name": name, "full_name": owner + "/" + name, "owner": map[string]any{"login": owner},
	}
	return body
}

func lastCommitOf(t *testing.T, database *store.Store, repo string) string {
	t.Helper()
	var commit string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(last_commit, 'never imported') from architecture_sources where project_key = 'CORE' and repo = $1
	`, repo).Scan(&commit); err != nil {
		t.Fatalf("read CORE's source %s: %v", repo, err)
	}
	return commit
}

func marked(t *testing.T, database *store.Store) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select read_owed_at is not null from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&marked); err != nil {
		t.Fatalf("read the mark of CORE's source: %v", err)
	}
	return marked
}

// An event that ends the App's access (an installation deleted or suspended, the repository removed
// from the installation, or a change to the repository) reads each source it reaches once, so the
// source records that GitHub now refuses its read, rather than keep the notes of a read GitHub no
// longer allows until its next push. A change to the repository reaches that repository's source
// alone: a second source on the same installation, in another repository, is neither marked nor
// read.
func TestAnEventThatEndsAccessReadsEachSourceItReachesOnce(t *testing.T) {
	t.Parallel()
	installation := map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}}
	arch := map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo, "private": true,
		"owner": map[string]any{"login": "legion"}}
	for _, row := range []struct {
		name, event string
		body        map[string]any
		second      bool
	}{
		{"an installation deleted", "installation", map[string]any{"action": "deleted", "installation": installation,
			"repositories": []any{arch}}, false},
		{"an installation suspended", "installation", map[string]any{"action": "suspend", "installation": installation,
			"repositories": []any{arch}}, false},
		{"the repository removed from the installation", "installation_repositories", map[string]any{"action": "removed",
			"installation": installation, "repositories_added": []any{}, "repositories_removed": []any{arch}}, false},
		{"the repository made private", "repository", map[string]any{"action": "privatized", "repository": arch,
			"installation": map[string]any{"id": float64(11)}}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if answer := syncCore(context.Background(), importer); answer.err != nil {
				t.Fatalf("import the source: %+v", answer)
			}
			if row.second {
				if _, err := database.Pool.Exec(context.Background(), `
					insert into architecture_sources (project_key, repo, branch, installation_id, created_by, answered_at)
					values ('CORE', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}', now())
				`); err != nil {
					t.Fatalf("add a second source on the installation: %v", err)
				}
			}
			fake.installationStatus = http.StatusNotFound
			pushes := startPushBus(t, importer, database)
			before := countsOf(fake)
			pushes.publishGitHub(t, row.event, "end-1", "end-1", row.body)
			pushes.awaitHandedOver(t)
			waitForPushWorkers(t, importer)
			if row.second {
				var marks int64
				var unread bool
				if err := database.Pool.QueryRow(context.Background(), `
					select read_marks, last_sync_at is null from architecture_sources where project_key = 'CORE' and repo = 'legion/ops'
				`).Scan(&marks, &unread); err != nil || marks != 0 || !unread {
					t.Fatalf("the repository's event marked legion/ops %d times (unread %t, err %v); want no mark and no read: it reaches %s alone",
						marks, unread, err, archRepo)
				}
			}
			if made := countsOf(fake).since(before); made.installations != 1 {
				t.Fatalf("the event made %+v GitHub calls; want 1 installation lookup, the read that records GitHub's refusal", made)
			}
			if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
				t.Fatalf("after the event the source records %s; want GitHub's refusal of its read", recorded)
			}
		})
	}
}

// A grant reads every enabled source of its installation, or of an installation of its account,
// and not only one whose last read GitHub refused the App: a read GitHub refused while the grant was
// on its way may record its refusal only after the grant looked for it.
func TestAGrantReadsEverySourceOfItsInstallationOrAccount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		installation int64
		account      string
		read         bool
	}{
		{"a grant on the source's installation", 11, "", true},
		{"a grant on another installation of the repository's owner", 12, "Legion", true},
		{"a grant on another installation of another account", 12, "acme", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if answer := syncCore(ctx, importer); answer.err != nil {
				t.Fatalf("import the source: %+v", answer)
			}
			fake.commit = commitTwo
			before := countsOf(fake)
			grantReaches(t, importer, database, row.installation, row.account)
			heads, commit := 0, commitOne
			if row.read {
				heads, commit = 1, commitTwo
			}
			if made := countsOf(fake).since(before); made.heads != heads {
				t.Fatalf("the grant made %+v GitHub calls; want %d head lookups", made, heads)
			}
			if got := lastCommitOf(t, database, archRepo); got != commit {
				t.Fatalf("after the grant the source holds %s; want %s", got, commit)
			}
		})
	}
}

// A grant stores its mark on each source in its own transaction, so a process that stops after the
// intake acknowledged the grant and before the read leaves the source owed to the next process.
func TestAGrantStoresItsMarkBeforeItAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	importer.Close()
	grantReaches(t, importer, database, 11, "legion")
	if !marked(t, database) {
		t.Fatal("the grant answered with the source not owed a read; want it owed, so the next process reads it")
	}
	fake.commit = commitTwo
	drainOwed(t, restartedImporter(t, importer))
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the next process's reads the source holds %s; want %s", got, commitTwo)
	}
}

// The start mark reads a source no answer reached for a day, so a push that never reached the
// importer leaves its source stale a day at most; it reads no source an answer reached within the
// day.
func TestTheStartMarkReadsASourceNoAnswerReachedForADay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	for _, repo := range []string{archRepo, infraRepo} {
		if _, err := importer.Sync(ctx, "CORE", repo); err != nil {
			t.Fatalf("import %s: %v", repo, err)
		}
	}
	importer.Close()
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = last_sync_at - case when repo = $1 then interval '25 hours' else interval '23 hours' end,
		    answered_at = answered_at - case when repo = $1 then interval '25 hours' else interval '23 hours' end
	`, infraRepo); err != nil {
		t.Fatalf("age the sources' reads: %v", err)
	}
	fake.commit = commitTwo
	fake.repos[infraRepo].commit = commitInfraTwo
	before := countsOf(fake)
	startReads(t, restartedImporter(t, importer))
	if got := lastCommitOf(t, database, infraRepo); got != commitInfraTwo {
		t.Fatalf("after the start mark %s, read 25 hours ago, holds %s; want its moved head %s", infraRepo, got, commitInfraTwo)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("after the start mark %s, read 23 hours ago, holds %s; want %s, which no mark read again", archRepo, got, commitOne)
	}
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the start mark made %+v GitHub calls; want the one head lookup of the source read 25 hours ago", made)
	}
}

// A push's read that GitHub fails with a 5xx leaves the source owed, so a process that stops before
// the retry time leaves the source to the next process, which reads it once that time comes.
func TestAReadGitHubFailedLeavesItsSourceOwedToTheNextProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit, fake.treeStatus = commitTwo, http.StatusBadGateway
	pushImport(t, importer)
	importer.Close()
	if !marked(t, database) {
		t.Fatalf("after a read GitHub failed the source records %s and is owed no read; want it owed, so the next process reads it",
			recordedImport(t, database))
	}
	fake.treeStatus = 0
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, restartedImporter(t, importer))
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the next process's read the source holds %s; want the pushed %s", got, commitTwo)
	}
}

// A running process marks each hour, by the database's clock, a source no answer reached for a
// day, and reads only such a source; its own clock does not move here.
func TestARunningProcessReadsEachHourASourceNoAnswerReachedForADay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	hours := clocktest.New(time.Now())
	importer.Clock = hours
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, importer)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	hour := func(what string) {
		t.Helper()
		next := hours.Now().Add(time.Hour)
		testwait.Until(t, what+": the hourly check to arm", func() (string, bool) {
			select {
			case <-done:
				t.Fatalf("%s: Run returned after its start mark; want it to mark each hour until its context ends", what)
			default:
			}
			return "", slices.Contains(hours.Armed(), next)
		})
		hours.Advance(time.Hour)
		hours.AwaitArmedAt(t, what+": the mark to end and arm the next", next.Add(time.Hour))
		waitForPushWorkers(t, importer)
	}
	ageSync(t, database, "23 hours")
	fake.commit = commitTwo
	before := countsOf(fake)
	hour("a source read 23 hours ago")
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the check over a source read 23 hours ago made %+v GitHub calls; want none", made)
	}
	ageSync(t, database, "2 hours")
	hour("a source read 25 hours ago")
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the check over a source read 25 hours ago made %+v GitHub calls; want its one head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the check the source holds %s; want its moved head %s", got, commitTwo)
	}
	hour("a source read within the hour")
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the check after the read made %+v GitHub calls in all; want no more than the read's", made)
	}
}

// One GitHub delivery of a push is imported once, however many times the intake receives it.
func TestADeliveryOfAPushReceivedTwiceIsImportedOnce(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	pushes := startPushBus(t, importer, database)
	body := pushBody(t, "legion", "arch", "refs/heads/main")
	pushes.publishGitHub(t, "push", "push-once", "push-once-1", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after the push the source records %s; want an import of %s", recorded, commitOne)
	}
	before := countsOf(fake)
	pushes.publishGitHub(t, "push", "push-once", "push-once-2", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the second receipt of the push's delivery made %+v GitHub calls; want none", made)
	}
}

// A push's read whose installation token GitHub fails to mint with a 5xx leaves the source owed,
// and the read at its retry time mints again and imports it.
func TestAReadWhoseTokenMintGitHubFailedWithA5xxIsReadAgainAtItsRetry(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), mintStatus: http.StatusBadGateway, mintFailures: 1}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if !marked(t, database) {
		t.Fatalf("after the mint GitHub failed the source records %s and is owed no read; want it owed", recordedImport(t, database))
	}
	if _, err := database.Pool.Exec(context.Background(), `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
		t.Fatalf("reach the source's retry time: %v", err)
	}
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after the read at the retry time the source records %s; want an import of %s", recorded, commitOne)
	}
	if mints := fake.mintCount(); mints != 2 {
		t.Fatalf("the reads asked GitHub for %d tokens; want 2, the failed mint and the one at the retry time", mints)
	}
}
