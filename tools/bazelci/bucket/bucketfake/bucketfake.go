// Package bucketfake is a stand-in of Cloud Storage's JSON API for one bucket, the bucket every
// test of the upload writes to: bucket.GCS reaches it through STORAGE_EMULATOR_HOST, as
// packages/daemon/internal/repocache/fakegcs is reached in the daemon's tests, so a test runs the
// real client against it. It answers in the fields and JSON types of Cloud Storage's own answers
// (packages/daemon/internal/repocache/fakegcs/testdata holds captures of them), and it serves what
// the upload and the daily comparison call and nothing else. It refuses with 400, rather than
// ignore, the parameters of those calls that would change the answer and that it does not
// implement: a list's delimiter, offsets, glob, versions, soft-deleted objects and folders, an
// upload's conditions other than ifGenerationMatch and any uploadType but multipart, and an
// object's resource asked for with an alt other than json. It serves:
//
//   - a multipart upload (POST /upload/storage/v1/b/<bucket>/o?uploadType=multipart) with
//     ifGenerationMatch, 0 for an object that must not exist: 412 where the condition does not
//     hold, checked when the upload is installed, after a Hold;
//   - an object's resource (GET /storage/v1/b/<bucket>/o/<object>), a list by prefix
//     (GET /storage/v1/b/<bucket>/o) and a customTime update (PATCH, refused with 400 where it
//     moves the customTime back, as Cloud Storage refuses it);
//   - an object's bytes by the XML path the Go client reads (GET /<bucket>/<object>).
//
// Its switches are for the tests of R5 and R20: HoldNext stops one upload after its bytes arrived
// and before its condition is read, until the test releases it, and StopAnswering holds every
// request without an answer for a span, then drops it. Writes is the bucket's write log, Requests
// its own record of every request in bucket.RequestRecord's form, and Lifecycle applies lifecycle
// rules as of a time.
package bucketfake

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/gibtime"
)

// Object is one object the stand-in holds.
type Object struct {
	Name           string
	Data           []byte
	Generation     int64
	Metageneration int64
	// CustomTime is zero for none.
	CustomTime time.Time
	Metadata   map[string]string
	Created    time.Time
	Updated    time.Time
}

// Write is one change of the bucket's objects, in the order they happened: an upload that was
// installed (Op "create" where no object was, "overwrite" where one was) or a customTime update
// ("update"). Kind is the object's legion-kind.
type Write struct {
	Op          string
	Name        string
	Kind        bucket.Kind
	Generation  int64
	Conditional bool
	Time        time.Time
}

// Server is the stand-in, an http.Handler.
type Server struct {
	bucket string
	now    func() time.Time

	mu         sync.Mutex
	objects    map[string]*Object
	generation int64
	writes     []Write
	requests   []bucket.RequestRecord
	holds      []*Hold
	downUntil  time.Time
}

// New is a stand-in of the bucket named name, with no object.
func New(name string) *Server {
	return &Server{bucket: name, now: time.Now, objects: map[string]*Object{}, generation: 1764000000000000}
}

// Hold stops the next upload whose object name matches, once its bytes arrived and before its
// generation condition is read and it becomes visible, until Release.
type Hold struct {
	match   func(name string) bool
	taken   bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

// HoldNext sets a Hold on the next upload whose object name match answers true for.
func (s *Server) HoldNext(match func(name string) bool) *Hold {
	h := &Hold{match: match, reached: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	s.holds = append(s.holds, h)
	s.mu.Unlock()
	return h
}

// Reached is closed once an upload stopped at the hold.
func (h *Hold) Reached() <-chan struct{} { return h.reached }

// Release lets the upload stopped at the hold go on; a second Release does nothing.
func (h *Hold) Release() { h.once.Do(func() { close(h.release) }) }

// StopAnswering makes the stand-in answer no request for the span d from now: each request that
// arrives in it waits, unanswered, until its client gives up or the span ends, and its connection
// is then dropped with no answer.
func (s *Server) StopAnswering(d time.Duration) {
	s.mu.Lock()
	s.downUntil = s.now().Add(d)
	s.mu.Unlock()
}

// Put makes the stand-in hold an object, as a completed upload with no condition would, for a
// test's setup; it is no Write.
func (s *Server) Put(name string, data []byte, metadata map[string]string, customTime time.Time) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.install(name, data, metadata, customTime)
	return o.Generation
}

// Delete removes an object, as the drills' delete does; it is no Write.
func (s *Server) Delete(name string) {
	s.mu.Lock()
	delete(s.objects, name)
	s.mu.Unlock()
}

// Object answers a copy of the object of that name.
func (s *Server) Object(name string) (Object, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[name]
	if !ok {
		return Object{}, false
	}
	c := *o
	c.Data = append([]byte(nil), o.Data...)
	return c, true
}

// Names answers the name of every object, sorted.
func (s *Server) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.objects))
}

