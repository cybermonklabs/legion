// Package gcsdouble is a stand-in for Cloud Storage that serves exactly the calls
// cloud.google.com/go/storage makes for the gateway's immutable answers, so the store's tests run
// the real client against it:
//
//   - an object insert of one request (uploadType=multipart), the client's upload of every body
//     up to its chunk size (16 MiB by default), with custom metadata and ifGenerationMatch: 0
//     creates only an object that does not exist yet and answers 412 where one does, a generation
//     writes only over that generation, and none writes in any case, as Cloud Storage does; a
//     CRC32C or an MD5 the client states is checked against the bytes, 400 where it differs;
//   - a media read through the XML API (GET or HEAD /{bucket}/{object}), the client's default
//     read, whose X-Goog-Meta-* headers carry the custom metadata (storage.Reader.Metadata), with
//     a Range and a generation as the client sends them on a reopen. Go's HTTP client gives every
//     header in its canonical form, so Reader.Metadata names a key written "body-sha256" as
//     "Body-Sha256", from Cloud Storage as from the double;
//   - a metadata read through the JSON API (GET /storage/v1/b/{bucket}/o/{object}), which
//     storage.ObjectHandle.Attrs makes, and whose metadata keys are as written.
//
// It refuses every other call, and every parameter of these it does not implement, with 400 and
// the reason notImplemented, naming what it refused. A 5xx would read as Cloud Storage's own
// failure, which the client retries without end for an idempotent call.
//
// A test points a client at it with option.WithEndpoint(URL()+"/storage/v1/") and
// option.WithoutAuthentication(); it sets nothing global.
package gcsdouble

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// maxBody bounds an insert's bytes the double holds in memory: four times the client's default
// chunk, past which the client uploads in a resumable session the double refuses anyway.
const maxBody = 64 << 20

var crc32c = crc32.MakeTable(crc32.Castagnoli)

type objectKey struct{ bucket, name string }

type object struct {
	bucket, name string
	body         []byte
	contentType  string
	metadata     map[string]string
	generation   int64
	created      time.Time
}

func (o *object) crc() uint32      { return crc32.Checksum(o.body, crc32c) }
func (o *object) md5Sum() [16]byte { return md5.Sum(o.body) }

// Server is a running double.
type Server struct {
	t    testing.TB
	url  string
	http *http.Server
	done chan struct{}

	mu         sync.Mutex
	objects    map[objectKey]*object
	generation int64
	failWrites bool
}

// Start serves a double on a loopback port for t, closed when t ends.
func Start(t testing.TB) *Server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("gcsdouble: %v", err)
	}
	s := &Server{
		t:          t,
		url:        "http://" + listener.Addr().String(),
		done:       make(chan struct{}),
		objects:    map[objectKey]*object{},
		generation: time.Now().UnixMicro(),
	}
	s.http = &http.Server{Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: time.Minute}
	go func() {
		defer close(s.done)
		_ = s.http.Serve(listener)
	}()
	t.Cleanup(func() {
		_ = s.http.Close()
		<-s.done
	})
	return s
}

// URL is the double's base address, http://<host>:<port>.
func (s *Server) URL() string { return s.url }

// Object is bucket/name's bytes, and whether it exists.
func (s *Server) Object(bucket, name string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[objectKey{bucket, name}]
	if !ok {
		return nil, false
	}
	return bytes.Clone(o.body), true
}

// Metadata is bucket/name's custom metadata, nil where it does not exist.
func (s *Server) Metadata(bucket, name string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[objectKey{bucket, name}]
	if !ok {
		return nil
	}
	return maps.Clone(o.metadata)
}

// Corrupt replaces bucket/name's bytes with b behind its writer's back, as a rewrite that kept the
// custom metadata would: the size, checksums and generation Cloud Storage keeps follow the new
// bytes, so the client reads them without complaint, and only a digest the metadata holds can tell.
func (s *Server) Corrupt(bucket, name string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[objectKey{bucket, name}]
	if !ok {
		s.t.Errorf("gcsdouble: Corrupt of %s/%s, which does not exist", bucket, name)
		return
	}
	o.body = bytes.Clone(b)
	s.generation++
	o.generation = s.generation
}

// FailWrites makes every insert answer 403, as a bucket answers a writer it no longer admits, while
// on is true. A 403 is no failure the client retries, so the writer sees it at once.
func (s *Server) FailWrites(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWrites = on
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, "/upload/storage/v1/b/"):
		bucket, rest, _ := strings.Cut(strings.TrimPrefix(path, "/upload/storage/v1/b/"), "/")
		if rest != "o" || r.Method != http.MethodPost || r.URL.Query().Get("uploadType") != "multipart" {
			notImplemented(w, r)
			return
		}
		s.insert(w, r, unescape(bucket))
	case strings.HasPrefix(path, "/storage/v1/b/"):
		parts := strings.Split(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
		if len(parts) != 3 || parts[1] != "o" || r.Method != http.MethodGet {
			notImplemented(w, r)
			return
		}
		name, err := url.PathUnescape(parts[2])
		if err != nil || name == "" {
			notImplemented(w, r)
			return
		}
		s.attrs(w, r, unescape(parts[0]), name)
	default:
		bucket, escaped, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		name, err := url.PathUnescape(escaped)
		if !ok || err != nil || name == "" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			notImplemented(w, r)
			return
		}
		s.media(w, r, unescape(bucket), name)
	}
}

