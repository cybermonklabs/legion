// Package gcstest serves one Cloud Storage bucket on loopback through the JSON API, for the tests
// of code that reaches Cloud Storage through google.golang.org/api/storage/v1: Dispatch's file
// store (files.NewGCS) and the broker's audit archive (auditexport.NewGCS). Neither owns it, and
// nothing a deployment builds imports it. A test hands its client ClientOptions; a process the
// test starts reaches the same bucket at URL.
package gcstest

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/api/option"
)

// GCS is one bucket behind the Cloud Storage JSON API on loopback, enough of it for its clients:
// an object's metadata and media read, either of them pinned to one generation, and a one-request
// multipart upload, with the error bodies GCS sends. An object keeps the custom metadata, CRC32C
// and MD5 its upload carried, and its metadata read answers them. As GCS does, it answers a
// missing object and a missing bucket alike, 404 notFound, told apart only by the message. It is
// stricter than GCS where its clients' guarantees rest on what they send: an upload is refused
// unless it is a single multipart request, carries ifGenerationMatch=0 (neither client ever
// overwrites) and holds the body's CRC32C and MD5 in its metadata, each matching the body, so a
// client that stopped sending any of them fails here rather than in production.
//
// A test steers the next upload with one-shot controls (RaceNextUpload, FailNextUpload,
// LoseNextUploadResponse, HoldNextUpload); controls set together act on that same upload.
// FailNext answers the next request of any kind with a status instead, and Authorizations reads
// the credential each request carried. The
// bucket's lock guards its state alone: no request holds it while it waits at a Hold or writes to
// the network, so reads, inspection and other uploads go on beside a held upload.
type GCS struct {
	url    string
	bucket string
	// stopped is closed when the test ends, before the server closes: a held upload stops
	// waiting, rather than keep the server's Close waiting for it.
	stopped chan struct{}

	mu      sync.Mutex
	objects map[string]memoryObject
	// generation is the last generation the bucket gave an object.
	generation int64
	requests   []string
	// authorization is each request's Authorization header, in requests' order.
	authorization []string
	// failNext, when set, is the status the next request answers once, unhandled (FailNext).
	failNext int
	// granted is the set of permissions the caller holds on the bucket; nil holds every one.
	granted map[string]bool
	next    nextUpload
}

// memoryObject is an object as the bucket holds it. Its body and metadata are never changed once
// it is stored, so a request writes them out after the bucket's lock is released.
type memoryObject struct {
	mime       string
	body       []byte
	metadata   map[string]string
	generation int64
	// crc32c and md5 are the checksums the bucket records, base64 as GCS writes them.
	crc32c string
	md5    string
}

// nextUpload is what the test set for the next upload the bucket takes. That upload takes all of
// it at once.
type nextUpload struct {
	// racer is stored under the upload's name just before the bucket handles the upload: another
	// writer that stored the key between a client's read and its write.
	racer *memoryObject
	hold  *Hold
	fail  bool
	lose  bool
}

// ServeGCS starts a GCS holding the empty bucket, stopped when t ends. files.NewGCS(ctx, bucket,
// fake.ClientOptions()...) and auditexport.NewGCS(ctx, bucket, fake.ClientOptions()...) reach it.
func ServeGCS(t testing.TB, bucket string) *GCS {
	t.Helper()
	fake := &GCS{bucket: bucket, objects: map[string]memoryObject{}, stopped: make(chan struct{})}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	// Registered after server.Close, so it runs before it.
	t.Cleanup(func() { close(fake.stopped) })
	fake.url = server.URL
	return fake
}

// URL is the bucket's server, http://127.0.0.1:<port>. Its JSON API endpoint is URL() +
// "/storage/v1/", which ClientOptions names and a process the test starts is handed.
func (f *GCS) URL() string {
	return f.url
}

// Endpoint is the bucket's JSON API endpoint, without credential options: what a test hands a
// client that finds its own credential.
func (f *GCS) Endpoint() string {
	return f.url + "/storage/v1/"
}