// Writes answers the write log so far.
func (s *Server) Writes() []Write {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Write(nil), s.writes...)
}

// Requests answers the stand-in's record of every request it received, in the order it finished
// them.
func (s *Server) Requests() []bucket.RequestRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bucket.RequestRecord(nil), s.requests...)
}

// Lifecycle applies the rules as of now: it deletes each object under a rule's prefix whose
// customTime is at least the rule's days before now, and answers their names. An object with no
// customTime matches no rule.
func (s *Server) Lifecycle(rules []gibtime.Rule, now time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted []string
	for name, o := range s.objects {
		for _, r := range rules {
			if strings.HasPrefix(name, r.Prefix) && !o.CustomTime.IsZero() && !now.Before(o.CustomTime.AddDate(0, 0, r.DaysSinceCustomTime)) {
				delete(s.objects, name)
				deleted = append(deleted, name)
				break
			}
		}
	}
	sort.Strings(deleted)
	return deleted
}

// install makes data the live object name under a new generation. The caller holds s.mu.
func (s *Server) install(name string, data []byte, metadata map[string]string, customTime time.Time) *Object {
	s.generation++
	now := s.now().UTC()
	o := &Object{Name: name, Data: data, Generation: s.generation, Metageneration: 1, CustomTime: customTime, Metadata: metadata, Created: now, Updated: now}
	s.objects[name] = o
	return o
}

// recorder is the ResponseWriter of one request: it counts the answer's body and keeps its start.
type recorder struct {
	http.ResponseWriter
	status int
	n      int64
	head   []byte
}

func (w *recorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	if room := 64<<10 - len(w.head); room > 0 {
		w.head = append(w.head, p[:min(n, room)]...)
	}
	return n, err
}

// countingBody counts what the handler reads of the request's body.
type countingBody struct {
	io.ReadCloser
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += int64(n)
	return n, err
}

// ServeHTTP serves one request and records it. A request that arrives while the stand-in answers
// none waits, and its connection is dropped.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	record := bucket.RequestRecord{Time: s.now().UTC(), Method: r.Method, Path: r.URL.EscapedPath()}
	body := &countingBody{ReadCloser: r.Body}
	r.Body = body
	rec := &recorder{ResponseWriter: w}
	defer func() {
		// The rest of a body the handler did not read is still a byte the client sent.
		_, _ = io.Copy(io.Discard, body)
		record.Status = rec.status
		record.RequestBytes = body.n
		record.ResponseBytes = rec.n
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			record.FillObject(rec.head)
		}
		s.mu.Lock()
		s.requests = append(s.requests, record)
		s.mu.Unlock()
	}()
	if s.unanswered(r) {
		record.Error = "the stand-in did not answer"
		panic(http.ErrAbortHandler)
	}
	s.route(r)(rec, r)
}

// unanswered waits while the stand-in answers no request, and says whether it waited.
func (s *Server) unanswered(r *http.Request) bool {
	s.mu.Lock()
	until := s.downUntil
	s.mu.Unlock()
	wait := until.Sub(s.now())
	if wait <= 0 {
		return false
	}
	// The server notices a client that gave up only once the request's body is read: read it, and
	// leave it unanswered.
	_, _ = io.Copy(io.Discard, r.Body)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
	case <-timer.C:
	}
	return true
}