func unescape(segment string) string {
	if u, err := url.PathUnescape(segment); err == nil {
		return u
	}
	return segment
}

// unimplemented names the first parameter of query, outside allowed, that sets a value: the client
// sends some parameters it leaves unset as empty, which ask for nothing.
func unimplemented(query url.Values, allowed ...string) string {
	for name, values := range query {
		if slices.Contains(allowed, name) {
			continue
		}
		for _, v := range values {
			if v != "" {
				return name
			}
		}
	}
	return ""
}

// resource is the part of the JSON object resource an insert carries that the double keeps or
// checks.
type resource struct {
	Name        string            `json:"name"`
	ContentType string            `json:"contentType"`
	Metadata    map[string]string `json:"metadata"`
	CRC32C      string            `json:"crc32c"`
	MD5Hash     string            `json:"md5Hash"`
}

func (s *Server) insert(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	if p := unimplemented(query, "uploadType", "name", "ifGenerationMatch", "projection", "alt", "prettyPrint"); p != "" {
		refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement the insert parameter "+p)
		return
	}
	if alt := query.Get("alt"); alt != "" && alt != "json" {
		refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement alt="+alt)
		return
	}
	match, hasMatch, ok := generationMatch(w, query)
	if !ok {
		return
	}
	s.mu.Lock()
	fail := s.failWrites
	s.mu.Unlock()
	if fail {
		refuse(w, http.StatusForbidden, "forbidden", "gcsdouble refuses every write while FailWrites is on")
		return
	}

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
		refuse(w, http.StatusBadRequest, "invalid", "a multipart upload's Content-Type must be multipart/related with a boundary")
		return
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	first, err := parts.NextRawPart()
	if err != nil {
		refuse(w, http.StatusBadRequest, "invalid", "a multipart upload holds no object resource: "+err.Error())
		return
	}
	var res resource
	if err := json.NewDecoder(io.LimitReader(first, 1<<20)).Decode(&res); err != nil {
		refuse(w, http.StatusBadRequest, "invalid", "a multipart upload's object resource is not JSON: "+err.Error())
		return
	}
	media, err := parts.NextRawPart()
	if err != nil {
		refuse(w, http.StatusBadRequest, "invalid", "a multipart upload holds no media: "+err.Error())
		return
	}
	body, err := io.ReadAll(io.LimitReader(media, maxBody+1))
	if err != nil || len(body) > maxBody {
		refuse(w, http.StatusBadRequest, "invalid", fmt.Sprintf("a multipart upload's media is unreadable or over %d bytes", maxBody))
		return
	}
	if _, err := parts.NextRawPart(); !errors.Is(err, io.EOF) {
		refuse(w, http.StatusBadRequest, "invalid", "a multipart upload holds more than an object resource and its media")
		return
	}

	name := query.Get("name")
	if name == "" {
		name = res.Name
	}
	if name == "" || (res.Name != "" && res.Name != name) {
		refuse(w, http.StatusBadRequest, "invalid", "an insert names no object, or two")
		return
	}
	if res.CRC32C != "" && res.CRC32C != encodeCRC(crc32.Checksum(body, crc32c)) {
		refuse(w, http.StatusBadRequest, "invalid", "Provided CRC32C \""+res.CRC32C+"\" doesn't match calculated CRC32C")
		return
	}
	if sum := md5.Sum(body); res.MD5Hash != "" && res.MD5Hash != base64.StdEncoding.EncodeToString(sum[:]) {
		refuse(w, http.StatusBadRequest, "invalid", "Provided MD5 hash \""+res.MD5Hash+"\" doesn't match calculated MD5 hash")
		return
	}
	contentType := res.ContentType
	if contentType == "" {
		contentType = media.Header.Get("Content-Type")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	s.mu.Lock()
	key := objectKey{bucket, name}
	live, exists := s.objects[key]
	if hasMatch && ((match == 0 && exists) || (match != 0 && (!exists || live.generation != match))) {
		s.mu.Unlock()
		refuseConditionNotMet(w)
		return
	}
	s.generation++
	o := &object{bucket: bucket, name: name, body: body, contentType: contentType, metadata: maps.Clone(res.Metadata), generation: s.generation, created: time.Now().UTC()}
	s.objects[key] = o
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, objectResource(o))
}

// generationMatch reads an insert's ifGenerationMatch, answering 400 for one that is no generation.
func generationMatch(w http.ResponseWriter, query url.Values) (match int64, has, ok bool) {
	v := query.Get("ifGenerationMatch")
	if v == "" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		refuse(w, http.StatusBadRequest, "invalid", "ifGenerationMatch "+v+" is no generation")
		return 0, false, false
	}
	return n, true, true
}

