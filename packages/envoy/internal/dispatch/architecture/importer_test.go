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
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const archRepo = "legion/arch"

const (
	commitOne        = "1111111111111111111111111111111111111111"
	commitTwo        = "2222222222222222222222222222222222222222"
	commitThree      = "3333333333333333333333333333333333333333"
	commitBroken     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	commitArch       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	commitInfraOne   = "cccccccccccccccccccccccccccccccccccccccc"
	commitInfraTwo   = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	commitOps        = "dddddddddddddddddddddddddddddddddddddddd"
	commitAcmeBroken = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

func writeCommit(w http.ResponseWriter, r *http.Request, sha string) {
	if r.Header.Get("Accept") == "application/vnd.github.sha" {
		w.Header().Set("Content-Type", "application/vnd.github.sha")
		fmt.Fprint(w, sha)
		return
	}
	fmt.Fprintf(w, `{"sha":%q}`, sha)
}

func writeNoCommit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnprocessableEntity)
	fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, r.PathValue("branch"))
}

type fakeSource struct {
	t                    *testing.T
	installationID       int64
	installationStatus   int
	contents             string
	commit               string
	files                map[string]string
	ciChecks             *string
	branchMissing        bool
	treeFailure          bool
	treeStatus           int
	blobStatus           int
	ciChecksBlobStatus   int
	ciChecksSize         int
	repos                map[string]*fakeRepo
	defaultBranch        string
	defaultBranchStatus  int
	treeShaFollowsCommit bool
	holdArchBlobs        bool
	holdInstallations    bool
	mintStatus           int
	mintFailures         int

	// blobShaFollowsContent names each note's blob by its content too, as GitHub does, so a note a
	// commit changes has a blob of another SHA; else a note's blob is named by its name alone.
	blobShaFollowsContent bool
	// dispatchPadding adds that many files that no read takes (pad0000.txt and on) to each
	// .dispatch listing, so that a test can list a directory of more than maxKeptEntries entries.
	dispatchPadding int

	// history holds, by repository and commit, the notes and CI checks map the repository held at
	// that commit when GitHub last answered a request of it there, so that GitHub answers a tree at
	// a commit the branch left, and a blob by its SHA after the branch moves, as GitHub does: an
	// object GitHub stored stays readable.
	history map[string]map[string]fakeSnapshot

	mu                sync.Mutex
	mints             int
	installationReads int
	headReads         int
	treeReads         int
	blobReads         int
	repositoryReads   int
	blobs             releasableHold
	installations     releasableHold
}

type releasableHold struct {
	open     sync.Once
	held     chan struct{}
	release  chan struct{}
	arrived  sync.Once
	released sync.Once
}

func (h *releasableHold) channels(t *testing.T) (held, release chan struct{}) {
	h.open.Do(func() {
		h.held, h.release = make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { h.releaseHeld(t) })
	})
	return h.held, h.release
}

func (h *releasableHold) waitHeld(t *testing.T) {
	t.Helper()
	held, _ := h.channels(t)
	testwait.Receive(t, "a read to reach the hold", held)
}

func (h *releasableHold) releaseHeld(t *testing.T) {
	_, release := h.channels(t)
	h.released.Do(func() { close(release) })
}

func (h *releasableHold) wait(t *testing.T, r *http.Request) {
	held, release := h.channels(t)
	h.arrived.Do(func() { close(held) })
	select {
	case <-release:
	case <-r.Context().Done():
	}
}

type fakeRepo struct {
	commit        string
	files         map[string]string
	ciChecks      *string
	branchMissing bool
	treeFailure   bool

	treeStatus         int
	blobStatus         int
	ciChecksBlobStatus int
	ciChecksSize       int
	holdBlobs          bool
}

// fakeSnapshot is what a repository held at a commit: its notes and its CI checks map.
type fakeSnapshot struct {
	files    map[string]string
	ciChecks *string
}

