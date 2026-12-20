package architecture

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// archRepo is the repository newImporterFixture's source of CORE reads.
const archRepo = "legion/arch"

// The fixture repositories' commits: full 40-hex SHAs, the only answer Ref accepts.
const (
	commitOne    = "1111111111111111111111111111111111111111"
	commitTwo    = "2222222222222222222222222222222222222222"
	commitThree  = "3333333333333333333333333333333333333333"
	commitBroken = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	// The heads of the sources other than legion/arch's main: legion/arch's own
	// in the collision race, acme/infra's two, legion/ops's, and acme/broken's,
	// whose branch is missing.
	commitArch       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	commitInfraOne   = "cccccccccccccccccccccccccccccccccccccccc"
	commitInfraTwo   = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	commitOps        = "dddddddddddddddddddddddddddddddddddddddd"
	commitAcmeBroken = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// writeCommit answers the commits route as GitHub does: the bare sha for Accept:
// application/vnd.github.sha, the commit's JSON otherwise.
func writeCommit(w http.ResponseWriter, r *http.Request, sha string) {
	if r.Header.Get("Accept") == "application/vnd.github.sha" {
		w.Header().Set("Content-Type", "application/vnd.github.sha")
		fmt.Fprint(w, sha)
		return
	}
	fmt.Fprintf(w, `{"sha":%q}`, sha)
}

// writeNoCommit answers the commits route as GitHub does for a branch that
// does not exist: 422 with its JSON error body.
func writeNoCommit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, r.PathValue("branch"))
}

// fakeSource is the GitHub App surface a sync walks: installation lookup,
// token mint, branch commit, the .dispatch listing, the architecture
// directory's subtree, and blob reads. Each repository answers its own head,
// files and failures: archRepo, the fixture's source, answers commit, files,
// ciChecks, branchMissing, treeFailure, treeStatus, blobStatus and
// ciChecksBlobStatus, and every other repository answers its entry in repos (a
// repository in neither has no installation, and its reads answer 404).
// archRepo is matched without case, as GitHub matches a repository's name.
// branchMissing answers the commits route as GitHub does for a branch that does
// not exist: 422 (see writeNoCommit). files is keyed by the file name inside
// SourceDir; the subtree sha is derived from the files, so identical files under
// a new commit answer the same sha exactly like git would. ciChecks, where not
// nil, is the text of .dispatch/ci-checks.yaml, whose blob sha is derived from
// it (ciChecksBlobSHA). installationStatus, when not zero, answers every
// installation lookup with that status and GitHub's error body instead of the
// installation.
type fakeSource struct {
	t                  *testing.T
	installationID     int64
	installationStatus int
	contents           string
	commit             string
	files              map[string]string
	ciChecks           *string
	branchMissing      bool
	treeFailure        bool
	treeStatus         int
	blobStatus         int
	ciChecksBlobStatus int
	// ciChecksSize, when not zero, is the size the .dispatch listing names for the CI checks map in
	// place of its text's length, so the listing can name one size while the blob holds another.
	ciChecksSize int
	repos        map[string]*fakeRepo
	// defaultBranch is every repository's default branch in the repository object, main where it
	// is empty, and defaultBranchStatus, when not zero, answers each read of that object with that
	// status and GitHub's error body instead.
	defaultBranch       string
	defaultBranchStatus int
	// treeShaFollowsCommit makes every commit answer a distinct subtree sha
	// even for identical files, so a test can force the full projection path.
	treeShaFollowsCommit bool
	// holdArchBlobs is fakeRepo.holdBlobs for archRepo, whose repository repo
	// builds from the fields above.
	holdArchBlobs bool
	// holdInstallations holds every installation lookup until the test
	// releases it. A sync's installation lookup is its first GitHub call and
	// is never served from a cache, so a second caller of one source that
	// arrives while this hold stands is certainly inside the running flight
	// before any head is read.
	holdInstallations bool

	mu                sync.Mutex
	installationReads int
	headReads         int
	treeReads         int
	blobReads         int
	repositoryReads   int
	// blobs is the hold holdArchBlobs (or another repository's holdBlobs)
	// stops its reads at, and installations the one holdInstallations stops
	// its lookups at.
	blobs         releasableHold
	installations releasableHold
}

// releasableHold is one route of the fake held open: every read the hold
// stops waits until the test releases it, so a test can keep one sync
// mid-fetch while it drives another caller. A test writes fakeSource as a
// literal and there is no constructor to make the channels in, so whichever
// side comes first — the test's waitHeld or the read it waits for — makes
// them.
type releasableHold struct {
	open     sync.Once
	held     chan struct{}
	release  chan struct{}
	arrived  sync.Once
	released sync.Once
}

// channels answers the hold's two channels: held, which the first read the
// hold stops closes, and release, which the test closes to let them answer.
func (h *releasableHold) channels(t *testing.T) (held, release chan struct{}) {
	h.open.Do(func() {
		h.held, h.release = make(chan struct{}), make(chan struct{})
		// A test that fails with a read still held must not hang the package.
		t.Cleanup(func() { h.releaseHeld(t) })
	})
	return h.held, h.release
}

// waitHeld returns once a held read has arrived.
func (h *releasableHold) waitHeld(t *testing.T) {
	t.Helper()
	held, _ := h.channels(t)
	testwait.Receive(t, "a read to reach the hold", held)
}

// releaseHeld lets every held read answer.
func (h *releasableHold) releaseHeld(t *testing.T) {
	_, release := h.channels(t)
	h.released.Do(func() { close(release) })
}

// wait blocks a held read until the release or the request's end.
func (h *releasableHold) wait(t *testing.T, r *http.Request) {
	held, release := h.channels(t)
	h.arrived.Do(func() { close(held) })
	select {
	case <-release:
	case <-r.Context().Done():
	}
}

// fakeRepo is one repository of the fake GitHub other than archRepo: its
// branch head, its architecture files, its CI checks map and its failures.
type fakeRepo struct {
	commit        string
	files         map[string]string
	ciChecks      *string
	branchMissing bool
	treeFailure   bool
	// treeStatus and blobStatus, when not zero, answer each subtree read and
	// every blob read with that status and GitHub's error body: a 404 subtree
	// is a commit without the directory (Dir reads it as empty), and a 422 is
	// an answer the client leaves to its caller. ciChecksBlobStatus, when not
	// zero, answers the read of the CI checks map's blob alone so, and
	// ciChecksSize is fakeSource.ciChecksSize for this repository.
	treeStatus         int
	blobStatus         int
	ciChecksBlobStatus int
	ciChecksSize       int
	// holdBlobs holds this repository's blob reads until the test releases
	// them, so one source can be the slow one while another answers at once.
	holdBlobs bool
}

// repo answers the repository the request's route names, as it stands now.
func (f *fakeSource) repo(r *http.Request) (fakeRepo, bool) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	if strings.EqualFold(name, archRepo) {
		return fakeRepo{
			commit: f.commit, files: f.files, ciChecks: f.ciChecks, branchMissing: f.branchMissing,
			treeFailure: f.treeFailure, treeStatus: f.treeStatus, blobStatus: f.blobStatus,
			ciChecksBlobStatus: f.ciChecksBlobStatus, ciChecksSize: f.ciChecksSize, holdBlobs: f.holdArchBlobs,
		}, true
	}
	repo, ok := f.repos[name]
	if !ok {
		return fakeRepo{}, false
	}
	return *repo, true
}

// archTreeSHA is the subtree sha the fakes answer for the architecture files of commit: derived
// from the files alone, or from the commit too where followsCommit.
func archTreeSHA(commit string, files map[string]string, followsCommit bool) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	digest := sha256.New()
	if followsCommit {
		_, _ = fmt.Fprintf(digest, "%s\x00", commit)
	}
	for _, name := range names {
		_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
	}
	return "tree-" + hex.EncodeToString(digest.Sum(nil))[:12]
}

// ciChecksBlobSHA is the blob sha fakeSource answers for a .dispatch/ci-checks.yaml of content.
func ciChecksBlobSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "blob-cichecks-" + hex.EncodeToString(sum[:])[:12]
}

// dispatchTree answers the .dispatch listing of the fakes: the architecture subtree of id subSHA,
// and the CI checks map of blob sha mapSHA and size mapSize where mapSHA is not empty, under a
// tree sha derived from both.
func dispatchTree(t *testing.T, w http.ResponseWriter, subSHA, mapSHA string, mapSize int) {
	digest := sha256.New()
	_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", archSubdirName, subSHA)
	entries := []map[string]any{{"path": archSubdirName, "mode": "040000", "type": "tree", "sha": subSHA}}
	if mapSHA != "" {
		_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", cichecks.FileName, mapSHA)
		entries = append(entries, map[string]any{
			"path": cichecks.FileName, "mode": "100644", "type": "blob", "sha": mapSHA, "size": mapSize,
		})
	}
	if err := json.NewEncoder(w).Encode(map[string]any{
		"sha": "dispatch-" + hex.EncodeToString(digest.Sum(nil))[:12], "truncated": false, "tree": entries,
	}); err != nil {
		t.Errorf("encode .dispatch tree: %v", err)
	}
}

func (f *fakeSource) reads() (trees, blobs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.treeReads, f.blobReads
}

// lookups counts what a sync asks for before it reads any content: the
// repository's installation, and its branch's head.
func (f *fakeSource) lookups() (installations, heads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installationReads, f.headReads
}

// repositoryReadCount is how many reads of a repository object (GET /repos/{owner}/{repo}) the
// fake answered.
func (f *fakeSource) repositoryReadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repositoryReads
}

