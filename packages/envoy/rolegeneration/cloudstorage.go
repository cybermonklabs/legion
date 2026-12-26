package rolegeneration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
)

// Object is the Backend of one Cloud Storage object. A version's token is its object generation in decimal, and its
// creation time is that generation's timeCreated. Each write is one multipart upload of a body held whole in the
// writer's buffer, so the client sends a write that Cloud Storage answered 429 (one object takes about one write a
// second) or 5xx again; every write is conditional, so a repeat of a write that landed is refused as a precondition
// failure and never lands twice.
type Object struct {
	handle *storage.ObjectHandle
}

func ParseURI(uri string) (bucket, name string, err error) {
	rest, ok := strings.CutPrefix(uri, "gs://")
	if !ok {
		return "", "", fmt.Errorf("%w: %q has no gs:// prefix", ErrInvalidURI, uri)
	}
	bucket, name, ok = strings.Cut(rest, "/")
	if !ok || bucket == "" || name == "" {
		return "", "", fmt.Errorf("%w: %q names no bucket or no object", ErrInvalidURI, uri)
	}
	return bucket, name, nil
}

func New(client *storage.Client, bucket, name string) *Object {
	return &Object{handle: client.Bucket(bucket).Object(name)}
}

func openCloudStorage(ctx context.Context, uri string) (*Object, func() error, error) {
	bucket, name, err := ParseURI(uri)
	if err != nil {
		return nil, nil, err
	}
	client, err := storage.NewClient(ctx, storage.WithJSONReads())
	if err != nil {
		return nil, nil, fmt.Errorf("rolegeneration: open a Cloud Storage client: %w", err)
	}
	return New(client, bucket, name), client.Close, nil
}

func (o *Object) Address() string {
	return "gs://" + o.handle.BucketName() + "/" + o.handle.ObjectName()
}

func (o *Object) Current(ctx context.Context) (Version, error) {
	for {
		attrs, err := o.handle.Attrs(ctx)
		if err != nil {
			return Version{}, o.readFailed(err)
		}
		v, err := o.body(ctx, attrs)
		if !errors.Is(err, ErrNoObject) {
			return v, err
		}
		if err := ctx.Err(); err != nil {
			return Version{}, err
		}
	}
}

func (o *Object) At(ctx context.Context, token string) (Version, error) {
	generation, err := objectGeneration(token)
	if err != nil {
		return Version{}, err
	}
	attrs, err := o.handle.Generation(generation).Attrs(ctx)
	if err != nil {
		return Version{}, o.readFailed(err)
	}
	if attrs.Generation != generation {
		return Version{}, fmt.Errorf("Cloud Storage answered object generation %d for a read of %d", attrs.Generation, generation)
	}
	return o.body(ctx, attrs)
}

func (o *Object) body(ctx context.Context, attrs *storage.ObjectAttrs) (Version, error) {
	if attrs.Created.IsZero() {
		return Version{}, fmt.Errorf("Cloud Storage answered no timeCreated for object generation %d", attrs.Generation)
	}
	r, err := o.handle.Generation(attrs.Generation).NewReader(ctx)
	if err != nil {
		return Version{}, o.readFailed(err)
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		return Version{}, err
	}
	if r.Attrs.Generation != attrs.Generation {
		return Version{}, fmt.Errorf("Cloud Storage answered object generation %d for a read of %d", r.Attrs.Generation, attrs.Generation)
	}
	return Version{Raw: raw, Token: strconv.FormatInt(attrs.Generation, 10), Created: attrs.Created}, nil
}

func (o *Object) Create(ctx context.Context, raw []byte) (Version, error) {
	return o.write(ctx, o.handle.If(storage.Conditions{DoesNotExist: true}), raw)
}

func (o *Object) Replace(ctx context.Context, token string, raw []byte) (Version, error) {
	generation, err := objectGeneration(token)
	if err != nil {
		return Version{}, err
	}
	return o.write(ctx, o.handle.If(storage.Conditions{GenerationMatch: generation}), raw)
}

func (o *Object) write(ctx context.Context, handle *storage.ObjectHandle, raw []byte) (Version, error) {
	writing, stop := context.WithCancel(ctx)
	defer stop()
	w := handle.NewWriter(writing)
	w.ChunkSize = writeBuffer
	w.ContentType = "application/json"
	if _, err := w.Write(raw); err != nil {
		stop()
		if closed := w.Close(); closed != nil {
			err = closed
		}
		return Version{}, writeFailed(err)
	}
	if err := w.Close(); err != nil {
		return Version{}, writeFailed(err)
	}
	attrs := w.Attrs()
	if attrs.Generation <= 0 {
		return Version{}, fmt.Errorf("Cloud Storage answered no object generation (%d)", attrs.Generation)
	}
	return Version{Raw: raw, Token: strconv.FormatInt(attrs.Generation, 10), Created: attrs.Created}, nil
}

const writeBuffer = 256 << 10

func objectGeneration(token string) (int64, error) {
	generation, err := strconv.ParseInt(token, 10, 64)
	if err != nil || generation <= 0 || strconv.FormatInt(generation, 10) != token {
		return 0, fmt.Errorf("%q is no object generation", token)
	}
	return generation, nil
}

func (o *Object) readFailed(err error) error {
	if errors.Is(err, storage.ErrObjectNotExist) {
		return fmt.Errorf("%w: %w", ErrNoObject, err)
	}
	return err
}

func writeFailed(err error) error {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return fmt.Errorf("%w: %w", ErrPrecondition, err)
	}
	return err
}
