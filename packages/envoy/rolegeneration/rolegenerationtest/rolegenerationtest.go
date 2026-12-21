// Package rolegenerationtest is a small fake of the two Cloud Storage JSON API calls that package
// rolegeneration makes: a media read of one object, and a multipart upload of one object under
// ifGenerationMatch. It holds no generation logic: it keeps each object's bytes and Cloud Storage
// generation number, applies ifGenerationMatch as Cloud Storage does, and logs every request, so
// a test of rolegeneration, or of a command built on it, sees each call the code made and what
// Cloud Storage would have answered.
//
// What it answers, in the fields and headers the Go client reads:
//
//   - GET /storage/v1/b/{bucket}/o/{object}?alt=media, the object path-escaped: 200 with the bytes
//     and Content-Type, Content-Length, X-Goog-Generation, X-Goog-Metageneration (always 1) and
//     X-Goog-Hash (crc32c and md5); 404 with Cloud Storage's JSON error where no object exists.
//   - POST /upload/storage/v1/b/{bucket}/o?uploadType=multipart: the object resource, then the
//     object's bytes. ifGenerationMatch=0 creates only, ifGenerationMatch=N writes only while the
//     object's generation is N, and none replaces whatever is there. A condition that does not
//     hold answers 412 with Cloud Storage's JSON error and changes nothing. A write that lands
//     takes the next generation (SetGeneration) and answers 200 with the object resource, whose
//     crc32c the client checks against the bytes it sent.
//   - Anything else answers 400 and is logged as "unexpected": another route, a parameter the
//     client did not send for these two calls (a resumable upload, ifGenerationNotMatch,
//     ifMetagenerationMatch, ifMetagenerationNotMatch, a read of one generation), or a body it
//     cannot read. So a test sees a call it did not expect.
//
// The check of a write's condition and its store happen under one lock, so concurrent writers see
// one order, as Cloud Storage's are.
package rolegenerationtest

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

// The kinds of request the server logs.
const (
	KindRead       = "read"
	KindUpload     = "upload"
	KindUnexpected = "unexpected"
)

// DefaultGeneration is the generation the first write takes unless SetGeneration names another: a
// value shaped like Cloud Storage's, which counts microseconds.
const DefaultGeneration int64 = 1765000000000000

// maxPartBytes bounds each part of an upload; a generation body is a few hundred bytes at most.
const maxPartBytes = 1 << 20

// defaultContentType is the content type Cloud Storage gives an object whose upload names none.
const defaultContentType = "application/octet-stream"

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

// Request is one request the server answered: its method, its kind (KindRead, KindUpload or
// KindUnexpected), the object it named, its ifGenerationMatch as the query held it ("" where it
// held none), and the status the server answered.
type Request struct {
	Method            string
	Kind              string
	Bucket            string
	Name              string
	IfGenerationMatch string
	Status            int
}

// Version is one write of an object that landed, an upload or a Put: the generation it took and
// the bytes it stored.
type Version struct {
	Generation int64
	Raw        []byte
}

// Server is the fake. NewServer starts one.
type Server struct {
	t      testing.TB
	server *httptest.Server

	mu           sync.Mutex
	next         int64
	objects      map[objectKey]*object
	versions     map[objectKey][]Version
	requests     []Request
	beforeUpload func(bucket, name string)
}

type objectKey struct{ bucket, name string }

// object is one live object: its bytes, its generation and its content type. An object never
// changes; a later write replaces it whole.
type object struct {
	raw         []byte
	generation  int64
	contentType string
}

// NewServer starts a fake on a loopback address and closes it when the test ends.
func NewServer(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		t:        t,
		next:     DefaultGeneration,
		objects:  map[objectKey]*object{},
		versions: map[objectKey][]Version{},
	}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

