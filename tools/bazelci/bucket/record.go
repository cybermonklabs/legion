package bucket

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RequestRecord is one request a job sent to Cloud Storage and the answer it got, one line of
// the job's request record (JSONL), written where the request leaves the job
// (RecordingTransport), so a read its own cache answered counts nothing (dispatch://INFRA-7803
// spec, R10: the cost reading takes storage from these records and the bucket's listings). Every
// try is a request of its own. The record holds no query and no header: a request's credentials
// and its parameters stay out of it.
type RequestRecord struct {
	// Time is when the request left.
	Time   time.Time `json:"time"`
	Method string    `json:"method"`
	// Path is the request's URL path as sent (escaped), with no query.
	Path string `json:"path"`
	// Status is the answer's HTTP status; 0 where no answer came (Error says why).
	Status int `json:"status"`
	// RequestBytes and ResponseBytes are the bytes of the request's body and of the answer's.
	RequestBytes  int64 `json:"request_bytes"`
	ResponseBytes int64 `json:"response_bytes"`
	// Object, Generation and Size are the object an answer's JSON resource names (a write's, a
	// customTime update's, an attributes read's), each empty where the answer holds none.
	Object     string `json:"object,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Error      string `json:"error,omitempty"`
}

// objectResource is the part of Cloud Storage's JSON object resource a record keeps.
type objectResource struct {
	Name       string `json:"name"`
	Generation string `json:"generation"`
	Size       string `json:"size"`
}

// FillObject sets the record's Object, Generation and Size from an answer's body where it is a
// JSON object resource.
func (r *RequestRecord) FillObject(body []byte) {
	var o objectResource
	if json.Unmarshal(body, &o) != nil || o.Name == "" {
		return
	}
	r.Object = o.Name
	r.Generation, _ = strconv.ParseInt(o.Generation, 10, 64)
	r.Size, _ = strconv.ParseInt(o.Size, 10, 64)
}

// Recorder appends RequestRecords to a JSONL file, one line each, safe for concurrent use.
type Recorder struct {
	mu   sync.Mutex
	file *os.File
	err  error
}

// NewRecorder creates (or truncates) the record file at path.
func NewRecorder(path string) (*Recorder, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &Recorder{file: f}, nil
}

// Add appends one record; the first failure to write is kept for Close.
func (r *Recorder) Add(rec RequestRecord) {
	line, err := json.Marshal(rec)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return
	}
	if err == nil {
		_, err = r.file.Write(append(line, '\n'))
	}
	r.err = err
}

// Close closes the file and answers the first failure to write it.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.file.Close(); r.err == nil {
		r.err = err
	}
	return r.err
}

// ReadRecords reads a record file.
func ReadRecords(path string) ([]RequestRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []RequestRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	for dec.More() {
		var rec RequestRecord
		if err := dec.Decode(&rec); err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

// RecordingTransport is an http.RoundTripper that records each request it sends through base
// into rec, once the answer's body is read to its end or closed.
func RecordingTransport(base http.RoundTripper, rec *Recorder) http.RoundTripper {
	return &recording{base: base, rec: rec}
}

type recording struct {
	base http.RoundTripper
	rec  *Recorder
}

// maxResourceBytes is the most of an answer's body a record reads for its object resource: an
// object resource is a few hundred bytes, and an object's own bytes are never read into memory.
const maxResourceBytes = 64 << 10

func (t *recording) RoundTrip(req *http.Request) (*http.Response, error) {
	record := RequestRecord{Time: time.Now().UTC(), Method: req.Method, Path: req.URL.EscapedPath()}
	sent := &countingBody{}
	if req.Body != nil && req.Body != http.NoBody {
		clone := req.Clone(req.Context())
		sent.ReadCloser = req.Body
		clone.Body = sent
		req = clone
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		record.RequestBytes = sent.n
		record.Error = err.Error()
		t.rec.Add(record)
		return nil, err
	}
	record.Status = resp.StatusCode
	body := &recordedBody{ReadCloser: resp.Body, done: func(b *recordedBody, readErr error) {
		record.RequestBytes = sent.n
		record.ResponseBytes = b.n
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			record.FillObject(b.head.Bytes())
		}
		if readErr != nil && readErr != io.EOF {
			record.Error = readErr.Error()
		}
		t.rec.Add(record)
	}}
	resp.Body = body
	return resp, nil
}

// countingBody counts the bytes read from a request's body.
type countingBody struct {
	io.ReadCloser
	n int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += int64(n)
	return n, err
}

// recordedBody counts an answer's body and keeps its first bytes, and calls done once: at its end
// or at its close, whichever comes first.
type recordedBody struct {
	io.ReadCloser
	n    int64
	head bytes.Buffer
	once sync.Once
	done func(*recordedBody, error)
}

func (b *recordedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if room := maxResourceBytes - b.head.Len(); room > 0 {
		b.head.Write(p[:min(n, room)])
	}
	if err != nil {
		b.once.Do(func() { b.done(b, err) })
	}
	return n, err
}

// maxDrainBytes is the most of an answer's unread rest Close reads before it records: a JSON
// answer's decoder can leave its last newline unread, and every byte the bucket sent counts.
const maxDrainBytes = 1 << 20

func (b *recordedBody) Close() error {
	_, _ = io.Copy(io.Discard, io.LimitReader(b, maxDrainBytes))
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.done(b, nil) })
	return err
}
