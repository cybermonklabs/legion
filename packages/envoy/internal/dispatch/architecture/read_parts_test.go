package architecture

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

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

func keptBlobs(t *testing.T, database *store.Store) []string {
	t.Helper()
	var blobs []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(sha order by sha), '{}')
		from architecture_sources, jsonb_object_keys(coalesce(read_parts->'blobs', '{}')) sha
		where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&blobs); err != nil {
		t.Fatalf("read CORE's kept blobs: %v", err)
	}
	return blobs
}

func requireHeadLookupFirst(t *testing.T, what string, reads []string) {
	t.Helper()
	if len(reads) == 0 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after %s the read asked GitHub for %v; want the head lookup first, not the part the failed read stopped at", what, reads)
	}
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
// first. GitHub then refuses the blob for good, as for a purged blob, with a 404 or a 422, and the
// branch moves with no push. The retry after the failed probe asks for the head, so it imports the
// moved branch, as the release before's next pass does. The head sends GitHub no more requests,
// charged and total, than this release's reads with no part kept at the same times, which stand
// in for the release before's reads.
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
			head.fake.commit, head.fake.files = commitTwo, infraFiles()
			moved := head.readsOf(func() { retryNow(t, head.importer, head.database) })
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

// A retry by a process of another build lists with its own keep rules, so it takes no listing
// the failed read kept and asks GitHub for the head first, not for the part that read stopped at.
func TestARetryByAnotherBuildStartsFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	s := newPartsSource(t, twoNotes())
	s.failedRead(t, storeBlob)
	other := NewImporter(s.database, s.importer.github, events.NewBroker()).ServesBuild("another-build")
	other.PushIntakeHold = s.importer.PushIntakeHold
	t.Cleanup(other.Close)
	reads := s.readsOf(func() { retryNow(t, other, s.database) })
	requireHeadLookupFirst(t, "a read by another build", reads)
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

// A read GitHub fails on a blob keeps the CI checks map's blob and the notes' blobs it got at
// commitOne. The branch moves, and the next read fails on the .dispatch tree at commitTwo, so it
// holds no listing: it keeps no blob, as no listing it holds names one.
func TestKeptPartsHoldNoBlobOfACommitTheBranchLeft(t *testing.T) {
	t.Parallel()
	const firstMap, secondMap = "app_id: 15368\n", "app_id: 15369\n"
	s := newPartsSource(t, twoNotes())
	s.fake.ciChecks = new(firstMap)
	s.failedRead(t, storeBlob)
	if got, want := keptBlobs(t, s.database), []string{ciChecksBlobSHA(firstMap), "blob-server.md"}; !slices.Equal(got, want) {
		t.Fatalf("the read GitHub failed on store.md kept the blobs %v; want %v", got, want)
	}
	s.fake.commit, s.fake.files, s.fake.ciChecks = commitTwo, infraFiles(), new(secondMap)
	s.fail(commitTwo+":"+dispatchDir, http.StatusServiceUnavailable)
	pushImport(t, s.importer)
	if got := keptBlobs(t, s.database); len(got) != 0 {
		t.Errorf("the read that failed on the .dispatch tree at %s kept the blobs %v of %s; want none", commitTwo, got, commitOne)
	}
	if kept := keptPartsOf(t, s.database); !strings.Contains(kept, `"commit": "`+commitTwo+`"`) {
		t.Errorf("the read that failed at %s keeps %s; want its parts at %s", commitTwo, kept, commitTwo)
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
