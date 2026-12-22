package rolegeneration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/rolegeneration"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	htransport "google.golang.org/api/transport/http"
)

// TestGenerationObjectOnARealBucket runs the package against real Cloud Storage, with Application
// Default Credentials, on the object GENERATION_TEST_OBJECT names (gs://<bucket>/<name>), which
// must not exist yet: each run names a new object, and the test leaves it in place. It skips where
// the variable is unset, as in CI. A recorder under the package's client logs each request and its
// answer, and lands another writer's update between the package's read and its write; an
// independent client makes that update and every read the test checks against.
func TestGenerationObjectOnARealBucket(t *testing.T) {
	t.Parallel()
	uri := os.Getenv("GENERATION_TEST_OBJECT")
	if uri == "" {
		t.Skip("GENERATION_TEST_OBJECT names no gs://<bucket>/<name> object; this test runs only against real Cloud Storage")
	}
	bucket, name, err := rolegeneration.ParseURI(uri)
	if err != nil {
		t.Fatalf("GENERATION_TEST_OBJECT: %v", err)
	}
	ctx := t.Context()

	hc, _, err := htransport.NewClient(ctx, option.WithScopes(storage.ScopeFullControl))
	if err != nil {
		t.Fatalf("an HTTP client with Application Default Credentials: %v", err)
	}
	rec := &recorder{base: hc.Transport}
	hc.Transport = rec
	client, err := storage.NewClient(ctx, option.WithHTTPClient(hc), storage.WithJSONReads())
	if err != nil {
		t.Fatalf("the package's Cloud Storage client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	independent, err := storage.NewClient(ctx)
	if err != nil {
		t.Fatalf("the independent Cloud Storage client: %v", err)
	}
	t.Cleanup(func() { _ = independent.Close() })

	object := rolegeneration.New(client, bucket, name)
	handle := independent.Bucket(bucket).Object(name)
	if _, err := handle.Attrs(ctx); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("%s must not exist yet, so each run names a new object; its attributes read: %v", uri, err)
	}
	t.Logf("object %s", uri)

	t.Run("StaleUpdate", func(t *testing.T) {
		if got, err := object.CreateAt(ctx, "live-a", 1); err != nil || got != 1 {
			t.Fatalf("CreateAt(live-a, 1) with no object = %d, %v; want 1", got, err)
		}
		_, created := readIndependently(t, ctx, handle)

		conflict := make(chan int64, 1)
		rec.reset(func(ctx context.Context) error {
			_, generation, err := readObject(ctx, handle)
			if err != nil {
				return err
			}
			written, err := writeObject(ctx, handle.If(storage.Conditions{GenerationMatch: generation}), moving(2, "live-conflict"))
			if err != nil {
				return err
			}
			conflict <- written
			return nil
		})
		if got, err := object.Advance(ctx, "live-b"); err != nil || got != 3 {
			t.Fatalf("Advance(live-b) on {1, live-a}, with {2, live-conflict} landing before its update = %d, %v; want 3", got, err)
		}
		if err := rec.hookError(); err != nil {
			t.Fatalf("the conflicting update: %v", err)
		}
		var conflictGeneration int64
		select {
		case conflictGeneration = <-conflict:
		default:
			t.Fatal("the conflicting update never ran: the package sent no upload with ifGenerationMatch above 0")
		}
		want := []string{
			"GET read 200",
			"POST upload ifGenerationMatch=" + strconv.FormatInt(created, 10) + " 412",
			"GET read 200",
			"POST upload ifGenerationMatch=" + strconv.FormatInt(conflictGeneration, 10) + " 200",
		}
		if lines := rec.lines(); !slices.Equal(lines, want) {
			t.Fatalf("Advance(live-b) made %v, want %v", lines, want)
		}

		read, err := object.Read(ctx)
		if err != nil {
			t.Fatalf("the package's Read: %v", err)
		}
		raw, generation := readIndependently(t, ctx, handle)
		if !bytes.Equal(read.Raw, raw) || read.ObjectGeneration != generation {
			t.Fatalf("the package read %s at object generation %d, the independent client %s at %d", read.Raw, read.ObjectGeneration, raw, generation)
		}
		if want := encode(t, moving(3, "live-b")); !bytes.Equal(raw, want) {
			t.Fatalf("the object holds %s, want %s", raw, want)
		}
	})

	t.Run("CreateAgainstExisting", func(t *testing.T) {
		from, stamp := int64(6), "serving:7:live:nonce"
		existing := rolegeneration.Body{Generation: 7, RecoveryID: "live-existing", State: rolegeneration.Serving, From: &from, Stamp: &stamp}
		condition := storage.Conditions{DoesNotExist: true}
		attrs, err := handle.Attrs(ctx)
		switch {
		case err == nil:
			condition = storage.Conditions{GenerationMatch: attrs.Generation}
		case !errors.Is(err, storage.ErrObjectNotExist):
			t.Fatalf("read the object's attributes: %v", err)
		}
		if _, err := writeObject(ctx, handle.If(condition), existing); err != nil {
			t.Fatalf("write %+v independently: %v", existing, err)
		}
		b0, g0 := readIndependently(t, ctx, handle)

		rec.reset(nil)
		_, err = object.Create(ctx, moving(1, "live-c"))
		if !errors.Is(err, rolegeneration.ErrPrecondition) {
			t.Fatalf("Create on an existing object = %v, want ErrPrecondition", err)
		}
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed {
			t.Fatalf("Create on an existing object = %v, want it to wrap a *googleapi.Error with code 412", err)
		}
		if lines, want := rec.lines(), []string{"POST upload ifGenerationMatch=0 412"}; !slices.Equal(lines, want) {
			t.Fatalf("Create on an existing object made %v, want %v", lines, want)
		}
		if raw, generation := readIndependently(t, ctx, handle); !bytes.Equal(raw, b0) || generation != g0 {
			t.Fatalf("Create changed the object from %s (object generation %d) to %s (%d)", b0, g0, raw, generation)
		}

		rec.reset(nil)
		if got, err := object.CreateAt(ctx, "live-c", 1); err != nil || got != 7 {
			t.Fatalf("CreateAt(live-c, 1) on {7, live-existing} = %d, %v; want 7", got, err)
		}
		if lines, want := rec.lines(), []string{"POST upload ifGenerationMatch=0 412", "GET read 200"}; !slices.Equal(lines, want) {
			t.Fatalf("CreateAt(live-c, 1) on an existing object made %v, want %v", lines, want)
		}
		if raw, generation := readIndependently(t, ctx, handle); !bytes.Equal(raw, b0) || generation != g0 {
			t.Fatalf("CreateAt changed the object from %s (object generation %d) to %s (%d)", b0, g0, raw, generation)
		}
	})

	raw, generation := readIndependently(t, ctx, handle)
	t.Logf("object %s holds %s at object generation %d", uri, raw, generation)
	if retried := rec.retried(); len(retried) > 0 {
		t.Logf("answers the client retried by itself: %v", retried)
	}
}

// recorder logs each request of the package's client, in order: its method, its path, its
// ifGenerationMatch and the status that answered it. An answer the client retries by itself (a
// transport error, 429 or a 5xx) goes to a log of its own, so the order the test checks is the
// order of the calls the package made. Once before forwarding the first upload whose
// ifGenerationMatch is above 0 after an armed reset, it runs that reset's hook, so another
// writer's update lands between the package's read and its write.
type recorder struct {
	base http.RoundTripper

	mu        sync.Mutex
	log       []string
	transient []string
	hook      func(context.Context) error
	hookErr   error
}

// reset empties the log and arms hook, nil for none.
func (r *recorder) reset(hook func(context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log, r.hook, r.hookErr = nil, hook, nil
}

func (r *recorder) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// retried answers every request whose answer the client retries by itself, in order.
func (r *recorder) retried() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.transient)
}