func (f *fakeSource) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.installationReads++
		f.mu.Unlock()
		if f.holdInstallations {
			f.installations.wait(f.t, r)
		}
		if f.installationStatus != 0 {
			writeStatus(w, f.installationStatus)
			return
		}
		if _, ok := f.repo(r); !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		contents := f.contents
		if contents == "" {
			contents = "read"
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": f.installationID, "app_slug": "dispatch-test",
			"permissions": map[string]string{"contents": contents},
		}); err != nil {
			f.t.Errorf("encode installation: %v", err)
		}
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"token": "ghs_fake_source", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		}); err != nil {
			f.t.Errorf("encode token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.repositoryReads++
		f.mu.Unlock()
		if _, ok := f.repo(r); !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.defaultBranchStatus != 0 {
			writeStatus(w, f.defaultBranchStatus)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"full_name": r.PathValue("owner") + "/" + r.PathValue("repo"), "default_branch": cmp.Or(f.defaultBranch, "main"),
		}); err != nil {
			f.t.Errorf("encode repository: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.headReads++
		f.mu.Unlock()
		repo, ok := f.repo(r)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if repo.branchMissing {
			writeNoCommit(w, r)
			return
		}
		writeCommit(w, r, repo.commit)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.treeReads++
		f.mu.Unlock()
		commit, dir, ok := strings.Cut(r.PathValue("ref"), ":")
		if !ok || (dir != dispatchDir && dir != SourceDir) {
			f.t.Errorf("tree read %q is neither %s nor %s", r.PathValue("ref"), dispatchDir, SourceDir)
		}
		repo, ok := f.repo(r)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if repo.treeFailure {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"upstream is sad"}`)
			return
		}
		if repo.treeStatus != 0 {
			writeStatus(w, repo.treeStatus)
			return
		}
		subSHA := archTreeSHA(commit, repo.files, f.treeShaFollowsCommit)
		if dir == dispatchDir {
			mapSHA, mapSize := "", 0
			if repo.ciChecks != nil {
				mapSHA, mapSize = ciChecksBlobSHA(*repo.ciChecks), cmp.Or(repo.ciChecksSize, len(*repo.ciChecks))
			}
			dispatchTree(f.t, w, subSHA, mapSHA, mapSize)
			return
		}
		names := make([]string, 0, len(repo.files))
		for name := range repo.files {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := []map[string]any{}
		for _, name := range names {
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(repo.files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": subSHA, "truncated": false, "tree": entries,
		}); err != nil {
			f.t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.blobReads++
		f.mu.Unlock()
		repo, _ := f.repo(r)
		if repo.holdBlobs {
			f.blobs.wait(f.t, r)
		}
		blobSHA := r.PathValue("sha")
		if strings.HasPrefix(blobSHA, "blob-cichecks-") {
			if repo.ciChecksBlobStatus != 0 {
				writeStatus(w, repo.ciChecksBlobStatus)
				return
			}
			if repo.blobStatus != 0 {
				writeStatus(w, repo.blobStatus)
				return
			}
			if repo.ciChecks == nil || ciChecksBlobSHA(*repo.ciChecks) != blobSHA {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"content": base64.StdEncoding.EncodeToString([]byte(*repo.ciChecks)), "encoding": "base64",
			}); err != nil {
				f.t.Errorf("encode ci-checks blob: %v", err)
			}
			return
		}
		if repo.blobStatus != 0 {
			writeStatus(w, repo.blobStatus)
			return
		}
		content, ok := repo.files[strings.TrimPrefix(blobSHA, "blob-")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			f.t.Errorf("encode blob: %v", err)
		}
	})
	return mux
}

// writeStatus answers status with GitHub's JSON error body for it.
func writeStatus(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"message":%q,"status":"%d"}`, http.StatusText(status), status)
}

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEager.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

// fixtureKeyPEM is the PEM of the one App key every client this package's tests build signs with,
// generated once per test binary on first use: generating a 2048-bit key costs 70-200 ms, more on
// a loaded runner, and no test here needs a key of its own. A client only reads the key, and
// rsa.PrivateKey signs safely from many goroutines, so parallel tests share it.
var fixtureKeyPEM = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

// newGitHubClient serves handler as the GitHub API and returns an App client
// pointed at it.
func newGitHubClient(t *testing.T, handler http.Handler) *githubapp.Client {
	t.Helper()
	pemText, err := fixtureKeyPEM()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	base := githubtest.Server(t, githubtest.Spec{Handle: handler.ServeHTTP})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new github client: %v", err)
	}
	return client
}