// ClientOptions point the JSON API client at this bucket's server, with no credential.
func (f *GCS) ClientOptions() []option.ClientOption {
	return []option.ClientOption{option.WithEndpoint(f.Endpoint()), option.WithoutAuthentication()}
}

// FailNext makes the next request, of any kind, answer status once with a backendError body,
// without handling it.
func (f *GCS) FailNext(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = status
}

// Grant limits the caller's permissions on the bucket to permissions
// ("storage.objects.get", "storage.objects.create"): a call needing any other answers 403, as GCS
// answers a principal its IAM policy does not grant. No call makes no permission held.
func (f *GCS) Grant(permissions ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.granted = map[string]bool{}
	for _, permission := range permissions {
		f.granted[permission] = true
	}
}

// StoredObject is an object as the bucket holds it, with the checksums it records, base64 as GCS
// writes them.
type StoredObject struct {
	ContentType string
	Body        []byte
	Metadata    map[string]string
	Generation  int64
	CRC32C      string
	MD5         string
}

// Seed is an object a test stores as it stands (SeedObject): one another writer left, a
// conflicting one, or a corrupted one.
type Seed struct {
	ContentType string
	Body        []byte
	Metadata    map[string]string
	// CRC32C and MD5, base64 as GCS writes them, are the checksums the bucket records for the
	// object; each left empty is the body's own. One that is not the body's seeds an object whose
	// bytes do not match what the bucket says of them.
	CRC32C string
	MD5    string
}

// Object is what the bucket holds under key.
func (f *GCS) Object(key string) (mime string, body []byte, held bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	object, held := f.objects[key]
	return object.mime, append([]byte(nil), object.body...), held
}

// Inspect is the whole of what the bucket holds under key: its bytes, custom metadata, generation
// and recorded checksums.
func (f *GCS) Inspect(key string) (StoredObject, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	object, held := f.objects[key]
	if !held {
		return StoredObject{}, false
	}
	return StoredObject{
		ContentType: object.mime,
		Body:        append([]byte(nil), object.body...),
		Metadata:    maps.Clone(object.metadata),
		Generation:  object.generation,
		CRC32C:      object.crc32c,
		MD5:         object.md5,
	}, true
}

// SetObject stores body under key as it stands, with no custom metadata (SeedObject): a fixture
// object, an object another writer left, or a corrupted or replaced one.
func (f *GCS) SetObject(key, mime string, body []byte) {
	f.SeedObject(key, Seed{ContentType: mime, Body: body})
}

// SeedObject stores seed under key as it stands, with the bucket's next generation, whatever the
// key held.
func (f *GCS) SeedObject(key string, seed Seed) {
	object := seeded(seed)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store(key, object)
}

// RaceNextUpload stores body under the next upload's name just before the bucket handles that
// upload: a concurrent writer that won the key after the client found it absent.
func (f *GCS) RaceNextUpload(mime string, body []byte) {
	racer := seeded(Seed{ContentType: mime, Body: body})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next.racer = &racer
}

// FailNextUpload makes the bucket answer the next upload 503 backendError, as GCS answers an
// internal error, before it creates anything: the client is told the upload failed, and it did.
func (f *GCS) FailNextUpload() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next.fail = true
}

// LoseNextUploadResponse makes the bucket create the next upload's object and then close the
// connection without answering: the object exists, and its client hears nothing of it, as when
// GCS's answer is lost on its way.
func (f *GCS) LoseNextUploadResponse() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next.lose = true
}

