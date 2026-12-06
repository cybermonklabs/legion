package bucket

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// GCS is a Cloud Storage bucket, through cloud.google.com/go/storage's JSON API client. Each call
// is one try: the client's own retries are off, so WithRetry's are the only ones, and every
// request the client sends goes through the RecordingTransport the GCS was made with. A write is
// one request (a multipart upload), so its bytes are sent once per try.
type GCS struct {
	client *storage.Client
	bucket *storage.BucketHandle
}

// NewGCS is the bucket name, reached with the OAuth 2.0 access token given (the upload job's,
// from google-github-actions/auth), each request recorded into rec. With STORAGE_EMULATOR_HOST
// set, the client reaches that stand-in instead, and token may be empty.
func NewGCS(ctx context.Context, name, token string, rec *Recorder) (*GCS, error) {
	var transport http.RoundTripper = RecordingTransport(http.DefaultTransport.(*http.Transport).Clone(), rec)
	if token != "" {
		transport = &bearer{base: transport, token: token}
	}
	client, err := storage.NewClient(ctx, option.WithHTTPClient(&http.Client{Transport: transport}), option.WithoutAuthentication())
	if err != nil {
		return nil, err
	}
	client.SetRetry(storage.WithPolicy(storage.RetryNever))
	return &GCS{client: client, bucket: client.Bucket(name)}, nil
}

// bearer adds the access token to each request.
type bearer struct {
	base  http.RoundTripper
	token string
}

func (b *bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(req)
}

// Close closes the client.
func (g *GCS) Close() error { return g.client.Close() }

// answer maps the client's error to the package's: ErrNotExist for 404, ErrExists for 412, and
// an *HTTPError for another status.
func answer(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storage.ErrObjectNotExist) {
		return fmt.Errorf("%w: %v", ErrNotExist, err)
	}
	var api *googleapi.Error
	if errors.As(err, &api) {
		switch api.Code {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %v", ErrNotExist, err)
		case http.StatusPreconditionFailed:
			return fmt.Errorf("%w: %v", ErrExists, err)
		}
		return &HTTPError{Code: api.Code, Err: err}
	}
	return err
}

func attrsOf(a *storage.ObjectAttrs) Attrs {
	return Attrs{Name: a.Name, Size: a.Size, Generation: a.Generation, CustomTime: a.CustomTime, Metadata: a.Metadata}
}

func (g *GCS) Attrs(ctx context.Context, name string) (Attrs, error) {
	a, err := g.bucket.Object(name).Attrs(ctx)
	if err != nil {
		return Attrs{}, answer(err)
	}
	return attrsOf(a), nil
}

func (g *GCS) Read(ctx context.Context, name string) ([]byte, error) {
	r, err := g.bucket.Object(name).NewReader(ctx)
	if err != nil {
		return nil, answer(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	return b, answer(err)
}

func (g *GCS) List(ctx context.Context, prefix string) ([]Attrs, error) {
	var list []Attrs
	it := g.bucket.Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		a, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return list, nil
		}
		if err != nil {
			return nil, answer(err)
		}
		list = append(list, attrsOf(a))
	}
}

func (g *GCS) Put(ctx context.Context, name string, body Body, meta Meta) error {
	return g.write(ctx, g.bucket.Object(name), body, meta)
}

func (g *GCS) Create(ctx context.Context, name string, body Body, meta Meta) error {
	return g.write(ctx, g.bucket.Object(name).If(storage.Conditions{DoesNotExist: true}), body, meta)
}

// write uploads the object in one request (ChunkSize 0, a multipart upload).
func (g *GCS) write(ctx context.Context, obj *storage.ObjectHandle, body Body, meta Meta) error {
	r, err := body()
	if err != nil {
		return localError{err}
	}
	defer r.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := obj.NewWriter(ctx)
	w.ChunkSize = 0
	w.ContentType = "application/octet-stream"
	w.Metadata = meta.Metadata()
	if !meta.CustomTime.IsZero() {
		w.CustomTime = meta.CustomTime
	}
	read := &bodyReader{r: r}
	if _, err := io.Copy(w, read); err != nil {
		cancel()
		_ = w.Close()
		if read.err != nil {
			return localError{read.err}
		}
		return answer(err)
	}
	return answer(w.Close())
}

// bodyReader keeps a write's failure to read its own bytes apart from the upload's.
type bodyReader struct {
	r   io.Reader
	err error
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

func (g *GCS) SetCustomTime(ctx context.Context, name string, t time.Time) error {
	_, err := g.bucket.Object(name).Update(ctx, storage.ObjectAttrsToUpdate{CustomTime: t})
	return answer(err)
}