// newImporterFixture seeds project CORE with an architecture source pointing
// at the fake GitHub, and returns the importer plus the database. The importer
// names the delivery intake's hold as the server's does, so its pass skips a
// synced source only while a test makes that hold live (holdPushIntake). It
// is closed when the test ends, so a flight a cancelled caller left behind
// does not outlive the pool it writes to.
func newImporterFixture(t *testing.T, fake *fakeSource) (*Importer, *store.Store) {
	t.Helper()
	if fake.installationID == 0 {
		fake.installationID = 11
	}
	if fake.commit == "" {
		fake.commit = commitOne
	}
	client := newGitHubClient(t, fake.handler())

	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', $1, '{"kind":"user","id":"alice"}')
	`, fake.installationID); err != nil {
		t.Fatalf("seed source: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())
	importer.PushIntakeHold = delivery.PushIntakeHold()
	// Cleanups run last registered first, and the pool's is storetest.Open's
	// above, so this one ends the flights before the pool closes under them.
	t.Cleanup(importer.Close)
	return importer, database
}

func projectEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, coalesce(payload->>'commit', payload->>'error'), notify
		from events where type like 'architecture.%' order by id
	`)
	if err != nil {
		t.Fatalf("query architecture events: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var eventType, detail string
		var notify bool
		if err := rows.Scan(&eventType, &detail, &notify); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		if notify {
			t.Errorf("%s woke agents; importer events are retained, never waking", eventType)
		}
		got = append(got, eventType+" "+detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate events: %v", err)
	}
	return got
}

func componentRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, title, prose, coalesce(parent, ''), external, array_to_string(paths, ',')
		from components where project_key = 'CORE' order by id
	`)
	if err != nil {
		t.Fatalf("query components: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, title, prose, parent, paths string
		var external bool
		if err := rows.Scan(&id, &title, &prose, &parent, &external, &paths); err != nil {
			t.Fatalf("scan component: %v", err)
		}
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%t|%s", id, title, strings.TrimSpace(prose), parent, external, paths))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate components: %v", err)
	}
	return got
}

const validAPI = "---\ntitle: HTTP API\nparent: server\ndepends_on: [store]\npaths: [internal/api]\n---\nThe API.\n"

func validFiles() map[string]string {
	return map[string]string{
		"api.md":    validAPI,
		"server.md": "---\ntitle: Server\n---\nThe server.\n",
		"store.md":  "---\ntitle: Store\nexternal: true\n---\nThe store.\n",
	}
}

func TestSyncProjectsComponentsDependenciesAndSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitOne || source.LastError != nil || source.LastSyncAt == nil {
		t.Fatalf("source after sync: %+v", source)
	}
	want := []string{
		"api|HTTP API|The API.|server|false|internal/api",
		"server|Server|The server.||false|",
		"store|Store|The store.||true|",
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("components = %#v\nwant %#v", got, want)
	}

	var dependencies string
	if err := database.Pool.QueryRow(ctx, `
		select string_agg(from_id || '->' || to_id, ',' order by from_id, to_id) from component_depends
	`).Scan(&dependencies); err != nil || dependencies != "api->store" {
		t.Fatalf("dependencies = %q err %v", dependencies, err)
	}

	var files map[string]string
	var commit string
	if err := database.Pool.QueryRow(ctx,
		`select commit, files from architecture_snapshots where project_key = 'CORE'`).Scan(&commit, &files); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if commit != commitOne || files["api.md"] != validAPI {
		t.Fatalf("snapshot: commit=%q files=%#v", commit, files)
	}

	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{"architecture.synced " + commitOne}) {
		t.Fatalf("events = %#v", got)
	}
}

// An unchanged head of a healthy source is the short-circuit: the freshness
// stamp moves, nothing is fetched past the head lookup, nothing is
// re-projected, no event — which is also what bounds a caller looping the
// sync route.
func TestSyncSameCommitIsIdempotentEventlessAndFetchesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	before := componentRows(t, database)
	treesBefore, blobsBefore := fake.reads()
	var firstSync time.Time
	if err := database.Pool.QueryRow(ctx, `select last_sync_at from architecture_sources where project_key = 'CORE'`).Scan(&firstSync); err != nil {
		t.Fatalf("read last_sync_at: %v", err)
	}

	for range 5 {
		source, err := importer.Sync(ctx, "CORE", archRepo)
		if err != nil {
			t.Fatalf("re-sync: %v", err)
		}
		if source.LastSyncAt == nil || !source.LastSyncAt.After(firstSync) {
			t.Fatalf("same-commit re-import did not refresh last_sync_at: %v -> %v", firstSync, source.LastSyncAt)
		}
	}
	if trees, blobs := fake.reads(); trees != treesBefore || blobs != blobsBefore {
		t.Fatalf("unchanged head re-fetched: tree reads %d -> %d, blob reads %d -> %d", treesBefore, trees, blobsBefore, blobs)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Fatalf("re-import changed the projection: %#v", got)
	}
	var snapshots int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1", snapshots, err)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{"architecture.synced " + commitOne}) {
		t.Fatalf("same-commit re-import emitted an event: %#v", got)
	}
}

// The head moved but the architecture directory did not (a push elsewhere in
// the repository): the subtree sha matches, so the new commit is recorded
// without a blob read, a snapshot, a re-projection, or an event.
func TestSyncMovedHeadWithUnchangedTreeRecordsTheCommitOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	before := componentRows(t, database)
	_, blobsBefore := fake.reads()

	fake.commit = commitTwo
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("moved-head sync: %v", err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitTwo || source.LastError != nil {
		t.Fatalf("source after moved head: %+v", source)
	}
	if _, blobs := fake.reads(); blobs != blobsBefore {
		t.Fatalf("unchanged tree re-read blobs: %d -> %d", blobsBefore, blobs)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Fatalf("unchanged tree changed the projection: %#v", got)
	}
	var snapshots int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1 (the model did not change)", snapshots, err)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{"architecture.synced " + commitOne}) {
		t.Fatalf("unchanged tree emitted an event: %#v", got)
	}

	// A real model change under the next head goes the whole way again.
	fake.commit = commitThree
	fake.files = map[string]string{"server.md": "---\ntitle: Server\n---\nThe server.\n"}
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("changed-tree sync: %v", err)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, []string{"server|Server|The server.||false|"}) {
		t.Fatalf("components after the tree changed = %#v", got)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{
		"architecture.synced " + commitOne, "architecture.synced " + commitThree,
	}) {
		t.Fatalf("events = %#v", got)
	}
}

func TestSyncInvalidSetKeepsThePreviousProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	before := componentRows(t, database)

	fake.commit = commitBroken
	fake.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil {
		t.Fatal("invalid set was accepted")
	}
	if source.LastError == nil || !strings.Contains(*source.LastError, "duplicate component id") {
		t.Fatalf("last_error = %v", source.LastError)
	}
	if source.LastCommit == nil || *source.LastCommit != commitOne {
		t.Fatalf("last_commit moved to the rejected commit: %v", source.LastCommit)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Fatalf("invalid set disturbed the projection: %#v", got)
	}
	if got := projectEvents(t, database); len(got) != 2 || !strings.HasPrefix(got[1], "architecture.sync_failed ") {
		t.Fatalf("events = %#v", got)
	}
}

func TestSyncRepeatedIdenticalFailureEmitsOneEventAndRecoveryEmitsSynced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, branchMissing: true, files: validFiles()}
	importer, database := newImporterFixture(t, fake)

	for attempt := range 3 {
		if _, err := importer.Sync(ctx, "CORE", archRepo); err == nil {
			t.Fatalf("attempt %d: missing branch was accepted", attempt)
		}
	}
	got := projectEvents(t, database)
	if len(got) != 1 || !strings.HasPrefix(got[0], "architecture.sync_failed ") {
		t.Fatalf("a persistently broken source emitted %#v", got)
	}

	// Recovery: the same commit it never managed to import, so only the
	// cleared error can explain the event.
	fake.branchMissing = false
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("recovery sync: %v", err)
	}
	if got := projectEvents(t, database); len(got) != 2 || got[1] != "architecture.synced "+commitOne {
		t.Fatalf("recovery events = %#v", got)
	}

	// And the recovered source stays silent while nothing changes.
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("steady sync: %v", err)
	}
	if got := projectEvents(t, database); len(got) != 2 {
		t.Fatalf("steady sync emitted an event: %#v", got)
	}
}

func TestSyncRemovedFileRetiresItsComponent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	fake.commit = commitTwo
	fake.files = map[string]string{"server.md": "---\ntitle: Server\n---\nThe server.\n"}
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, []string{"server|Server|The server.||false|"}) {
		t.Fatalf("components after removal = %#v", got)
	}
	var dependencies int
	if err := database.Pool.QueryRow(ctx, `select count(*) from component_depends`).Scan(&dependencies); err != nil || dependencies != 0 {
		t.Fatalf("dependency rows = %d err %v, want 0", dependencies, err)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{
		"architecture.synced " + commitOne, "architecture.synced " + commitTwo,
	}) {
		t.Fatalf("events = %#v", got)
	}
}

// Two callers of one source cost one set of GitHub calls: they share the
// flight, so GitHub is asked once for the installation, once for the head,
// once for the .dispatch listing, once for the notes' tree and once per file,
// one snapshot is written, one event is emitted, and both callers are answered
// that one row. The second caller starts while the first's installation lookup
// is held — the flight's first GitHub call, and an uncached one — so it joins
// the flight before any head is read.
func TestTwoConcurrentImportsOfOneSourceShareOneGitHubSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := validFiles()
	fake := &fakeSource{t: t, files: files, holdInstallations: true}
	importer, database := newImporterFixture(t, fake)
	taken := countFlightsTaken(importer)

	started := syncInBackground(importer)
	fake.installations.waitHeld(t)
	joined := joinInBackground(t, importer, taken, archRepo)
	fake.installations.releaseHeld(t)

	for _, caller := range []struct {
		who      string
		answered <-chan syncAnswer
	}{
		{"the caller that started the flight", started},
		{"the caller that joined it", joined},
	} {
		answer := waitForSync(t, caller.answered, caller.who)
		if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
			t.Fatalf("%s answered %+v (err %v); want the row at %s with no error",
				caller.who, answer.source, answer.err, commitOne)
		}
	}

	installations, heads := fake.lookups()
	trees, blobs := fake.reads()
	if installations != 1 || heads != 1 || trees != 2 || blobs != len(files) {
		t.Fatalf("two callers of one source cost %d installation lookups, %d head lookups, %d tree reads and %d blob reads; want 1, 1, 2 and %d",
			installations, heads, trees, blobs, len(files))
	}
	var snapshots int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1", snapshots, err)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{"architecture.synced " + commitOne}) {
		t.Fatalf("two callers of one source emitted %#v, want one architecture.synced", got)
	}
}

// One source's slow GitHub holds up no other source of its project: a flight
// is one source's, so acme/infra imports and answers while legion/arch is
// still inside the blob read the test holds.
//
// The pooled-connection check is folded in because it belongs to the same
// held moment: while a sync waits on GitHub it must hold no pooled
// connection. The code keeps that rule — loadSourceByRepo is one
// Pool.QueryRow, resolve's transaction commits before the token call, and
// Ref, Dir and DirFiles all run outside every transaction — so the check
// passes today and earns its place the day someone moves a fetch inside a
// transaction, where a slow GitHub would hold a connection of the shared
// pool for as long as it took.
func TestASlowSourceDoesNotBlockAnotherSourceOfItsProject(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())

	slow := syncInBackground(importer)
	fake.blobs.waitHeld(t)
	if use := database.Pool.Use(); use.InUse != 0 {
		t.Fatalf("%d pooled connections are in use while a sync waits on GitHub; want 0, because no fetch may run inside a transaction", use.InUse)
	}

	infra := waitForSync(t, syncRepoInBackground(importer, infraRepo), "acme/infra's sync, while legion/arch's was held")
	if infra.err != nil || infra.source.LastCommit == nil || *infra.source.LastCommit != commitInfraOne {
		t.Fatalf("acme/infra answered %+v (err %v); want the row at %s with no error", infra.source, infra.err, commitInfraOne)
	}

	fake.blobs.releaseHeld(t)
	held := waitForSync(t, slow, "legion/arch's released sync")
	if held.err != nil || held.source.LastCommit == nil || *held.source.LastCommit != commitOne {
		t.Fatalf("legion/arch answered %+v (err %v); want the row at %s with no error", held.source, held.err, commitOne)
	}
	want := []string{
		archRepo + " api", archRepo + " server", archRepo + " store",
		infraRepo + " infra", infraRepo + " infra-db", infraRepo + " infra-dns",
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("components = %#v\nwant %#v", got, want)
	}
}

// The process stopping ends the flight it left running and waits for it: the
// caller, whose own context is never cancelled, is answered, and the row
// records nothing, because a stopping process is the one thing that
// suppresses a sync's record of its own failure.
func TestCloseWaitsForTheSyncItLeftRunning(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer, database := newImporterFixture(t, fake)

	answered := syncInBackground(importer)
	fake.blobs.waitHeld(t)
	closed := make(chan struct{})
	go func() {
		importer.Close()
		close(closed)
	}()
	testwait.Receive(t, "Close to end the flight held in its blob read and wait for it", closed)

	answer := waitForSync(t, answered, "the caller whose flight Close ended")
	if answer.err == nil {
		t.Fatalf("the caller was answered %+v with no error; want the failure of the flight Close ended", answer.source)
	}
	var lastCommit, lastError, lastSyncAt *string
	if err := database.Pool.QueryRow(context.Background(), `
		select last_commit, last_error, last_sync_at::text from architecture_sources where project_key = 'CORE'
	`).Scan(&lastCommit, &lastError, &lastSyncAt); err != nil {
		t.Fatalf("read the source row: %v", err)
	}
	text := func(value *string) string {
		if value == nil {
			return "<nil>"
		}
		return *value
	}
	if lastCommit != nil || lastError != nil || lastSyncAt != nil {
		t.Fatalf("the row records commit %s, error %s, last_sync_at %s; want all three unwritten by a sync the process stopped",
			text(lastCommit), text(lastError), text(lastSyncAt))
	}
	if got := projectEvents(t, database); len(got) != 0 {
		t.Fatalf("events = %#v, want none: a sync the process stopped records nothing", got)
	}
}

// Two server processes (two Importer instances, no shared mutex) syncing one project while its
// head keeps moving, made to meet at the lock of the project's source rows: the two projections
// serialize on that lock, so neither fails; the one that finds the other committed first is
// superseded and retried; and the source is left with one whole snapshot's worth of components.
//
// The meeting is forced rather than left to chance. Process A's projection is held at the point
// right after it took the lock (afterSourcesLocked), and process B's sync starts only then, so
// B's projection comes to the lock while A holds it. The test waits for B to queue behind A's
// lock (storetest.LockWaiters), and only then lets A go. With the lock, queueing is all B can do
// there: it cannot reach afterSourcesLocked until A's transaction ends. Without it, B's projection
// has nothing to queue behind: it passes the lock and reaches afterSourcesLocked while A is held,
// and the wait fails the test there, in every run and before either projection writes, so the
// result does not depend on which of the two would have committed first.
//
// With the lock, A commits, and B finds the row written since its load, is superseded, and
// retries from the load: both syncs succeed, and the source holds one snapshot's components at
// its last commit. The wait shows only that B queued at the lock, not that nothing failed once A
// was let go. A failure in either sync whose load the other process's commit overtook, a
// projection's among them, would show in neither sync's answer: recordFailure finds the row
// superseded by that commit and drops the failure, and the flight retries. So both importers count
// each failure recordFailure drops (afterFailureSuperseded), and the test wants none.
func TestSyncAcrossProcessesSerializesOnTheSourceRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// Two rows check snapshot atomicity; the held lock forces the overlap.
	files := map[string]string{}
	for n := range 2 {
		files[fmt.Sprintf("c%d.md", n)] = fmt.Sprintf("---\ntitle: C%d\n---\nprose", n)
	}
	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	var heads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		// A push lands between the two processes' head lookups.
		writeCommit(w, r, fmt.Sprintf("%040x", heads.Add(1)))
	})
	mux.Handle("/", fake.handler())
	client := newGitHubClient(t, mux)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, b := NewImporter(database, client, events.NewBroker()), NewImporter(database, client, events.NewBroker())
	// Cleanups run last registered first, and the pool's is storetest.Open's above, so these end
	// the flights before the pool closes under them.
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	held := make(chan pgx.Tx, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	// Registered after Close, so a test that fails while a projection is held lets it go before
	// Close waits for the flights.
	t.Cleanup(letGo)
	// Set before any sync runs, since every sync of either process reads them.
	var dropped atomic.Int64
	var locks atomic.Int32
	for _, process := range []*Importer{a, b} {
		process.afterFailureSuperseded = func() { dropped.Add(1) }
		// The first projection to get here is A's, since B's sync starts only once A's is held:
		// it hands the test its transaction. It and any projection that gets here before the test
		// lets A go wait for that; every later one, a retry among them, goes straight on.
		process.afterSourcesLocked = func(tx pgx.Tx) {
			if locks.Add(1) == 1 {
				held <- tx
			}
			<-release
		}
	}

	answeredA := syncInBackground(a)
	holder := testwait.Receive(t, "process A's projection to hold the lock of the source rows", held)
	answeredB := syncInBackground(b)
	met := testwait.Until(t, "process B's projection to queue behind A's lock of the source rows (what was last read)", func() (string, bool) {
		select {
		case answer := <-answeredB:
			t.Fatalf("process B's sync answered %+v (err %v) while A held the lock of the source rows; want it queued behind that lock",
				answer.source, answer.err)
		default:
		}
		// With the lock, no projection but A's reaches afterSourcesLocked until A is let go, so a
		// second arrival is B's, past a lock A still holds.
		if locks.Load() >= 2 {
			t.Fatalf("process B's projection passed the lock of the source rows while A held it: the projection takes no lock")
		}
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d backends queued behind A's lock", waiters), waiters >= 1
	})
	t.Logf("as A held the lock of the source rows: %s", met)
	letGo()
	answerA := waitForSync(t, answeredA, "process A's sync")
	answerB := waitForSync(t, answeredB, "process B's sync")
	if answerA.err != nil || answerB.err != nil {
		t.Fatalf("process A answered err %v, process B err %v; want both syncs to succeed", answerA.err, answerB.err)
	}

	var components, snapshotsInUse int
	var lastCommit, projectedCommit string
	var componentIDs []string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from components where project_key = 'CORE'),
		       (select count(distinct snapshot_id) from components where project_key = 'CORE'),
		       (select array_agg(id order by id) from components where project_key = 'CORE'),
		       (select last_commit from architecture_sources where project_key = 'CORE'),
		       (select s.commit from architecture_snapshots s
		          where s.id = (select max(snapshot_id) from components where project_key = 'CORE'))
	`).Scan(&components, &snapshotsInUse, &componentIDs, &lastCommit, &projectedCommit); err != nil {
		t.Fatalf("read projection: %v", err)
	}
	if components != 2 || snapshotsInUse != 1 || lastCommit != projectedCommit {
		t.Fatalf("components=%d snapshots in use=%d last_commit=%s projected=%s; want 2 components from one snapshot at last_commit",
			components, snapshotsInUse, lastCommit, projectedCommit)
	}
	if want := []string{"c0", "c1"}; !reflect.DeepEqual(componentIDs, want) {
		t.Fatalf("component IDs = %#v, want %#v", componentIDs, want)
	}
	if got := dropped.Load(); got != 0 {
		t.Fatalf("%d failures were dropped as superseded: a projection failed under a sync the other process committed, which the source row's lock is there to prevent; want none", got)
	}
}

// A PUT that moves the source to another repository while a sync of the old
// one is mid-fetch: the sync finds the row changed under its lock and writes
// nothing — no old-repo commit on the new row, no error recorded against it.
func TestSyncAbortsWhenTheSourceMovedMidFetch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11}
	var moved atomic.Bool
	var database *store.Store
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if moved.CompareAndSwap(false, true) {
			if _, err := database.Pool.Exec(ctx,
				`update architecture_sources set repo = 'legion/other' where project_key = 'CORE'`); err != nil {
				t.Errorf("move source: %v", err)
			}
		}
		fake.handler().ServeHTTP(w, r)
	})
	mux.Handle("/", fake.handler())
	client := newGitHubClient(t, mux)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if !errors.Is(err, errSourceMoved) {
		t.Fatalf("sync over a moved source: err=%v, want errSourceMoved", err)
	}
	if source.Repo != "legion/other" || source.LastCommit != nil || source.LastError != nil || source.LastSyncAt != nil {
		t.Fatalf("the moved row was written to: %+v", source)
	}
	if got := componentRows(t, database); len(got) != 0 {
		t.Fatalf("the old repository's model was projected onto the new source: %#v", got)
	}
	if got := projectEvents(t, database); len(got) != 0 {
		t.Fatalf("an aborted sync emitted %#v", got)
	}
}

