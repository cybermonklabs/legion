package envoyload

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type memoryObjects struct {
	mu      sync.Mutex
	objects map[string]memoryObject
	gen     int64
	fail    map[string]error
}

type memoryObject struct {
	data       []byte
	generation int64
	created    time.Time
}

type memoryStore struct {
	*memoryObjects
	prefix string
}

func newMemoryStore() memoryStore {
	return memoryStore{memoryObjects: &memoryObjects{objects: map[string]memoryObject{}, fail: map[string]error{}}}
}

func (s memoryStore) at(prefix string) memoryStore {
	return memoryStore{memoryObjects: s.memoryObjects, prefix: s.prefix + prefix}
}

func (s memoryStore) failInsert(object string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[s.prefix+object] = err
}

func (s memoryStore) InsertOnce(_ context.Context, object, _ string, data []byte) (ObjectRef, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := s.prefix + object
	if err, ok := s.fail[name]; ok {
		return ObjectRef{}, err
	}
	if _, ok := s.objects[name]; ok {
		return ObjectRef{}, fmt.Errorf("insert %s: %w", name, ErrPreconditionFailed)
	}
	s.gen++
	s.objects[name] = memoryObject{data: bytes.Clone(data), generation: s.gen, created: time.Now()}
	return ObjectRef{Object: object, Bytes: uint64(len(data)), SHA256: sha256Hex(data), ObjectGeneration: strconv.FormatInt(s.gen, 10)}, nil
}

func (s memoryStore) ReadObject(_ context.Context, object, generation string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[s.prefix+object]
	if !ok || (generation != "" && generation != strconv.FormatInt(obj.generation, 10)) {
		return nil, fmt.Errorf("read %s#%s: %w", s.prefix+object, generation, ErrNotFound)
	}
	return bytes.Clone(obj.data), nil
}

func (s memoryStore) ListObjects(_ context.Context, prefix string) ([]ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var infos []ObjectInfo
	for name, obj := range s.objects {
		if strings.HasPrefix(name, s.prefix+prefix) {
			infos = append(infos, ObjectInfo{Object: strings.TrimPrefix(name, s.prefix), Generation: strconv.FormatInt(obj.generation, 10), Created: obj.created})
		}
	}
	slices.SortFunc(infos, func(a, b ObjectInfo) int { return strings.Compare(a.Object, b.Object) })
	return infos, nil
}

func (s memoryStore) names() []string {
	infos, _ := s.ListObjects(context.Background(), "")
	names := make([]string, len(infos))
	for i, info := range infos {
		names[i] = info.Object
	}
	return names
}

const spoolScript = `i=0
while [ "$i" -lt 300 ]; do
	printf 'out %04d\n' "$i"
	printf 'err %04d\n' "$i" >&2
	i=$((i + 1))
done
printf 'tail\r'
printf 'tail\t' >&2`

const spoolPartSize = 256

func spoolLines(word, tail string) string {
	var b strings.Builder
	for i := range 300 {
		fmt.Fprintf(&b, "%s %04d\n", word, i)
	}
	return b.String() + tail
}

var (
	spoolStdout = spoolLines("out", "tail\r")
	spoolStderr = spoolLines("err", "tail\t")
)

func startSpool(t *testing.T, store ObjectStore, id string, script string) *ProcessSpool {
	t.Helper()
	s := &ProcessSpool{Store: store, Program: "helper", InstanceID: id, PartSize: spoolPartSize}
	if err := s.Start(context.Background(), exec.Command("/bin/sh", "-c", script)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Signal(syscall.SIGKILL)
		s.Abandon()
	})
	return s
}

func awaitSpool(t *testing.T, s *ProcessSpool) ProcessOutput {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: the child's output did not end", s.InstanceID)
	}
	return s.Output()
}

func hasProblem(problems []string, word string) bool {
	return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, word) })
}