func (s *Server) attrs(w http.ResponseWriter, r *http.Request, bucket, name string) {
	query := r.URL.Query()
	if p := unimplemented(query, "alt", "projection", "prettyPrint"); p != "" {
		refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement the metadata read parameter "+p)
		return
	}
	if alt := query.Get("alt"); alt != "" && alt != "json" {
		refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement alt="+alt+" on the JSON API; the client's default media read is the XML API's")
		return
	}
	s.mu.Lock()
	o, ok := s.objects[objectKey{bucket, name}]
	var res map[string]any
	if ok {
		res = objectResource(o)
	}
	s.mu.Unlock()
	if !ok {
		refuse(w, http.StatusNotFound, "notFound", "No such object: "+bucket+"/"+name)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) media(w http.ResponseWriter, r *http.Request, bucket, name string) {
	query := r.URL.Query()
	if p := unimplemented(query, "generation"); p != "" {
		refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement the media read parameter "+p)
		return
	}
	for header := range r.Header {
		if strings.HasPrefix(strings.ToLower(header), "x-goog-encryption") {
			refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement "+header)
			return
		}
	}
	s.mu.Lock()
	o, ok := s.objects[objectKey{bucket, name}]
	var snapshot object
	if ok {
		snapshot = *o
	}
	s.mu.Unlock()
	if g := query.Get("generation"); ok && g != "" && g != strconv.FormatInt(snapshot.generation, 10) {
		ok = false
	}
	if !ok {
		w.Header().Set("Content-Type", "application/xml; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<?xml version='1.0' encoding='UTF-8'?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>")
		return
	}
	sum := snapshot.md5Sum()
	h := w.Header()
	h.Set("Content-Type", snapshot.contentType)
	h.Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	h.Set("X-Goog-Generation", strconv.FormatInt(snapshot.generation, 10))
	h.Set("X-Goog-Metageneration", "1")
	h.Set("X-Goog-Stored-Content-Encoding", "identity")
	h.Set("X-Goog-Stored-Content-Length", strconv.Itoa(len(snapshot.body)))
	h.Add("X-Goog-Hash", "crc32c="+encodeCRC(snapshot.crc()))
	h.Add("X-Goog-Hash", "md5="+base64.StdEncoding.EncodeToString(sum[:]))
	for k, v := range snapshot.metadata {
		h.Set("X-Goog-Meta-"+k, v)
	}
	http.ServeContent(w, r, "", snapshot.created, bytes.NewReader(snapshot.body))
}

// objectResource is Cloud Storage's JSON object resource, its numbers as strings as Cloud Storage
// writes them, and metadata left out where there is none.
func objectResource(o *object) map[string]any {
	sum := o.md5Sum()
	created := o.created.Format("2006-01-02T15:04:05.000Z")
	res := map[string]any{
		"kind":           "storage#object",
		"id":             o.bucket + "/" + o.name + "/" + strconv.FormatInt(o.generation, 10),
		"name":           o.name,
		"bucket":         o.bucket,
		"generation":     strconv.FormatInt(o.generation, 10),
		"metageneration": "1",
		"contentType":    o.contentType,
		"storageClass":   "STANDARD",
		"size":           strconv.Itoa(len(o.body)),
		"md5Hash":        base64.StdEncoding.EncodeToString(sum[:]),
		"crc32c":         encodeCRC(o.crc()),
		"etag":           base64.StdEncoding.EncodeToString(binary.AppendUvarint([]byte{0x08}, uint64(o.generation))),
		"timeCreated":    created,
		"updated":        created,
	}
	if len(o.metadata) > 0 {
		res["metadata"] = o.metadata
	}
	return res
}

// encodeCRC is a CRC32C as Cloud Storage writes it: four bytes, big-endian, in base64.
func encodeCRC(sum uint32) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, sum))
}

func notImplemented(w http.ResponseWriter, r *http.Request) {
	refuse(w, http.StatusBadRequest, "notImplemented", "gcsdouble does not implement "+r.Method+" "+r.URL.EscapedPath())
}

func refuseConditionNotMet(w http.ResponseWriter) {
	const text = "At least one of the pre-conditions you specified did not hold."
	writeJSON(w, http.StatusPreconditionFailed, map[string]any{"error": map[string]any{
		"code":    http.StatusPreconditionFailed,
		"message": text,
		"errors":  []map[string]string{{"message": text, "domain": "global", "reason": "conditionNotMet", "locationType": "header", "location": "If-Match"}},
	}})
}

// refuse answers Cloud Storage's JSON error shape.
func refuse(w http.ResponseWriter, status int, reason, text string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{
		"code":    status,
		"message": text,
		"errors":  []map[string]string{{"message": text, "domain": "global", "reason": reason}},
	}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