// Client is a Cloud Storage client of the server, reading through the JSON API with no
// credentials, closed when t ends.
func (s *Server) Client(t testing.TB) *storage.Client {
	t.Helper()
	client, err := storage.NewClient(context.Background(),
		option.WithEndpoint(s.server.URL+"/storage/v1/"),
		option.WithoutAuthentication(),
		storage.WithJSONReads())
	if err != nil {
		t.Fatalf("a Cloud Storage client of the fake: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// Host is the server's host:port, what STORAGE_EMULATOR_HOST names to point a client at it.
func (s *Server) Host() string { return s.server.Listener.Addr().String() }

// SetGeneration makes next the generation the next write takes; each write after it takes one
// more.
func (s *Server) SetGeneration(next int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = next
}

// BeforeUpload makes the server call hook for each upload it read whole, before it checks the
// upload's condition and outside its lock, so a test can land a conflicting Put between a
// writer's read and its update. A nil hook removes it.
func (s *Server) BeforeUpload(hook func(bucket, name string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeUpload = hook
}

// Put makes bucket/name hold raw, with content type application/json, as an upload with no
// condition would, and answers the generation it took. It is no request, so Requests does not
// list it; Versions does.
func (s *Server) Put(bucket, name string, raw []byte) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.storeLocked(objectKey{bucket, name}, raw, "application/json").generation
}

// Get answers bucket/name's bytes and generation, ok false where no object exists.
func (s *Server) Get(bucket, name string) (raw []byte, generation int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objects[objectKey{bucket, name}]
	if o == nil {
		return nil, 0, false
	}
	return slices.Clone(o.raw), o.generation, true
}

// Versions answers every write of bucket/name that landed, in the order they landed.
func (s *Server) Versions(bucket, name string) []Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	versions := slices.Clone(s.versions[objectKey{bucket, name}])
	for i := range versions {
		versions[i].Raw = slices.Clone(versions[i].Raw)
	}
	return versions
}

// Requests answers every request the server answered so far, in the order it decided them.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// storeLocked makes raw the live object of key under the next generation and records the
// version. The caller holds s.mu.
func (s *Server) storeLocked(key objectKey, raw []byte, contentType string) *object {
	o := &object{raw: slices.Clone(raw), generation: s.next, contentType: contentType}
	s.next++
	s.objects[key] = o
	s.versions[key] = append(s.versions[key], Version{Generation: o.generation, Raw: slices.Clone(raw)})
	return o
}

// readParameters and uploadParameters are the query parameters the Go client sends for a media
// read and a multipart upload of these calls; any other makes the request unexpected.
var (
	readParameters   = []string{"alt", "prettyPrint", "projection"}
	uploadParameters = []string{"alt", "ifGenerationMatch", "name", "prettyPrint", "projection", "uploadType"}
)

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	query := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/storage/v1/b/"):
		parts := strings.Split(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
		if len(parts) != 3 || parts[1] != "o" {
			break
		}
		bucket, name, ok := unescapeObject(parts[0], parts[2])
		if !ok || query.Get("alt") != "media" || !onlyParameters(query, readParameters) {
			break
		}
		s.read(w, bucket, name)
		return
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/upload/storage/v1/b/"):
		parts := strings.Split(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/")
		if len(parts) != 2 || parts[1] != "o" {
			break
		}
		bucket, err := url.PathUnescape(parts[0])
		if err != nil || bucket == "" || query.Get("uploadType") != "multipart" || !onlyParameters(query, uploadParameters) {
			break
		}
		s.upload(w, r, bucket, query)
		return
	}
	s.unexpected(w, r, "", "", fmt.Sprintf("the fake serves a media read and a multipart upload, not %s %s", r.Method, r.URL.RequestURI()))
}

// read answers bucket/name's bytes, or 404.
func (s *Server) read(w http.ResponseWriter, bucket, name string) {
	s.mu.Lock()
	o := s.objects[objectKey{bucket, name}]
	status := http.StatusOK
	if o == nil {
		status = http.StatusNotFound
	}
	s.requests = append(s.requests, Request{Method: http.MethodGet, Kind: KindRead, Bucket: bucket, Name: name, Status: status})
	s.mu.Unlock()
	if o == nil {
		message := "No such object: " + bucket + "/" + name
		writeError(w, http.StatusNotFound, errorItem{Message: message, Domain: "global", Reason: "notFound"})
		return
	}
	h := w.Header()
	h.Set("Content-Type", o.contentType)
	h.Set("Content-Length", strconv.Itoa(len(o.raw)))
	h.Set("X-Goog-Generation", strconv.FormatInt(o.generation, 10))
	h.Set("X-Goog-Metageneration", "1")
	h.Set("X-Goog-Hash", "crc32c="+encodeCRC32C(o.raw)+",md5="+encodeMD5(o.raw))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(o.raw)
}

// resource is the part of an upload's JSON object resource the server reads.
type resource struct {
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
}

// upload reads a multipart upload whole, calls the BeforeUpload hook, then under the lock checks
// its ifGenerationMatch against the live object and stores it, or answers 412.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, bucket string, query url.Values) {
	condition := query.Get("ifGenerationMatch")
	var match int64 = -1
	if _, set := query["ifGenerationMatch"]; set {
		n, err := strconv.ParseInt(condition, 10, 64)
		if err != nil || n < 0 {
			s.unexpected(w, r, bucket, query.Get("name"), fmt.Sprintf("ifGenerationMatch %q is no generation", condition))
			return
		}
		match = n
	}
	res, raw, mediaType, err := readMultipart(r)
	if err != nil {
		s.unexpected(w, r, bucket, query.Get("name"), err.Error())
		return
	}
	name := query.Get("name")
	if name == "" {
		name = res.Name
	}
	if name == "" || (res.Name != "" && res.Name != name) {
		s.unexpected(w, r, bucket, name, fmt.Sprintf("the upload names the object %q in its query and %q in its resource", query.Get("name"), res.Name))
		return
	}
	contentType := res.ContentType
	if contentType == "" {
		contentType = mediaType
	}
	if contentType == "" {
		contentType = defaultContentType
	}

	s.mu.Lock()
	hook := s.beforeUpload
	s.mu.Unlock()
	if hook != nil {
		hook(bucket, name)
	}

	key := objectKey{bucket, name}
	s.mu.Lock()
	live := s.objects[key]
	holds := match < 0 || (match == 0 && live == nil) || (match > 0 && live != nil && live.generation == match)
	if !holds {
		s.requests = append(s.requests, Request{Method: r.Method, Kind: KindUpload, Bucket: bucket, Name: name, IfGenerationMatch: condition, Status: http.StatusPreconditionFailed})
		s.mu.Unlock()
		writeError(w, http.StatusPreconditionFailed, errorItem{
			Message:      "At least one of the pre-conditions you specified did not hold.",
			Domain:       "global",
			Reason:       "conditionNotMet",
			LocationType: "header",
			Location:     "If-Match",
		})
		return
	}
	o := s.storeLocked(key, raw, contentType)
	s.requests = append(s.requests, Request{Method: r.Method, Kind: KindUpload, Bucket: bucket, Name: name, IfGenerationMatch: condition, Status: http.StatusOK})
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, objectResource{
		Kind:           "storage#object",
		Bucket:         bucket,
		Name:           name,
		Generation:     strconv.FormatInt(o.generation, 10),
		Metageneration: "1",
		ContentType:    o.contentType,
		Size:           strconv.Itoa(len(o.raw)),
		CRC32C:         encodeCRC32C(o.raw),
		MD5Hash:        encodeMD5(o.raw),
	})
}