// HoldNextUpload makes the next upload wait at the returned Hold once the bucket has read and
// checked it, before it creates the object.
func (f *GCS) HoldNextUpload() *Hold {
	hold := &Hold{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next.hold = hold
	return hold
}

// Hold is the barrier one upload waits at (HoldNextUpload). Entered is closed when the upload
// arrives at it, and Release lets the upload go on to the bucket's create. An upload whose request
// ends while it waits, because its client gave up or the test ended, creates nothing and answers
// 503; Abandoned says so.
type Hold struct {
	entered chan struct{}
	release chan struct{}
	done    chan struct{}
	once    sync.Once
	// abandoned is written before done is closed.
	abandoned bool
}

// Entered is closed once the upload waits at the hold.
func (h *Hold) Entered() <-chan struct{} {
	return h.entered
}

// Release lets the held upload go on; one that has not arrived yet passes straight through. A
// second Release does nothing.
func (h *Hold) Release() {
	h.once.Do(func() { close(h.release) })
}

// Done is closed once the held upload stopped waiting, released or abandoned.
func (h *Hold) Done() <-chan struct{} {
	return h.done
}

// Abandoned waits for Done and reports whether the upload's request ended before its release,
// so that it created nothing.
func (h *Hold) Abandoned() bool {
	<-h.done
	return h.abandoned
}

// Requests is every request the bucket has received, as "<method> <decoded path>", in the order
// they arrived: a held upload is listed before it is answered.
func (f *GCS) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

// Authorizations is the Authorization header of each request, in Requests' order.
func (f *GCS) Authorizations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.authorization...)
}

func (f *GCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.authorization = append(f.authorization, r.Header.Get("Authorization"))
	failed := f.failNext
	f.failNext = 0
	f.mu.Unlock()
	query := r.URL.Query()
	if failed != 0 {
		writeGCSError(w, query.Get("alt") == "media", failed, "backendError", http.StatusText(failed))
		return
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/v1/b/"):
		f.read(w, r.URL.Path, query)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/upload/storage/v1/b/"):
		f.upload(w, r, query)
	default:
		writeGCSError(w, false, http.StatusMethodNotAllowed, "invalid", r.Method+" "+r.URL.Path)
	}
}