func (s *Server) route(r *http.Request) http.HandlerFunc {
	path := r.URL.EscapedPath()
	jsonPrefix := "/storage/v1/b/" + url.PathEscape(s.bucket) + "/o"
	uploadPath := "/upload/storage/v1/b/" + url.PathEscape(s.bucket) + "/o"
	switch {
	case path == uploadPath:
		if r.Method != http.MethodPost {
			return refuse(http.StatusMethodNotAllowed, "bucketfake serves POST uploads alone")
		}
		return s.upload
	case path == jsonPrefix:
		if r.Method != http.MethodGet {
			return refuse(http.StatusMethodNotAllowed, "bucketfake serves a list with GET alone")
		}
		return s.list
	case strings.HasPrefix(path, jsonPrefix+"/"):
		name, err := url.PathUnescape(strings.TrimPrefix(path, jsonPrefix+"/"))
		if err != nil || name == "" {
			return refuse(http.StatusBadRequest, "no object name")
		}
		switch r.Method {
		case http.MethodGet:
			return func(w http.ResponseWriter, r *http.Request) { s.attrs(w, r, name) }
		case http.MethodPatch:
			return func(w http.ResponseWriter, r *http.Request) { s.patch(w, r, name) }
		}
		return refuse(http.StatusMethodNotAllowed, "bucketfake serves GET and PATCH of an object alone")
	case strings.HasPrefix(r.URL.Path, "/"+s.bucket+"/") && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		return func(w http.ResponseWriter, r *http.Request) {
			s.read(w, r, strings.TrimPrefix(r.URL.Path, "/"+s.bucket+"/"))
		}
	}
	return refuse(http.StatusNotFound, "bucketfake serves no "+r.Method+" "+path)
}

// apiError is Cloud Storage's JSON error answer.
type apiError struct {
	Error apiErrorBody `json:"error"`
}

type apiErrorBody struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Errors  []apiErrorItem `json:"errors"`
}

type apiErrorItem struct {
	Message      string `json:"message"`
	Domain       string `json:"domain"`
	Reason       string `json:"reason"`
	LocationType string `json:"locationType,omitempty"`
	Location     string `json:"location,omitempty"`
}

func writeError(w http.ResponseWriter, status int, item apiErrorItem) {
	item.Domain = "global"
	writeJSON(w, status, apiError{Error: apiErrorBody{Code: status, Message: item.Message, Errors: []apiErrorItem{item}}})
}

func refuse(status int, message string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, status, apiErrorItem{Message: message, Reason: "invalid"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) notFound(w http.ResponseWriter, name string) {
	writeError(w, http.StatusNotFound, apiErrorItem{Message: "No such object: " + s.bucket + "/" + name, Reason: "notFound"})
}

var conditionNotMet = apiErrorItem{
	Message: "At least one of the pre-conditions you specified did not hold.", Reason: "conditionNotMet",
	LocationType: "header", Location: "If-Match",
}

// resource is Cloud Storage's JSON object resource, every number a string as Cloud Storage writes
// it.
type resource struct {
	Kind           string            `json:"kind"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Bucket         string            `json:"bucket"`
	Generation     string            `json:"generation"`
	Metageneration string            `json:"metageneration"`
	ContentType    string            `json:"contentType"`
	StorageClass   string            `json:"storageClass"`
	Size           string            `json:"size"`
	MD5Hash        string            `json:"md5Hash"`
	CRC32C         string            `json:"crc32c"`
	ETag           string            `json:"etag"`
	TimeCreated    string            `json:"timeCreated"`
	Updated        string            `json:"updated"`
	CustomTime     string            `json:"customTime,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

func timeText(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

func crc32c(data []byte) string {
	sum := crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli))
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, sum))
}

func (s *Server) resource(o *Object) resource {
	sum := md5.Sum(o.Data)
	r := resource{
		Kind: "storage#object", ID: fmt.Sprintf("%s/%s/%d", s.bucket, o.Name, o.Generation), Name: o.Name, Bucket: s.bucket,
		Generation: strconv.FormatInt(o.Generation, 10), Metageneration: strconv.FormatInt(o.Metageneration, 10),
		ContentType: "application/octet-stream", StorageClass: "STANDARD", Size: strconv.Itoa(len(o.Data)),
		MD5Hash: base64.StdEncoding.EncodeToString(sum[:]), CRC32C: crc32c(o.Data),
		ETag:        base64.StdEncoding.EncodeToString([]byte(strconv.FormatInt(o.Generation, 10))),
		TimeCreated: timeText(o.Created), Updated: timeText(o.Updated), Metadata: o.Metadata,
	}
	if !o.CustomTime.IsZero() {
		r.CustomTime = timeText(o.CustomTime)
	}
	return r
}

