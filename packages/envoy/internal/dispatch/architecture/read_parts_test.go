package architecture

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storeBlob is the path end of the blob of store.md, the last note of twoNotes a read takes.
const storeBlob = "/git/blobs/blob-store.md"

// partsSource is a source whose GitHub answers each request whose path ends with a key of failing
// with that status. It records in order the paths of the head lookups, trees and blobs it gets.
type partsSource struct {
	fake     *fakeSource
	importer *Importer
	database *store.Store
	requests *allRequests
	mu       sync.Mutex
	failing  map[string]int
	reads    []string
}

func newPartsSource(t *testing.T, files map[string]string) *partsSource {
	t.Helper()
	s := &partsSource{fake: &fakeSource{t: t, files: files}, failing: map[string]int{}}
	s.importer, s.database = newImporterFixture(t, s.fake)
	upstream := s.fake.handler()
	s.requests = countedRequests(t, s.importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := 0
		s.mu.Lock()
		if strings.Contains(r.URL.Path, "/commits/") || strings.Contains(r.URL.Path, "/git/") {
			s.reads = append(s.reads, r.URL.Path)
		}
		for suffix, failing := range s.failing {
			if strings.HasSuffix(r.URL.Path, suffix) {
				status = failing
			}
		}
		s.mu.Unlock()
		if status != 0 {
			writeStatus(w, status)
			return
		}
		upstream.ServeHTTP(w, r)
	}))
	return s
}

// fail makes GitHub answer each request whose path ends with suffix with status, or, with status
// 0, answer it again.
func (s *partsSource) fail(suffix string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if status == 0 {
		delete(s.failing, suffix)
		return
	}
	s.failing[suffix] = status
}

// readsOf runs read and answers the paths of the head lookups, trees and blobs it asked GitHub
// for, in order.
func (s *partsSource) readsOf(read func()) []string {
	s.mu.Lock()
	from := len(s.reads)
	s.mu.Unlock()
	read()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads[from:])
}

// failedRead runs a push's read that GitHub fails with a 503 on the request whose path ends with
// suffix, after which GitHub answers that request again. The read keeps the parts it got.
func (s *partsSource) failedRead(t *testing.T, suffix string) {
	t.Helper()
	s.fail(suffix, http.StatusServiceUnavailable)
	pushImport(t, s.importer)
	s.fail(suffix, 0)
	if recorded := recordedImport(t, s.database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("the read GitHub failed on %s recorded %s; want a failure", suffix, recorded)
	}
	if kept := keptPartsOf(t, s.database); kept == "null" {
		t.Fatalf("the read GitHub failed on %s kept no parts; want the listings and blobs it got", suffix)
	}
}

// dropParts drops CORE's kept parts, as the release before keeps none.
func (s *partsSource) dropParts(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
		t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
	}
}

// retryNow runs CORE's retry, as at its retry time (read_retry_at, the column a save's hold uses).
func retryNow(t *testing.T, importer *Importer, database *store.Store) {
	t.Helper()
	reachTheSaveHold(t, database)
	drainOwed(t, importer)
}

func keptPartsOf(t *testing.T, database *store.Store) string {
	t.Helper()
	var kept string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(read_parts::text, 'null') from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&kept); err != nil {
		t.Fatalf("read CORE's kept parts: %v", err)
	}
	return kept
}

// keptBlobs and keptMaps answer the SHAs of the notes' blobs and of the CI checks map's blobs that
// CORE's parts keep.
func keptBlobs(t *testing.T, database *store.Store) []string {
	t.Helper()
	return keptSHAs(t, database, "blobs")
}

func keptMaps(t *testing.T, database *store.Store) []string {
	t.Helper()
	return keptSHAs(t, database, "maps")
}

func keptSHAs(t *testing.T, database *store.Store, member string) []string {
	t.Helper()
	var shas []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(sha order by sha), '{}')
		from architecture_sources, jsonb_object_keys(coalesce(read_parts -> $2::text, '{}')) sha
		where project_key = 'CORE' and repo = $1
	`, archRepo, member).Scan(&shas); err != nil {
		t.Fatalf("read CORE's kept %s: %v", member, err)
	}
	return shas
}

func requireHeadLookupFirst(t *testing.T, what string, reads []string) {
	t.Helper()
	if len(reads) == 0 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after %s the read asked GitHub for %v; want the head lookup first, not the part the failed read stopped at", what, reads)
	}
}

// anotherBuild answers an importer of another build on importer's database and GitHub, as a process
// of the next release in a rolling deploy.
func anotherBuild(t *testing.T, importer *Importer) *Importer {
	t.Helper()
	other := NewImporter(importer.store, importer.github, events.NewBroker()).ServesBuild("another-build")
	other.PushIntakeHold = importer.PushIntakeHold
	t.Cleanup(other.Close)
	return other
}

// saveInSettings saves CORE's source in Settings as this release's handler does.
func saveInSettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by,
			read_owed_at, read_marks, read_retry_at)
		values ('CORE', $1, 'main', true, 11, '{"kind":"user","id":"alice"}', now(), 1, now() + interval '5 minutes')
		on conflict (project_key, repo) do update set
			branch = excluded.branch,
			enabled = true,
			installation_id = excluded.installation_id,
			created_by = excluded.created_by,
			last_sync_at = null,
			last_commit = null,
			last_tree_sha = null,
			last_error = null,
			last_error_class = null
	`, archRepo); err != nil {
		t.Fatalf("save CORE's source in Settings: %v", err)
	}
}