// Bytes Postgres cannot store as text or jsonb — invalid UTF-8, NUL — are a
// named model problem on the row (the drift rule), not an internal error
// escaping the projection transaction.
func TestSyncRejectsBinaryFilesOnTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, content := range map[string]string{
		"nul.md":  "---\ntitle: z\n---\nbody\x00here",
		"utf8.md": "---\ntitle: w\n---\nbody \xff\xfe here",
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeSource{t: t, files: map[string]string{name: content, "ok.md": "fine\n"}}
			importer, database := newImporterFixture(t, fake)
			source, err := importer.Sync(ctx, "CORE", archRepo)
			if err == nil {
				t.Fatal("a binary file was accepted")
			}
			want := name + ": file must be valid UTF-8 text without NUL bytes"
			if source.Project == "" || source.LastError == nil || !strings.Contains(*source.LastError, want) {
				t.Fatalf("row after sync: %+v err=%v, want last_error naming %q", source, err, want)
			}
			if got := componentRows(t, database); len(got) != 0 {
				t.Fatalf("a rejected set was projected: %#v", got)
			}
			if got := projectEvents(t, database); len(got) != 1 || !strings.HasPrefix(got[0], "architecture.sync_failed ") {
				t.Fatalf("events = %#v", got)
			}
		})
	}
}

// YAML spells U+0000 in plain ASCII ("\0", "\x00", "\u0000"), so a file the byte check passes can
// still decode to front matter PostgreSQL cannot store. Each decoded string is checked as well, and
// the problem is named on the row as a binary file's is, not an internal error escaping the
// projection. An unknown key reaches KnownFields before that check, so recordFailure writes its
// error through text.StorableReplacement before it reaches last_error or the sync_failed event.
func TestSyncRejectsAFrontMatterNulOnTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, test := range []struct {
		field, matter, want string
		replacement         bool
	}{
		{"title", `title: "Ser\0ver"`, "server.md: front matter title must be valid UTF-8 text without NUL characters", false},
		{"parent", `parent: "a\x00pi"`, "server.md: front matter parent must be valid UTF-8 text without NUL characters", false},
		{"depends_on", `depends_on: ["st\u0000ore"]`, "server.md: front matter depends_on must be valid UTF-8 text without NUL characters", false},
		{"paths", `paths: ["src/\0x"]`, "server.md: front matter paths must be valid UTF-8 text without NUL characters", false},
		{"key", `"\0": value`, "server.md: front matter", true},
	} {
		t.Run(test.field, func(t *testing.T) {
			files := validFiles()
			files["server.md"] = "---\n" + test.matter + "\n---\nThe server.\n"
			importer, database := newImporterFixture(t, &fakeSource{t: t, files: files})
			source, err := importer.Sync(ctx, "CORE", archRepo)
			if err == nil {
				t.Fatal("front matter holding a NUL was accepted")
			}
			if source.Project == "" || source.LastError == nil || !strings.Contains(*source.LastError, test.want) {
				t.Fatalf("row after sync: %+v err=%v, want last_error naming %q", source, err, test.want)
			}
			if strings.IndexByte(*source.LastError, 0) >= 0 {
				t.Fatalf("last_error %q holds a raw U+0000", *source.LastError)
			}
			if test.replacement && !strings.Contains(*source.LastError, "\uFFFD") {
				t.Fatalf("last_error %q does not write the front-matter key's U+0000 as U+FFFD", *source.LastError)
			}
			if got := componentRows(t, database); len(got) != 0 {
				t.Fatalf("a rejected set was projected: %#v", got)
			}
			if got := projectEvents(t, database); len(got) != 1 || !strings.HasPrefix(got[0], "architecture.sync_failed ") || strings.IndexByte(got[0], 0) >= 0 || test.replacement && !strings.Contains(got[0], "\uFFFD") {
				t.Fatalf("events = %#v", got)
			}
		})
	}
}

// A projection PostgreSQL refuses for any reason is a failure on the row as a model problem is: the
// source says why the import stopped, one sync_failed event says so, and the previous projection
// stays, rather than an error that records nothing.
func TestAProjectionFailureIsRecordedOnTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	before := componentRows(t, database)
	if _, err := database.Pool.Exec(ctx, `alter table components add constraint test_refuses_boom check (title <> 'Boom')`); err != nil {
		t.Fatalf("add the refusing constraint: %v", err)
	}
	fake.commit = commitTwo
	fake.files = validFiles()
	fake.files["server.md"] = "---\ntitle: Boom\n---\nThe server.\n"
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil {
		t.Fatal("a projection the database refused reported success")
	}
	if source.Project == "" || source.LastError == nil || !strings.Contains(*source.LastError, "project component server") {
		t.Fatalf("row after sync: %+v err=%v, want last_error naming the refused component", source, err)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Fatalf("components after the refused projection = %#v, want the previous %#v", got, before)
	}
	if got := projectEvents(t, database); len(got) != 2 || !strings.HasPrefix(got[1], "architecture.sync_failed ") {
		t.Fatalf("events = %#v", got)
	}
}

// What one failure writes — last_error, the sync_failed payload, the
// Settings row — is capped: the first problems and a count of the rest.
func TestRecordedFailureIsCapped(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{}
	const members = 5000
	for n := range members {
		files[fmt.Sprintf("c%d.md", n)] = []byte(fmt.Sprintf("---\nparent: c%d\n---\n", (n+1)%members))
	}
	_, err := notes.Parse(files)
	if err == nil || len(err.Error()) <= maxFailureMessage {
		t.Fatalf("a %d-member cycle produced err=%v; want a problem longer than the cap", members, err)
	}
	message := capFailureMessage(err)
	if len(message) > maxFailureMessage {
		t.Fatalf("capped message is %d bytes, cap %d", len(message), maxFailureMessage)
	}
	if !strings.HasPrefix(message, "c0.md: containment cycle") || !strings.HasSuffix(message, "more problems") {
		t.Fatalf("capped message = %q", message)
	}

	// Many short problems: the first ones survive whole, the rest are counted.
	var problems []error
	for n := range 1000 {
		problems = append(problems, fmt.Errorf("f%d.md: unknown parent %q", n, "ghost"))
	}
	message = capFailureMessage(errors.Join(problems...))
	if len(message) > maxFailureMessage || !strings.HasPrefix(message, "f0.md: unknown parent") {
		t.Fatalf("capped message = %d bytes, starts %q", len(message), message[:40])
	}
	var kept, more int
	if _, err := fmt.Sscanf(message[strings.LastIndex(message, "\n")+1:], "… and %d more problems", &more); err != nil {
		t.Fatalf("capped message tail: %q", message[strings.LastIndex(message, "\n")+1:])
	}
	kept = strings.Count(message, "\n")
	if kept+more != 1000 {
		t.Fatalf("kept %d + more %d != 1000", kept, more)
	}
}

// A commit another process already snapshotted is a duplicate key on
// (project_key, commit): the import reuses that snapshot instead of recording
// an error, and the row keeps its clean state.
func TestSyncReusesAnExistingSnapshotForTheSameCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	var seeded int64
	if err := database.Pool.QueryRow(ctx, `
		insert into architecture_snapshots (project_key, commit, files)
		values ('CORE', $1, '{"seeded": "by another process"}') returning id
	`, commitOne).Scan(&seeded); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("sync over an existing snapshot: %v", err)
	}
	if source.LastError != nil {
		t.Fatalf("duplicate snapshot key recorded an error: %v", *source.LastError)
	}
	var snapshots int
	var files map[string]string
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1", snapshots, err)
	}
	if err := database.Pool.QueryRow(ctx, `select files from architecture_snapshots where id = $1`, seeded).Scan(&files); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if files["seeded"] != "by another process" {
		t.Fatalf("the immutable snapshot was rewritten: %#v", files)
	}
	var snapshotIDs int64
	if err := database.Pool.QueryRow(ctx,
		`select distinct snapshot_id from components where project_key = 'CORE'`).Scan(&snapshotIDs); err != nil || snapshotIDs != seeded {
		t.Fatalf("components point at snapshot %d err %v, want %d", snapshotIDs, err, seeded)
	}
}

func TestSyncUpstreamFailureAndMissingSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, treeFailure: true, files: validFiles()}
	importer, database := newImporterFixture(t, fake)

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || IsAccessFailure(err) {
		t.Fatalf("upstream 500: err=%v, want a non-access failure", err)
	}
	if source.LastError == nil || !strings.Contains(*source.LastError, "status 500") {
		t.Fatalf("last_error = %v", source.LastError)
	}

	if _, err := importer.Sync(ctx, "NOPE", archRepo); err == nil || !strings.Contains(err.Error(), ErrNoSource.Error()) {
		t.Fatalf("unconfigured project: err=%v, want ErrNoSource", err)
	}
	_ = database
}

func TestSyncMissingBranchIsAnAccessFailure(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, branchMissing: true, files: validFiles()}
	importer, _ := newImporterFixture(t, fake)

	if _, err := importer.Sync(context.Background(), "CORE", archRepo); !IsAccessFailure(err) {
		t.Fatalf("missing branch: err=%v, want an access failure", err)
	}
}

// The stored installation id is a cache: a sync re-resolves it and records the
// new one when GitHub moved the installation.
func TestSyncRecordsAReResolvedInstallation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	fake.installationID = 99

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync: %v", err)
	}
	var stored int64
	if err := database.Pool.QueryRow(ctx,
		`select installation_id from architecture_sources where project_key = 'CORE'`).Scan(&stored); err != nil || stored != 99 {
		t.Fatalf("stored installation id = %d err %v, want 99", stored, err)
	}
}

// ListDue names every enabled source no sync has succeeded on as its project and repository,
// ordered by project and then by the order the project's sources were added (not by repository
// name).
func TestListDueNamesEveryEnabledSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	importer, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice'), ('OLD', 'Retired', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('OPS', 'legion/ops', 'main', 1, '{"kind":"user","id":"alice"}'),
		       ('OLD', 'legion/old', 'main', 1, '{"kind":"user","id":"alice"}'),
		       ('CORE', 'acme/infra', 'main', 1, '{"kind":"user","id":"alice"}');
		update architecture_sources set enabled = false where project_key = 'OLD';
	`); err != nil {
		t.Fatalf("seed sources: %v", err)
	}
	sources, err := importer.ListDue(ctx)
	if err != nil {
		t.Fatalf("list the sources due an import: %v", err)
	}
	want := []EnabledSource{{"CORE", archRepo}, {"CORE", "acme/infra"}, {"OPS", "legion/ops"}}
	if !reflect.DeepEqual(sources, want) {
		t.Fatalf("enabled sources = %#v\nwant %#v", sources, want)
	}
}

// graph_edges carries the component arms: part_of from components.parent,
// depends_on from component_depends, both with node kind 'component' addressed
// '<project>/<id>' — and never a row in refs.
func TestGraphEdgesCarriesTheComponentArms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	importer, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `
		select from_kind, from_id, kind, to_kind, to_id, source_seq is null
		from graph_edges where from_kind = 'component' order by kind, from_id
	`)
	if err != nil {
		t.Fatalf("read graph_edges: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var fromKind, fromID, kind, toKind, toID string
		var structural bool
		if err := rows.Scan(&fromKind, &fromID, &kind, &toKind, &toID, &structural); err != nil {
			t.Fatalf("scan edge: %v", err)
		}
		if !structural {
			t.Errorf("%s edge carries a source_seq; component edges are projection rows", kind)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s", fromKind, fromID, kind, toKind, toID))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate graph_edges: %v", err)
	}
	want := []string{
		"component CORE/api depends_on component CORE/store",
		"component CORE/api part_of component CORE/server",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("component edges = %#v\nwant %#v", got, want)
	}

	var refRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from refs`).Scan(&refRows); err != nil || refRows != 0 {
		t.Fatalf("refs rows = %d err %v, want 0 (component edges are never mentions)", refRows, err)
	}
}