func TestProcessLogSpoolsCoverTheWholeChildOutput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("every byte of both streams", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore()
		s := startSpool(t, store, "whole", spoolScript)
		out := awaitSpool(t, s)
		if p := out.Problems(); len(p) > 0 {
			t.Fatalf("a whole output has problems: %q", p)
		}
		if !out.WaitResult.Succeeded() || *out.WaitResult.ExitCode != 0 {
			t.Errorf("wait result %+v, want exit 0", out.WaitResult)
		}
		if out.PID == nil || *out.PID != s.PID() || out.Program != "helper" || out.InstanceID != "whole" {
			t.Errorf("identity: pid %v program %q instance %q", out.PID, out.Program, out.InstanceID)
		}
		for i, want := range []string{spoolStdout, spoolStderr} {
			st := out.Streams[i]
			if wantParts := (len(want) + spoolPartSize - 1) / spoolPartSize; len(st.Parts) != wantParts || wantParts < 3 {
				t.Fatalf("%s: %d parts, want %d", st.Stream, len(st.Parts), wantParts)
			}
			for _, p := range st.Parts[:len(st.Parts)-1] {
				if p.Length != spoolPartSize {
					t.Errorf("%s part %d: %d bytes, want %d", st.Stream, p.Index, p.Length, spoolPartSize)
				}
			}
			if name := fmt.Sprintf("output/whole/%s-2", st.Stream); st.Parts[2].Object != name {
				t.Errorf("%s part 2 is %q, want %q", st.Stream, st.Parts[2].Object, name)
			}
			if !st.EOF || !st.Flushed || len(st.Errors) != 0 || st.Bytes != int64(len(want)) {
				t.Errorf("%s: eof %t flushed %t errors %v bytes %d", st.Stream, st.EOF, st.Flushed, st.Errors, st.Bytes)
			}
			got, err := ReconstructStream(ctx, store, st)
			if err != nil || string(got) != want {
				t.Errorf("%s: rebuilt %d bytes (%v), want the child's %d exact bytes", st.Stream, len(got), err, len(want))
			}
		}

		tampered := out.Streams[0]
		tampered.Parts = slices.Clone(tampered.Parts)
		tampered.Parts[1].SHA256 = sha256Hex([]byte("other"))
		if _, err := ReconstructStream(ctx, store, tampered); err == nil {
			t.Error("a part whose hash differs rebuilt with no error")
		}
		gap := out.Streams[1]
		gap.Parts = slices.Delete(slices.Clone(gap.Parts), 2, 3)
		if _, err := ReconstructStream(ctx, store, gap); err == nil {
			t.Error("parts with a gap rebuilt with no error")
		}
	})

	t.Run("a failed part write", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore()
		store.failInsert("output/write/stdout-1", errors.New("injected write failure"))
		out := awaitSpool(t, startSpool(t, store, "write", spoolScript))
		st := out.Streams[0]
		if st.Flushed || len(st.Parts) != 1 || len(st.Errors) != 2 || st.Errors[0].Op != "write" || st.Errors[1].Op != "discard" {
			t.Fatalf("stdout after a failed write: flushed %t, %d parts, errors %+v", st.Flushed, len(st.Parts), st.Errors)
		}
		if st.Bytes != int64(len(spoolStdout)) || !out.WaitResult.Succeeded() {
			t.Errorf("the spool stopped reading: %d of %d bytes, wait %+v", st.Bytes, len(spoolStdout), out.WaitResult)
		}
		if p := out.Problems(); !hasProblem(p, "write error") || !hasProblem(p, "not flushed") {
			t.Errorf("problems %q do not name the write", p)
		}
		if _, err := ReconstructStream(ctx, store, st); err == nil {
			t.Error("a stream with a failed write rebuilt with no error")
		}
		if p := out.Streams[1].problems(); len(p) > 0 {
			t.Errorf("stderr has problems %q", p)
		}
	})

	t.Run("a failed flush", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore()
		last := len(spoolStderr) / spoolPartSize
		store.failInsert(fmt.Sprintf("output/flush/stderr-%d", last), errors.New("injected flush failure"))
		out := awaitSpool(t, startSpool(t, store, "flush", spoolScript))
		st := out.Streams[1]
		if st.Flushed || !st.EOF || len(st.Parts) != last || len(st.Errors) != 1 || st.Errors[0].Op != "flush" {
			t.Fatalf("stderr after a failed flush: flushed %t eof %t, %d parts, errors %+v", st.Flushed, st.EOF, len(st.Parts), st.Errors)
		}
		if p := out.Problems(); !hasProblem(p, "flush error") || !hasProblem(p, "not flushed") {
			t.Errorf("problems %q do not name the flush", p)
		}
		got, err := ReconstructStream(ctx, store, st)
		if err == nil || string(got) != spoolStderr[:last*spoolPartSize] {
			t.Errorf("rebuilt %d bytes (%v), want the %d stored bytes and an error", len(got), err, last*spoolPartSize)
		}
	})

	t.Run("a missing EOF", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore()
		s := startSpool(t, store, "eof", `sleep 5 & printf partial`)
		testwait.Eventually(t, "the child's bytes", func() bool { return s.Output().Streams[0].Bytes == int64(len("partial")) })
		live := s.Output()
		if p := live.Problems(); !hasProblem(p, "no Wait result") || !hasProblem(p, "no EOF") {
			t.Errorf("an open output has problems %q, want no Wait result and no EOF", p)
		}
		s.Abandon()
		out := awaitSpool(t, s)
		st := out.Streams[0]
		if st.EOF || len(st.Errors) != 1 || st.Errors[0].Op != "read" {
			t.Fatalf("stdout without EOF: eof %t errors %+v", st.EOF, st.Errors)
		}
		if p := out.Problems(); !hasProblem(p, "no EOF") {
			t.Errorf("problems %q do not name the missing EOF", p)
		}
		got, err := ReconstructStream(ctx, store, st)
		if err == nil || string(got) != "partial" {
			t.Errorf("rebuilt %q (%v), want the read bytes and an error", got, err)
		}
	})

	t.Run("a killed child", func(t *testing.T) {
		t.Parallel()
		store := newMemoryStore()
		s := startSpool(t, store, "killed", `printf before; printf oops >&2; exec sleep 60`)
		testwait.Eventually(t, "the child's bytes", func() bool {
			out := s.Output()
			return out.Streams[0].Bytes == 6 && out.Streams[1].Bytes == 4
		})
		if err := s.Signal(syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		out := awaitSpool(t, s)
		w := out.WaitResult
		if w == nil || w.Signal == nil || *w.Signal != "killed" || w.ExitCode != nil || w.Error == nil || w.Succeeded() {
			t.Fatalf("a killed child's wait result %+v, want signal killed and no exit code", w)
		}
		for _, st := range out.Streams {
			if !st.EOF || !st.Flushed || len(st.Errors) != 0 {
				t.Errorf("%s of a killed child: eof %t flushed %t errors %+v", st.Stream, st.EOF, st.Flushed, st.Errors)
			}
		}
		if p := out.Problems(); len(p) > 0 {
			t.Errorf("a killed child's whole output has problems %q", p)
		}
		if got, err := ReconstructStream(ctx, store, out.Streams[0]); err != nil || string(got) != "before" {
			t.Errorf("rebuilt %q (%v), want before", got, err)
		}
		if err := s.Signal(syscall.SIGKILL); !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("a signal after Wait: %v, want os.ErrProcessDone", err)
		}
	})
}

