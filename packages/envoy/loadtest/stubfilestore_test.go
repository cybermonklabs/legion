package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestFileStoreSumsHashEachSizeOfOneFixedStream: the sum of each size is the SHA-256 of that many
// bytes of the one fixed stream, which every read of the stream gives again.
func TestFileStoreSumsHashEachSizeOfOneFixedStream(t *testing.T) {
	sizes := []int{3, 0, 1 << 20, 3, 70000}
	sums := fileStoreSums(sizes)
	stream := fileStoreStream(1 << 20)
	if len(sums) != 4 {
		t.Errorf("the sums of %v are %d, want one for each of its 4 sizes", sizes, len(sums))
	}
	for _, n := range sizes {
		if want := files.SHA256(stream[:n]); sums[n] != want {
			t.Errorf("the sum of %d bytes is %s, want %s", n, sums[n], want)
		}
	}
	if !bytes.Equal(fileStoreStream(1000), stream[:1000]) {
		t.Error("a second read of the stream gives other bytes")
	}
}

// fileStoreAccount writes the run's throwaway service-account file, of the universe ud, whose
// token_uri is tokenURL, and returns its path.
func fileStoreAccount(t *testing.T, ud, email, tokenURL string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"type": "service_account", "project_id": "loadtest", "private_key_id": "k1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "client_email": email,
		"client_id": "1", "token_uri": tokenURL, "universe_domain": ud})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "account.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestStubFileStoreAnswersDispatchsOwnStore: Dispatch's own Cloud Storage store (files.NewGCS),