// componentFact is one component_facts row as text: each time in UTC, "null" for a null.
type componentFact struct{ Made, Changed, Digest string }

// stamp spells a recorded time as componentFacts does.
func stamp(at *time.Time) string {
	if at == nil {
		return "null"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// componentFacts reads CORE's component_facts rows by component id.
func componentFacts(t *testing.T, database *store.Store) map[string]componentFact {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id, made_at, changed_at, digest from component_facts where project_key = 'CORE'`)
	if err != nil {
		t.Fatalf("read component_facts: %v", err)
	}
	defer rows.Close()
	facts := map[string]componentFact{}
	for rows.Next() {
		var id string
		var made, changed *time.Time
		var digest *string
		if err := rows.Scan(&id, &made, &changed, &digest); err != nil {
			t.Fatalf("scan component_facts: %v", err)
		}
		fact := componentFact{Made: stamp(made), Changed: stamp(changed), Digest: "null"}
		if digest != nil {
			fact.Digest = *digest
		}
		facts[id] = fact
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate component_facts: %v", err)
	}
	return facts
}

// Every import deletes the source's components and inserts them again, and component_facts still
// records when each was made and last changed: an import that changes nothing moves no time, a
// change to one component moves its changed_at alone, a component retired and imported again is
// made again, and a component stored before its times were recorded (the migration's null row)
// keeps them unrecorded through an import that leaves it unchanged and gains its digest.
func TestComponentFactsRecordWhenAComponentWasMadeAndChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const platform = "---\ntitle: Platform\n---\nThe platform.\n"
	tree := func(web string) map[string]string {
		return map[string]string{"platform.md": platform, "web.md": "---\ntitle: Web\nparent: platform\n---\n" + web}
	}
	// Every commit answers its own subtree sha, so an import of identical files still projects.
	fake := &fakeSource{t: t, files: tree("The web.\n"), treeShaFollowsCommit: true}
	importer, database := newImporterFixture(t, fake)
	// importAt imports files at commit through the full projection and answers the import's time
	// (the source's last_sync_at, written by the import's transaction).
	importAt := func(commit string, files map[string]string) time.Time {
		t.Helper()
		fake.commit, fake.files = commit, files
		source, err := importer.Sync(ctx, "CORE", archRepo)
		if err != nil {
			t.Fatalf("import %s: %v", commit, err)
		}
		if source.LastCommit == nil || *source.LastCommit != commit || source.LastError != nil || source.LastSyncAt == nil {
			t.Fatalf("source after importing %s = %+v", commit, source)
		}
		var snapshots int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from architecture_snapshots where project_key = 'CORE' and commit = $1`, commit).Scan(&snapshots); err != nil || snapshots != 1 {
			t.Fatalf("snapshots of %s = %d err %v, want 1: the import took a shortcut", commit, snapshots, err)
		}
		return *source.LastSyncAt
	}
	check := func(step string, want map[string]componentFact) {
		t.Helper()
		if got := componentFacts(t, database); !reflect.DeepEqual(got, want) {
			t.Fatalf("component facts %s = %+v\nwant %+v", step, got, want)
		}
	}

	// Commit A makes both components at its import.
	importA := importAt(commitOne, tree("The web.\n"))
	afterA := componentFacts(t, database)
	for _, id := range []string{"platform", "web"} {
		if afterA[id].Digest == "null" {
			t.Fatalf("%s after A has no digest: %+v", id, afterA)
		}
	}
	if afterA["platform"].Digest == afterA["web"].Digest {
		t.Fatalf("platform and web digest alike: %+v", afterA)
	}
	check("after A", map[string]componentFact{
		"platform": {stamp(&importA), stamp(&importA), afterA["platform"].Digest},
		"web":      {stamp(&importA), stamp(&importA), afterA["web"].Digest},
	})

	// A's files again, at another commit: both components are inserted again and nothing moves.
	importAt(commitTwo, tree("The web.\n"))
	check("after A again", afterA)

	// Commit B changes web's prose alone: web's changed_at moves, platform stays.
	importB := importAt(commitThree, tree("The web, rewritten.\n"))
	if !importB.After(importA) {
		t.Fatalf("import B at %s is not after import A at %s", importB, importA)
	}
	afterB := componentFacts(t, database)
	if afterB["web"].Digest == afterA["web"].Digest || afterB["web"].Digest == "null" {
		t.Fatalf("web's digest after B = %q, want a new one (A's %q)", afterB["web"].Digest, afterA["web"].Digest)
	}
	check("after B", map[string]componentFact{
		"platform": afterA["platform"],
		"web":      {stamp(&importA), stamp(&importB), afterB["web"].Digest},
	})

	// Commit C retires web, and its row goes with it.
	importAt(strings.Repeat("4", 40), map[string]string{"platform.md": platform})
	check("after C", map[string]componentFact{"platform": afterA["platform"]})

	// Commit D brings web back as B left it: it is made again at D.
	importD := importAt(strings.Repeat("5", 40), tree("The web, rewritten.\n"))
	if !importD.After(importB) {
		t.Fatalf("import D at %s is not after import B at %s", importD, importB)
	}
	check("after D", map[string]componentFact{
		"platform": afterA["platform"],
		"web":      {stamp(&importD), stamp(&importD), afterB["web"].Digest},
	})

	// platform as the migration seeds a component stored before this release: nothing recorded.
	if _, err := database.Pool.Exec(ctx,
		`update component_facts set made_at = null, changed_at = null, digest = null where project_key = 'CORE' and id = 'platform'`); err != nil {
		t.Fatalf("seed platform unrecorded: %v", err)
	}
	// Commit E changes web alone: platform gains its digest and keeps its times unrecorded.
	importE := importAt(strings.Repeat("6", 40), tree("The web, once more.\n"))
	afterE := componentFacts(t, database)
	check("after E", map[string]componentFact{
		"platform": {"null", "null", afterA["platform"].Digest},
		"web":      {stamp(&importD), stamp(&importE), afterE["web"].Digest},
	})
	if afterE["web"].Digest == afterB["web"].Digest {
		t.Fatalf("web's digest after E = %q, want a new one", afterE["web"].Digest)
	}
}

// The sync's own deadline is an import failure like any other, and it is
// recorded whoever is still listening: the caller that hangs up is answered
// at once with its own cancellation, while the flight it started runs on and
// lands the deadline on the row (and emits one sync_failed), so the Settings
// row and the ticker's next tick both see why nothing imported. Only the
// process stopping suppresses the record.
//
// The deadline runs on the importer's clock (Importer.Clock), a fake of each half's own that the
// test moves past syncTimeout only once the sync is held at its blob read and the flight has armed
// the deadline. A deadline of real time could pass while the sync still loads its source row, as
// it did on a loaded machine: the load then fails with the deadline, and the sync returns it
// unrecorded, since no row was loaded to record it on. Held at the blob read, the sync has its
// row, so the deadline it meets there is the one this test is about.
func TestSyncDeadlineIsRecordedOnTheRow(t *testing.T) {
	t.Parallel()
	// It runs beside the package's other tests: syncTimeout keeps production's value, each half's
	// deadline runs on a fake clock of its own and each database is its own, so it writes nothing
	// another test reads. Its one bound of wall time, the cancelled caller's answer within a second
	// of the cancel, measures an answer that syncAfter gives from a select on the caller's own
	// context, with no query and no GitHub read in it, so the tests running beside it do not delay
	// that answer by anything near a second.
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)

	fake := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer, database := newImporterFixture(t, fake)
	deadlines := clocktest.New(start)
	importer.Clock = deadlines

	answered := syncInBackground(importer)
	fake.blobs.waitHeld(t)
	deadlines.AwaitArmedAt(t, "the flight's deadline, syncTimeout after it began", start.Add(syncTimeout))
	deadlines.Advance(syncTimeout)
	answer := waitForSync(t, answered, "the sync held past its deadline")
	source, err := answer.source, answer.err
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held blob: err=%v, want the deadline", err)
	}
	if source.LastError == nil || !strings.Contains(*source.LastError, "deadline") {
		t.Fatalf("last_error = %v, want the deadline on the row", source.LastError)
	}
	if got := projectEvents(t, database); len(got) != 1 || !strings.HasPrefix(got[0], "architecture.sync_failed") {
		t.Fatalf("events = %#v, want one sync_failed", got)
	}

	// A caller that goes away is answered at once with its own cancellation,
	// and the flight it left behind still records the deadline it meets. The
	// caller hangs up once its flight is held at the blob read, and its answer
	// is waited for before the fake moves, so the flight's deadline cannot have
	// ended the flight and answered the caller in its place.
	fake2 := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer2, database2 := newImporterFixture(t, fake2)
	deadlines2 := clocktest.New(start)
	importer2.Clock = deadlines2
	ctx, cancel := context.WithCancel(context.Background())
	// returned is written before the answer is sent and read after it is received, so the channel
	// orders the two.
	var returned time.Time
	answered2 := make(chan syncAnswer, 1)
	go func() {
		source, err := importer2.Sync(ctx, "CORE", archRepo)
		returned = time.Now()
		answered2 <- syncAnswer{source: source, err: err}
	}()
	fake2.blobs.waitHeld(t)
	cancel()
	cancelled := time.Now()
	err = waitForSync(t, answered2, "the cancelled caller").err
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: err=%v, want its own cancellation", err)
	}
	if waited := returned.Sub(cancelled); waited > time.Second {
		t.Fatalf("the cancelled caller returned %v after the cancel; want it answered at once", waited)
	}
	// Close would cancel the flight, which is the one thing that suppresses
	// the record, so wait for the record first and let Close wait the flight
	// out before reading what it wrote. The flight is still held at its blob
	// read, and meets its deadline once the fake passes it.
	deadlines2.AwaitArmedAt(t, "the abandoned flight's deadline, syncTimeout after it began", start.Add(syncTimeout))
	deadlines2.Advance(syncTimeout)
	lastError := testwait.Until(t, "the abandoned flight to record the deadline it met", func() (*string, bool) {
		var recorded *string
		if err := database2.Pool.QueryRow(context.Background(),
			`select last_error from architecture_sources where project_key = 'CORE'`).Scan(&recorded); err != nil {
			t.Fatalf("read row: %v", err)
		}
		return recorded, recorded != nil
	})
	importer2.Close()
	if err := database2.Pool.QueryRow(context.Background(),
		`select last_error from architecture_sources where project_key = 'CORE'`).Scan(&lastError); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if lastError == nil || !strings.Contains(*lastError, "deadline") {
		t.Fatalf("last_error = %v, want the deadline the abandoned flight met", lastError)
	}
	if got := projectEvents(t, database2); len(got) != 1 || !strings.HasPrefix(got[0], "architecture.sync_failed") {
		t.Fatalf("events = %#v, want one sync_failed", got)
	}
}