func TestAFailedSpoolDrainsBothPipesWithBoundedRetention(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	for _, stream := range []string{"stdout", "stderr"} {
		store.failInsert("output/verbose/"+stream+"-0", errors.New("original storage failure"))
	}
	rec := startedRecorder(t, store, "verbose", "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.PartSize = spoolPartSize
	const count = 20000
	script := fmt.Sprintf(`i=0
while [ "$i" -lt %d ]; do
	printf '0123456789abcdef'
	printf 'fedcba9876543210' >&2
	i=$((i + 1))
done`, count)
	child := startHelperChild(t, rec, "verbose", script)
	testwait.Receive(t, "the verbose child to exit despite both failed spools", child.Done())
	output := child.Output()
	if !output.WaitResult.Succeeded() {
		t.Fatalf("the drained child did not exit 0: %+v", output.WaitResult)
	}
	for i, stream := range output.Streams {
		if stream.Bytes != count*16 || !stream.EOF || stream.Flushed || len(stream.Parts) != 0 {
			t.Errorf("%s: bytes=%d eof=%t flushed=%t parts=%d", stream.Stream, stream.Bytes, stream.EOF, stream.Flushed, len(stream.Parts))
		}
		if len(stream.Errors) != 2 || !strings.Contains(stream.Errors[0].Detail, "original storage failure") ||
			stream.Errors[1].Op != "discard" || !strings.Contains(stream.Errors[1].Detail, strconv.Itoa(count*16-spoolPartSize)) {
			t.Errorf("%s lost its write error or discarded byte count: %+v", stream.Stream, stream.Errors)
		}
		child.mu.Lock()
		retained, capacity := len(child.pending[i]), cap(child.pending[i])
		child.mu.Unlock()
		if retained != spoolPartSize || capacity > 2*spoolPartSize {
			t.Errorf("%s retained %d bytes with capacity %d after %d bytes", stream.Stream, retained, capacity, stream.Bytes)
		}
	}
	if data, err := child.Snapshot(context.Background(), store); err == nil || len(data) != 2*spoolPartSize {
		t.Errorf("snapshot returned %d bytes, error %v; want the retained prefixes and an error", len(data), err)
	}
	if !hasProblem(output.Problems(), "discard") {
		t.Errorf("the manifest hides discarded output: %v", output.Problems())
	}
	end, _, err := rec.FinalizeAndPublish(context.Background(), FinalizeConfig{})
	if err != nil || end.Status != StatusIncomplete || !slices.Contains(failureKinds(end.Failures), "process_output") {
		t.Errorf("failed output finalized as %s, failures=%+v, error=%v", end.Status, end.Failures, err)
	}
}

func attemptStoreServer(t *testing.T, serve http.HandlerFunc) GCSAttemptStore {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != capturedBody || r.Header.Get("Content-Type") != "text/plain" ||
				r.URL.EscapedPath() != "/upload/storage/v1/b/"+capturedBucket+"/o" ||
				r.URL.Query().Encode() != (url.Values{"uploadType": {"media"}, "name": {capturedObject}, "ifGenerationMatch": {"0"}}).Encode() {
				t.Errorf("upload %s %s, content type %q, bytes %q: %v", r.Method, r.URL, r.Header.Get("Content-Type"), data, err)
				http.Error(w, "invalid upload", http.StatusBadRequest)
				return
			}
		case http.MethodGet:
			if r.URL.EscapedPath() != "/storage/v1/b/"+capturedBucket+"/o/"+url.PathEscape(capturedObject) {
				t.Errorf("metadata request %s %s", r.Method, r.URL)
				http.NotFound(w, r)
				return
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.Error(w, "invalid method", http.StatusMethodNotAllowed)
			return
		}
		serve(w, r)
	}))
	srv.Config.SetKeepAlivesEnabled(false)
	t.Cleanup(srv.Close)
	return GCSAttemptStore{Client: storageTestClient(srv), Bucket: capturedBucket, Prefix: capturedPrefix}
}