// releaseBeforeImports writes on CORE's source what the release before's read of twoNotes at
// commitOne writes. That release knows no read_parts, so it leaves them as they are.
func releaseBeforeImports(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = now(), last_commit = $1, last_error = null, last_tree_sha = $2, succeeded_at = now(),
		    failed_tree_sha = null, failed_tree_kind = null, failed_tree_build = null, failed_tree_at = null
		where project_key = 'CORE' and repo = $3
	`, commitOne, archTreeSHA(commitOne, twoNotes(), false), archRepo); err != nil {
		t.Fatalf("write the release before's import of %s: %v", commitOne, err)
	}
}

// A read GitHub fails on a blob with a 503 keeps its parts, and its first retry asks for that blob
// first. GitHub then refuses the blob for good, as for a purged blob, with a 404 or a 422. The
// retry after the failed probe asks for the head first and fails on the blob again; the branch then
// moves with no push, and the next retry asks for the head first, so it imports the moved branch,
// as the release before's next pass does. The head sends GitHub no more requests, charged and
// total, than this release's reads with no part kept at the same times, which stand in for the
// release before's reads.
func TestAPartGitHubKeepsRefusingHidesNoMovedHeadFromTheNextRetry(t *testing.T) {
	t.Parallel()
	for _, refusal := range []int{http.StatusNotFound, http.StatusUnprocessableEntity} {
		t.Run(strconv.Itoa(refusal), func(t *testing.T) {
			t.Parallel()
			head := newPartsSource(t, twoNotes())
			head.failedRead(t, storeBlob)
			head.fail(storeBlob, refusal)
			if probed := head.readsOf(func() { retryNow(t, head.importer, head.database) }); len(probed) != 1 || !strings.HasSuffix(probed[0], storeBlob) {
				t.Fatalf("the first retry asked GitHub for %v; want only the blob the failed read stopped at", probed)
			}
			again := head.readsOf(func() { retryNow(t, head.importer, head.database) })
			requireHeadLookupFirst(t, "the failed probe", again)
			if recorded := recordedImport(t, head.database); len(again) == 0 || !strings.HasSuffix(again[len(again)-1], storeBlob) || !strings.Contains(recorded, " failed: ") {
				t.Fatalf("at the same commit the retry after the failed probe asked GitHub for %v and the source records %s; want the refused blob last, failed again", again, recorded)
			}
			head.fake.commit, head.fake.files = commitTwo, infraFiles()
			moved := head.readsOf(func() { retryNow(t, head.importer, head.database) })
			requireHeadLookupFirst(t, "the branch moved with no push", moved)
			if recorded := recordedImport(t, head.database); recorded != commitTwo {
				t.Fatalf("after the branch moved with no push the next retry asked GitHub for %v and the source records %s; want an import of %s", moved, recorded, commitTwo)
			}
			if got := sourceComponents(t, head.database); !slices.Equal(got, infraComponents) {
				t.Errorf("the retry imported %v; want %v", got, infraComponents)
			}

			before := newPartsSource(t, twoNotes())
			before.fail(storeBlob, http.StatusServiceUnavailable)
			pushImport(t, before.importer)
			before.fail(storeBlob, refusal)
			before.dropParts(t)
			pushImport(t, before.importer)
			before.dropParts(t)
			pushImport(t, before.importer)
			before.fake.commit, before.fake.files = commitTwo, infraFiles()
			before.dropParts(t)
			pushImport(t, before.importer)
			if recorded := recordedImport(t, before.database); recorded != commitTwo {
				t.Fatalf("the reads with no part kept record %s; want an import of %s", recorded, commitTwo)
			}
			h, b := head.requests.receipts(), before.requests.receipts()
			t.Logf("P2_1_RECEIPTS status=%d head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d",
				refusal, h.charged, h.total, b.charged, b.total)
			if h.charged > b.charged || h.total > b.total {
				t.Errorf("the head sent GitHub %+v and the reads with no part kept %+v; want no more, charged and total", h, b)
			}
		})
	}
}

// A read GitHub fails on a blob keeps the listings it got at commitOne. The branch then moves to
// commitTwo, where the notes hold one more note, by a force-push whose push arrives, or by a push
// that is lost, so that the retry reads it. Either read lists the trees at commitTwo and imports
// the notes listed there, not the listings kept at commitOne.
func TestAReadAtAnotherCommitTakesNoListingOfTheFailedReadsCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(*testing.T, *partsSource)
	}{
		{"the push of a force-push", func(t *testing.T, s *partsSource) { pushImport(t, s.importer) }},
		{"the retry after a lost push", func(t *testing.T, s *partsSource) { retryNow(t, s.importer, s.database) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			moved := twoNotes()
			moved["infra.md"] = infraFiles()["infra.md"]
			s.fake.commit, s.fake.files = commitTwo, moved
			reads := s.readsOf(func() { row.read(t, s) })
			if recorded := recordedImport(t, s.database); recorded != commitTwo {
				t.Fatalf("the read at %s records %s; want an import of %s", commitTwo, recorded, commitTwo)
			}
			for _, dir := range []string{dispatchDir, SourceDir} {
				if !slices.ContainsFunc(reads, func(path string) bool { return strings.HasSuffix(path, "/git/trees/"+commitTwo+":"+dir) }) {
					t.Errorf("the read at %s asked GitHub for %v; want the listing of %s at %s, not the one kept at %s", commitTwo, reads, dir, commitTwo, commitOne)
				}
			}
			want := []string{archRepo + " infra", archRepo + " server", archRepo + " store"}
			if got := sourceComponents(t, s.database); !slices.Equal(got, want) {
				t.Errorf("the read at %s imported %v; want %v, the notes listed at %s", commitTwo, got, want, commitTwo)
			}
		})
	}
}

// A retry by a process of another build takes the listings and blobs the failed read kept: it asks
// GitHub for the blob that read stopped at, then for the head, and lists no tree again.
func TestARetryByAnotherBuildListsNoTreeTheFailedReadGot(t *testing.T) {
	t.Parallel()
	s := newPartsSource(t, twoNotes())
	s.failedRead(t, storeBlob)
	reads := s.readsOf(func() { retryNow(t, anotherBuild(t, s.importer), s.database) })
	if len(reads) != 2 || !strings.HasSuffix(reads[0], storeBlob) || !strings.Contains(reads[1], "/commits/") {
		t.Errorf("the retry by another build asked GitHub for %v; want the blob the failed read stopped at, then the head, and no tree", reads)
	}
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Errorf("the retry by another build records %s; want an import of %s", recorded, commitOne)
	}
}

// A push, a save in Settings or a grant after a read GitHub failed on a blob asks for a read the
// head lookup must answer, so the read after it asks GitHub for the head first, not for the part
// the failed read stopped at.
func TestAMarkASaveOrAGrantAfterAFailedReadStartsTheRetryFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event func(*testing.T, *partsSource)
	}{
		{"a push", func(t *testing.T, s *partsSource) { pushImport(t, s.importer) }},
		{"a save in Settings", func(t *testing.T, s *partsSource) {
			saveInSettings(t, s.database)
			retryNow(t, s.importer, s.database)
		}},
		{"a grant", func(t *testing.T, s *partsSource) {
			grantReaches(t, s.importer, s.database, s.fake.installationID, "")
			retryNow(t, s.importer, s.database)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			reads := s.readsOf(func() { row.event(t, s) })
			requireHeadLookupFirst(t, row.name, reads)
			if recorded := recordedImport(t, s.database); recorded != commitOne {
				t.Errorf("the read after %s records %s; want an import of %s", row.name, recorded, commitOne)
			}
		})
	}
}

// Each answer to a read after a read GitHub failed on a blob drops the parts that read kept: a
// touch, after the release before imported the head; a projection; and a failure GitHub answered,
// notes that do not parse.
func TestEveryAnswerDropsTheKeptParts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answer  func(*testing.T, *partsSource)
		failure string
	}{
		{"a touch", func(t *testing.T, s *partsSource) {
			releaseBeforeImports(t, s.database)
			retryNow(t, s.importer, s.database)
		}, ""},
		{"a projection", func(t *testing.T, s *partsSource) { retryNow(t, s.importer, s.database) }, ""},
		{"an answered failure", func(t *testing.T, s *partsSource) {
			s.fake.commit, s.fake.files = commitTwo, unparsableFiles()
			pushImport(t, s.importer)
		}, "duplicate component id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			s.failedRead(t, storeBlob)
			row.answer(t, s)
			recorded := recordedImport(t, s.database)
			if row.failure == "" && recorded != commitOne || row.failure != "" && !strings.Contains(recorded, row.failure) {
				t.Fatalf("after %s the source records %s; want %s", row.name, recorded, cmp.Or(row.failure, commitOne))
			}
			if kept := keptPartsOf(t, s.database); kept != "null" {
				t.Errorf("after %s the source keeps the parts %s; want none", row.name, kept)
			}
		})
	}
}

// The parts hold at most one notes set and one CI checks map. A read GitHub fails on a blob keeps
// the map's blob and the notes' blobs it got at commitOne. The branch moves with no push to
// commitTwo, whose notes and map differ, and the retry probes the blob the read stopped at, then
// fails on the .dispatch tree at commitTwo: it keeps the notes listing of commitOne, so the blobs
// it names, the probed one included, and the map's blob it got. The next retry lists both trees
// at commitTwo and fails on a blob there: the notes' blobs of commitOne, the probed one included,
// and the map's blob of commitOne go, as no listing it holds names them. The read after it asks
// GitHub for the head and the blob alone.
func TestKeptPartsHoldOneNotesSetAndOneMap(t *testing.T) {
	t.Parallel()
	const firstMap, secondMap = "app_id: 15368\n", "app_id: 15369\n"
	s := newPartsSource(t, twoNotes())
	s.fake.ciChecks = new(firstMap)
	s.failedRead(t, storeBlob)
	requireKept := func(what string, blobs, maps []string) {
		t.Helper()
		if got := keptBlobs(t, s.database); !slices.Equal(got, blobs) {
			t.Errorf("%s kept the notes' blobs %v; want %v", what, got, blobs)
		}
		if got := keptMaps(t, s.database); !slices.Equal(got, maps) {
			t.Errorf("%s kept the map's blobs %v; want %v", what, got, maps)
		}
	}
	requireKept("the read GitHub failed on store.md", []string{"blob-server.md"}, []string{ciChecksBlobSHA(firstMap)})

	s.fake.commit, s.fake.files, s.fake.ciChecks = commitTwo, infraFiles(), new(secondMap)
	s.fail(commitTwo+":"+dispatchDir, http.StatusServiceUnavailable)
	// The moved commit does not hold store.md and the probe gets no store.md here: the retry ends
	// with the probe, and the next one starts from the head lookup.
	probed := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(probed) != 1 || !strings.HasSuffix(probed[0], storeBlob) {
		t.Errorf("the retry after the branch moved asked GitHub for %v; want store.md alone, the probe", probed)
	}
	moved := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(moved) != 2 || !strings.Contains(moved[0], "/commits/") || !strings.Contains(moved[1], commitTwo+":"+dispatchDir) {
		t.Errorf("the retry after the probe asked GitHub for %v; want the head and the .dispatch tree at %s", moved, commitTwo)
	}
	if kept := keptPartsOf(t, s.database); !strings.Contains(kept, `"commit": "`+commitTwo+`"`) {
		t.Errorf("the read that failed at %s keeps %s; want its parts at %s", commitTwo, kept, commitTwo)
	}
	requireKept("the read that failed on the .dispatch tree at "+commitTwo, []string{"blob-server.md"}, []string{ciChecksBlobSHA(firstMap)})

	s.fail(commitTwo+":"+dispatchDir, 0)
	s.fail("/git/blobs/blob-infra.md", http.StatusServiceUnavailable)
	listed := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	requireHeadLookupFirst(t, "a probe of the streak", listed)
	requireKept("the read that failed on infra.md at "+commitTwo, []string{"blob-infra-db.md", "blob-infra-dns.md"}, []string{ciChecksBlobSHA(secondMap)})

	s.fail("/git/blobs/blob-infra.md", 0)
	last := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(last) != 2 || !strings.Contains(last[0], "/commits/") || !strings.HasSuffix(last[1], "/git/blobs/blob-infra.md") {
		t.Errorf("the last retry asked GitHub for %v; want the head and infra.md alone", last)
	}
	if recorded := recordedImport(t, s.database); recorded != commitTwo {
		t.Fatalf("the last retry records %s; want an import of %s", recorded, commitTwo)
	}
	if got := sourceComponents(t, s.database); !slices.Equal(got, infraComponents) {
		t.Errorf("the last retry imported %v; want %v", got, infraComponents)
	}
}

// In a rolling deploy the release before imports the head after this release's read GitHub
// failed on a blob, and leaves the parts that read kept. The retry asks GitHub for the head
// alone, as the release before's next read does, finds the head imported and touches the source;
// it does not ask first for the blob the failed read stopped at.
func TestARetryAfterTheReleaseBeforesAnswerStartsFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	s := newPartsSource(t, twoNotes())
	s.failedRead(t, storeBlob)
	releaseBeforeImports(t, s.database)
	reads := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if len(reads) != 1 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after the release before imported %s the retry asked GitHub for %v; want the head lookup alone", commitOne, reads)
	}
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Errorf("the retry records %s; want %s", recorded, commitOne)
	}
}

// shortReads names each path of reads by its end: "head" for a head lookup, else "trees/" and the
// tree's ref or "blobs/" and the blob's SHA.
func shortReads(reads []string) []string {
	short := make([]string, 0, len(reads))
	for _, path := range reads {
		if strings.Contains(path, "/commits/") {
			short = append(short, "head")
			continue
		}
		_, end, _ := strings.Cut(path, "/git/")
		short = append(short, end)
	}
	return short
}

// A push during a read, while GitHub fails a blob, is read from the head lookup at once, as the
// release before reads a source at each push. A push while a retry of a read GitHub failed on that
// blob resolves the source stops the retry's probe, so the retry asks GitHub for the head first. A
// push after a read looked the head up leaves the source due when that read fails, so the next
// read asks GitHub for the head at once, not after the backoff.
func TestAPushDuringAFailingReadIsReadFromTheHeadLookupAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, arm string
		// prepare readies the source; begin starts the read the push comes during and answers the
		// hold that read waits in.
		prepare func(*testing.T, *partsSource)
		begin   func(*testing.T, *partsSource) *releasableHold
		want    []string
	}{
		{"while a retry resolves the source", "push_while_the_retry_resolves", func(t *testing.T, s *partsSource) {
			s.failedRead(t, storeBlob)
			s.fail(storeBlob, http.StatusServiceUnavailable)
			s.fake.holdInstallations = true
			reachTheSaveHold(t, s.database)
		}, func(_ *testing.T, s *partsSource) *releasableHold {
			s.importer.Wake()
			return &s.fake.installations
		}, []string{"head", "blobs/blob-store.md"}},
		{"after a read looked the head up", "push_after_the_head_lookup", func(_ *testing.T, s *partsSource) {
			s.fail(storeBlob, http.StatusServiceUnavailable)
			s.fake.holdArchBlobs = true
		}, func(t *testing.T, s *partsSource) *releasableHold {
			if err := s.importer.Pushed(context.Background(), archRepo, "main", nil); err != nil {
				t.Fatalf("the first push answered %v; want nil", err)
			}
			return &s.fake.blobs
		}, []string{"blobs/blob-store.md", "head", "blobs/blob-store.md"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newPartsSource(t, twoNotes())
			row.prepare(t, s)
			before := s.requests.receipts()
			hold := row.begin(t, s)
			hold.waitHeld(t)
			s.mu.Lock()
			pushed := len(s.reads)
			s.mu.Unlock()
			if err := s.importer.Pushed(context.Background(), archRepo, "main", nil); err != nil {
				t.Fatalf("the push answered %v; want nil", err)
			}
			hold.releaseHeld(t)
			waitForPushWorkers(t, s.importer)
			s.mu.Lock()
			after := shortReads(s.reads[pushed:])
			s.mu.Unlock()
			sent := s.requests.receipts().since(before)
			t.Logf("P2_1_PUSH_DURING_READ arm=%s after_push=%v charged=%d total=%d", row.arm, after, sent.charged, sent.total)
			if !slices.Equal(after, row.want) {
				t.Errorf("after the push GitHub was asked for %v; want %v, the push's read from the head lookup at once", after, row.want)
			}
		})
	}
}

// A read GitHub fails on the CI checks map's blob with a 503 keeps that blob as the part it failed
// on. GitHub then answers the blob with more bytes than a file may hold, though the .dispatch tree
// lists it within that bound. The retry's probe refuses the map as the read does
// (readCIChecksMap), so the retry imports the notes, as the release before does, and asks GitHub
// for the map's blob once.
func TestAProbeRefusesAMapTooLargeAsTheReadDoes(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("#", notes.MaxFileSize+1)
	mapBlob := "/git/blobs/" + ciChecksBlobSHA(large)
	s := newPartsSource(t, twoNotes())
	s.fake.ciChecks, s.fake.ciChecksSize = &large, 14
	s.failedRead(t, mapBlob)
	reads := s.readsOf(func() { retryNow(t, s.importer, s.database) })
	if recorded := recordedImport(t, s.database); recorded != commitOne {
		t.Fatalf("the retry asked GitHub for %v and records %s; want an import of %s with the map refused", reads, recorded, commitOne)
	}
	if asked := slices.DeleteFunc(slices.Clone(reads), func(path string) bool { return !strings.HasSuffix(path, mapBlob) }); len(asked) != 1 {
		t.Errorf("the retry asked GitHub for %v; want the map's blob once", reads)
	}
	if got, want := sourceComponents(t, s.database), []string{archRepo + " server", archRepo + " store"}; !slices.Equal(got, want) {
		t.Errorf("the retry imported %v; want %v", got, want)
	}
}

// pathNotes is a set of 47 notes, n01.md to n47.md; a read takes their blobs in that order.
func pathNotes() map[string]string {
	files := map[string]string{}
	for n := 1; n <= 47; n++ {
		files[noteName(n)] = fmt.Sprintf("---\ntitle: Note %02d\n---\nNote %02d.\n", n, n)
	}
	return files
}

func noteName(n int) string { return fmt.Sprintf("n%02d.md", n) }

// withNoteChanged answers pathNotes with note n's text changed.
func withNoteChanged(n int) map[string]string {
	files := pathNotes()
	files[noteName(n)] += "Changed.\n"
	return files
}

// faultAt fails each request whose path matches, at the simulated time at alone.
func faultAt(at time.Duration, matches func(string) bool) func(time.Duration, string) bool {
	return func(now time.Duration, path string) bool { return now == at && matches(path) }
}

func faults(each ...func(time.Duration, string) bool) func(time.Duration, string) bool {
	return func(now time.Duration, path string) bool {
		return slices.ContainsFunc(each, func(fails func(time.Duration, string) bool) bool { return fails(now, path) })
	}
}

func endsWith(suffix string) func(string) bool {
	return func(path string) bool { return strings.HasSuffix(path, suffix) }
}

// blobOf matches the blob of note n, whose SHA follows its content (blobShaFollowsContent).
func blobOf(n int) func(string) bool {
	return func(path string) bool { return strings.Contains(path, "/git/blobs/blob-"+noteName(n)+"-") }
}

// pathRow is a read of pathNotes that GitHub fails at 0, and the retries after it.
type pathRow struct {
	name, arm string
	// moved is the notes the branch holds at commitTwo from 1 minute on, with no push; nil: the
	// branch stays at commitOne.
	moved map[string]string
	// buildAt is when a process of another build starts to read the source; 0: none does.
	buildAt time.Duration
	// fails names the requests GitHub refuses with a 503 at a simulated time.
	fails func(time.Duration, string) bool
	// unchanged says no note changes, so the head lists the notes tree once.
	unchanged bool
	// overUntil, when not 0, pins a named limit: just before the release before's hourly read number
	// overUntil the head has sent GitHub exactly overCharged charged requests and overTotal requests
	// in all more than the release before, and from that read on no more.
	overUntil              int
	overCharged, overTotal int64
}

// runPath simulates a day of the head's reads of row's source, a minute apart to 2 hours and then
// an hour apart, with the hourly mark, and measures them against two schedules of the release
// before, which this release's read with no part kept stands in for: a pass every 5 minutes, whose
// first pass after the read at 0 reads the source at 5 minutes, and a slow pass, at 15 minutes 10
// seconds; both then read it each hour. Through the release before's hourly read at 1 hour 15
// minutes 10 seconds and every later time to 24 hours, the head sends GitHub no more requests than
// either, charged and total, unless the row pins a named limit (overUntil). The head asks GitHub for each tree and
// blob once, lists the notes tree once when no note changed, and imports the branch head. Where
// another build reads, the release before's stand-in reads from a new process at the same time.
func runPath(t *testing.T, row pathRow) {
	t.Helper()
	const horizon = 24 * time.Hour
	const hourlyRead = time.Hour + 15*time.Minute + 10*time.Second
	// source answers a source whose GitHub fails what row names at the simulated time its second
	// result sets, and whose branch that function moves at 1 minute when row moves it.
	source := func() (*outage, func(time.Duration)) {
		var now atomic.Int64
		o := newOutage(t, pathNotes(), func(r *http.Request) bool { return row.fails(time.Duration(now.Load()), r.URL.Path) })
		o.fake.blobShaFollowsContent = true
		return o, func(at time.Duration) {
			now.Store(int64(at))
			if row.moved != nil && at >= time.Minute {
				o.fake.commit, o.fake.files = commitTwo, row.moved
			}
		}
	}
	always := horizon + time.Hour
	started := time.Now()
	head, headAt := source()
	reader := head.importer
	var headReads []timedRead
	headAt(0)
	head.read(t, row.arm+"_head", &headReads, 0, always, func() { pushImport(t, reader) })
	for at := time.Duration(0); at < horizon; {
		step := time.Minute
		if at >= 2*time.Hour {
			step = time.Hour
		}
		at += step
		ageReads(t, head.database, step)
		if row.buildAt > 0 && at == row.buildAt {
			reader = anotherBuild(t, head.importer)
		}
		headAt(at)
		head.read(t, row.arm+"_head", &headReads, at, always, func() {
			if at%time.Hour == 0 {
				reader.markStale(context.Background())
			}
			drainOwed(t, reader)
		})
	}
	if took := time.Since(started); took > 45*time.Second {
		t.Fatalf("the simulated day took %v; want under 45s, so no retry time passed between its minutes", took)
	}
	if head.refused.Load() == 0 {
		t.Fatal("GitHub refused no request of the head's reads; want the read at 0 to fail")
	}

	for _, model := range []struct {
		name  string
		first time.Duration
	}{{"every_5_minutes", 5 * time.Minute}, {"slow_pass_15_minutes", 15*time.Minute + 10*time.Second}} {
		schedule := []time.Duration{0}
		for at := model.first; at <= horizon; at += time.Hour {
			schedule = append(schedule, at)
		}
		before, beforeAt := source()
		beforeReader := before.importer
		var beforeReads []timedRead
		previous := time.Duration(0)
		for _, at := range schedule {
			if row.buildAt > 0 && at >= row.buildAt && beforeReader == before.importer {
				beforeReader = anotherBuild(t, before.importer)
			}
			ageReads(t, before.database, at-previous)
			previous = at
			if _, err := before.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
				t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
			}
			beforeAt(at)
			before.read(t, row.arm+"_release_before", &beforeReads, at, always, func() { pushImport(t, beforeReader) })
		}
		if len(beforeReads) != len(schedule) {
			t.Fatalf("the release before's %d reads (%s) sent GitHub requests at %d of them; want every one", len(schedule), model.name, len(beforeReads))
		}
		for _, end := range []time.Duration{15 * time.Minute, 45 * time.Minute, time.Hour + 5*time.Minute, hourlyRead,
			2*time.Hour + 5*time.Minute, 2*time.Hour + 15*time.Minute + 10*time.Second, horizon} {
			h, b := sentBy(headReads, end), sentBy(beforeReads, end)
			t.Logf("P1_PATH_SUM arm=%s model=%s through=%s head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d",
				row.arm, model.name, end, h.charged, h.total, b.charged, b.total)
		}
		ends := []time.Duration{horizon}
		even := hourlyRead
		if row.overUntil > 0 {
			even = model.first + time.Duration(row.overUntil)*time.Hour
			over := even - time.Second
			h, b := sentBy(headReads, over), sentBy(beforeReads, over)
			t.Logf("P1_NAMED_LIMIT arm=%s model=%s through=%s head_over_charged=%d head_over_total=%d even_at=%s",
				row.arm, model.name, over, h.charged-b.charged, h.total-b.total, even)
			if h.charged-b.charged != row.overCharged || h.total-b.total != row.overTotal {
				t.Errorf("through %s, just before the release before's hourly read %d (%s), the head sent GitHub %+v and the release before %+v; want exactly %d charged and %d in all more",
					over, row.overUntil, model.name, h, b, row.overCharged, row.overTotal)
			}
			ends = append(ends, even)
		}
		for _, read := range slices.Concat(headReads, beforeReads) {
			if read.at >= even {
				ends = append(ends, read.at)
			}
		}
		for _, end := range ends {
			if h, b := sentBy(headReads, end), sentBy(beforeReads, end); h.charged > b.charged || h.total > b.total {
				t.Errorf("through %s the head sent GitHub %+v and the release before (%s) %+v; want no more, charged and total", end, h, model.name, b)
			}
		}
	}
	head.mu.Lock()
	listings := 0
	for path, answers := range head.answered {
		if answers > 1 {
			t.Errorf("GitHub answered the head's reads %d times for %s; want once: a tree or blob a read got is kept", answers, path)
		}
		if strings.HasSuffix(path, ":"+SourceDir) {
			listings += answers
		}
	}
	head.mu.Unlock()
	if row.unchanged && listings != 1 {
		t.Errorf("GitHub listed the notes tree %d times for the head; want once, as no note changed", listings)
	}
	want := commitOne
	if row.moved != nil {
		want = commitTwo
	}
	if recorded := recordedImport(t, head.database); recorded != want {
		t.Errorf("after the outage the head's source records %s; want an import of %s", recorded, want)
	}
}

// Path A: a read GitHub fails on the blob of note k of 47 at 0. The branch moves with no push at 1
// minute, to a commit where no note or one other note changed, and the head's retry at 15 minutes
// probes the blob, finds the moved head and meets a 503 on the .dispatch tree at that commit,
// which no read of the release before meets. The retry at 45 minutes takes the notes listing and
// the blobs the reads got. Where the read at 0 got no blob before the failed one (k = 1) and a note
// changed, nothing pays for that second 503: a named limit, pinned at exactly one request over the
// release before until its second hourly read (mutant-retry-5m-path-a breaks it).
func TestABranchThatMovesDuringAnOutageCostsNoMoreThanTheReleaseBeforeByItsHourlyRead(t *testing.T) {
	t.Parallel()
	for _, k := range []int{1, 2, 24, 47} {
		for _, changed := range []bool{false, true} {
			row := pathRow{
				name:      fmt.Sprintf("blob %d of 47, no note changed", k),
				arm:       fmt.Sprintf("path_a_blob_%d_unchanged", k),
				moved:     pathNotes(),
				fails:     faults(faultAt(0, blobOf(k)), faultAt(15*time.Minute, endsWith(commitTwo+":"+dispatchDir))),
				unchanged: !changed,
			}
			if changed {
				other := 47
				if k == 47 {
					other = 1
				}
				row.name, row.arm, row.moved = fmt.Sprintf("blob %d of 47, note %d changed", k, other), fmt.Sprintf("path_a_blob_%d_changed", k), withNoteChanged(other)
				if k == 1 {
					row.overUntil, row.overCharged, row.overTotal = 2, 1, 1
				}
			}
			t.Run(row.name, func(t *testing.T) { runPath(t, row) })
		}
	}
}

// Path B: a read GitHub fails on the blob of note k of 47 at 0, and a process of another build
// reads the source from 15 minutes on, as in a rolling deploy, while GitHub fails the .dispatch
// tree at 15 minutes. The retry by the other build takes the listings and blobs the read at 0 got,
// so it asks GitHub for no tree again and never meets that 503.
func TestARetryByAnotherBuildCostsNoMoreThanTheReleaseBeforeByItsHourlyRead(t *testing.T) {
	t.Parallel()
	for _, k := range []int{1, 2, 24, 47} {
		row := pathRow{
			name:      fmt.Sprintf("blob %d of 47", k),
			arm:       fmt.Sprintf("path_b_blob_%d", k),
			buildAt:   15 * time.Minute,
			fails:     faults(faultAt(0, blobOf(k)), faultAt(15*time.Minute, endsWith(commitOne+":"+dispatchDir))),
			unchanged: true,
		}
		t.Run(row.name, func(t *testing.T) { runPath(t, row) })
	}
}

// A read GitHub fails at 0 on the .dispatch tree, the notes tree or the first blob, and GitHub
// answers again after it. The branch moves with no push at 1 minute, to a commit where no note or
// the first note changed. The head's retry at 15 minutes probes the part at the commit the read
// failed at before it finds the moved head, so where the moved commit does not hold that part, the
// probe costs one request the release before does not send: a named limit, pinned at its measured
// excess over the release before until its first hourly read (mutant-no-probe-left breaks it).
// The notes listing the probe got serves the moved commit where no note changed, and the first
// blob where its note did not change.
func TestAProbeOfAPartTheBranchLeftCostsNoMoreByTheReleaseBeforesHourlyRead(t *testing.T) {
	t.Parallel()
	for _, part := range []struct {
		name, arm string
		matches   func(string) bool
	}{
		{"the .dispatch tree", "dispatch_tree", endsWith(commitOne + ":" + dispatchDir)},
		{"the notes tree", "notes_tree", endsWith(commitOne + ":" + SourceDir)},
		{"the first blob", "first_blob", blobOf(1)},
	} {
		for _, changed := range []bool{false, true} {
			row := pathRow{
				name:      part.name + ", no note changed",
				arm:       "probe_left_" + part.arm + "_unchanged",
				moved:     pathNotes(),
				fails:     faultAt(0, part.matches),
				unchanged: !changed,
			}
			if changed {
				row.name, row.arm, row.moved = part.name+", the first note changed", "probe_left_"+part.arm+"_changed", withNoteChanged(1)
			}
			switch {
			case part.arm == "dispatch_tree":
				row.overUntil, row.overCharged, row.overTotal = 1, 1, 1
			case part.arm == "first_blob" && changed:
				// Measured: one charged request and one installation lookup more.
				row.overUntil, row.overCharged, row.overTotal = 1, 1, 2
			}
			t.Run(row.name, func(t *testing.T) { runPath(t, row) })
		}
	}
}