// readMultipart reads a multipart/related upload body whole: the JSON object resource, then the
// object's bytes and their part's content type, and nothing after them.
func readMultipart(r *http.Request) (resource, []byte, string, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
		return resource{}, nil, "", fmt.Errorf("an upload's Content-Type is multipart/related with a boundary, not %q", r.Header.Get("Content-Type"))
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	metadata, err := parts.NextRawPart()
	if err != nil {
		return resource{}, nil, "", fmt.Errorf("the upload has no object resource: %v", err)
	}
	var res resource
	if err := json.NewDecoder(io.LimitReader(metadata, maxPartBytes)).Decode(&res); err != nil {
		return resource{}, nil, "", fmt.Errorf("the upload's object resource is not JSON: %v", err)
	}
	media, err := parts.NextRawPart()
	if err != nil {
		return resource{}, nil, "", fmt.Errorf("the upload has no object bytes: %v", err)
	}
	raw, err := io.ReadAll(io.LimitReader(media, maxPartBytes+1))
	if err != nil {
		return resource{}, nil, "", fmt.Errorf("read the upload's object bytes: %v", err)
	}
	if len(raw) > maxPartBytes {
		return resource{}, nil, "", fmt.Errorf("the upload's object bytes are over %d bytes", maxPartBytes)
	}
	if _, err := parts.NextRawPart(); !errors.Is(err, io.EOF) {
		return resource{}, nil, "", errors.New("the upload holds more than the object resource and the object bytes")
	}
	return res, raw, media.Header.Get("Content-Type"), nil
}