func checkAttemptObjectRef(t *testing.T, ref ObjectRef) {
	t.Helper()
	want := ObjectRef{
		Object:           "object.txt",
		Bytes:            30,
		SHA256:           "a2a87c5b6a6e1f6954cf43a226b8d7ed179082f25c4b277a6781cc838971807b",
		ObjectGeneration: "1796860749247196",
	}
	if ref != want {
		t.Errorf("stored reference = %+v, want %+v", ref, want)
	}
}

func TestGCSAttemptStoreRecoversStoredWrites(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		dropAnswer    bool
		metadataRetry bool
		wantUploads   int32
		wantMetadata  int32
	}{
		{name: "object kept but 412 returned", wantUploads: 1, wantMetadata: 1},
		{name: "object kept but connection lost", dropAnswer: true, wantUploads: 2, wantMetadata: 1},
		{name: "metadata temporarily unavailable", metadataRetry: true, wantUploads: 1, wantMetadata: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			answer, _ := capturedStorageAnswer(t, "insert")
			precondition, _ := capturedStorageAnswer(t, "precondition-failed")
			var uploads, metadata atomic.Int32
			var stored atomic.Value
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					if uploads.Add(1) == 1 {
						stored.Store([]byte(capturedBody))
						if test.dropAnswer {
							panic(http.ErrAbortHandler)
						}
					}
					writeAnswer(w, http.StatusPreconditionFailed, precondition)
					return
				}
				if r.URL.Query().Get("alt") == "media" {
					if r.URL.Query().Get("generation") != "1796860749247196" {
						t.Errorf("read generation = %q", r.URL.Query().Get("generation"))
					}
					_, _ = w.Write(stored.Load().([]byte))
					return
				}
				n := metadata.Add(1)
				if n <= test.wantMetadata && r.URL.RawQuery != "" {
					t.Errorf("recovery metadata query = %q, want the live generation", r.URL.RawQuery)
				}
				if test.metadataRetry && n == 1 {
					http.Error(w, "metadata unavailable", http.StatusServiceUnavailable)
					return
				}
				writeAnswer(w, http.StatusOK, answer)
			})

			ref, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody))
			if err != nil {
				t.Fatalf("a stored write was not recovered: %v", err)
			}
			checkAttemptObjectRef(t, ref)
			if uploads.Load() != test.wantUploads || metadata.Load() != test.wantMetadata {
				t.Errorf("uploads=%d metadata=%d, want %d and %d", uploads.Load(), metadata.Load(), test.wantUploads, test.wantMetadata)
			}
			data, err := store.ReadObject(t.Context(), ref.Object, ref.ObjectGeneration)
			if err != nil || string(data) != capturedBody {
				t.Errorf("read stored generation = %q, %v", data, err)
			}
		})
	}
}

