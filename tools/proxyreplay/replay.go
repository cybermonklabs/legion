package proxyreplay

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
)

type verifiedBody struct {
	file *os.File
	size int64
}

type replayResponse struct {
	Response
	body *verifiedBody
}

// Replayer serves only bodies opened and hashed by OpenReplay. Violations are
// latched independently of the child command's exit status.
type Replayer struct {
	responses  map[string]replayResponse
	bodies     map[string]*verifiedBody
	mu         sync.Mutex
	violations []string
}

// OpenReplay reads the complete record and verifies every distinct body before a
// caller can start the server or command. Open files keep requests on the verified
// tree; section readers let concurrent GETs read the same body independently.
// The caller must keep the tree read-only until Close.
func OpenReplay(recordPath, bodiesDir string) (*Replayer, error) {
	file, err := os.Open(recordPath)
	if err != nil {
		return nil, fmt.Errorf("record %s: %w", recordPath, err)
	}
	record, readErr := ReadRecord(file)
	closeErr := file.Close()
	if readErr != nil {
		return nil, fmt.Errorf("record %s: %w", recordPath, readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("record %s: %w", recordPath, closeErr)
	}
	root, err := os.OpenRoot(bodiesDir)
	if err != nil {
		return nil, fmt.Errorf("bodies %s: %w", bodiesDir, err)
	}
	defer root.Close()
	replay := &Replayer{responses: make(map[string]replayResponse), bodies: make(map[string]*verifiedBody)}
	for _, response := range record.Responses {
		body := replay.bodies[response.SHA256]
		if body == nil {
			body, err = verifyBody(root, response.SHA256, response.SHA256)
			if err != nil {
				_ = replay.Close()
				return nil, fmt.Errorf("path %q: %w", response.Path, err)
			}
			replay.bodies[response.SHA256] = body
		}
		if (response.Status == http.StatusNoContent || response.Status == http.StatusNotModified || response.Status == http.StatusResetContent) && body.size != 0 {
			_ = replay.Close()
			return nil, fmt.Errorf("path %q: status %d cannot carry a body", response.Path, response.Status)
		}
		replay.responses[response.Path] = replayResponse{Response: response, body: body}
	}
	return replay, nil
}

func verifyBody(root *os.Root, path, digest string) (*verifiedBody, error) {
	file, err := root.Open(path)
	if err != nil {
		return nil, fmt.Errorf("body %s: %w", digest, err)
	}
	fail := func(err error) (*verifiedBody, error) {
		_ = file.Close()
		return nil, fmt.Errorf("body %s: %w", digest, err)
	}
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() {
		return fail(fmt.Errorf("not a regular file"))
	}
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return fail(err)
	}
	if size != info.Size() || fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return fail(fmt.Errorf("SHA-256 or size mismatch"))
	}
	return &verifiedBody{file: file, size: size}, nil
}

// Close releases the verified files, after the server and its handlers stop.
func (replay *Replayer) Close() error {
	var first error
	for _, body := range replay.bodies {
		if err := body.file.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Violations returns every refused request in arrival order, including duplicates.
func (replay *Replayer) Violations() []string {
	replay.mu.Lock()
	defer replay.mu.Unlock()
	return append([]string(nil), replay.violations...)
}

func (replay *Replayer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.RequestURI()
	response, ok := replay.responses[path]
	if !ok || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		replay.mu.Lock()
		replay.violations = append(replay.violations, r.Method+" "+path)
		replay.mu.Unlock()
		writeEmpty(w, http.StatusNotFound)
		return
	}
	writeHeaders(w, response.Status, response.ContentType, response.body.size)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, io.NewSectionReader(response.body.file, 0, response.body.size))
	}
}

func writeHeaders(w http.ResponseWriter, status int, contentType string, size int64) {
	// An absent Content-Type must stay absent, rather than being sniffed from bytes.
	w.Header()["Content-Type"] = nil
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(status)
}

func writeEmpty(w http.ResponseWriter, status int) {
	writeHeaders(w, status, "", 0)
}