// unexpected logs and answers 400 for a request the fake does not serve.
func (s *Server) unexpected(w http.ResponseWriter, r *http.Request, bucket, name, why string) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Kind: KindUnexpected, Bucket: bucket, Name: name, IfGenerationMatch: r.URL.Query().Get("ifGenerationMatch"), Status: http.StatusBadRequest})
	s.mu.Unlock()
	s.t.Logf("rolegenerationtest: unexpected %s %s: %s", r.Method, r.URL.RequestURI(), why)
	writeError(w, http.StatusBadRequest, errorItem{Message: why, Domain: "global", Reason: "invalid"})
}

// unescapeObject reads a JSON API path's bucket and object segments, each path-escaped.
func unescapeObject(escapedBucket, escapedName string) (bucket, name string, ok bool) {
	bucket, err := url.PathUnescape(escapedBucket)
	if err != nil || bucket == "" {
		return "", "", false
	}
	name, err = url.PathUnescape(escapedName)
	if err != nil || name == "" {
		return "", "", false
	}
	return bucket, name, true
}

// onlyParameters reports whether query names no parameter but those in allowed.
func onlyParameters(query url.Values, allowed []string) bool {
	for key := range query {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

// objectResource is the part of Cloud Storage's JSON object resource the Go client reads after an
// upload, its numbers as decimal strings as Cloud Storage writes them.
type objectResource struct {
	Kind           string `json:"kind"`
	Bucket         string `json:"bucket"`
	Name           string `json:"name"`
	Generation     string `json:"generation"`
	Metageneration string `json:"metageneration"`
	ContentType    string `json:"contentType"`
	Size           string `json:"size"`
	CRC32C         string `json:"crc32c"`
	MD5Hash        string `json:"md5Hash"`
}

// errorItem is the one item of Cloud Storage's JSON error.
type errorItem struct {
	Message      string `json:"message"`
	Domain       string `json:"domain"`
	Reason       string `json:"reason"`
	LocationType string `json:"locationType,omitempty"`
	Location     string `json:"location,omitempty"`
}

// writeError answers status with Cloud Storage's JSON error holding item, whose message is the
// error's message too.
func writeError(w http.ResponseWriter, status int, item errorItem) {
	type body struct {
		Code    int         `json:"code"`
		Message string      `json:"message"`
		Errors  []errorItem `json:"errors"`
	}
	writeJSON(w, status, struct {
		Error body `json:"error"`
	}{body{Code: status, Message: item.Message, Errors: []errorItem{item}}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// encodeCRC32C is raw's CRC32C as Cloud Storage writes it: Castagnoli, four bytes big-endian, in
// base64.
func encodeCRC32C(raw []byte) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, crc32.Checksum(raw, crc32cTable)))
}

// encodeMD5 is raw's MD5 in base64, as Cloud Storage writes it.
func encodeMD5(raw []byte) string {
	sum := md5.Sum(raw)
	return base64.StdEncoding.EncodeToString(sum[:])
}