func TestGCSAttemptStoreRefusesUnprovenStoredContent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		stored     string
		missingMD5 bool
		generation int64
	}{
		{name: "different size", stored: "other bytes", generation: capturedGeneration},
		{name: "equal size different bytes", stored: strings.ToUpper(capturedBody), generation: capturedGeneration},
		{name: "missing MD5", stored: capturedBody, missingMD5: true, generation: capturedGeneration},
		{name: "invalid generation", stored: capturedBody},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sum := md5.Sum([]byte(test.stored))
			meta := StorageObject{
				Name: capturedObject, Bucket: capturedBucket, Generation: test.generation,
				Size: uint64(len(test.stored)), MD5Hash: base64.StdEncoding.EncodeToString(sum[:]),
			}
			if test.missingMD5 {
				meta.MD5Hash = ""
			}
			answer, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}
			precondition, _ := capturedStorageAnswer(t, "precondition-failed")
			var uploads atomic.Int32
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					uploads.Add(1)
					writeAnswer(w, http.StatusPreconditionFailed, precondition)
					return
				}
				writeAnswer(w, http.StatusOK, answer)
			})
			ref, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody))
			if !errors.Is(err, ErrPreconditionFailed) || ref != (ObjectRef{}) {
				t.Errorf("unproven stored bytes = %+v, %v; want no reference and ErrPreconditionFailed", ref, err)
			}
			if uploads.Load() != 1 {
				t.Errorf("refused content caused %d uploads, want only the conditional insert", uploads.Load())
			}
		})
	}
}

func TestGCSAttemptStoreBoundsTransientRetries(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 599} {
		for _, recover := range []bool{false, true} {
			t.Run(fmt.Sprintf("status %d recover %t", status, recover), func(t *testing.T) {
				t.Parallel()
				answer, _ := capturedStorageAnswer(t, "insert")
				var uploads atomic.Int32
				store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost {
						t.Errorf("uncommitted upload caused %s", r.Method)
						http.Error(w, "not stored", http.StatusNotFound)
						return
					}
					n := uploads.Add(1)
					if recover && n == 3 {
						writeAnswer(w, http.StatusOK, answer)
						return
					}
					if status == 0 {
						panic(http.ErrAbortHandler)
					}
					http.Error(w, "transient upload failure", status)
				})
				ref, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody))
				if recover {
					if err != nil {
						t.Fatalf("third upload = %v", err)
					}
					checkAttemptObjectRef(t, ref)
				} else if err == nil || ref != (ObjectRef{}) {
					t.Errorf("exhausted upload = %+v, %v; want no reference and an error", ref, err)
				}
				if uploads.Load() != 3 {
					t.Errorf("uploads=%d, want three bounded attempts", uploads.Load())
				}
			})
		}
	}
}