// repo answers the repository r names, and records what it holds at its commit (history).
func (f *fakeSource) repo(r *http.Request) (fakeRepo, bool) {
	name := r.PathValue("owner") + "/" + r.PathValue("repo")
	var repo fakeRepo
	if strings.EqualFold(name, archRepo) {
		repo = fakeRepo{
			commit: f.commit, files: f.files, ciChecks: f.ciChecks, branchMissing: f.branchMissing,
			treeFailure: f.treeFailure, treeStatus: f.treeStatus, blobStatus: f.blobStatus,
			ciChecksBlobStatus: f.ciChecksBlobStatus, ciChecksSize: f.ciChecksSize, holdBlobs: f.holdArchBlobs,
		}
	} else {
		held, ok := f.repos[name]
		if !ok {
			return fakeRepo{}, false
		}
		repo = *held
	}
	if repo.commit != "" && !repo.branchMissing {
		snapshot := fakeSnapshot{files: maps.Clone(repo.files)}
		if repo.ciChecks != nil {
			snapshot.ciChecks = new(*repo.ciChecks)
		}
		f.mu.Lock()
		if f.history == nil {
			f.history = map[string]map[string]fakeSnapshot{}
		}
		key := strings.ToLower(name)
		if f.history[key] == nil {
			f.history[key] = map[string]fakeSnapshot{}
		}
		f.history[key][repo.commit] = snapshot
		f.mu.Unlock()
	}
	return repo, true
}

// atCommit answers repo as it was at commit, where GitHub answered a request at that commit before:
// GitHub lists a tree at a commit the branch left.
func (f *fakeSource) atCommit(r *http.Request, repo fakeRepo, commit string) fakeRepo {
	if commit == repo.commit {
		return repo
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if snapshot, ok := f.history[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))][commit]; ok {
		repo.files, repo.ciChecks = snapshot.files, snapshot.ciChecks
	}
	return repo
}

// snapshots answers what the repository r names held at each commit GitHub answered a request at,
// in the order of the commits: GitHub answers a blob by its SHA after the branch moves.
func (f *fakeSource) snapshots(r *http.Request) []fakeSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := f.history[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))]
	snapshots := make([]fakeSnapshot, 0, len(held))
	for _, commit := range slices.Sorted(maps.Keys(held)) {
		snapshots = append(snapshots, held[commit])
	}
	return snapshots
}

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

func ciChecksBlobSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "blob-cichecks-" + hex.EncodeToString(sum[:])[:12]
}

// noteBlobSHA is the SHA of the blob of the note name holding content.
func noteBlobSHA(name, content string, followsContent bool) string {
	if !followsContent {
		return "blob-" + name
	}
	sum := sha256.Sum256([]byte(content))
	return "blob-" + name + "-" + hex.EncodeToString(sum[:])[:8]
}

func dispatchTree(t *testing.T, w http.ResponseWriter, subSHA, mapSHA string, mapSize, padding int) {
	digest := sha256.New()
	_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", archSubdirName, subSHA)
	entries := []map[string]any{{"path": archSubdirName, "mode": "040000", "type": "tree", "sha": subSHA}}
	if mapSHA != "" {
		_, _ = fmt.Fprintf(digest, "%s\x00%s\x00", cichecks.FileName, mapSHA)
		entries = append(entries, map[string]any{
			"path": cichecks.FileName, "mode": "100644", "type": "blob", "sha": mapSHA, "size": mapSize,
		})
	}
	for n := range padding {
		name := fmt.Sprintf("pad%04d.txt", n)
		_, _ = fmt.Fprintf(digest, "%s\x00", name)
		entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": 1})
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

func (f *fakeSource) lookups() (installations, heads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.installationReads, f.headReads
}

func (f *fakeSource) mintCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mints
}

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
		f.mu.Lock()
		f.mints++
		failed := f.mintStatus != 0 && f.mints <= f.mintFailures
		f.mu.Unlock()
		if failed {
			writeStatus(w, f.mintStatus)
			return
		}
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
		repo = f.atCommit(r, repo, commit)
		subSHA := archTreeSHA(commit, repo.files, f.treeShaFollowsCommit)
		if dir == dispatchDir {
			mapSHA, mapSize := "", 0
			if repo.ciChecks != nil {
				mapSHA, mapSize = ciChecksBlobSHA(*repo.ciChecks), cmp.Or(repo.ciChecksSize, len(*repo.ciChecks))
			}
			dispatchTree(f.t, w, subSHA, mapSHA, mapSize, f.dispatchPadding)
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
				"path": name, "mode": "100644", "type": "blob", "sha": noteBlobSHA(name, repo.files[name], f.blobShaFollowsContent), "size": len(repo.files[name]),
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
			held := slices.Concat([]fakeSnapshot{{ciChecks: repo.ciChecks}}, f.snapshots(r))
			at := slices.IndexFunc(held, func(snapshot fakeSnapshot) bool {
				return snapshot.ciChecks != nil && ciChecksBlobSHA(*snapshot.ciChecks) == blobSHA
			})
			if at < 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"content": base64.StdEncoding.EncodeToString([]byte(*held[at].ciChecks)), "encoding": "base64",
			}); err != nil {
				f.t.Errorf("encode ci-checks blob: %v", err)
			}
			return
		}
		if repo.blobStatus != 0 {
			writeStatus(w, repo.blobStatus)
			return
		}
		content, ok := "", false
		for _, snapshot := range slices.Concat([]fakeSnapshot{{files: repo.files}}, f.snapshots(r)) {
			for name, file := range snapshot.files {
				if noteBlobSHA(name, file, f.blobShaFollowsContent) == blobSHA {
					content, ok = file, true
				}
			}
			if ok {
				break
			}
		}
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