// Two server processes that both fetched the same head before either
// projected it: the second waits on the row lock, finds the row recorded since
// its load, and starts again from the load, which takes the unchanged-head
// refresh — one snapshot, one architecture.synced.
func TestSyncAcrossProcessesEmitsOneEventForOneHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne}
	// Gate the first two head lookups so both processes are mid-fetch at once:
	// neither may project until both have loaded their (identical, pre-sync)
	// source rows. The second process's retry looks the head up once more.
	var arrived sync.WaitGroup
	arrived.Add(2)
	var lookups atomic.Int64
	mux := http.NewServeMux()
	fetches := fake.handler()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		if lookups.Add(1) <= 2 {
			arrived.Done()
			arrived.Wait()
		}
		fetches.ServeHTTP(w, r)
	})
	mux.Handle("/", fetches)
	client := newGitHubClient(t, mux)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	processes := []*Importer{
		NewImporter(database, client, events.NewBroker()),
		NewImporter(database, client, events.NewBroker()),
	}
	var wait sync.WaitGroup
	failures := make([]error, len(processes))
	for n, process := range processes {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, failures[n] = process.Sync(ctx, "CORE", archRepo)
		}()
	}
	wait.Wait()
	for n, err := range failures {
		if err != nil {
			t.Fatalf("process %d: %v", n, err)
		}
	}
	if got := projectEvents(t, database); len(got) != 1 || !strings.HasPrefix(got[0], "architecture.synced") {
		t.Fatalf("events after two same-head syncs = %#v, want exactly one architecture.synced", got)
	}
	var snapshots int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots where project_key = 'CORE'`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1", snapshots, err)
	}
}

// infraRepo is the second source of CORE in the multi-source tests.
const infraRepo = "acme/infra"

// infraFiles is acme/infra's model: infra > infra-db, and infra-dns depending on infra-db. None of
// its ids is one of validFiles'.
func infraFiles() map[string]string {
	return map[string]string{
		"infra.md":     "---\ntitle: Infrastructure\n---\nThe cluster.\n",
		"infra-db.md":  "---\ntitle: Database\nparent: infra\n---\nThe database.\n",
		"infra-dns.md": "---\ntitle: DNS\ndepends_on: [infra-db]\n---\nNames.\n",
	}
}

// addSource gives CORE a source from repo on main, which fake serves as files at commit.
func addSource(t *testing.T, database *store.Store, fake *fakeSource, repo, commit string, files map[string]string) {
	t.Helper()
	if fake.repos == nil {
		fake.repos = map[string]*fakeRepo{}
	}
	fake.repos[repo] = &fakeRepo{commit: commit, files: files}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', $1, 'main', $2, '{"kind":"user","id":"alice"}')
	`, repo, fake.installationID); err != nil {
		t.Fatalf("add source %s: %v", repo, err)
	}
}

// sourceComponents names every component of CORE with the repository of the source projecting
// it, by source and then id.
func sourceComponents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select s.repo || ' ' || c.id
		from components c join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
		where c.project_key = 'CORE' order by s.id, c.id
	`)
	if err != nil {
		t.Fatalf("query components by source: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read components by source: %v", err)
	}
	return got
}

// attachments names each component CORE's issues are attached to with the repository of the
// source projecting it now, or "retired" when no source does.
func attachments(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select m.issue_key || ' ' || m.component_id || ' ' || coalesce(s.repo, 'retired')
		from issue_component_members m
		left join components c on c.project_key = m.project_key and c.id = m.component_id
		left join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
		where m.project_key = 'CORE' order by m.issue_key, m.component_id
	`)
	if err != nil {
		t.Fatalf("query attachments: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read attachments: %v", err)
	}
	return got
}

// projectionState reads CORE's whole projection as text: every component row with its source's
// repository, every component arm of graph_edges (part_of, depends_on, and an issue's affects),
// and every attachment.
func projectionState(t *testing.T, database *store.Store) string {
	t.Helper()
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws(E'\n',
			(select string_agg(s.repo || ' ' || to_jsonb(c)::text, E'\n' order by s.id, c.id)
			   from components c join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id),
			(select string_agg(concat_ws(' ', g.from_id, g.kind, g.to_id), E'\n' order by g.from_id, g.kind, g.to_id)
			   from graph_edges g where g.to_kind = 'component'))
	`).Scan(&state); err != nil {
		t.Fatalf("read the projection: %v", err)
	}
	return state + "\n" + strings.Join(attachments(t, database), "\n")
}

// attachToCore creates CORE-1 attached to each of ids.
func attachToCore(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
		insert into issue_components (issue_key, mode) values ('CORE-1', 'explicit');
	`); err != nil {
		t.Fatalf("create CORE-1: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issue_component_members (issue_key, project_key, component_id) select 'CORE-1', 'CORE', unnest($1::text[])
	`, ids); err != nil {
		t.Fatalf("attach CORE-1 to %v: %v", ids, err)
	}
}

// sourceEvents reads every architecture event as its type, the source's repo@branch it names, and
// its commit and component count or its error.
func sourceEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select concat_ws(' ', type, (payload->>'repo') || '@' || (payload->>'branch'),
		                 coalesce(payload->>'commit', payload->>'error'), payload->>'components')
		from events where type like 'architecture.%' order by id
	`)
	if err != nil {
		t.Fatalf("query architecture events: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read architecture events: %v", err)
	}
	return got
}

// A project with two sources imports each from its own repository's head: each row records its
// own commit and how many components it projects, each component belongs to the source whose files
// define it, each source's edges stand, and each source's synced event names its repository and
// branch. A second import of both records the same heads, fetches no file and changes nothing.
func TestEverySourceOfAProjectImportsItsOwnHeadAndComponents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())

	results, err := importer.SyncProject(ctx, "CORE")
	if err != nil || len(results) != 2 {
		t.Fatalf("sync CORE: %d results, err %v; want both sources", len(results), err)
	}
	for n, want := range []struct {
		repo, commit string
		components   int
	}{{archRepo, commitOne, 3}, {infraRepo, commitInfraOne, 3}} {
		got := results[n]
		if got.Err != nil || got.Source.Repo != want.repo || got.Source.LastCommit == nil || *got.Source.LastCommit != want.commit ||
			got.Source.LastError != nil || got.Source.Components != want.components {
			t.Fatalf("result %d = %+v (err %v), want %s at %s projecting %d", n, got.Source, got.Err, want.repo, want.commit, want.components)
		}
	}
	wantComponents := []string{
		"legion/arch api", "legion/arch server", "legion/arch store",
		"acme/infra infra", "acme/infra infra-db", "acme/infra infra-dns",
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, wantComponents) {
		t.Fatalf("components = %#v\nwant %#v", got, wantComponents)
	}
	before := projectionState(t, database)
	for _, edge := range []string{"CORE/api depends_on CORE/store", "CORE/api part_of CORE/server", "CORE/infra-db part_of CORE/infra", "CORE/infra-dns depends_on CORE/infra-db"} {
		if !strings.Contains(before, edge) {
			t.Fatalf("projection lacks %q:\n%s", edge, before)
		}
	}
	wantEvents := []string{"architecture.synced legion/arch@main " + commitOne + " 3", "architecture.synced acme/infra@main " + commitInfraOne + " 3"}
	if got := sourceEvents(t, database); !reflect.DeepEqual(got, wantEvents) {
		t.Fatalf("events = %#v\nwant %#v", got, wantEvents)
	}

	trees, blobs := fake.reads()
	results, err = importer.SyncProject(ctx, "CORE")
	if err != nil || len(results) != 2 {
		t.Fatalf("second sync of CORE: %d results, err %v", len(results), err)
	}
	for n, commit := range []string{commitOne, commitInfraOne} {
		if got := results[n]; got.Err != nil || got.Source.LastCommit == nil || *got.Source.LastCommit != commit || got.Source.Components != 3 {
			t.Fatalf("second sync result %d = %+v (err %v), want %s still", n, got.Source, got.Err, commit)
		}
	}
	if gotTrees, gotBlobs := fake.reads(); gotTrees != trees || gotBlobs != blobs {
		t.Fatalf("unchanged heads re-fetched: trees %d -> %d, blobs %d -> %d", trees, gotTrees, blobs, gotBlobs)
	}
	if after := projectionState(t, database); after != before {
		t.Fatalf("a second import changed the projection:\nbefore\n%s\nafter\n%s", before, after)
	}
	if got := sourceEvents(t, database); !reflect.DeepEqual(got, wantEvents) {
		t.Fatalf("a second import emitted events: %#v", got)
	}
}

// One source's model failure is that source's alone: its row records the error and keeps its
// commit, its previous components stay, and every component, edge and attachment of the other
// source is untouched, the other source importing as usual. The failed event names the failing
// source's repository and branch, and the same failure on the next import emits nothing more.
func TestOneSourcesFailedImportKeepsEverySourcesProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	if _, err := importer.SyncProject(ctx, "CORE"); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	attachToCore(t, database, "api", "infra-db")
	before := projectionState(t, database)

	fake.commit = commitBroken
	fake.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	for range 2 {
		results, err := importer.SyncProject(ctx, "CORE")
		if err != nil || len(results) != 2 {
			t.Fatalf("sync CORE: %d results, err %v", len(results), err)
		}
		failed, other := results[0], results[1]
		if failed.Err == nil || failed.Source.LastError == nil || !strings.Contains(*failed.Source.LastError, "duplicate component id") ||
			failed.Source.LastCommit == nil || *failed.Source.LastCommit != commitOne || failed.Source.Components != 3 {
			t.Fatalf("legion/arch after its broken model = %+v (err %v), want the error recorded over %s's 3 components", failed.Source, failed.Err, commitOne)
		}
		if other.Err != nil || other.Source.Repo != infraRepo || other.Source.LastError != nil {
			t.Fatalf("acme/infra beside legion/arch's failure = %+v (err %v), want a clean import", other.Source, other.Err)
		}
		if after := projectionState(t, database); after != before {
			t.Fatalf("a failed import changed the projection:\nbefore\n%s\nafter\n%s", before, after)
		}
	}
	got := sourceEvents(t, database)
	if len(got) != 3 || !strings.HasPrefix(got[2], "architecture.sync_failed legion/arch@main ") || !strings.Contains(got[2], "duplicate component id") {
		t.Fatalf("events = %#v, want the two syncs and one sync_failed naming legion/arch@main", got)
	}
}

