package envoyload

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultPartSize is the size of each part of a child's output but a stream's last.
const DefaultPartSize = 1 << 20

const octetStream = "application/octet-stream"

var instanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][-A-Za-z0-9_.]{0,127}$`)

// ObjectStore writes the write-once objects of one attempt. Each name is relative to the
// attempt's folder. InsertOnce never overwrites an object and refuses different existing content
// (ErrPreconditionFailed). A store may accept verified identical content. It keeps no reference
// to data once it returns.
type ObjectStore interface {
	InsertOnce(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error)
}

// ObjectInfo is one listed object: its name relative to the reader, its generation and when it
// was created.
type ObjectInfo struct {
	Object     string
	Generation string
	Created    time.Time
}

// ObjectReader reads back what an ObjectStore wrote. An empty generation reads the live one.
type ObjectReader interface {
	ReadObject(ctx context.Context, object, generation string) ([]byte, error)
	ListObjects(ctx context.Context, prefix string) ([]ObjectInfo, error)
}

func resultsFolderPrefix(folder string) string {
	return "results/" + folder + "/envoy-harness/"
}

// RunPrefix is the folder in the bucket that holds every attempt of a run.
func RunPrefix(folder, run string) string {
	return resultsFolderPrefix(folder) + run + "/"
}

// AttemptPrefix is the folder in the bucket of one attempt, a pod of the run's Job.
func AttemptPrefix(folder, run, podUID string) string {
	return RunPrefix(folder, run) + podUID + "/"
}

// GCSAttemptStore is the ObjectStore and ObjectReader of the objects under Prefix in Bucket.
// Prefix is AttemptPrefix's folder of an attempt that writes, or empty to read from the bucket's
// root, as ReadAttemptState does.
type GCSAttemptStore struct {
	Client *StorageClient
	Bucket string
	Prefix string
}

// InsertOnce writes Prefix+object without overwriting it and cites its name relative to Prefix.
// It retries lost connections, 408, 429 or 5xx answers at most twice under ctx, waiting 100 ms
// then 200 ms. A 412 reads metadata and accepts only a valid generation with the exact size and
// nonempty matching MD5; different or unproven content remains a precondition failure.
// Transient metadata failures use the same retry budget and retry the read, never the upload.
func (s GCSAttemptStore) InsertOnce(ctx context.Context, object, contentType string, data []byte) (ObjectRef, error) {
	client := *s.Client
	tokens := attemptStoreTokens{source: client.Tokens}
	if client.Tokens != nil {
		client.Tokens = &tokens
	}
	var precondition error
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return ObjectRef{}, err
		}
		var obj StorageObject
		var err error
		if precondition == nil {
			obj, err = client.InsertOnce(ctx, s.Bucket, s.Prefix+object, contentType, data)
			if tokens.err == nil && errors.Is(err, ErrPreconditionFailed) {
				precondition = err
			}
		}
		if precondition != nil {
			obj, err = client.GetMeta(ctx, s.Bucket, s.Prefix+object, 0)
			if err == nil {
				if obj.MD5Hash == "" {
					err = errors.New("the stored object's metadata has no MD5")
				} else {
					err = checkStoredContent(obj, data)
				}
				if err != nil {
					return ObjectRef{}, errors.Join(precondition, err)
				}
			}
		}
		if err == nil {
			return ObjectRef{Object: object, Bytes: obj.Size, SHA256: sha256Hex(data), ObjectGeneration: strconv.FormatInt(obj.Generation, 10)}, nil
		}
		if ctx.Err() != nil {
			return ObjectRef{}, ctx.Err()
		}
		if tokens.err != nil || attempt == 2 || !retryAttemptStoreError(err) {
			if precondition != nil {
				err = errors.Join(precondition, err)
			}
			return ObjectRef{}, err
		}
		if err := sleepContext(ctx, 100*time.Millisecond<<attempt); err != nil {
			return ObjectRef{}, err
		}
	}
}

type attemptStoreTokens struct {
	source TokenSource
	err    error
}

func (s *attemptStoreTokens) Token(ctx context.Context) (string, error) {
	var token string
	token, s.err = s.source.Token(ctx)
	return token, s.err
}

func retryAttemptStoreError(err error) bool {
	var api *StorageAPIError
	if errors.As(err, &api) {
		return api.Status == http.StatusRequestTimeout || api.Status == http.StatusTooManyRequests ||
			api.Status >= 500 && api.Status <= 599
	}
	var network net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) ||
		errors.As(err, &network) && network.Timeout()
}

// ReadObject reads the bytes of Prefix+object at generation, its live one where empty.
func (s GCSAttemptStore) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	var gen int64
	if generation != "" {
		var err error
		if gen, err = strconv.ParseInt(generation, 10, 64); err != nil || gen <= 0 {
			return nil, fmt.Errorf("object %s: generation %q is not a generation number", object, generation)
		}
	}
	data, _, err := s.Client.GetBytes(ctx, s.Bucket, s.Prefix+object, gen)
	return data, err
}

// ListObjects lists every object under Prefix+prefix, each named relative to Prefix.
func (s GCSAttemptStore) ListObjects(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	list, err := s.Client.List(ctx, s.Bucket, s.Prefix+prefix, "")
	if err != nil {
		return nil, err
	}
	infos := make([]ObjectInfo, 0, len(list.Items))
	for _, item := range list.Items {
		infos = append(infos, ObjectInfo{
			Object:     strings.TrimPrefix(item.Name, s.Prefix),
			Generation: strconv.FormatInt(item.Generation, 10),
			Created:    item.TimeCreated,
		})
	}
	return infos, nil
}

// WaitResult is how a child's Wait returned: its exit code, or the signal that ended it, and
// Wait's error. A child a signal ended has a nil ExitCode, never 0.
type WaitResult struct {
	At       time.Time `json:"at"`
	ExitCode *int      `json:"exit_code"`
	Signal   *string   `json:"signal"`
	Error    *string   `json:"error"`
}

// Succeeded is whether the child exited 0 of itself.
func (w *WaitResult) Succeeded() bool {
	return w != nil && w.Signal == nil && w.Error == nil && w.ExitCode != nil && *w.ExitCode == 0
}

func waitResultOf(state *os.ProcessState, err error) WaitResult {
	r := WaitResult{At: time.Now().UTC()}
	if err != nil {
		r.Error = new(err.Error())
	}
	if state == nil {
		return r
	}
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		r.Signal = new(ws.Signal().String())
		return r
	}
	r.ExitCode = new(state.ExitCode())
	return r
}

// ProcessSpool runs one child process and spools its stdout and stderr, unfiltered from byte 0,
// into contiguous numbered parts output/<InstanceID>/stdout-<n> and stderr-<n> of Store, from
// pipes it opens before the child starts. Each part but a stream's last holds PartSize bytes
// (DefaultPartSize where 0). A part that cannot be written ends the stream's writes, so no part
// follows a gap; the spool still reads the pipe to its end, so the child never blocks on it.
type ProcessSpool struct {
	Store      ObjectStore
	Program    string
	InstanceID string
	PartSize   int

	mu      sync.Mutex
	cmd     *exec.Cmd
	readers [2]io.ReadCloser
	out     ProcessOutput
	pending [2][]byte
	done    chan struct{}
}

// Start opens the child's stdout and stderr pipes, starts cmd and spools both streams. The
// child's Wait runs once both streams have ended, as exec.Cmd requires of its pipes. ctx bounds
// each part's write.
func (s *ProcessSpool) Start(ctx context.Context, cmd *exec.Cmd) error {
	if s.Store == nil || s.Program == "" || !instanceIDPattern.MatchString(s.InstanceID) || s.PartSize < 0 {
		return fmt.Errorf("process spool: a store, a program, a plain instance id and a part size of 0 or more are required (instance id %q)", s.InstanceID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil {
		return fmt.Errorf("process spool %s: already started", s.InstanceID)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("process spool %s: %w", s.InstanceID, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("process spool %s: %w", s.InstanceID, err)
	}
	startedAt := time.Now().UTC()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("process spool %s: starting %s: %w", s.InstanceID, cmd.Path, err)
	}
	s.cmd, s.readers, s.done = cmd, [2]io.ReadCloser{stdout, stderr}, make(chan struct{})
	s.out = ProcessOutput{
		Program:    s.Program,
		InstanceID: s.InstanceID,
		PID:        new(cmd.Process.Pid),
		StartedAt:  startedAt,
		Streams: []OutputStream{
			{Stream: "stdout", Parts: []OutputPart{}, Errors: []StreamError{}},
			{Stream: "stderr", Parts: []OutputPart{}, Errors: []StreamError{}},
		},
	}
	var spooled sync.WaitGroup
	for i, r := range s.readers {
		spooled.Add(1)
		go func() {
			defer spooled.Done()
			s.spool(ctx, i, r)
		}()
	}
	go func() {
		spooled.Wait()
		err := cmd.Wait()
		result := waitResultOf(cmd.ProcessState, err)
		s.mu.Lock()
		s.out.WaitResult = &result
		s.mu.Unlock()
		close(s.done)
	}()
	return nil
}

func (s *ProcessSpool) spool(ctx context.Context, i int, r io.Reader) {
	buf := make([]byte, cmp.Or(s.PartSize, DefaultPartSize))
	n, stored := 0, true
	var discarded int64
	for {
		m, err := r.Read(buf[n:])
		if m > 0 {
			s.mu.Lock()
			s.out.Streams[i].Bytes += int64(m)
			if stored {
				s.pending[i] = append(s.pending[i], buf[n:n+m]...)
			} else {
				discarded += int64(m)
			}
			s.mu.Unlock()
		}
		n += m
		if n == len(buf) {
			stored = stored && s.writePart(ctx, i, buf, "write")
			n = 0
		}
		if errors.Is(err, io.EOF) {
			s.mu.Lock()
			s.out.Streams[i].EOF = true
			s.mu.Unlock()
			break
		}
		if err != nil {
			s.streamError(i, "read", err)
			break
		}
	}
	if n > 0 {
		stored = stored && s.writePart(ctx, i, buf[:n], "flush")
	}
	if discarded > 0 {
		s.streamError(i, "discard", fmt.Errorf("%d tail bytes drained but not retained after the spool write failed", discarded))
	}
	s.mu.Lock()
	s.out.Streams[i].Flushed = stored
	s.mu.Unlock()
}

func (s *ProcessSpool) writePart(ctx context.Context, i int, data []byte, op string) bool {
	s.mu.Lock()
	st := &s.out.Streams[i]
	index, offset := len(st.Parts), int64(0)
	if index > 0 {
		last := st.Parts[index-1]
		offset = last.Offset + last.Length
	}
	name := "output/" + s.InstanceID + "/" + st.Stream + "-" + strconv.Itoa(index)
	s.mu.Unlock()
	ref, err := s.Store.InsertOnce(ctx, name, octetStream, data)
	if err == nil && ref.Bytes != uint64(len(data)) {
		err = fmt.Errorf("stored %d bytes of %d", ref.Bytes, len(data))
	}
	if err != nil {
		s.streamError(i, op, fmt.Errorf("%s: %w", name, err))
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Parts = append(st.Parts, OutputPart{
		Index:            index,
		Offset:           offset,
		Length:           int64(len(data)),
		Object:           ref.Object,
		ObjectGeneration: ref.ObjectGeneration,
		SHA256:           ref.SHA256,
	})
	s.pending[i] = s.pending[i][:0]
	return true
}

// Snapshot returns stored parts (read through reader when non-nil) followed by unflushed bytes
// still buffered in memory, with no overlap across part boundaries. A failed stream returns its
// error with the retained prefix; bytes drained after its failed part are not retained.
func (s *ProcessSpool) Snapshot(ctx context.Context, reader ObjectReader) ([]byte, error) {
	s.mu.Lock()
	if len(s.out.Streams) < 2 {
		s.mu.Unlock()
		return nil, nil
	}
	var parts [2][]OutputPart
	var tail [2][]byte
	var problems []error
	for i := range 2 {
		parts[i] = slices.Clone(s.out.Streams[i].Parts)
		tail[i] = slices.Clone(s.pending[i])
		for _, e := range s.out.Streams[i].Errors {
			problems = append(problems, fmt.Errorf("%s %s: %s", s.out.Streams[i].Stream, e.Op, e.Detail))
		}
	}
	s.mu.Unlock()
	var combined []byte
	for i := range 2 {
		for _, part := range parts[i] {
			if reader == nil {
				continue
			}
			data, err := reader.ReadObject(ctx, part.Object, part.ObjectGeneration)
			if err != nil {
				return nil, fmt.Errorf("process spool %s: reading %s: %w", s.InstanceID, part.Object, err)
			}
			combined = append(combined, data...)
		}
		combined = append(combined, tail[i]...)
	}
	return combined, errors.Join(problems...)
}

func (s *ProcessSpool) streamError(i int, op string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.out.Streams[i].Errors = append(s.out.Streams[i].Errors, StreamError{At: time.Now().UTC(), Op: op, Detail: err.Error()})
}

// Done is closed once both streams have ended and the child's Wait has returned.
func (s *ProcessSpool) Done() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// PID is the child's process id, or 0 before Start.
func (s *ProcessSpool) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd == nil {
		return 0
	}
	return s.cmd.Process.Pid
}

// Signal sends sig to the child's exact process. Until its Wait returns the process id cannot
// belong to another process; after, Signal returns os.ErrProcessDone.
func (s *ProcessSpool) Signal(sig os.Signal) error {
	s.mu.Lock()
	cmd, done := s.cmd, s.done
	s.mu.Unlock()
	if cmd == nil {
		return fmt.Errorf("process spool %s: not started", s.InstanceID)
	}
	select {
	case <-done:
		return os.ErrProcessDone
	default:
	}
	return cmd.Process.Signal(sig)
}

// Abandon closes the read end of both pipes, for a stream another process holds open after the
// child is gone: each stream ends with a read error and no EOF, and the child's Wait runs.
func (s *ProcessSpool) Abandon() {
	s.mu.Lock()
	readers := s.readers
	s.mu.Unlock()
	for _, r := range readers {
		if r != nil {
			_ = r.Close()
		}
	}
}

// Output is the child's process_output as it stands: a copy that later spooling leaves alone.
func (s *ProcessSpool) Output() ProcessOutput {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.out
	out.Streams = make([]OutputStream, len(s.out.Streams))
	for i, st := range s.out.Streams {
		st.Parts, st.Errors = slices.Clone(st.Parts), slices.Clone(st.Errors)
		out.Streams[i] = st
	}
	if s.out.WaitResult != nil {
		w := *s.out.WaitResult
		out.WaitResult = &w
	}
	return out
}

// Problems lists why the output is not complete evidence: a missing Wait result, or a stream
// without its EOF, its flush, or contiguous parts of every byte read, or with an error. None means
// a reader can rebuild every byte the child wrote.
func (o ProcessOutput) Problems() []string {
	var problems []string
	if o.WaitResult == nil {
		problems = append(problems, o.InstanceID+": no Wait result")
	}
	if len(o.Streams) != 2 || o.Streams[0].Stream != "stdout" || o.Streams[1].Stream != "stderr" {
		return append(problems, o.InstanceID+": the streams are not stdout and stderr")
	}
	for _, st := range o.Streams {
		for _, p := range st.problems() {
			problems = append(problems, o.InstanceID+" "+st.Stream+": "+p)
		}
	}
	return problems
}

func (st OutputStream) problems() []string {
	var problems []string
	if !st.EOF {
		problems = append(problems, "no EOF")
	}
	if !st.Flushed {
		problems = append(problems, "not flushed")
	}
	for _, e := range st.Errors {
		problems = append(problems, e.Op+" error: "+e.Detail)
	}
	if err := checkParts(st); err != nil {
		problems = append(problems, err.Error())
	}
	return problems
}

func checkParts(st OutputStream) error {
	var offset int64
	for i, p := range st.Parts {
		if p.Index != i || p.Offset != offset || p.Length <= 0 {
			return fmt.Errorf("part %d (index %d, offset %d, length %d) does not follow byte %d", i, p.Index, p.Offset, p.Length, offset)
		}
		offset += p.Length
	}
	if offset != st.Bytes {
		return fmt.Errorf("the parts hold %d of the %d bytes read", offset, st.Bytes)
	}
	return nil
}

// ReconstructStream reads a stream's parts back in order and returns their bytes. It checks each
// part's index, offset, length and SHA-256; the error also names every reason the stream is not
// complete (no EOF, no flush, an error, bytes read that no part holds), with the bytes rebuilt so far.
func ReconstructStream(ctx context.Context, store ObjectReader, st OutputStream) ([]byte, error) {
	var total int64
	for _, p := range st.Parts {
		total += max(p.Length, 0)
	}
	out := make([]byte, 0, total)
	for i, p := range st.Parts {
		if p.Index != i || p.Offset != int64(len(out)) {
			return out, fmt.Errorf("%s part %d: index %d at offset %d does not follow byte %d", st.Stream, i, p.Index, p.Offset, len(out))
		}
		data, err := store.ReadObject(ctx, p.Object, p.ObjectGeneration)
		if err != nil {
			return out, fmt.Errorf("%s part %d: %w", st.Stream, i, err)
		}
		if int64(len(data)) != p.Length {
			return out, fmt.Errorf("%s part %d: %d bytes, the manifest says %d", st.Stream, i, len(data), p.Length)
		}
		if sum := sha256Hex(data); sum != p.SHA256 {
			return out, fmt.Errorf("%s part %d: SHA-256 %s, the manifest says %s", st.Stream, i, sum, p.SHA256)
		}
		out = append(out, data...)
	}
	var problems []error
	for _, p := range st.problems() {
		problems = append(problems, fmt.Errorf("%s: %s", st.Stream, p))
	}
	return out, errors.Join(problems...)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