func writeStatus(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"message":%q,"status":"%d"}`, http.StatusText(status), status)
}

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

var fixtureKeyPEM = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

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
	payloadcases.RequireNewest(t, database.Pool, "../model/testdata/event_payloads/architecture.synced-writer.json", map[string]any{
		"repo": archRepo, "commit": commitOne,
	})
}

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
	var sourceID, snapshotID int64
	if err := database.Pool.QueryRow(ctx, `
		update architecture_sources set last_sync_at = now(), last_commit = $1, last_tree_sha = $2
		where project_key = 'CORE' and repo = $3 returning id`,
		commitOne, archTreeSHA(commitOne, legacy, fake.treeShaFollowsCommit), archRepo).Scan(&sourceID); err != nil {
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
	payloadcases.RequireNewest(t, database.Pool, "../model/testdata/event_payloads/architecture.sync_failed-writer.json", map[string]any{
		"repo": archRepo, "error": *source.LastError,
	})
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

	fake.branchMissing = false
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("recovery sync: %v", err)
	}
	if got := projectEvents(t, database); len(got) != 2 || got[1] != "architecture.synced "+commitOne {
		t.Fatalf("recovery events = %#v", got)
	}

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

	infra := waitForSync(t, syncProjectInBackground(importer, "CORE", infraRepo), "acme/infra's sync, while legion/arch's was held")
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

// Two processes' syncs of one source serialize: while A's read holds the source's claim and its
// projection holds the lock of the source rows, B's sync waits on that lock, since its mark writes
// the source's row, and never reaches the projection; once A's store commits and gives the claim
// back, B marks, claims, reads and projects, and the rows hold one projection. No mark can land while
// a store holds the row, so B's mark lands when A's store commits; a person's sync whose source a
// read holds outside a store waits for that read too, as
// TestAPersonsSyncWaitsForAReadClaimedBeforeItsMarkAndReadsTheHeadAgain checks.
func TestSyncAcrossProcessesSerializesOnTheSourcesClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{}
	for n := range 2 {
		files[fmt.Sprintf("c%d.md", n)] = fmt.Sprintf("---\ntitle: C%d\n---\nprose", n)
	}
	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	var heads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	held := make(chan int64, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var locks atomic.Int32
	for _, process := range []*Importer{a, b} {
		process.afterSourcesLocked = func(tx pgx.Tx) {
			if locks.Add(1) == 1 {
				var pid int64
				if err := tx.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
					t.Errorf("read the backend of A's projection: %v", err)
				}
				held <- pid
			}
			<-release
		}
	}

	answeredA := syncInBackground(a)
	holder := testwait.Receive(t, "process A's projection to hold the lock of the source rows", held)
	answeredB := syncInBackground(b)
	testwait.Eventually(t, "process B's sync to wait on the source row A's projection holds", func() bool {
		var waiting bool
		err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity
			               where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))
		`, holder).Scan(&waiting)
		return err == nil && waiting
	})
	if got := locks.Load(); got != 1 {
		t.Fatalf("%d projections reached the lock of the source rows while A held the source's claim; want 1, A's, with B waiting on A's store", got)
	}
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
}