// An import whose model holds an id another source of the project projects fails for the
// importing source alone, its error naming each id and the repository holding it; both sources'
// previous projections stay. Once the holder drops the ids, the failed source's next import (a
// full one, as its row carries an error) takes them.
func TestACollidingComponentIDFailsTheImportingSourceAndNamesTheHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	if _, err := importer.SyncProject(ctx, "CORE"); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	before := projectionState(t, database)

	colliding := infraFiles()
	colliding["server.md"] = "---\ntitle: Another server\n---\nMine.\n"
	colliding["store.md"] = "---\ntitle: Another store\n---\nMine.\n"
	fake.repos[infraRepo].commit, fake.repos[infraRepo].files = commitInfraTwo, colliding
	source, err := importer.Sync(ctx, "CORE", infraRepo)
	wants := []string{
		`component id "server" is already a component of CORE from legion/arch`,
		`component id "store" is already a component of CORE from legion/arch`,
	}
	for _, want := range wants {
		if err == nil || !strings.Contains(err.Error(), want) || source.LastError == nil || !strings.Contains(*source.LastError, want) {
			t.Fatalf("colliding import: err %v, row %+v; want both to say %q", err, source, want)
		}
	}
	if source.LastCommit == nil || *source.LastCommit != commitInfraOne || source.Components != 3 {
		t.Fatalf("acme/infra after the collision = %+v, want %s's 3 components kept", source, commitInfraOne)
	}
	if after := projectionState(t, database); after != before {
		t.Fatalf("a colliding import changed the projection:\nbefore\n%s\nafter\n%s", before, after)
	}
	if got := sourceEvents(t, database); len(got) != 3 || !strings.HasPrefix(got[2], "architecture.sync_failed acme/infra@main ") {
		t.Fatalf("events = %#v, want a sync_failed naming acme/infra@main", got)
	}

	fake.commit = commitTwo
	fake.files = map[string]string{"api.md": "---\ntitle: HTTP API\n---\nThe API.\n"}
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("legion/arch dropping server and store: %v", err)
	}
	if _, err := importer.Sync(ctx, "CORE", infraRepo); err != nil {
		t.Fatalf("acme/infra once the ids are free: %v", err)
	}
	want := []string{
		"legion/arch api",
		"acme/infra infra", "acme/infra infra-db", "acme/infra infra-dns", "acme/infra server", "acme/infra store",
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("components = %#v\nwant %#v", got, want)
	}
}

// Two server processes (two Importer instances, no shared mutex) importing two sources of one
// project whose models share an id at once: the projections serialize on the project's source
// rows, so one import succeeds and the other fails naming the winner's repository - never a
// primary-key error from both inserting the id.
func TestACollisionRacedAcrossProcessesFailsOneSourceByName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{
		t: t, installationID: 11, commit: commitArch,
		files: map[string]string{"shared.md": "---\ntitle: Arch's\n---\n", "arch-only.md": "---\ntitle: Arch\n---\n"},
		repos: map[string]*fakeRepo{infraRepo: {
			commit: commitInfraOne,
			files:  map[string]string{"shared.md": "---\ntitle: Infra's\n---\n", "infra-only.md": "---\ntitle: Infra\n---\n"},
		}},
	}
	// Both processes look up their heads before either projects.
	var arrived sync.WaitGroup
	arrived.Add(2)
	mux := http.NewServeMux()
	fetches := fake.handler()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		arrived.Done()
		arrived.Wait()
		fetches.ServeHTTP(w, r)
	})
	mux.Handle("/", fetches)
	client := newGitHubClient(t, mux)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}'),
			('CORE', 'acme/infra', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repos := []string{archRepo, infraRepo}
	var wait sync.WaitGroup
	failures := make([]error, len(repos))
	for n, repo := range repos {
		process := NewImporter(database, client, events.NewBroker())
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, failures[n] = process.Sync(ctx, "CORE", repo)
		}()
	}
	wait.Wait()
	if (failures[0] == nil) == (failures[1] == nil) {
		t.Fatalf("legion/arch: %v; acme/infra: %v; want exactly one to fail", failures[0], failures[1])
	}
	winner, loser := 0, 1
	if failures[0] != nil {
		winner, loser = 1, 0
	}
	want := `component id "shared" is already a component of CORE from ` + repos[winner]
	if !strings.Contains(failures[loser].Error(), want) || strings.Contains(failures[loser].Error(), "23505") {
		t.Fatalf("%s failed with %v, want %q and no primary-key error", repos[loser], failures[loser], want)
	}
	var lastError *string
	if err := database.Pool.QueryRow(ctx, `select last_error from architecture_sources where repo = $1`, repos[loser]).Scan(&lastError); err != nil ||
		lastError == nil || !strings.Contains(*lastError, want) {
		t.Fatalf("%s's row: last_error %v (err %v), want %q", repos[loser], lastError, err, want)
	}
	only := map[string]string{archRepo: "arch-only", infraRepo: "infra-only"}[repos[winner]]
	wantComponents := []string{repos[winner] + " " + only, repos[winner] + " shared"}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, wantComponents) {
		t.Fatalf("components = %#v\nwant %#v", got, wantComponents)
	}
}

// A component id is the project's, whichever source supplies it: an issue attached to a component
// of a deleted source reads it as retired, and once another source of the project imports that id
// the attachment is live again, now on that source.
func TestAnIDAnotherSourceImportsRevivesItsAttachment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	if _, err := importer.SyncProject(ctx, "CORE"); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	attachToCore(t, database, "server")
	if got := attachments(t, database); !reflect.DeepEqual(got, []string{"CORE-1 server legion/arch"}) {
		t.Fatalf("attachments = %#v", got)
	}

	if _, err := database.Pool.Exec(ctx, `delete from architecture_sources where project_key = 'CORE' and repo = $1`, archRepo); err != nil {
		t.Fatalf("delete legion/arch: %v", err)
	}
	if got := attachments(t, database); !reflect.DeepEqual(got, []string{"CORE-1 server retired"}) {
		t.Fatalf("attachments after deleting legion/arch = %#v, want server retired", got)
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, []string{"acme/infra infra", "acme/infra infra-db", "acme/infra infra-dns"}) {
		t.Fatalf("components after deleting legion/arch = %#v, want acme/infra's alone", got)
	}

	files := infraFiles()
	files["server.md"] = "---\ntitle: Server\n---\nNow infra's.\n"
	fake.repos[infraRepo].commit, fake.repos[infraRepo].files = commitInfraTwo, files
	if _, err := importer.Sync(ctx, "CORE", infraRepo); err != nil {
		t.Fatalf("acme/infra importing server: %v", err)
	}
	if got := attachments(t, database); !reflect.DeepEqual(got, []string{"CORE-1 server acme/infra"}) {
		t.Fatalf("attachments after acme/infra imported server = %#v, want it live on acme/infra", got)
	}
}