// read answers an object's metadata or, with alt=media, its bytes. A generation parameter names
// the one generation it reads: the object under any other is absent.
func (f *GCS) read(w http.ResponseWriter, path string, query url.Values) {
	media := query.Get("alt") == "media"
	bucket, key, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/o/")
	if bucket != f.bucket {
		writeGCSError(w, media, http.StatusNotFound, "notFound", "The specified bucket does not exist.")
		return
	}
	f.mu.Lock()
	allowed := f.allowed("storage.objects.get")
	object, held := f.objects[key]
	f.mu.Unlock()
	if !allowed {
		writeGCSError(w, media, http.StatusForbidden, "forbidden", "caller does not have storage.objects.get access to the Google Cloud Storage object. Permission 'storage.objects.get' denied on resource (or it may not exist).")
		return
	}
	if generation := query.Get("generation"); generation != "" && generation != strconv.FormatInt(object.generation, 10) {
		held = false
	}
	if !held {
		writeGCSError(w, media, http.StatusNotFound, "notFound", "No such object: "+bucket+"/"+key)
		return
	}
	if media {
		w.Header().Set("Content-Type", object.mime)
		w.Header().Set("Content-Length", strconv.Itoa(len(object.body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(object.body)
		return
	}
	writeGCSObject(w, bucket, key, object)
}

// upload creates the object a one-request multipart upload carries, unless its name holds one.
func (f *GCS) upload(w http.ResponseWriter, r *http.Request, query url.Values) {
	bucket, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/upload/storage/v1/b/"), "/o")
	if bucket != f.bucket {
		writeGCSError(w, false, http.StatusNotFound, "notFound", "The specified bucket does not exist.")
		return
	}
	f.mu.Lock()
	allowed := f.allowed("storage.objects.create")
	f.mu.Unlock()
	if !allowed {
		writeGCSError(w, false, http.StatusForbidden, "forbidden", "caller does not have storage.objects.create access to the Google Cloud Storage object. Permission 'storage.objects.create' denied on resource (or it may not exist).")
		return
	}
	if query.Get("uploadType") != "multipart" {
		writeGCSError(w, false, http.StatusBadRequest, "invalid", "this bucket takes only one-request multipart uploads, whose metadata hashes GCS checks; got uploadType="+query.Get("uploadType"))
		return
	}
	if query.Get("ifGenerationMatch") != "0" {
		writeGCSError(w, false, http.StatusBadRequest, "invalid", "an upload must carry ifGenerationMatch=0, so it never overwrites an object")
		return
	}
	metadata, body, err := readMultipartUpload(r)
	if err != nil {
		writeGCSError(w, false, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	if err := checkUploadHashes(metadata, body); err != nil {
		writeGCSError(w, false, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	f.mu.Lock()
	next := f.next
	f.next = nextUpload{}
	f.mu.Unlock()
	if next.hold != nil && !f.wait(next.hold, r) {
		writeGCSError(w, false, http.StatusServiceUnavailable, "backendError", "the upload's request ended while the bucket held it, and nothing was stored")
		return
	}
	if next.fail {
		writeGCSError(w, false, http.StatusServiceUnavailable, "backendError", "We encountered an internal error. Please try again.")
		return
	}
	f.mu.Lock()
	if next.racer != nil {
		f.store(metadata.Name, *next.racer)
	}
	if _, held := f.objects[metadata.Name]; held {
		f.mu.Unlock()
		writeGCSError(w, false, http.StatusPreconditionFailed, "conditionNotMet", "At least one of the pre-conditions you specified did not hold.")
		return
	}
	object := f.store(metadata.Name, memoryObject{
		mime:     metadata.ContentType,
		body:     body,
		metadata: metadata.Metadata,
		crc32c:   metadata.Crc32c,
		md5:      metadata.Md5Hash,
	})
	f.mu.Unlock()
	if next.lose {
		// net/http closes the connection of a handler that panics with ErrAbortHandler before it
		// wrote anything, and logs nothing.
		panic(http.ErrAbortHandler)
	}
	writeGCSObject(w, bucket, metadata.Name, object)
}

// wait holds the upload r at hold until the test releases it, and reports whether the upload goes
// on: not when its request ended first, or the test did.
func (f *GCS) wait(hold *Hold, r *http.Request) bool {
	close(hold.entered)
	defer close(hold.done)
	select {
	case <-hold.release:
	case <-r.Context().Done():
	case <-f.stopped:
	}
	select {
	case <-f.stopped:
		hold.abandoned = true
	default:
		hold.abandoned = r.Context().Err() != nil
	}
	return !hold.abandoned
}

// store gives object the bucket's next generation and stores it under key. f.mu is held.
func (f *GCS) store(key string, object memoryObject) memoryObject {
	f.generation++
	object.generation = f.generation
	f.objects[key] = object
	return object
}

// allowed reports whether the caller holds permission. f.mu is held.
func (f *GCS) allowed(permission string) bool {
	return f.granted == nil || f.granted[permission]
}

// seeded is seed as the bucket holds it, a copy of its bytes and metadata, with the body's own
// checksums where it names none.
func seeded(seed Seed) memoryObject {
	object := memoryObject{
		mime:     seed.ContentType,
		body:     append([]byte(nil), seed.Body...),
		metadata: maps.Clone(seed.Metadata),
		crc32c:   seed.CRC32C,
		md5:      seed.MD5,
	}
	if object.crc32c == "" {
		object.crc32c = bodyCRC32C(object.body)
	}
	if object.md5 == "" {
		object.md5 = bodyMD5(object.body)
	}
	return object
}

// uploadMetadata is the part of an object resource an upload's first part carries that the
// bucket reads.
type uploadMetadata struct {
	Name        string            `json:"name"`
	ContentType string            `json:"contentType"`
	Crc32c      string            `json:"crc32c"`
	Md5Hash     string            `json:"md5Hash"`
	Metadata    map[string]string `json:"metadata"`
}

// readMultipartUpload reads a multipart/related upload, the object resource as JSON and then the
// media, to the request body's end: only then does the server watch the connection, so that a
// client giving up on a held upload ends its request's context.
func readMultipartUpload(r *http.Request) (uploadMetadata, []byte, error) {
	var metadata uploadMetadata
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" {
		return metadata, nil, fmt.Errorf("an upload's content type must be multipart/related, got %q", r.Header.Get("Content-Type"))
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	first, err := reader.NextPart()
	if err != nil {
		return metadata, nil, fmt.Errorf("read the metadata part: %w", err)
	}
	if err := json.NewDecoder(first).Decode(&metadata); err != nil {
		return metadata, nil, fmt.Errorf("decode the metadata part: %w", err)
	}
	second, err := reader.NextPart()
	if err != nil {
		return metadata, nil, fmt.Errorf("read the media part: %w", err)
	}
	body, err := io.ReadAll(second)
	if err != nil {
		return metadata, nil, fmt.Errorf("read the media part: %w", err)
	}
	switch _, err := reader.NextPart(); {
	case err == nil:
		return metadata, nil, fmt.Errorf("an upload holds two parts, the metadata and the media; this one holds more")
	case !errors.Is(err, io.EOF):
		return metadata, nil, fmt.Errorf("read the upload's end: %w", err)
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return metadata, nil, fmt.Errorf("read the upload's end: %w", err)
	}
	if metadata.Name == "" {
		return metadata, nil, fmt.Errorf("the metadata names no object")
	}
	return metadata, body, nil
}

// checkUploadHashes refuses an upload whose metadata does not carry the body's CRC32C and MD5, as
// GCS refuses one whose hashes do not match.
func checkUploadHashes(metadata uploadMetadata, body []byte) error {
	if want := bodyCRC32C(body); metadata.Crc32c != want {
		return fmt.Errorf("Provided CRC32C %q doesn't match calculated CRC32C %q.", metadata.Crc32c, want)
	}
	if want := bodyMD5(body); metadata.Md5Hash != want {
		return fmt.Errorf("Provided MD5 hash %q doesn't match calculated MD5 hash %q.", metadata.Md5Hash, want)
	}
	return nil
}

// bodyCRC32C is body's CRC32C (Castagnoli), four big-endian bytes in base64, as GCS writes it.
func bodyCRC32C(body []byte) string {
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	return base64.StdEncoding.EncodeToString(crc)
}

// bodyMD5 is body's MD5 in base64, as GCS writes it.
func bodyMD5(body []byte) string {
	sum := md5.Sum(body)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// gcsObject is the part of an object resource the bucket answers, in GCS's field names and JSON
// types: its 64-bit numbers are strings.
type gcsObject struct {
	Kind           string            `json:"kind"`
	Name           string            `json:"name"`
	Bucket         string            `json:"bucket"`
	Generation     string            `json:"generation"`
	Metageneration string            `json:"metageneration"`
	ContentType    string            `json:"contentType"`
	Size           string            `json:"size"`
	MD5Hash        string            `json:"md5Hash"`
	CRC32C         string            `json:"crc32c"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

func writeGCSObject(w http.ResponseWriter, bucket, key string, object memoryObject) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	_ = json.NewEncoder(w).Encode(gcsObject{
		Kind:           "storage#object",
		Name:           key,
		Bucket:         bucket,
		Generation:     strconv.FormatInt(object.generation, 10),
		Metageneration: "1",
		ContentType:    object.mime,
		Size:           strconv.Itoa(len(object.body)),
		MD5Hash:        object.md5,
		CRC32C:         object.crc32c,
		Metadata:       object.metadata,
	})
}

// writeGCSError answers as GCS does: a JSON error resource, or, for a media download, the message
// alone as plain text.
func writeGCSError(w http.ResponseWriter, media bool, status int, reason, message string) {
	if media {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, message)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code":    status,
		"message": message,
		"errors":  []map[string]string{{"message": message, "domain": "global", "reason": reason}},
	}})
}