// A person's sync waits for a read claimed before its mark, whose head may be older than the
// person's call: that read keeps its claim and stores the older head it downloaded, and then the
// person's sync reads the head again. So the person's sync answers the head after its call, and
// the older head is downloaded once.
func TestAPersonsSyncWaitsForAReadClaimedBeforeItsMarkAndReadsTheHeadAgain(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	answeredA := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	held := claimAndMarksOf(t, database)
	answeredB := syncInBackground(b)
	awaitTheMarkBesideTheClaim(t, database, held, "process B's sync")
	select {
	case early := <-answeredB:
		t.Fatalf("process B answered %+v (err %v) while A's read was held; want it to wait for that read", early.source, early.err)
	default:
	}
	branch.releaseHeld()
	answerA := waitForSync(t, answeredA, "process A's sync")
	if answerA.err != nil || answerA.source.LastCommit == nil || *answerA.source.LastCommit != commitOne {
		t.Fatalf("process A answered %+v (err %v); want the row at %s, the head its read looked up", answerA.source, answerA.err, commitOne)
	}
	requireSettledAtTheNewerHead(t, database, waitForSync(t, answeredB, "process B's sync"), commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
	requireNothingOwed(t, database, "B's read of the newer head")
}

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

func TestAFailedCommitOfASyncIsReturnedAndNotRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, wrote string }{
		{"the installation it resolved again", `select installation_id = 99 from architecture_sources where project_key = 'CORE'`},
		{"the import", `select exists (select from components where project_key = 'CORE')`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			fake.installationID = 99
			errCommit := errors.New("the test fails this commit")
			failing := store.WithBeforeRequestWriteCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
				var wrote bool
				if err := tx.QueryRow(ctx, row.wrote).Scan(&wrote); err != nil {
					return err
				}
				if wrote {
					return errCommit
				}
				return nil
			})
			source, err := importer.Sync(failing, "CORE", archRepo)
			if !errors.Is(err, errCommit) || source.Project != "" {
				t.Errorf("the sync whose commit failed answered %+v, %v; want the failure and no row", source, err)
			}
			var recorded bool
			if err := database.Pool.QueryRow(ctx, `select last_sync_at is not null or last_error is not null
				from architecture_sources where project_key = 'CORE'`).Scan(&recorded); err != nil {
				t.Fatalf("read the source's row: %v", err)
			}
			if got := projectEvents(t, database); recorded || len(got) != 0 {
				t.Errorf("the failed commit recorded a sync %t and the events %#v, want neither", recorded, got)
			}
			source, err = importer.Sync(ctx, "CORE", archRepo)
			if err != nil || source.LastCommit == nil || *source.LastCommit != commitOne || source.LastError != nil {
				t.Fatalf("the next sync answered %+v, %v; want the import of %s", source, err, commitOne)
			}
			if got, want := projectEvents(t, database), []string{"architecture.synced " + commitOne}; !reflect.DeepEqual(got, want) {
				t.Fatalf("events = %#v, want %#v", got, want)
			}
		})
	}
}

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