// built as production builds it from Application Default Credentials, here the run's throwaway
// service-account file of a universe of the copy's own, signs its own token and calls no token
// endpoint, and the stand-in answers it after the stated time: the health probe's missing key, an
// upload and its second upload, which finds it held, a read of each upload whole (one of the fixed
// stream, one of its own bytes), a missing object, and the object of a byteless version the copy
// gave the stream's sum, once the sizes file names its size. Each is an answer; a call with no
// bearer, with one of another account, an upload past the bytes it holds, and a bucket it does not
// hold are each refused, counted and logged.
func TestStubFileStoreAnswersDispatchsOwnStore(t *testing.T) {
	const ud, email, bucket = "loadtest.svc.cluster.local", "dispatch-copy@loadtest.invalid", "loadtest-copy"
	var tokenCalls atomic.Int64
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tokenCalls.Add(1)
		http.Error(w, "no token endpoint stands in for the copy", http.StatusInternalServerError)
	}))
	t.Cleanup(tokens.Close)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", fileStoreAccount(t, ud, email, tokens.URL))
	t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", ud)
	sizes := filepath.Join(t.TempDir(), "sizes.json")
	opts, err := stubFileStoreArgs([]string{"-bucket", bucket, "-account", email, "-sizes", sizes, "-hold-bytes", "40",
		"-no-record", "the bucket's record holds no answer time of the day", "-latency", "20ms"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.answerTime != (standIn{AnswerTime: standInFallback, Latency: "20ms", Why: "the bucket's record holds no answer time of the day"}) {
		t.Errorf("the answer time is %+v, want the stated 20ms with -no-record's words", opts.answerTime)
	}
	var logged bytes.Buffer
	server := httptest.NewServer(newStubFileStore(opts, log.New(&logged, "", 0)))
	t.Cleanup(server.Close)
	ctx := context.Background()
	store, err := files.NewGCS(ctx, bucket, option.WithEndpoint(server.URL+"/storage/v1/"))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := store.Healthy(ctx); err != nil {
		t.Fatalf("the health probe of the stand-in failed: %v", err)
	}
	if took := time.Since(started); took < 20*time.Millisecond {
		t.Errorf("the probe was answered after %s, before the stated 20ms", took)
	}
	stream := fileStoreStream(70000)
	for _, body := range [][]byte{stream, []byte("a file of its own")} {
		sha := files.SHA256(body)
		for range 2 {
			if err := store.Put(ctx, sha, "image/png", body); err != nil {
				t.Fatalf("upload of %d bytes: %v", len(body), err)
			}
		}
		got, err := files.ReadAll(ctx, store, sha)
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("the read of the %d-byte upload gave %d bytes, %v", len(body), len(got), err)
		}
	}
	byteless := files.SHA256(fileStoreStream(12345))
	if _, err := files.ReadAll(ctx, store, byteless); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("an object of a size the sizes file does not name read as %v, want the store's not found", err)
	}
	if err := os.WriteFile(sizes, []byte("[12345]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := files.ReadAll(ctx, store, byteless)
	if err != nil || !bytes.Equal(got, fileStoreStream(12345)) {
		t.Fatalf("the byteless version's object read as %d bytes, %v; want the stream's 12345", len(got), err)
	}
	if tokenCalls.Load() != 0 {
		t.Errorf("the store called the token endpoint %d times, where a universe of its own signs its own token", tokenCalls.Load())
	}
	served := func() standInServed {
		t.Helper()
		response, err := http.Get(server.URL + standInServedRoute)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		var out map[string]standInServed
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out[stubFileStoreKey]
	}
	if got := served(); got != (standInServed{Alive: true, Answered: 11}) {
		t.Errorf("the stand-in served %+v, want 11 answers: the probe, four for each upload, the missing object and the byteless one", got)
	}

	another := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"someone@else.invalid"}`))
	for _, bearer := range []string{"", "Bearer x." + another + ".y"} {
		request, _ := http.NewRequest(http.MethodGet, server.URL+"/storage/v1/b/"+bucket+"/o/files%2Fsha256%2Fabc", nil)
		if bearer != "" {
			request.Header.Set("Authorization", bearer)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Errorf("a call with the bearer %q was answered %d, want 401", bearer, response.StatusCode)
		}
	}
	big := bytes.Repeat([]byte("y"), 41)
	if err := store.Put(ctx, files.SHA256(big), "image/png", big); err == nil {
		t.Error("an upload of no stream's bytes past -hold-bytes was taken")
	}
	other, err := files.NewGCS(ctx, "another-bucket", option.WithEndpoint(server.URL+"/storage/v1/"))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Healthy(ctx); err == nil {
		t.Error("a bucket the stand-in does not hold passed the health probe")
	}
	if got := served(); got.Refused != 4 {
		t.Errorf("the stand-in served %+v, want 4 refusals: two bearers, the upload past what it holds and the other bucket", got)
	}
	for _, want := range []string{"refused GET /storage/v1/b/loadtest-copy/o/files/sha256/abc (file_store): HTTP 401", "(file_store): HTTP 507", "/storage/v1/b/another-bucket/o/"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the stand-in's log holds no %q:\n%s", want, logged.String())
		}
	}
}

// TestFileStoreRewriteGivesEachBytelessVersionTheStreamsSum: on a copy's database, loadgen
// file-store-rewrite gives every version whose row holds no bytes the sum of its size's prefix of
// the fixed stream, leaves a version that holds its bytes (of a size a byteless one has too) and a
// document's version as they are, writes the sizes the stand-in serves, and a second run changes
// nothing.
func TestFileStoreRewriteGivesEachBytelessVersionTheStreamsSum(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('FSR', 'File store fixture', 2, 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank) values ('FSR-1', 'FSR', 1, 'files', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`)
	var fileID, docID string
	for _, a := range []struct {
		slug, kind string
		id         *string
	}{{"logo.png", "file", &fileID}, {"spec", "doc", &docID}} {
		if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('FSR-1', 'FSR', $1, $1, $2, '{"kind":"user","id":"alice"}'::jsonb) returning id::text`, a.slug, a.kind).Scan(a.id); err != nil {
			t.Fatal(err)
		}
	}
	held := files.SHA256([]byte("abc"))
	exec(`insert into artifact_versions (artifact_id, number, content, mime, size, sha256) values ($1::uuid, 1, 'abc'::bytea, 'image/png', 3, $2)`, fileID, held)
	exec(`insert into artifact_versions (artifact_id, number, mime, size, sha256) values ($1::uuid, 2, 'image/png', 5000, 'production-sum-1'),
		($1::uuid, 3, 'image/png', 5000, 'production-sum-2'), ($1::uuid, 4, 'image/png', 777, 'production-sum-3'), ($1::uuid, 5, 'image/png', 3, 'production-sum-4')`, fileID)
	exec(`insert into artifact_versions (artifact_id, number, markdown, mime, size) values ($1::uuid, 1, '# spec', 'text/markdown', 6)`, docID)
	pgFile := filepath.Join(t.TempDir(), "pg-url")
	if err := os.WriteFile(pgFile, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "sizes.json")
	sums := fileStoreSums([]int{5000, 777, 3})
	for run := range 2 {
		if err := runFileStoreRewrite([]string{"-pg-file", pgFile, "-sizes-out", out}); err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
		rows, err := database.Pool.Query(ctx, `select a.kind, v.number, coalesce(v.sha256, '') from artifact_versions v join artifacts a on a.id = v.artifact_id order by a.kind, v.number`)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var kind, sha string
			var number int
			if err := rows.Scan(&kind, &number, &sha); err != nil {
				t.Fatal(err)
			}
			got = append(got, kind+" "+string(rune('0'+number))+" "+sha)
		}
		rows.Close()
		want := []string{"doc 1 ", "file 1 " + held, "file 2 " + sums[5000], "file 3 " + sums[5000], "file 4 " + sums[777], "file 5 " + sums[3]}
		if !slices.Equal(got, want) {
			t.Errorf("run %d left the versions %q, want %q", run+1, got, want)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var written []int
		if err := json.Unmarshal(raw, &written); err != nil || !slices.Equal(written, []int{3, 777, 5000}) {
			t.Errorf("run %d wrote the sizes %s (%v), want [3, 777, 5000]", run+1, raw, err)
		}
	}
}