func (r *recorder) hookError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hookErr
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := "other " + req.URL.Path
	switch {
	case strings.HasPrefix(req.URL.Path, "/upload/storage/v1/b/"):
		kind = "upload"
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/storage/v1/b/"):
		kind = "read"
	}
	match := req.URL.Query().Get("ifGenerationMatch")
	r.mu.Lock()
	var hook func(context.Context) error
	if n, err := strconv.ParseInt(match, 10, 64); kind == "upload" && err == nil && n > 0 {
		hook, r.hook = r.hook, nil
	}
	r.mu.Unlock()
	if hook != nil {
		if err := hook(req.Context()); err != nil {
			r.mu.Lock()
			r.hookErr = err
			r.mu.Unlock()
		}
	}

	res, err := r.base.RoundTrip(req)
	outcome := ""
	if err != nil {
		outcome = "failed: " + err.Error()
	} else {
		outcome = strconv.Itoa(res.StatusCode)
	}
	line := requestLine(req.Method, kind, match, outcome)
	transient := err != nil || res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= http.StatusInternalServerError
	r.mu.Lock()
	if transient {
		r.transient = append(r.transient, line)
	} else {
		r.log = append(r.log, line)
	}
	r.mu.Unlock()
	return res, err
}

// readObject reads the object's bytes and object generation through handle.
func readObject(ctx context.Context, handle *storage.ObjectHandle) ([]byte, int64, error) {
	reader, err := handle.NewReader(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		return nil, 0, err
	}
	return raw, reader.Attrs.Generation, nil
}

// readIndependently is readObject, failing the test on an error.
func readIndependently(t *testing.T, ctx context.Context, handle *storage.ObjectHandle) ([]byte, int64) {
	t.Helper()
	raw, generation, err := readObject(ctx, handle)
	if err != nil {
		t.Fatalf("read the object independently: %v", err)
	}
	return raw, generation
}

// writeObject writes b's encoding through handle, under whatever condition it carries, and answers
// the object generation it made.
func writeObject(ctx context.Context, handle *storage.ObjectHandle, b rolegeneration.Body) (int64, error) {
	raw, err := b.Encode()
	if err != nil {
		return 0, err
	}
	w := handle.NewWriter(ctx)
	w.ContentType = "application/json"
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return 0, err
	}
	if err := w.Close(); err != nil {
		return 0, fmt.Errorf("write %s: %w", raw, err)
	}
	return w.Attrs().Generation, nil
}