func TestGCSAttemptStoreStopsPermanentErrorsAndCancellation(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity} {
		t.Run(fmt.Sprintf("permanent HTTP %d", status), func(t *testing.T) {
			t.Parallel()
			var uploads atomic.Int32
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				http.Error(w, "permanent upload failure", status)
			})
			_, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody))
			var apiErr *StorageAPIError
			if !errors.As(err, &apiErr) || apiErr.Status != status || uploads.Load() != 1 {
				t.Errorf("permanent failure = %v after %d requests", err, uploads.Load())
			}
		})
	}
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancellation during upload %t", during), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var uploads atomic.Int32
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				cancel()
				http.Error(w, "transient upload failure", http.StatusServiceUnavailable)
			})
			if !during {
				cancel()
			}
			_, err := store.InsertOnce(ctx, "object.txt", "text/plain", []byte(capturedBody))
			want := int32(0)
			if during {
				want = 1
			}
			if !errors.Is(err, context.Canceled) || uploads.Load() != want {
				t.Errorf("cancellation = %v after %d requests, want context.Canceled after %d", err, uploads.Load(), want)
			}
		})
	}
	for _, test := range []struct {
		name   string
		answer string
	}{
		{name: "malformed resource", answer: "not JSON"},
		{name: "integrity failure", answer: `{"name":"object.txt","bucket":"bucket-1","generation":"1","size":"30","md5Hash":"wrong"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var uploads atomic.Int32
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				writeAnswer(w, http.StatusOK, []byte(test.answer))
			})
			if _, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody)); err == nil || uploads.Load() != 1 {
				t.Errorf("invalid answer = %v after %d requests", err, uploads.Load())
			}
		})
	}
	for _, status := range []int{0, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("metadata failure %d", status), func(t *testing.T) {
			t.Parallel()
			precondition, _ := capturedStorageAnswer(t, "precondition-failed")
			var uploads, metadata atomic.Int32
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					uploads.Add(1)
					writeAnswer(w, http.StatusPreconditionFailed, precondition)
					return
				}
				metadata.Add(1)
				if status == 0 {
					panic(http.ErrAbortHandler)
				}
				http.Error(w, "metadata unavailable", status)
			})
			ref, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody))
			wantMetadata := int32(1)
			if status == 0 || status == http.StatusServiceUnavailable {
				wantMetadata = 3
			}
			if !errors.Is(err, ErrPreconditionFailed) || ref != (ObjectRef{}) || uploads.Load() != 1 || metadata.Load() != wantMetadata {
				t.Errorf("unproven recovery = %+v, %v after uploads=%d metadata=%d, want refusal after one upload and %d reads",
					ref, err, uploads.Load(), metadata.Load(), wantMetadata)
			}
		})
	}
	t.Run("expired deadline", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.Error(w, "expired request", http.StatusRequestTimeout)
		})
		ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
		defer cancel()
		if _, err := store.InsertOnce(ctx, "object.txt", "text/plain", []byte(capturedBody)); !errors.Is(err, context.DeadlineExceeded) || requests.Load() != 0 {
			t.Errorf("expired write = %v after %d requests", err, requests.Load())
		}
	})
	for _, tokenFailure := range []string{"HTTP 503", "lost connection", "invalid token resource"} {
		t.Run("token "+tokenFailure, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch tokenFailure {
				case "HTTP 503":
					http.Error(w, "token service unavailable", http.StatusServiceUnavailable)
				case "lost connection":
					panic(http.ErrAbortHandler)
				default:
					writeAnswer(w, http.StatusOK, []byte(`{}`))
				}
			}))
			defer tokens.Close()
			store := attemptStoreServer(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("upload reached storage after token failure")
				http.Error(w, "no token", http.StatusUnauthorized)
			})
			store.Client.Tokens = MetadataTokenSource{URL: tokens.URL, HTTPClient: tokens.Client()}
			if _, err := store.InsertOnce(t.Context(), "object.txt", "text/plain", []byte(capturedBody)); err == nil || requests.Load() != 1 {
				t.Errorf("token failure = %v after %d token requests", err, requests.Load())
			}
		})
	}
}