func (s *Server) attrs(w http.ResponseWriter, r *http.Request, name string) {
	if alt := r.URL.Query().Get("alt"); alt != "" && alt != "json" {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "bucketfake serves an object's bytes by the XML path alone, not alt=" + alt, Reason: "invalid"})
		return
	}
	s.mu.Lock()
	o, ok := s.objects[name]
	var res resource
	if ok {
		res = s.resource(o)
	}
	s.mu.Unlock()
	if !ok {
		s.notFound(w, name)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, name string) {
	s.mu.Lock()
	o, ok := s.objects[name]
	var c Object
	if ok {
		c = *o
	}
	s.mu.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/xml; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<?xml version='1.0' encoding='UTF-8'?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>")
		return
	}
	sum := md5.Sum(c.Data)
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(len(c.Data)))
	h.Set("Last-Modified", c.Updated.UTC().Format(http.TimeFormat))
	h.Set("X-Goog-Generation", strconv.FormatInt(c.Generation, 10))
	h.Set("X-Goog-Metageneration", strconv.FormatInt(c.Metageneration, 10))
	h.Set("X-Goog-Stored-Content-Encoding", "identity")
	h.Set("X-Goog-Stored-Content-Length", strconv.Itoa(len(c.Data)))
	h.Add("X-Goog-Hash", "crc32c="+crc32c(c.Data))
	h.Add("X-Goog-Hash", "md5="+base64.StdEncoding.EncodeToString(sum[:]))
	for k, v := range c.Metadata {
		h.Set("X-Goog-Meta-"+k, v)
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(c.Data)
	}
}

// unsupported answers the first parameter of names that the query sets to anything but empty or
// false: the Go client sends every parameter of a call, unset ones empty or false.
func unsupported(query url.Values, names ...string) string {
	for _, name := range names {
		if v := query.Get(name); v != "" && v != "false" {
			return name
		}
	}
	return ""
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if name := unsupported(query, "delimiter", "startOffset", "endOffset", "matchGlob", "versions", "softDeleted", "includeFoldersAsPrefixes", "includeTrailingDelimiter"); name != "" {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "bucketfake does not implement the list parameter " + name, Reason: "invalid"})
		return
	}
	prefix, after := query.Get("prefix"), query.Get("pageToken")
	limit := 1000
	if v := query.Get("maxResults"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "maxResults " + v + " is no positive number", Reason: "invalid"})
			return
		}
		limit = min(n, limit)
	}
	s.mu.Lock()
	var names []string
	for name := range s.objects {
		if strings.HasPrefix(name, prefix) && name > after {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	page := struct {
		Kind          string     `json:"kind"`
		Items         []resource `json:"items,omitempty"`
		NextPageToken string     `json:"nextPageToken,omitempty"`
	}{Kind: "storage#objects"}
	for i, name := range names {
		if i == limit {
			page.NextPageToken = names[i-1]
			break
		}
		page.Items = append(page.Items, s.resource(s.objects[name]))
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) patch(w http.ResponseWriter, r *http.Request, name string) {
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "the update's body is no JSON object: " + err.Error(), Reason: "invalid"})
		return
	}
	var customTime time.Time
	for key, value := range fields {
		var text string
		if json.Unmarshal(value, &text) != nil {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "the update's " + key + " is no string", Reason: "invalid"})
			return
		}
		// The Go client names the object's bucket and name beside what it updates.
		if key == "bucket" && text == s.bucket || key == "name" && text == name {
			continue
		}
		if key != "customTime" {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "bucketfake updates customTime alone, not " + key, Reason: "invalid"})
			return
		}
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "customTime " + text + " is no RFC 3339 time", Reason: "invalid"})
			return
		}
		customTime = t
	}
	s.mu.Lock()
	o, ok := s.objects[name]
	if !ok {
		s.mu.Unlock()
		s.notFound(w, name)
		return
	}
	if customTime.Before(o.CustomTime) {
		s.mu.Unlock()
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "Custom time cannot be decreased.", Reason: "invalid"})
		return
	}
	o.CustomTime = customTime
	o.Metageneration++
	o.Updated = s.now().UTC()
	s.writes = append(s.writes, Write{Op: "update", Name: name, Kind: bucket.Kind(o.Metadata[bucket.MetaKind]), Generation: o.Generation, Time: o.Updated})
	res := s.resource(o)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, res)
}

