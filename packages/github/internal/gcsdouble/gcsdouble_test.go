package gcsdouble_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/github/internal/gcsdouble"
)

const bucket = "example-bucket"

func client(t *testing.T, s *gcsdouble.Server, opts ...option.ClientOption) *storage.Client {
	t.Helper()
	options := append([]option.ClientOption{option.WithEndpoint(s.URL() + "/storage/v1/"), option.WithoutAuthentication()}, opts...)
	c, err := storage.NewClient(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// context30 bounds each call, so a call the client retries without end fails the test by name.
func context30(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// create writes body to name once, as the gateway's immutable store does: ifGenerationMatch=0,
// with metadata.
func create(ctx context.Context, c *storage.Client, name string, metadata map[string]string, body []byte) error {
	w := c.Bucket(bucket).Object(name).If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	w.ContentType = "application/octet-stream"
	w.Metadata = metadata
	if _, err := w.Write(body); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

func read(ctx context.Context, c *storage.Client, name string) ([]byte, map[string]string, error) {
	r, err := c.Bucket(bucket).Object(name).NewReader(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	return b, r.Metadata(), err
}

func code(err error) int {
	var e *googleapi.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func TestAnInsertIfGenerationMatchZeroRefusesAnExistingObject(t *testing.T) {
	t.Parallel()
	s := gcsdouble.Start(t)
	c := client(t, s)
	ctx := context30(t)
	name := "immutable/0123abcd"
	metadata := map[string]string{"repository": "acme/widgets", "body-sha256": "aa"}
	if err := create(ctx, c, name, metadata, []byte("first")); err != nil {
		t.Fatalf("the first insert: %v", err)
	}
	err := create(ctx, c, name, map[string]string{"repository": "other/x"}, []byte("second"))
	if code(err) != 412 {
		t.Fatalf("the second insert of the name answered %v, want 412", err)
	}
	if got, ok := s.Object(bucket, name); !ok || string(got) != "first" {
		t.Fatalf("the object holds %q (%t), want the first insert's bytes", got, ok)
	}
	if got := s.Metadata(bucket, name); !maps.Equal(got, metadata) {
		t.Fatalf("the object's metadata is %v, want the first insert's %v", got, metadata)
	}

	body, readMetadata, err := read(ctx, c, name)
	if want := asHeaders(metadata); err != nil || string(body) != "first" || !maps.Equal(readMetadata, want) {
		t.Fatalf("the media read answered %q with metadata %v (%v), want the first bytes and %v", body, readMetadata, err, want)
	}
	attrs, err := c.Bucket(bucket).Object(name).Attrs(ctx)
	if err != nil || !maps.Equal(attrs.Metadata, metadata) || attrs.Size != int64(len("first")) || attrs.ContentType != "application/octet-stream" {
		t.Fatalf("the metadata read answered %+v (%v), want size 5, application/octet-stream and %v", attrs, err, metadata)
	}

	if _, _, err := read(ctx, c, "immutable/missing"); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("a media read of a missing object answered %v, want storage.ErrObjectNotExist", err)
	}
	if _, err := c.Bucket(bucket).Object("immutable/missing").Attrs(ctx); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("a metadata read of a missing object answered %v, want storage.ErrObjectNotExist", err)
	}
}

func TestTheDoubleRefusesWhatItDoesNotImplement(t *testing.T) {
	t.Parallel()
	s := gcsdouble.Start(t)
	c := client(t, s)
	jsonReads := client(t, s, storage.WithJSONReads())
	ctx := context30(t)
	if err := create(ctx, c, "kept", nil, []byte("kept")); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if code(err) != 400 || !strings.Contains(err.Error(), "gcsdouble does not implement") {
			t.Errorf("%s answered %v, want 400 naming what the double does not implement", what, err)
		}
	}

	_, err := c.Bucket(bucket).Attrs(ctx)
	refused("a bucket's metadata read", err)
	_, err = c.Bucket(bucket).Objects(ctx, nil).Next()
	if errors.Is(err, iterator.Done) {
		err = nil
	}
	refused("a list", err)
	refused("a delete", c.Bucket(bucket).Object("kept").Delete(ctx))
	_, _, err = read(ctx, jsonReads, "kept")
	refused("a JSON media read", err)

	w := c.Bucket(bucket).Object("resumable").If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	w.ChunkSize = 256 << 10
	if _, err := w.Write(bytes.Repeat([]byte("x"), 512<<10)); err == nil {
		err = w.Close()
		refused("a resumable upload", err)
	} else {
		w.Close()
		refused("a resumable upload", err)
	}

	m := c.Bucket(bucket).Object("metageneration").If(storage.Conditions{MetagenerationMatch: 1}).NewWriter(ctx)
	_, _ = m.Write([]byte("x"))
	refused("an insert with ifMetagenerationMatch", m.Close())

	for _, name := range []string{"resumable", "metageneration"} {
		if _, ok := s.Object(bucket, name); ok {
			t.Errorf("a refused write left object %s", name)
		}
	}
	if got, ok := s.Object(bucket, "kept"); !ok || string(got) != "kept" {
		t.Errorf("the refused delete changed the object to %q (%t)", got, ok)
	}
}

func TestFailWritesRefusesAnInsert(t *testing.T) {
	t.Parallel()
	s := gcsdouble.Start(t)
	c := client(t, s)
	ctx := context30(t)
	s.FailWrites(true)
	if err := create(ctx, c, "refused", nil, []byte("x")); code(err) != 403 {
		t.Fatalf("an insert while writes fail answered %v, want 403", err)
	}
	if _, ok := s.Object(bucket, "refused"); ok {
		t.Fatal("the refused insert left an object")
	}
	s.FailWrites(false)
	if err := create(ctx, c, "refused", nil, []byte("x")); err != nil {
		t.Fatalf("an insert once writes no longer fail: %v", err)
	}
}

func TestACorruptedObjectServesItsNewBytesUnderItsOldMetadata(t *testing.T) {
	t.Parallel()
	s := gcsdouble.Start(t)
	c := client(t, s)
	ctx := context30(t)
	metadata := map[string]string{"body-sha256": "digest of the first bytes"}
	if err := create(ctx, c, "o", metadata, []byte("first")); err != nil {
		t.Fatal(err)
	}
	s.Corrupt(bucket, "o", []byte("changed"))
	body, readMetadata, err := read(ctx, c, "o")
	if want := asHeaders(metadata); err != nil || string(body) != "changed" || !maps.Equal(readMetadata, want) {
		t.Fatalf("the read of the corrupted object answered %q with %v (%v), want the new bytes under the old metadata %v", body, readMetadata, err, want)
	}
}

// asHeaders is metadata as a media read gives it back: Go's HTTP client hands the client every
// header in its canonical form, real Cloud Storage's X-Goog-Meta-* among them, so
// storage.Reader.Metadata names each key so.
func asHeaders(metadata map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range metadata {
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}
