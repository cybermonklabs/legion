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
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
)

const (
	KindRead       = "read"
	KindMetadata   = "metadata"
	KindUpload     = "upload"
	KindUnexpected = "unexpected"
)

const DefaultGeneration int64 = 1765000000000000

const maxPartBytes = 1 << 20

const defaultContentType = "application/octet-stream"

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

type Request struct {
	Method            string
	Kind              string
	Bucket            string
	Name              string
	Generation        string
	IfGenerationMatch string
	Status            int
}

type Version struct {
	Generation int64
	Raw        []byte
}

type Server struct {
	t      testing.TB
	server *httptest.Server

	mu           sync.Mutex
	next         int64
	objects      map[objectKey]*object
	versions     map[objectKey][]Version
	requests     []Request
	beforeUpload func(bucket, name string)
	limited      int
}

type objectKey struct{ bucket, name string }

type object struct {
	raw         []byte
	generation  int64
	contentType string
	created     time.Time
}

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

func (s *Server) Host() string { return s.server.Listener.Addr().String() }

func (s *Server) SetGeneration(next int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next = next
}

func (s *Server) BeforeUpload(hook func(bucket, name string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.beforeUpload = hook
}

// RateLimitUploads answers the next n uploads 429, as Cloud Storage answers writes to one object faster than it takes
// them, and stores none of them.
func (s *Server) RateLimitUploads(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limited = n
}

func (s *Server) Put(bucket, name string, raw []byte) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.storeLocked(objectKey{bucket, name}, raw, "application/json").generation
}

func (s *Server) Get(bucket, name string) (raw []byte, generation int64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objects[objectKey{bucket, name}]
	if o == nil {
		return nil, 0, false
	}
	return slices.Clone(o.raw), o.generation, true
}

// Delete removes the object, as a delete through Cloud Storage does; a later write makes it again at a new generation.
func (s *Server) Delete(bucket, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objects, objectKey{bucket, name})
}

func (s *Server) Versions(bucket, name string) []Version {
	s.mu.Lock()
	defer s.mu.Unlock()
	versions := slices.Clone(s.versions[objectKey{bucket, name}])
	for i := range versions {
		versions[i].Raw = slices.Clone(versions[i].Raw)
	}
	return versions
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) storeLocked(key objectKey, raw []byte, contentType string) *object {
	o := &object{raw: slices.Clone(raw), generation: s.next, contentType: contentType, created: time.Now().UTC()}
	s.next++
	s.objects[key] = o
	s.versions[key] = append(s.versions[key], Version{Generation: o.generation, Raw: slices.Clone(raw)})
	return o
}

var (
	readParameters   = []string{"alt", "generation", "prettyPrint", "projection"}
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
		alt := query.Get("alt")
		if !ok || (alt != "media" && alt != "json" && alt != "") || !onlyParameters(query, readParameters) {
			break
		}
		generation := int64(-1)
		if _, pinned := query["generation"]; pinned {
			n, err := strconv.ParseInt(query.Get("generation"), 10, 64)
			if err != nil || n <= 0 {
				break
			}
			generation = n
		}
		s.read(w, bucket, name, alt == "media", generation)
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
	s.unexpected(w, r, "", "", fmt.Sprintf("the fake serves a media read, a metadata read and a multipart upload, not %s %s", r.Method, r.URL.RequestURI()))
}

func (s *Server) read(w http.ResponseWriter, bucket, name string, media bool, generation int64) {
	s.mu.Lock()
	o := s.objects[objectKey{bucket, name}]
	if o != nil && generation > 0 && o.generation != generation {
		o = nil
	}
	status := http.StatusOK
	if o == nil {
		status = http.StatusNotFound
	}
	kind, pinned := KindMetadata, ""
	if media {
		kind = KindRead
	}
	if generation > 0 {
		pinned = strconv.FormatInt(generation, 10)
	}
	s.requests = append(s.requests, Request{Method: http.MethodGet, Kind: kind, Bucket: bucket, Name: name, Generation: pinned, Status: status})
	s.mu.Unlock()
	if o == nil {
		message := "No such object: " + bucket + "/" + name
		writeError(w, http.StatusNotFound, errorItem{Message: message, Domain: "global", Reason: "notFound"})
		return
	}
	if !media {
		writeJSON(w, http.StatusOK, o.resource(bucket, name))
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

type resource struct {
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
}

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
	if s.limited > 0 {
		s.limited--
		s.requests = append(s.requests, Request{Method: r.Method, Kind: KindUpload, Bucket: bucket, Name: name, IfGenerationMatch: condition, Status: http.StatusTooManyRequests})
		s.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, errorItem{
			Message: "The object exceeded the rate limit for object mutation operations (create, update, and delete).",
			Domain:  "usageLimits",
			Reason:  "rateLimitExceeded",
		})
		return
	}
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
	writeJSON(w, http.StatusOK, o.resource(bucket, name))
}

func (o *object) resource(bucket, name string) objectResource {
	created := o.created.Format(time.RFC3339Nano)
	return objectResource{
		Kind:           "storage#object",
		Bucket:         bucket,
		Name:           name,
		Generation:     strconv.FormatInt(o.generation, 10),
		Metageneration: "1",
		ContentType:    o.contentType,
		Size:           strconv.Itoa(len(o.raw)),
		CRC32C:         encodeCRC32C(o.raw),
		MD5Hash:        encodeMD5(o.raw),
		TimeCreated:    created,
		Updated:        created,
	}
}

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

func (s *Server) unexpected(w http.ResponseWriter, r *http.Request, bucket, name, why string) {
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Kind: KindUnexpected, Bucket: bucket, Name: name, IfGenerationMatch: r.URL.Query().Get("ifGenerationMatch"), Status: http.StatusBadRequest})
	s.mu.Unlock()
	s.t.Logf("rolegenerationtest: unexpected %s %s: %s", r.Method, r.URL.RequestURI(), why)
	writeError(w, http.StatusBadRequest, errorItem{Message: why, Domain: "global", Reason: "invalid"})
}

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

func onlyParameters(query url.Values, allowed []string) bool {
	for key := range query {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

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
	TimeCreated    string `json:"timeCreated"`
	Updated        string `json:"updated"`
}

type errorItem struct {
	Message      string `json:"message"`
	Domain       string `json:"domain"`
	Reason       string `json:"reason"`
	LocationType string `json:"locationType,omitempty"`
	Location     string `json:"location,omitempty"`
}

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

func encodeCRC32C(raw []byte) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, crc32.Checksum(raw, crc32cTable)))
}

func encodeMD5(raw []byte) string {
	sum := md5.Sum(raw)
	return base64.StdEncoding.EncodeToString(sum[:])
}