// A project's one source from before sources were per repository reads id 0, and its next sync
// takes the unchanged-head shortcut like any healthy source past its first read of the CI checks
// map: the freshness stamp moves, no tree or blob is read, its components stay as they were, and
// no event is emitted.
func TestTheLegacySourceResyncsThroughTheUnchangedHeadShortcut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11}
	client := newGitHubClient(t, fake.handler())
	database := storetest.Open(t)
	// One multi-statement Exec takes no parameters, so the commit is spelled into the text. The
	// repository's head row names a version of its CI checks map at this commit, so the source is
	// past its first read of the map and takes the unchanged-head shortcut.
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by, last_sync_at, last_commit, last_tree_sha)
			values ('CORE', 0, 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}', now() - interval '1 hour', '`+commitOne+`', 'tree-legacy');
		insert into architecture_snapshots (id, project_key, commit, files) values (700, 'CORE', '`+commitOne+`', '{}');
		insert into components (project_key, id, title, prose, snapshot_id, source_id) values
			('CORE', 'legacy', 'Legacy', 'From before.', 700, 0), ('CORE', 'other', 'Other', 'Also.', 700, 0);
		insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values ('legion/arch', '`+commitOne+`', '', '{}');
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			select repo, id, commit_sha, nextval('ci_check_map_read_seq') from ci_check_maps where repo = 'legion/arch';
	`); err != nil {
		t.Fatalf("seed the legacy source: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())
	before := componentRows(t, database)

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("sync the legacy source: %v", err)
	}
	if source.ID != 0 || source.LastCommit == nil || *source.LastCommit != commitOne || source.LastError != nil ||
		source.LastSyncAt == nil || time.Since(*source.LastSyncAt) > time.Minute || source.Components != 2 {
		t.Fatalf("legacy source after sync = %+v, want id 0 at %s, freshly stamped, projecting 2", source, commitOne)
	}
	if trees, blobs := fake.reads(); trees != 0 || blobs != 0 {
		t.Fatalf("the shortcut read %d trees and %d blobs, want none", trees, blobs)
	}
	if got := componentRows(t, database); !reflect.DeepEqual(got, before) {
		t.Fatalf("components = %#v, want the legacy projection %#v", got, before)
	}
	if got := sourceEvents(t, database); len(got) != 0 {
		t.Fatalf("the shortcut emitted %#v", got)
	}
}

// SyncProject leaves out a source deleted while it runs, and a project with no source is
// ErrNoSource.
func TestSyncProjectLeavesOutASourceDeletedMidCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11,
		repos: map[string]*fakeRepo{infraRepo: {commit: commitInfraOne, files: infraFiles()}}}
	var database *store.Store
	mux := http.NewServeMux()
	fetches := fake.handler()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("owner")+"/"+r.PathValue("repo") == archRepo {
			if _, err := database.Pool.Exec(ctx, `delete from architecture_sources where repo = $1`, infraRepo); err != nil {
				t.Errorf("delete acme/infra: %v", err)
			}
		}
		fetches.ServeHTTP(w, r)
	})
	mux.Handle("/", fetches)
	client := newGitHubClient(t, mux)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice'), ('BARE', 'Bare', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values
			('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}'),
			('CORE', 'acme/infra', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())

	results, err := importer.SyncProject(ctx, "CORE")
	if err != nil || len(results) != 1 || results[0].Err != nil || results[0].Source.Repo != archRepo {
		t.Fatalf("sync CORE = %+v, err %v; want legion/arch's import alone", results, err)
	}
	if _, err := importer.SyncProject(ctx, "BARE"); !errors.Is(err, ErrNoSource) {
		t.Fatalf("sync a project with no source: err %v, want ErrNoSource", err)
	}
}

// movingBranch is archRepo's main branch as a GitHub the test pushes to while a sync is in
// flight: the head is whatever the test last moved it to, each commit answers its own files and
// its own .dispatch/ci-checks.yaml where ciChecks holds one (the subtree sha derived from the
// files, the note blob shas naming their commit, and the map's blob sha derived from its text, as
// git's, so two commits holding one text hold one blob), and one read can be held — the next head
// lookup, answering the head as it stood when the lookup arrived or the status the test named, the
// next read of the repository object, or every blob read of one commit, its map's text among them
// — until the test releases it, so another process's sync lands while the held one is mid-fetch.
type movingBranch struct {
	t *testing.T
	// hold is the one read held open at a time, with the channels and the cleanup that releases
	// them (releasableHold).
	hold releasableHold

	mu       sync.Mutex
	head     string
	commits  map[string]map[string]string
	ciChecks map[string]string
	holdHead bool
	// heldHeadStatus, when not zero, is what the held head lookup answers instead of the head:
	// that status with GitHub's error body for it (writeStatus).
	heldHeadStatus int
	holdBlobsOf    string
	// branches holds the head of each branch other than the one head moves, by name, and "" for a
	// branch GitHub no longer has; a lookup of a branch it does not name answers head.
	// defaultBranch is the repository object's default branch, main where it is empty, and
	// repositoryReads counts the reads of that object. holdRepository holds the next of those
	// reads, which answers the default branch as it stood when the read arrived, or
	// heldRepositoryStatus where that is not zero.
	branches             map[string]string
	defaultBranch        string
	repositoryReads      int
	holdRepository       bool
	heldRepositoryStatus int
	// treeStatus, when not zero, answers every tree read with that status and GitHub's error body
	// for it (failTrees).
	treeStatus int
}

func newMovingBranch(t *testing.T, head string, commits map[string]map[string]string) *movingBranch {
	return &movingBranch{t: t, head: head, commits: commits}
}

// moveHead pushes commit as the branch's new head.
func (b *movingBranch) moveHead(commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.head = commit
}

// moveBranch pushes commit as the head of the branch name, which head does not move.
func (b *movingBranch) moveBranch(name, commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.branches == nil {
		b.branches = map[string]string{}
	}
	b.branches[name] = commit
}

// setDefaultBranch makes name the repository's default branch, as a change of the repository's
// settings does.
func (b *movingBranch) setDefaultBranch(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.defaultBranch = name
}

// repositoryReadCount is how many reads of the repository object the branch answered.
func (b *movingBranch) repositoryReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.repositoryReads
}

// holdNextHeadLookup holds the next head lookup; holdBlobs holds every blob read of commit.
func (b *movingBranch) holdNextHeadLookup() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdHead = true
}

// holdNextHeadLookupAnswering is holdNextHeadLookup for a lookup GitHub then answers status
// rather than the head.
func (b *movingBranch) holdNextHeadLookupAnswering(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdHead = true
	b.heldHeadStatus = status
}

// holdNextRepositoryRead holds the next read of the repository object, which then answers status
// where it is not zero, else the default branch as it stood when the read arrived.
func (b *movingBranch) holdNextRepositoryRead(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdRepository, b.heldRepositoryStatus = true, status
}

func (b *movingBranch) holdBlobs(commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdBlobsOf = commit
}

// failTrees answers every tree read from now on with status, and 0 ends it.
func (b *movingBranch) failTrees(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.treeStatus = status
}

// waitHeld returns once a held read has arrived.
func (b *movingBranch) waitHeld(t *testing.T) {
	t.Helper()
	b.hold.waitHeld(t)
}

func (b *movingBranch) releaseHeld() { b.hold.releaseHeld(b.t) }

// wait blocks a held read until the release or the request's end.
func (b *movingBranch) wait(r *http.Request) { b.hold.wait(b.t, r) }

// handler serves the branch's reads, and the installation and token routes from fakeSource.
func (b *movingBranch) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", (&fakeSource{t: b.t, installationID: 11}).handler())
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		head, hold, status := b.head, b.holdHead, b.heldHeadStatus
		named, ok := b.branches[r.PathValue("branch")]
		if ok {
			head = named
		}
		b.holdHead, b.heldHeadStatus = false, 0
		b.mu.Unlock()
		if hold {
			b.wait(r)
		}
		if status != 0 {
			writeStatus(w, status)
			return
		}
		if ok && named == "" {
			writeNoCommit(w, r)
			return
		}
		writeCommit(w, r, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.repositoryReads++
		branch := cmp.Or(b.defaultBranch, "main")
		hold, status := b.holdRepository, b.heldRepositoryStatus
		b.holdRepository, b.heldRepositoryStatus = false, 0
		b.mu.Unlock()
		if hold {
			b.wait(r)
		}
		if status != 0 {
			writeStatus(w, status)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"full_name": r.PathValue("owner") + "/" + r.PathValue("repo"), "default_branch": branch,
		}); err != nil {
			b.t.Errorf("encode repository: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		b.mu.Lock()
		files := b.commits[commit]
		mapYAML, hasMap := b.ciChecks[commit]
		status := b.treeStatus
		b.mu.Unlock()
		if status != 0 {
			writeStatus(w, status)
			return
		}
		subSHA := archTreeSHA(commit, files, false)
		if dir == dispatchDir {
			mapSHA := ""
			if hasMap {
				mapSHA = ciChecksBlobSHA(mapYAML)
			}
			dispatchTree(b.t, w, subSHA, mapSHA, len(mapYAML))
			return
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		entries := []map[string]any{}
		for _, name := range names {
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": subSHA, "truncated": false, "tree": entries,
		}); err != nil {
			b.t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha := r.PathValue("sha")
		b.mu.Lock()
		var content string
		var ok, hold bool
		if strings.HasPrefix(sha, "blob-cichecks-") {
			for commit, text := range b.ciChecks {
				if ciChecksBlobSHA(text) == sha {
					content, ok = text, true
					hold = hold || commit == b.holdBlobsOf
				}
			}
		} else {
			commit, name, _ := strings.Cut(sha, ".")
			content, ok = b.commits[commit][name]
			hold = commit == b.holdBlobsOf
		}
		b.mu.Unlock()
		if hold {
			b.wait(r)
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			b.t.Errorf("encode blob: %v", err)
		}
	})
	return mux
}

// twoProcesses seeds CORE's source from archRepo and returns two importers on one database, as
// two server processes are: no mutex in common, one GitHub. Both are closed when the test ends,
// so a flight a cancelled caller left behind does not outlive the pool it writes to.
func twoProcesses(t *testing.T, branch *movingBranch) (a, b *Importer, database *store.Store) {
	t.Helper()
	client := newGitHubClient(t, branch.handler())
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, b = NewImporter(database, client, events.NewBroker()), NewImporter(database, client, events.NewBroker())
	// Cleanups run last registered first, and the pool's is storetest.Open's above, so these end
	// the flights before the pool closes under them.
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	return a, b, database
}

// processOn is one more server process on database, whose GitHub is branch alone: a test that holds
// a read of two processes at once gives each process a branch of its own, since a movingBranch
// holds one read at a time. It is closed when the test ends, as twoProcesses' are.
func processOn(t *testing.T, database *store.Store, branch *movingBranch) *Importer {
	t.Helper()
	process := NewImporter(database, newGitHubClient(t, branch.handler()), events.NewBroker())
	t.Cleanup(process.Close)
	return process
}

// syncAnswer is what one Sync returned.
type syncAnswer struct {
	source model.ArchitectureSource
	err    error
}

// syncInBackground starts process's sync of CORE's source from archRepo and answers it on the
// channel.
func syncInBackground(process *Importer) <-chan syncAnswer {
	return syncRepoInBackground(process, archRepo)
}

// syncRepoInBackground starts process's sync of CORE's source from repo and answers it on the
// channel.
func syncRepoInBackground(process *Importer, repo string) <-chan syncAnswer {
	return syncProjectInBackground(process, "CORE", repo)
}

// syncProjectInBackground starts process's sync of project's source from repo and answers it on
// the channel.
func syncProjectInBackground(process *Importer, project, repo string) <-chan syncAnswer {
	answer := make(chan syncAnswer, 1)
	go func() {
		source, err := process.Sync(context.Background(), project, repo)
		answer <- syncAnswer{source: source, err: err}
	}()
	return answer
}

// countFlightsTaken counts on the answer each flight a caller of process holds, joined or started
// (afterFlightTaken). Call it before process's first sync: every caller reads the hook, so it is
// written before any caller runs.
func countFlightsTaken(process *Importer) *atomic.Int32 {
	taken := &atomic.Int32{}
	process.afterFlightTaken = func() { taken.Add(1) }
	return taken
}

// joinInBackground starts a caller of repo's sync meant to join the flight already running, and
// returns once two callers of process hold a flight (taken, from countFlightsTaken): the one that
// started the flight already running, and this one. A caller that joins a flight makes no GitHub
// read or query a test can wait for, so the hook is what the test waits on; the flight cannot end
// underneath it meanwhile, because the test still holds the read that flight is stopped at.
func joinInBackground(t *testing.T, process *Importer, taken *atomic.Int32, repo string) <-chan syncAnswer {
	t.Helper()
	answer := syncRepoInBackground(process, repo)
	testwait.Until(t, "the later caller to hold the flight already running", func() (int32, bool) {
		held := taken.Load()
		return held, held >= 2
	})
	return answer
}

// waitForSync answers what a background sync returned, failing the test rather than hanging when
// it never does: a caller left waiting on a flight is the regression these tests are about.
func waitForSync(t *testing.T, answered <-chan syncAnswer, who string) syncAnswer {
	t.Helper()
	return testwait.Receive(t, who+" to return", answered)
}

// requireSettledAtTheNewerHead checks the held process's answer and the stored state once both
// syncs have ended: the row, the components and the events are the newer head's, and the held
// process answers that row with no error.
func requireSettledAtTheNewerHead(t *testing.T, database *store.Store, held syncAnswer, head string, wantComponents, wantEvents []string) {
	t.Helper()
	text := func(value *string) string {
		if value == nil {
			return "<nil>"
		}
		return *value
	}
	if held.err != nil || text(held.source.LastCommit) != head || held.source.LastError != nil {
		t.Errorf("the held sync answered commit %s, error %s (err %v); want the row at %s with no error",
			text(held.source.LastCommit), text(held.source.LastError), held.err, head)
	}
	var lastCommit, lastError *string
	if err := database.Pool.QueryRow(context.Background(),
		`select last_commit, last_error from architecture_sources where project_key = 'CORE'`).Scan(&lastCommit, &lastError); err != nil {
		t.Fatalf("read the source row: %v", err)
	}
	if text(lastCommit) != head || lastError != nil {
		t.Errorf("the row records commit %s, error %s; want %s and no error", text(lastCommit), text(lastError), head)
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, wantComponents) {
		t.Errorf("components = %#v\nwant %#v", got, wantComponents)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, wantEvents) {
		t.Errorf("events = %#v\nwant %#v", got, wantEvents)
	}
}

// infraComponents are infraFiles' components as sourceComponents names them on archRepo.
var infraComponents = []string{archRepo + " infra", archRepo + " infra-db", archRepo + " infra-dns"}

// A process held in its blob reads at one head while the branch moves and another process imports
// the newer head: once released, the held process never projects its older head over the newer
// one, and the newer head's synced event is the only one.
func TestAProcessHeldAtAnOlderHeadNeverProjectsItOverTheNewer(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
}

// The unchanged-head shortcut on a process whose head lookup answered the recorded commit before
// another process imported a newer head: its freshness write never records the older commit over
// the newer projection.
func TestAStaleUnchangedHeadNeverRecordsTheOlderCommit(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, b, database := twoProcesses(t, branch)
	if _, err := a.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	branch.holdNextHeadLookup()
	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}

// A failure a process met at a head the branch has since left, while another process imported
// the newer head: the healthy source is never marked failed, and no sync_failed event is emitted.
func TestAFailureMetBeforeAnotherProcessesImportNeverMarksTheSourceFailed(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne:    validFiles(),
		commitBroken: {"api.md": "x\n", "API.md": "duplicate\n"},
		commitTwo:    infraFiles(),
	})
	a, b, database := twoProcesses(t, branch)
	if _, err := a.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}

	branch.moveHead(commitBroken)
	branch.holdBlobs(commitBroken)
	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}

// A person who pushes and then asks for a Refresh is never answered from a flight that read the
// branch head before the push: the second caller joins the flight already running, is handed an
// answer whose head lookup predates its own call, and takes a second flight rather than that
// answer. One importer with two callers is the case that matters, since two processes never
// share a flight.
func TestACallerAfterTheHeadWasReadIsNotToldTheOlderHead(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	process, _, database := twoProcesses(t, branch)
	taken := countFlightsTaken(process)

	beforeThePush := syncInBackground(process)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	afterThePush := joinInBackground(t, process, taken, archRepo)
	branch.releaseHeld()

	older := waitForSync(t, beforeThePush, "the caller that asked before the push")
	if older.err != nil || older.source.LastCommit == nil || *older.source.LastCommit != commitOne {
		t.Fatalf("the caller that asked before the push answered %+v (err %v); want the row at %s with no error",
			older.source, older.err, commitOne)
	}
	requireSettledAtTheNewerHead(t, database,
		waitForSync(t, afterThePush, "the caller that asked after the push"), commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}