// upload reads a multipart upload whole, waits at a Hold that matches it, then installs it where
// its condition holds.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if t := query.Get("uploadType"); t != "multipart" {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "bucketfake serves uploadType multipart alone, not " + t, Reason: "invalid"})
		return
	}
	if name := unsupported(query, "ifGenerationNotMatch", "ifMetagenerationMatch", "ifMetagenerationNotMatch"); name != "" {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "bucketfake does not implement the condition " + name, Reason: "invalid"})
		return
	}
	match := int64(-1)
	if v := query.Get("ifGenerationMatch"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "ifGenerationMatch " + v + " is no generation", Reason: "invalid"})
			return
		}
		match = n
	}
	meta, data, err := readMultipart(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: err.Error(), Reason: "invalid"})
		return
	}
	name := meta.Name
	if name == "" {
		name = query.Get("name")
	}
	if name == "" {
		writeError(w, http.StatusBadRequest, apiErrorItem{Message: "the upload names no object", Reason: "invalid"})
		return
	}
	var customTime time.Time
	if meta.CustomTime != "" {
		if customTime, err = time.Parse(time.RFC3339Nano, meta.CustomTime); err != nil {
			writeError(w, http.StatusBadRequest, apiErrorItem{Message: "customTime " + meta.CustomTime + " is no RFC 3339 time", Reason: "invalid"})
			return
		}
	}
	if !s.waitAtHold(r, name) {
		return
	}
	s.mu.Lock()
	live, exists := s.objects[name]
	if match == 0 && exists || match > 0 && (!exists || live.Generation != match) {
		s.mu.Unlock()
		writeError(w, http.StatusPreconditionFailed, conditionNotMet)
		return
	}
	op := "create"
	if exists {
		op = "overwrite"
	}
	o := s.install(name, data, meta.Metadata, customTime)
	s.writes = append(s.writes, Write{Op: op, Name: name, Kind: bucket.Kind(meta.Metadata[bucket.MetaKind]), Generation: o.Generation, Conditional: match >= 0, Time: o.Created})
	res := s.resource(o)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, res)
}

// waitAtHold stops the upload of name at the first Hold that matches it, until the Hold is
// released (true) or the request ends (false).
func (s *Server) waitAtHold(r *http.Request, name string) bool {
	s.mu.Lock()
	var hold *Hold
	for _, h := range s.holds {
		if !h.taken && h.match(name) {
			h.taken = true
			hold = h
			break
		}
	}
	s.mu.Unlock()
	if hold == nil {
		return true
	}
	close(hold.reached)
	select {
	case <-hold.release:
		return true
	case <-r.Context().Done():
		return false
	}
}

// uploadMeta is the part of the object resource an upload's first part carries that the
// stand-in reads.
type uploadMeta struct {
	Name       string            `json:"name"`
	Metadata   map[string]string `json:"metadata"`
	CustomTime string            `json:"customTime"`
}

// readMultipart reads a multipart/related upload: the object resource, then the object's bytes.
func readMultipart(r *http.Request) (uploadMeta, []byte, error) {
	var meta uploadMeta
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" {
		return meta, nil, fmt.Errorf("a multipart upload's Content-Type is multipart/related, not %q", r.Header.Get("Content-Type"))
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	first, err := parts.NextPart()
	if err != nil {
		return meta, nil, fmt.Errorf("the upload has no metadata part: %w", err)
	}
	if err := json.NewDecoder(first).Decode(&meta); err != nil {
		return meta, nil, fmt.Errorf("the upload's metadata part is no object resource: %w", err)
	}
	second, err := parts.NextPart()
	if err != nil {
		return meta, nil, fmt.Errorf("the upload has no media part: %w", err)
	}
	data, err := io.ReadAll(second)
	if err != nil {
		return meta, nil, err
	}
	if _, err := parts.NextPart(); err != io.EOF {
		return meta, nil, fmt.Errorf("the upload has more than two parts")
	}
	return meta, data, nil
}
