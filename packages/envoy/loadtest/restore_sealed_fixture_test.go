package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	sealedTestBucket  = "example-dump-bucket"
	sealedTestPrefix  = "sealed/2026-12-19T03:00:00Z/"
	sealedTestSecret  = "projects/example-project/secrets/example-dump-key/versions/3"
	sealedTestArchive = "dispatch.pgdump"
	sealedTestRow     = "a-planted-title"
	sealedTestToken   = "example-token-"
)

type fakeSealedObject struct {
	data       []byte
	key        []byte
	generation int64
	served     int
}

type fakeGoogle struct {
	url string

	mu             sync.Mutex
	key            []byte
	objects        map[string]*fakeSealedObject
	reads          map[string]int
	tokens         int
	uses           int
	firstTokenUses int
	failures       int
	exchanged      string
	cut            func(name string, from, last int) int
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{key: newSealedTestKey(t), objects: map[string]*fakeSealedObject{}, reads: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g
}

func newSealedTestKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, sealedKeyBytes)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func (g *fakeGoogle) services() sealedServices {
	return sealedServices{storage: g.url, secrets: g.url, metadata: g.url, rangeBytes: 64 << 10, pause: time.Millisecond}
}

func (g *fakeGoogle) seal(t *testing.T, dir string) *sealedOptions {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		g.objects[sealedTestPrefix+filepath.ToSlash(name)] = &fakeSealedObject{data: raw, key: g.key, generation: 1000 + int64(len(g.objects))}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	manifest := g.objects[sealedTestPrefix+restoreManifestFile]
	return &sealedOptions{Bucket: sealedTestBucket, KeySecret: sealedTestSecret, ManifestSHA256: sha256Hex(manifest.data), services: g.services()}
}

func (g *fakeGoogle) exchange(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.exchanged = name
	for _, object := range g.objects {
		object.served = 0
	}
}

func (g *fakeGoogle) counted(name string) (reads, tokens int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[name], g.tokens
}

func (g *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failures > 0 {
		g.failures--
		refuseSealedTest(w, r, http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/token" {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			refuseSealedTest(w, r, http.StatusForbidden)
			return
		}
		g.tokens++
		g.uses = 0
		answerSealedTest(w, map[string]any{"access_token": sealedTestToken + strconv.Itoa(g.tokens), "expires_in": 3599, "token_type": "Bearer"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+sealedTestToken+strconv.Itoa(g.tokens) || (g.tokens == 1 && g.firstTokenUses > 0 && g.uses >= g.firstTokenUses) {
		refuseSealedTest(w, r, http.StatusUnauthorized)
		return
	}
	g.uses++
	const objects = "/storage/v1/b/" + sealedTestBucket + "/o"
	name, named := strings.CutPrefix(r.URL.Path, objects+"/")
	switch {
	case r.URL.Path == "/v1/"+sealedTestSecret+":access":
		answerSealedTest(w, map[string]any{"name": sealedTestSecret, "payload": map[string]any{"data": g.key}})
	case r.URL.Path == objects:
		g.list(w, r.URL.Query())
	case named && strings.Count(r.URL.EscapedPath(), "/") == 6 && g.objects[name] != nil:
		g.reads[name]++
		g.read(w, r, name, g.objects[name])
	default:
		refuseSealedTest(w, r, http.StatusNotFound)
	}
}

func answerSealedTest(w http.ResponseWriter, answer map[string]any) {
	_ = json.NewEncoder(w).Encode(answer)
}

func refuseSealedTest(w http.ResponseWriter, r *http.Request, status int) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "refused %v of %s", r.Header, sealedTestRow)
}

func (g *fakeGoogle) list(w http.ResponseWriter, query url.Values) {
	var names []string
	for _, name := range sortedKeys(g.objects) {
		if strings.HasPrefix(name, query.Get("prefix")) {
			names = append(names, name)
		}
	}
	from, _ := strconv.Atoi(query.Get("pageToken"))
	to := min(from+2, len(names))
	items := []map[string]any{}
	for _, name := range names[from:to] {
		object := g.objects[name]
		item := map[string]any{"name": name, "size": strconv.Itoa(len(object.data)), "generation": strconv.FormatInt(object.generation, 10)}
		if object.key != nil {
			item["customerEncryption"] = map[string]any{"encryptionAlgorithm": "AES256", "keySha256": base64OfSum(object.key)}
		}
		items = append(items, item)
	}
	page := map[string]any{"items": items}
	if to < len(names) {
		page["nextPageToken"] = strconv.Itoa(to)
	}
	answerSealedTest(w, page)
}

func base64OfSum(raw []byte) string {
	sum := sha256.Sum256(raw)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func opensSealedTest(header http.Header, key []byte) bool {
	given := header.Get("X-Goog-Encryption-Key")
	if key == nil {
		return given == ""
	}
	return header.Get("X-Goog-Encryption-Algorithm") == "AES256" && given == base64.StdEncoding.EncodeToString(key) &&
		header.Get("X-Goog-Encryption-Key-Sha256") == base64OfSum(key)
}

func (g *fakeGoogle) read(w http.ResponseWriter, r *http.Request, name string, object *fakeSealedObject) {
	var from, last int
	_, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &from, &last)
	switch {
	case !opensSealedTest(r.Header, object.key):
		refuseSealedTest(w, r, http.StatusBadRequest)
		return
	case r.URL.Query().Get("alt") != "media" || r.URL.Query().Get("ifGenerationMatch") != strconv.FormatInt(object.generation, 10):
		refuseSealedTest(w, r, http.StatusPreconditionFailed)
		return
	case err != nil || from > last || last >= len(object.data):
		refuseSealedTest(w, r, http.StatusRequestedRangeNotSatisfiable)
		return
	}
	body := object.data[from : last+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, last, len(object.data)))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusPartialContent)
	if g.cut != nil {
		if sent := g.cut(name, from, last); sent < len(body) {
			_, _ = w.Write(body[:sent])
			w.(http.Flusher).Flush()
			object.served += sent
			panic(http.ErrAbortHandler)
		}
	}
	_, _ = w.Write(body)
	object.served += len(body)
	if name == g.exchanged && object.served >= len(object.data) {
		object.generation++
	}
}