// Claims take the enabled owed sources, oldest mark first, then by project and source; neither a
// disabled source nor one whose retry time has not come, nor one another claim holds.
func TestClaimsTakeTheEnabledOwedSourcesOldestMarkFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	importer, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice'), ('OLD', 'Retired', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, read_owed_at)
		values ('OPS', 'legion/ops', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '3 minutes'),
		       ('OLD', 'legion/old', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '9 minutes'),
		       ('CORE', 'acme/infra', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '3 minutes'),
		       ('CORE', 'acme/later', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '5 minutes'),
		       ('CORE', 'acme/held', 'main', 1, '{"kind":"user","id":"alice"}', now() - interval '8 minutes');
		update architecture_sources set enabled = false where project_key = 'OLD';
		update architecture_sources set read_owed_at = now() - interval '7 minutes' where repo = 'legion/arch';
		update architecture_sources set read_retry_at = now() + interval '1 minute' where repo = 'acme/later';
		update architecture_sources set read_claim = 'another', read_claim_until = now() + interval '1 minute' where repo = 'acme/held';
	`); err != nil {
		t.Fatalf("seed sources: %v", err)
	}
	var claimed []string
	for {
		claim, err := importer.claimOwed(ctx)
		if err != nil {
			t.Fatalf("claim an owed source: %v", err)
		}
		if claim == nil {
			break
		}
		claimed = append(claimed, claim.project+" "+claim.repo)
	}
	want := []string{"CORE " + archRepo, "CORE acme/infra", "OPS legion/ops"}
	if !reflect.DeepEqual(claimed, want) {
		t.Fatalf("claims took %#v\nwant %#v", claimed, want)
	}
}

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

type componentFact struct{ Made, Changed, Digest string }

func stamp(at *time.Time) string {
	if at == nil {
		return "null"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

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

func TestComponentFactsRecordWhenAComponentWasMadeAndChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const platform = "---\ntitle: Platform\n---\nThe platform.\n"
	tree := func(web string) map[string]string {
		return map[string]string{"platform.md": platform, "web.md": "---\ntitle: Web\nparent: platform\n---\n" + web}
	}
	fake := &fakeSource{t: t, files: tree("The web.\n"), treeShaFollowsCommit: true}
	importer, database := newImporterFixture(t, fake)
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

	importAt(commitTwo, tree("The web.\n"))
	check("after A again", afterA)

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

	importAt(strings.Repeat("4", 40), map[string]string{"platform.md": platform})
	check("after C", map[string]componentFact{"platform": afterA["platform"]})

	importD := importAt(strings.Repeat("5", 40), tree("The web, rewritten.\n"))
	if !importD.After(importB) {
		t.Fatalf("import D at %s is not after import B at %s", importD, importB)
	}
	check("after D", map[string]componentFact{
		"platform": afterA["platform"],
		"web":      {stamp(&importD), stamp(&importD), afterB["web"].Digest},
	})

	if _, err := database.Pool.Exec(ctx,
		`update component_facts set made_at = null, changed_at = null, digest = null where project_key = 'CORE' and id = 'platform'`); err != nil {
		t.Fatalf("seed platform unrecorded: %v", err)
	}
	importE := importAt(strings.Repeat("6", 40), tree("The web, once more.\n"))
	afterE := componentFacts(t, database)
	check("after E", map[string]componentFact{
		"platform": {"null", "null", afterA["platform"].Digest},
		"web":      {stamp(&importD), stamp(&importE), afterE["web"].Digest},
	})
	if afterE["web"].Digest == afterB["web"].Digest {
		t.Fatalf("web's digest after E = %q, want a new one", afterE["web"].Digest)
	}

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
	importG := importAt(strings.Repeat("8", 40), typed)
	if !importG.After(importF) {
		t.Fatalf("import G at %s is not after import F at %s", importG, importF)
	}
	check("after G", map[string]componentFact{
		"platform": afterE["platform"],
		"web":      afterE["web"],
		"api":      {stamp(&importF), stamp(&importG), afterF["api"].Digest},
	})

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

	reordered := withAPI("{web: build, platform: build}")
	importAt(strings.Repeat("a", 40), reordered)
	check("after I", afterH)
	reordered["web.md"] = "---\ntitle: Web\nparent: platform\ndepends_on: {}\n---\nThe web, once more.\n"
	importAt(strings.Repeat("d", 40), reordered)
	check("after J", afterH)
}

func TestSyncDeadlineIsRecordedOnTheRow(t *testing.T) {
	t.Parallel()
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

	fake2 := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer2, database2 := newImporterFixture(t, fake2)
	deadlines2 := clocktest.New(start)
	importer2.Clock = deadlines2
	ctx, cancel := context.WithCancel(context.Background())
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

// Two processes' syncs of one unchanged head, asked at once, append one architecture.synced event
// and store one snapshot: only the read that holds the source's claim stores, and a sync whose read
// stored nothing answers with the other's answer, or finds the head the other stored.
func TestSyncAcrossProcessesEmitsOneEventForOneHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne}
	client := newGitHubClient(t, fake.handler())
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

const infraRepo = "acme/infra"

func infraFiles() map[string]string {
	return map[string]string{
		"infra.md":     "---\ntitle: Infrastructure\n---\nThe cluster.\n",
		"infra-db.md":  "---\ntitle: Database\nparent: infra\n---\nThe database.\n",
		"infra-dns.md": "---\ntitle: DNS\ndepends_on: {infra-db: build}\n---\nNames.\n",
	}
}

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
	if err := failures[loser]; !strings.Contains(err.Error(), want) ||
		store.ReadSQLState(err).Is(pgerrcode.UniqueViolation) || store.TextNamesSQLState(err.Error(), pgerrcode.UniqueViolation) {
		t.Fatalf("%s failed with %v, want %q and no primary-key error", repos[loser], err, want)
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

func TestTheLegacySourceResyncsThroughTheUnchangedHeadShortcut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11}
	client := newGitHubClient(t, fake.handler())
	database := storetest.Open(t)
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

type movingBranch struct {
	t    *testing.T
	hold releasableHold

	mu                   sync.Mutex
	head                 string
	commits              map[string]map[string]string
	ciChecks             map[string]string
	holdHead             bool
	heldHeadStatus       int
	holdBlobsOf          string
	branches             map[string]string
	defaultBranch        string
	repositoryReads      int
	holdRepository       bool
	heldRepositoryStatus int
	treeStatus           int
}

func newMovingBranch(t *testing.T, head string, commits map[string]map[string]string) *movingBranch {
	return &movingBranch{t: t, head: head, commits: commits}
}

func (b *movingBranch) moveHead(commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.head = commit
}

func (b *movingBranch) moveBranch(name, commit string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.branches == nil {
		b.branches = map[string]string{}
	}
	b.branches[name] = commit
}

func (b *movingBranch) setDefaultBranch(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.defaultBranch = name
}

func (b *movingBranch) repositoryReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.repositoryReads
}

func (b *movingBranch) holdNextHeadLookup() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdHead = true
}

func (b *movingBranch) holdNextHeadLookupAnswering(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.holdHead = true
	b.heldHeadStatus = status
}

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

func (b *movingBranch) failTrees(status int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.treeStatus = status
}

func (b *movingBranch) waitHeld(t *testing.T) {
	t.Helper()
	b.hold.waitHeld(t)
}

func (b *movingBranch) releaseHeld() { b.hold.releaseHeld(b.t) }

func (b *movingBranch) wait(r *http.Request) { b.hold.wait(b.t, r) }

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
			dispatchTree(b.t, w, subSHA, mapSHA, len(mapYAML), 0)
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
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	return a, b, database
}

func processOn(t *testing.T, database *store.Store, branch *movingBranch) *Importer {
	t.Helper()
	process := NewImporter(database, newGitHubClient(t, branch.handler()), events.NewBroker())
	t.Cleanup(process.Close)
	return process
}

type syncAnswer struct {
	source model.ArchitectureSource
	err    error
}

func syncInBackground(process *Importer) <-chan syncAnswer {
	return syncProjectInBackground(process, "CORE", archRepo)
}

func syncProjectInBackground(process *Importer, project, repo string) <-chan syncAnswer {
	answer := make(chan syncAnswer, 1)
	go func() {
		source, err := process.Sync(context.Background(), project, repo)
		answer <- syncAnswer{source: source, err: err}
	}()
	return answer
}

func countFlightsTaken(process *Importer) *atomic.Int32 {
	taken := &atomic.Int32{}
	process.afterFlightTaken = func() { taken.Add(1) }
	return taken
}

func joinInBackground(t *testing.T, process *Importer, taken *atomic.Int32, repo string) <-chan syncAnswer {
	t.Helper()
	answer := syncProjectInBackground(process, "CORE", repo)
	testwait.Until(t, "the later caller to hold the flight already running", func() (int32, bool) {
		held := taken.Load()
		return held, held >= 2
	})
	return answer
}

func waitForSync(t *testing.T, answered <-chan syncAnswer, who string) syncAnswer {
	t.Helper()
	return testwait.Receive(t, who+" to return", answered)
}

// requireSettledAtTheNewerHead checks the row, the components and the events at head, and the held
// sync's answer: the row at head with no error. A held person's sync whose read stored nothing, since
// another read took the source, answers with that read's answer, which covers its mark.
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

var infraComponents = []string{archRepo + " infra", archRepo + " infra-db", archRepo + " infra-dns"}

// lapseClaims ends every claim of a source, as a stopped process's claim ends 5 minutes after it
// was taken, so another process may claim the source while the read that held it is still held.
func lapseClaims(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update architecture_sources set read_claim_until = now() - interval '1 second' where read_claim is not null`); err != nil {
		t.Fatalf("let the held read's claim lapse: %v", err)
	}
}

func TestAProcessHeldAtAnOlderHeadNeverProjectsItOverTheNewer(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	held := syncInBackground(a)
	branch.waitHeld(t)
	lapseClaims(t, database)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
}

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
	lapseClaims(t, database)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}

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
	lapseClaims(t, database)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("the second process's sync: %v", err)
	}
	branch.releaseHeld()

	requireSettledAtTheNewerHead(t, database, <-held, commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}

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
