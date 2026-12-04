package architecture

import (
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
// token mint, branch commit, the architecture directory's subtree, and blob
// reads. Each repository answers its own head, files and failures: archRepo,
// the fixture's source, answers commit, files, branchMissing, treeFailure,
// treeStatus and blobStatus, and every other repository answers its entry in
// repos (a repository in neither has no installation, and its reads answer
// 404). branchMissing answers the commits route as GitHub does for a branch
// that does not exist: 422 (see writeNoCommit). files is keyed by the file name
// inside SourceDir; the subtree sha is derived from the files, so identical
// files under a new commit answer the same sha exactly like git would.
// installationStatus, when not zero, answers every installation lookup with
// that status and GitHub's error body instead of the installation.
type fakeSource struct {
	t                  *testing.T
	installationID     int64
	installationStatus int
	contents           string
	commit             string
	files              map[string]string
	branchMissing      bool
	treeFailure        bool
	treeStatus         int
	blobStatus         int
	repos              map[string]*fakeRepo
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
// branch head, its architecture files and its failures.
type fakeRepo struct {
	commit        string
	files         map[string]string
	branchMissing bool
	treeFailure   bool
	// treeStatus and blobStatus, when not zero, answer the subtree read and
	// every blob read with that status and GitHub's error body: a 404 subtree
	// is a commit without the directory (Dir reads it as empty), and a 422 is
	// an answer the client leaves to its caller.
	treeStatus int
	blobStatus int
	// holdBlobs holds this repository's blob reads until the test releases
	// them, so one source can be the slow one while another answers at once.
	holdBlobs bool
}

// repo answers the repository the request's route names, as it stands now.
func (f *fakeSource) repo(r *http.Request) (fakeRepo, bool) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	if name == archRepo {
		return fakeRepo{
			commit: f.commit, files: f.files, branchMissing: f.branchMissing,
			treeFailure: f.treeFailure, treeStatus: f.treeStatus, blobStatus: f.blobStatus,
			holdBlobs: f.holdArchBlobs,
		}, true
	}
	repo, ok := f.repos[name]
	if !ok {
		return fakeRepo{}, false
	}
	return *repo, true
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
		if !ok || dir != SourceDir {
			f.t.Errorf("tree read %q is not the %s subtree", r.PathValue("ref"), SourceDir)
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
			"sha": f.treeSHA(commit, repo.files), "truncated": false, "tree": entries,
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
		if repo.blobStatus != 0 {
			writeStatus(w, repo.blobStatus)
			return
		}
		content, ok := repo.files[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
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

// treeSHA is the sha the fake answers for the architecture subtree that holds files at commit:
// derived from the files alone, as git's is, or from the commit as well under
// treeShaFollowsCommit. A test that writes a source row as an earlier import left it reads the
// subtree's sha here.
func (f *fakeSource) treeSHA(commit string, files map[string]string) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	digest := sha256.New()
	if f.treeShaFollowsCommit {
		fmt.Fprintf(digest, "%s\x00", commit)
	}
	for _, name := range names {
		fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
	}
	return "tree-" + hex.EncodeToString(digest.Sum(nil))[:12]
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

// componentEdges reads CORE's component_depends rows as `<from>-><to> <kind>`, in id order, with
// "null" for an edge that holds no kind: a row a build from before kinds wrote.
func componentEdges(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_id || '->' || to_id || ' ' || coalesce(kind, 'null') from component_depends
		where project_key = 'CORE' order by from_id, to_id
	`)
	if err != nil {
		t.Fatalf("read component_depends: %v", err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read component_depends: %v", err)
	}
	return edges
}

const validAPI = "---\ntitle: HTTP API\nparent: server\ndepends_on: {store: build}\npaths: [internal/api]\n---\nThe API.\n"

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

	if got := componentEdges(t, database); !reflect.DeepEqual(got, []string{"api->store build"}) {
		t.Fatalf("dependencies = %#v, want api's one edge to store with its kind, build", got)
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

// A build edge that moves to another target leaves the runtime edge beside it as it was: commit A
// holds a with {b: build, r: runtime}, and commit B, a distinct tree, a with {c: build, r:
// runtime}. After B the source is at B with no error, and a's edges are exactly a->c build and
// a->r runtime, with no a->b.
//
// Negative controls, each run once as a temporary edit: an importer that writes every edge as
// build fails on a->r, and one that skips commit B fails on a->c.
func TestImportKeepsTheRuntimeEdgeWhenBuildEdgesChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	notesWith := func(aDependsOn string) map[string]string {
		return map[string]string{
			"a.md": "---\ntitle: A\ndepends_on: " + aDependsOn + "\n---\nA.\n",
			"b.md": "---\ntitle: B\n---\nB.\n",
			"c.md": "---\ntitle: C\n---\nC.\n",
			"r.md": "---\ntitle: R\n---\nR.\n",
		}
	}
	fake := &fakeSource{t: t, files: notesWith("{b: build, r: runtime}")}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import A: %v", err)
	}
	if got, want := componentEdges(t, database), []string{"a->b build", "a->r runtime"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("edges after A = %#v\nwant %#v", got, want)
	}

	fake.commit, fake.files = commitTwo, notesWith("{c: build, r: runtime}")
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("import B: %v", err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitTwo || source.LastError != nil {
		t.Fatalf("source after B = %+v, want it at %s with no error", source, commitTwo)
	}
	if got, want := componentEdges(t, database), []string{"a->c build", "a->r runtime"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("edges after B = %#v\nwant %#v", got, want)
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

// A source whose rows a build from before kinds wrote, each edge with no kind, is read and parsed
// again at its next sync, even at the commit and the tree it last imported: its notes there are in
// the old list form, so the sync is refused, records a last_error naming the note and each edge,
// and keeps the rows as they were. Commit B, whose notes carry kinds, then projects every edge with
// its kind and clears the error.
//
// Negative control, run once as a temporary edit: without the test of edges with no kind in
// syncOnce, the sync at A only touches the source and records no error.
func TestALegacySourceIsRefusedUntilItsNotesCarryKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	legacy := map[string]string{
		"a.md": "---\ntitle: A\ndepends_on: [b, r]\n---\nA.\n",
		"b.md": "---\ntitle: B\n---\nB.\n",
		"r.md": "---\ntitle: R\n---\nR.\n",
	}
	fake := &fakeSource{t: t, files: legacy}
	importer, database := newImporterFixture(t, fake)
	// Commit A as a build from before kinds projected it: the source row records A's commit and
	// tree with no error, and the edges are inserted with three columns, as that build writes them.
	var sourceID, snapshotID int64
	if err := database.Pool.QueryRow(ctx, `
		update architecture_sources set last_sync_at = now(), last_commit = $1, last_tree_sha = $2
		where project_key = 'CORE' and repo = $3 returning id`,
		commitOne, fake.treeSHA(commitOne, legacy), archRepo).Scan(&sourceID); err != nil {
		t.Fatalf("record commit A on the source: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into architecture_snapshots (project_key, commit, files) values ('CORE', $1, '{}') returning id`,
		commitOne).Scan(&snapshotID); err != nil {
		t.Fatalf("record A's snapshot: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into components (project_key, id, title, prose, snapshot_id, source_id)
		select 'CORE', id, upper(id), upper(id) || '.', $1, $2 from unnest(array['a', 'b', 'r']) id`,
		snapshotID, sourceID); err != nil {
		t.Fatalf("project A's components: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into component_depends (project_key, from_id, to_id) values ('CORE', 'a', 'b'), ('CORE', 'a', 'r')`); err != nil {
		t.Fatalf("project A's edges with three columns: %v", err)
	}
	legacyEdges := []string{"a->b null", "a->r null"}

	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || !strings.Contains(err.Error(), `a.md: depends_on edge "b" has no kind`) {
		t.Fatalf("sync at A: err %v, want the parse's refusal of a.md's edge to b, which has no kind", err)
	}
	if _, blobs := fake.reads(); blobs == 0 {
		t.Fatal("the sync at A read no note: it took the unchanged-head shortcut over edges with no kind")
	}
	if source.LastError == nil || source.LastCommit == nil || *source.LastCommit != commitOne {
		t.Fatalf("source after the sync at A = %+v, want it still at %s with an error", source, commitOne)
	}
	for _, edge := range []string{"b", "r"} {
		if want := `a.md: depends_on edge "` + edge + `" has no kind`; !strings.Contains(*source.LastError, want) {
			t.Errorf("last_error after the sync at A = %q, want it to name %q", *source.LastError, want)
		}
	}
	if got := componentEdges(t, database); !reflect.DeepEqual(got, legacyEdges) {
		t.Fatalf("edges after the refused sync = %#v, want A's rows as they were, %#v", got, legacyEdges)
	}

	fake.commit, fake.files = commitTwo, map[string]string{
		"a.md": "---\ntitle: A\ndepends_on: {b: build, r: runtime}\n---\nA.\n",
		"b.md": legacy["b.md"],
		"r.md": legacy["r.md"],
	}
	source, err = importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("sync at B: %v", err)
	}
	if source.LastError != nil || source.LastCommit == nil || *source.LastCommit != commitTwo {
		t.Fatalf("source after the sync at B = %+v, want it at %s with no error", source, commitTwo)
	}
	if got, want := componentEdges(t, database), []string{"a->b build", "a->r runtime"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("edges after B = %#v\nwant %#v", got, want)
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
// once for the tree and once per file, one snapshot is written, one event is
// emitted, and both callers are answered that one row. The second caller
// starts while the first's installation lookup is held — the flight's first
// GitHub call, and an uncached one — so it joins the flight before any head
// is read.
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
	if installations != 1 || heads != 1 || trees != 1 || blobs != len(files) {
		t.Fatalf("two callers of one source cost %d installation lookups, %d head lookups, %d tree reads and %d blob reads; want 1, 1, 1 and %d",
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

// syncCount is what Close waits on, and a sync.WaitGroup is not it: a flight
// may start while a wait is already waiting, which is the Add-after-Wait a
// WaitGroup forbids. The counter holds stop open while a flight is
// outstanding, returns once the last one ends, and refuses every flight that
// begins after it, so a goroutine that starts late does nothing.
func TestTheFlightCounterWaitsForEveryFlightAndThenRefusesMore(t *testing.T) {
	// Not parallel: it holds that stop waits by a 200 ms window in which stop must not return, which
	// the load of tests beside it can pass before stop has run at all.
	var flights syncCount
	if !flights.begin() {
		t.Fatal("the first flight was refused by a counter nobody has stopped")
	}
	stopped := make(chan struct{})
	go func() {
		flights.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("stop returned while a flight was still outstanding")
	case <-time.After(200 * time.Millisecond):
	}

	flights.done()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop did not return once the last flight ended")
	}
	if flights.begin() {
		t.Fatal("a flight that began after stop was admitted; want it refused, so a goroutine starting late does nothing")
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
	files := map[string]string{}
	for n := range 60 {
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
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from components where project_key = 'CORE'),
		       (select count(distinct snapshot_id) from components where project_key = 'CORE'),
		       (select last_commit from architecture_sources where project_key = 'CORE'),
		       (select s.commit from architecture_snapshots s
		          where s.id = (select max(snapshot_id) from components where project_key = 'CORE'))
	`).Scan(&components, &snapshotsInUse, &lastCommit, &projectedCommit); err != nil {
		t.Fatalf("read projection: %v", err)
	}
	if components != 60 || snapshotsInUse != 1 || lastCommit != projectedCommit {
		t.Fatalf("components=%d snapshots in use=%d last_commit=%s projected=%s; want 60 components from one snapshot at last_commit",
			components, snapshotsInUse, lastCommit, projectedCommit)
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
		{"depends_on", `depends_on: {"st\u0000ore": build}`, "server.md: front matter depends_on must be valid UTF-8 text without NUL characters", false},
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

// ListEnabled names every enabled source as its project and repository, ordered by project and
// then by the order the project's sources were added (not by repository name).
func TestListEnabledNamesEveryEnabledSource(t *testing.T) {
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
	sources, err := importer.ListEnabled(ctx)
	if err != nil {
		t.Fatalf("list enabled: %v", err)
	}
	want := []EnabledSource{{"CORE", archRepo}, {"CORE", "acme/infra"}, {"OPS", "legion/ops"}}
	if !reflect.DeepEqual(sources, want) {
		t.Fatalf("enabled sources = %#v\nwant %#v", sources, want)
	}
}

// graph_edges carries the component arms: part_of from components.parent,
// depends_on from component_depends, both with node kind 'component' addressed
// '<project>/<id>' — and never a row in refs. Its dependency_kind is the kind of
// each depends_on edge, and null on every other arm: part_of, an issue's affects,
// and every arm of the view that holds no component edge.
func TestGraphEdgesCarriesTheComponentArms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := validFiles()
	files["server.md"] = "---\ntitle: Server\ndepends_on: {store: runtime}\n---\nThe server.\n"
	importer, database := newImporterFixture(t, &fakeSource{t: t, files: files})
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync: %v", err)
	}
	attachToCore(t, database, "api")

	rows, err := database.Pool.Query(ctx, `
		select from_kind, from_id, kind, to_kind, to_id, source_seq is null, coalesce(dependency_kind, 'null')
		from graph_edges where 'component' in (from_kind, to_kind) order by kind, from_id
	`)
	if err != nil {
		t.Fatalf("read graph_edges: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var fromKind, fromID, kind, toKind, toID, dependencyKind string
		var structural bool
		if err := rows.Scan(&fromKind, &fromID, &kind, &toKind, &toID, &structural, &dependencyKind); err != nil {
			t.Fatalf("scan edge: %v", err)
		}
		if !structural {
			t.Errorf("%s edge carries a source_seq; component edges are projection rows", kind)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s %s", fromKind, fromID, kind, toKind, toID, dependencyKind))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate graph_edges: %v", err)
	}
	want := []string{
		"issue CORE-1 affects component CORE/api null",
		"component CORE/api depends_on component CORE/store build",
		"component CORE/server depends_on component CORE/store runtime",
		"component CORE/api part_of component CORE/server null",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("component edges = %#v\nwant %#v", got, want)
	}
	var kindedElsewhere int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_edges
		where dependency_kind is not null and not (from_kind = 'component' and kind = 'depends_on')
	`).Scan(&kindedElsewhere); err != nil || kindedElsewhere != 0 {
		t.Fatalf("graph_edges rows with a dependency_kind outside the component depends_on arm = %d err %v, want 0", kindedElsewhere, err)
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

// mainComponentDigest is componentDigest as main wrote it at 5b588242, before an edge had a kind:
// the same fields, with depends_on the ids of the edges' targets alone, sorted. A test stores it to
// hold a database as that build's import left it.
func mainComponentDigest(component notes.Component) string {
	paths := component.Paths
	if paths == nil {
		paths = []string{}
	}
	dependsOn := make([]string, 0, len(component.DependsOn))
	for _, dependency := range component.DependsOn {
		dependsOn = append(dependsOn, dependency.ID)
	}
	sort.Strings(dependsOn)
	encoded, _ := json.Marshal(struct {
		Title     string   `json:"title"`
		Prose     string   `json:"prose"`
		Parent    string   `json:"parent"`
		External  bool     `json:"external"`
		Paths     []string `json:"paths"`
		DependsOn []string `json:"depends_on"`
	}{component.Title, component.Prose, component.Parent, component.External, paths, dependsOn})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Every import deletes the source's components and inserts them again, and component_facts still
// records when each was made and last changed: an import that changes nothing moves no time, a
// change to one component moves its changed_at alone, a component retired and imported again is
// made again, and a component stored before its times were recorded (the migration's null row)
// keeps them unrecorded through an import that leaves it unchanged and gains its digest. Each
// edge is digested with its kind: the first import of this build over digests main wrote, whose
// edges had no kind, moves the digest and changed_at of a component with an edge once and keeps
// both of a component with none; a change of one edge's kind alone moves its source component's
// changed_at, not its made_at nor the target's facts; and a reordered mapping, or `{}` where
// depends_on was absent, moves nothing.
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

	// Commit F makes api, with an edge of each kind, to platform and to web; platform and web
	// have none of their own.
	withAPI := func(dependsOn string) map[string]string {
		files := tree("The web, once more.\n")
		files["api.md"] = "---\ntitle: API\ndepends_on: " + dependsOn + "\n---\nThe API.\n"
		return files
	}
	typed := withAPI("{platform: build, web: runtime}")
	importF := importAt(strings.Repeat("7", 40), typed)
	afterF := componentFacts(t, database)
	check("after F", map[string]componentFact{
		"platform": afterE["platform"],
		"web":      afterE["web"],
		"api":      {stamp(&importF), stamp(&importF), afterF["api"].Digest},
	})

	// The digests main wrote at F, whose formula digests an edge by its target's id alone
	// (mainComponentDigest): the database as main's import of the same notes left it, before the
	// first import of this build. A component with no edge digests alike under both formulas.
	set := make(map[string][]byte, len(typed))
	for name, content := range typed {
		set[name] = []byte(content)
	}
	parsed, err := notes.Parse(set)
	if err != nil {
		t.Fatalf("parse F's notes: %v", err)
	}
	for _, component := range parsed.Components {
		mains := mainComponentDigest(component)
		if edged := len(component.DependsOn) > 0; edged == (mains == afterF[component.ID].Digest) {
			t.Fatalf("%s, with %d edge(s), digests %q under main's formula and %q under this build's; want them alike exactly when it has no edge",
				component.ID, len(component.DependsOn), mains, afterF[component.ID].Digest)
		}
		if _, err := database.Pool.Exec(ctx,
			`update component_facts set digest = $2 where project_key = 'CORE' and id = $1`, component.ID, mains); err != nil {
			t.Fatalf("store main's digest of %s: %v", component.ID, err)
		}
	}
	// Commit G imports the same notes, the first import of this build: api's edges gained their
	// kinds, so its digest and changed_at move once; platform and web keep both.
	importG := importAt(strings.Repeat("8", 40), typed)
	if !importG.After(importF) {
		t.Fatalf("import G at %s is not after import F at %s", importG, importF)
	}
	check("after G", map[string]componentFact{
		"platform": afterE["platform"],
		"web":      afterE["web"],
		"api":      {stamp(&importF), stamp(&importG), afterF["api"].Digest},
	})

	// Commit H changes the kind of api's edge to web alone: api's changed_at and digest move, its
	// made_at stays, and web, the target, keeps its facts.
	importH := importAt(strings.Repeat("9", 40), withAPI("{platform: build, web: build}"))
	afterH := componentFacts(t, database)
	if afterH["api"].Digest == afterF["api"].Digest {
		t.Fatalf("api's digest after H = %q, want a new one: only an edge's kind changed", afterH["api"].Digest)
	}
	check("after H", map[string]componentFact{
		"platform": afterE["platform"],
		"web":      afterE["web"],
		"api":      {stamp(&importF), stamp(&importH), afterH["api"].Digest},
	})

	// Commit I writes api's mapping in another order, and commit J writes `{}` on web, whose
	// depends_on was absent: neither moves anything.
	reordered := withAPI("{web: build, platform: build}")
	importAt(strings.Repeat("a", 40), reordered)
	check("after I", afterH)
	reordered["web.md"] = "---\ntitle: Web\nparent: platform\ndepends_on: {}\n---\nThe web, once more.\n"
	importAt(strings.Repeat("d", 40), reordered)
	check("after J", afterH)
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
		"infra-dns.md": "---\ntitle: DNS\ndepends_on: {infra-db: build}\n---\nNames.\n",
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
// takes the unchanged-head shortcut like any healthy source: the freshness stamp moves, no tree or
// blob is read, its components stay as they were, and no event is emitted.
func TestTheLegacySourceResyncsThroughTheUnchangedHeadShortcut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11}
	client := newGitHubClient(t, fake.handler())
	database := storetest.Open(t)
	// One multi-statement Exec takes no parameters, so the commit is spelled into the text.
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by, last_sync_at, last_commit, last_tree_sha)
			values ('CORE', 0, 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}', now() - interval '1 hour', '`+commitOne+`', 'tree-legacy');
		insert into architecture_snapshots (id, project_key, commit, files) values (700, 'CORE', '`+commitOne+`', '{}');
		insert into components (project_key, id, title, prose, snapshot_id, source_id) values
			('CORE', 'legacy', 'Legacy', 'From before.', 700, 0), ('CORE', 'other', 'Other', 'Also.', 700, 0);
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
// flight: the head is whatever the test last moved it to, each commit answers its own files
// (the subtree sha derived from them, the blob shas naming their commit), and one read can be
// held — the next head lookup, answering the head as it stood when the lookup arrived or the
// status the test named, or every blob read of one commit — until the test releases it, so
// another process's sync lands while the held one is mid-fetch.
type movingBranch struct {
	t *testing.T
	// hold is the one read held open at a time, with the channels and the cleanup that releases
	// them (releasableHold).
	hold releasableHold

	mu       sync.Mutex
	head     string
	commits  map[string]map[string]string
	holdHead bool
	// heldHeadStatus, when not zero, is what the held head lookup answers instead of the head:
	// that status with GitHub's error body for it (writeStatus).
	heldHeadStatus int
	holdBlobsOf    string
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

func (b *movingBranch) holdBlobs(commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdBlobsOf = commit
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
		b.holdHead, b.heldHeadStatus = false, 0
		b.mu.Unlock()
		if hold {
			b.wait(r)
		}
		if status != 0 {
			writeStatus(w, status)
			return
		}
		writeCommit(w, r, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, _, _ := strings.Cut(r.PathValue("ref"), ":")
		b.mu.Lock()
		files := b.commits[commit]
		b.mu.Unlock()
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		entries := []map[string]any{}
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": "tree-" + hex.EncodeToString(digest.Sum(nil))[:12], "truncated": false, "tree": entries,
		}); err != nil {
			b.t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		commit, name, _ := strings.Cut(r.PathValue("sha"), ".")
		b.mu.Lock()
		content, ok := b.commits[commit][name]
		hold := commit == b.holdBlobsOf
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
	answer := make(chan syncAnswer, 1)
	go func() {
		source, err := process.Sync(context.Background(), "CORE", repo)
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