func pipeSealedTestDump(t *testing.T, dsn string, args ...string) []byte {
	t.Helper()
	source, err := newRestoreTarget(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "pg_dump", append([]string{"--format=custom"}, args...)...)
	cmd.Env = append(os.Environ(), source.env...)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("pg_dump: %v", err)
	}
	return raw
}

func replaceSealedTestPart(t *testing.T, dir, name string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := readRestoreTestManifest(t, dir)
	for _, part := range manifest["parts"].([]any) {
		if part := part.(map[string]any); part["name"] == name {
			part["sha256"], part["bytes"] = sha256Hex(raw), len(raw)
		}
	}
	writeRestoreTestManifest(t, dir, manifest)
}

func sealedTestTables() []string {
	statements := []string{
		`create table sealed_authors (id bigint generated by default as identity primary key, name text not null unique)`,
		`insert into sealed_authors (name) values ('` + sealedTestRow + `'), ('another author')`,
		`create table sealed_notes (id bigserial primary key, author bigint not null references sealed_authors, body text not null)`,
		`insert into sealed_notes (author, body) select 1 + g % 2, (select string_agg(md5(g || ':' || n), '') from generate_series(1, 32) n) from generate_series(1, 4000) g`,
		`create index sealed_notes_of_an_author on sealed_notes (author, id desc)`,
		`create function sealed_stamp() returns trigger language plpgsql as 'begin return new; end'`,
		`create trigger sealed_note_stamped before insert on sealed_notes for each row execute function sealed_stamp()`,
		`create table sealed_nothing (id integer primary key)`,
	}
	for n := range 6 {
		statements = append(statements, fmt.Sprintf(`create table sealed_small_%d as select g as id from generate_series(1, %d) g`, n, n+1))
	}
	return statements
}

func makeSealedTestSource(t *testing.T) string {
	t.Helper()
	admin, _ := restoreTestServer(t)
	dsn := testdb.DatabaseOn(t, admin, "", "restore_test")
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range append(sealedTestTables(), `create table projects (key text primary key, created_at timestamptz not null)`) {
		if _, err := conn.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := conn.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	return dsn
}

func writeSealedTestDump(t *testing.T) string {
	t.Helper()
	return writeSealedTestDumpOf(t, pipeSealedTestDump(t, makeSealedTestSource(t), "--compress=zstd:1"))
}

func writeSealedTestDumpOf(t *testing.T, archive []byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, raw := range map[string][]byte{
		sealedTestArchive: archive,
		"loose.sql":       []byte("create table public.loose (id integer, title text);\n"),
		"loose.copy":      []byte("1\t" + sealedTestRow + "\n2\t\\N\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRestoreTestPartsManifest(t, dir, restoreRecentSnapshot(), "0", []dumpLoadStep{
		{Part: sealedTestArchive, Section: "pre-data"}, {Part: "loose.sql"}, {Part: sealedTestArchive, Section: "data"},
		{Part: "loose.copy", Table: "loose", Columns: []string{"id", "title"}}, {Part: sealedTestArchive, Section: "post-data"},
	})
	return dir
}
