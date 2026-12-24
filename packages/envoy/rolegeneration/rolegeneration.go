package rolegeneration

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
)

var (
	ErrNoObject        = errors.New("rolegeneration: the generation object does not exist")
	ErrUnreadable      = errors.New("rolegeneration: the generation object's body is unreadable")
	ErrWriteRefused    = errors.New("rolegeneration: the write was refused")
	ErrInvalidURI      = errors.New("rolegeneration: the object address is not gs://<bucket>/<name>")
	ErrPrecondition    = errors.New("rolegeneration: the generation object is not the copy the write expected")
	ErrLowerGeneration = errors.New("rolegeneration: the write would lower the generation")
	ErrMaxGeneration   = errors.New("rolegeneration: the generation is at its maximum")
)

const MaxBodyBytes = 64 << 10

type Copy struct {
	Body             Body
	Raw              []byte
	ObjectGeneration int64
}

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

func Open(ctx context.Context, uri string) (*Object, func() error, error) {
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

func (o *Object) uri() string { return "gs://" + o.handle.BucketName() + "/" + o.handle.ObjectName() }

func (o *Object) Read(ctx context.Context) (Copy, error) {
	r, err := o.handle.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return Copy{}, fmt.Errorf("read %s: %w: %w", o.uri(), ErrNoObject, err)
	}
	if err != nil {
		return Copy{}, fmt.Errorf("read %s: %w", o.uri(), err)
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, MaxBodyBytes+1))
	if err != nil {
		return Copy{}, fmt.Errorf("read %s: %w", o.uri(), err)
	}
	generation := r.Attrs.Generation
	if generation <= 0 {
		return Copy{}, fmt.Errorf("read %s: Cloud Storage answered no object generation (%d) with the body", o.uri(), generation)
	}
	body, err := Decode(raw)
	if err != nil {
		return Copy{}, fmt.Errorf("read %s (object generation %d): %w", o.uri(), generation, err)
	}
	return Copy{Body: body, Raw: raw, ObjectGeneration: generation}, nil
}

func (o *Object) Create(ctx context.Context, b Body) (int64, error) {
	return o.write(ctx, o.handle.If(storage.Conditions{DoesNotExist: true}), b)
}

func (o *Object) Replace(ctx context.Context, read Copy, next Body) (int64, error) {
	if read.ObjectGeneration <= 0 {
		return 0, fmt.Errorf("replace %s: %d is no object generation to match", o.uri(), read.ObjectGeneration)
	}
	if next.Generation < read.Body.Generation {
		return 0, fmt.Errorf("replace %s: %w: generation %d is below the %d read", o.uri(), ErrLowerGeneration, next.Generation, read.Body.Generation)
	}
	return o.write(ctx, o.handle.If(storage.Conditions{GenerationMatch: read.ObjectGeneration}), next)
}

func (o *Object) write(ctx context.Context, handle *storage.ObjectHandle, b Body) (int64, error) {
	raw, err := b.Encode()
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", o.uri(), err)
	}
	writing, stop := context.WithCancel(ctx)
	defer stop()
	w := handle.NewWriter(writing)
	w.ChunkSize = 0
	w.ContentType = "application/json"
	if _, err := w.Write(raw); err != nil {
		stop()
		if closed := w.Close(); closed != nil {
			err = closed
		}
		return 0, o.writeFailed(err)
	}
	if err := w.Close(); err != nil {
		return 0, o.writeFailed(err)
	}
	generation := w.Attrs().Generation
	if generation <= 0 {
		return 0, fmt.Errorf("write %s: Cloud Storage answered no object generation (%d)", o.uri(), generation)
	}
	return generation, nil
}

func (o *Object) writeFailed(err error) error {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return fmt.Errorf("write %s: %w: %w", o.uri(), ErrPrecondition, err)
	}
	return fmt.Errorf("write %s: %w", o.uri(), err)
}

func (o *Object) Advance(ctx context.Context, recoveryID string) (int64, error) {
	if recoveryID == "" {
		return 0, fmt.Errorf("advance %s: the recovery id is empty", o.uri())
	}
	for {
		current, err := o.Read(ctx)
		if err != nil {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if current.Body.RecoveryID == recoveryID {
			return current.Body.Generation, nil
		}
		if current.Body.Generation >= MaxGeneration {
			return 0, fmt.Errorf("advance %s: %w: generation %d", o.uri(), ErrMaxGeneration, current.Body.Generation)
		}
		next := Body{Generation: current.Body.Generation + 1, RecoveryID: recoveryID, State: Moving}
		_, err = o.Replace(ctx, current, next)
		if err == nil {
			return next.Generation, nil
		}
		if !errors.Is(err, ErrPrecondition) {
			return 0, fmt.Errorf("advance: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return 0, fmt.Errorf("advance %s: %w", o.uri(), err)
		}
	}
}

func (o *Object) CreateAt(ctx context.Context, recoveryID string, at int64) (int64, error) {
	if at < 1 || at > MaxGeneration {
		return 0, fmt.Errorf("create %s: generation %d is not from 1 to %d", o.uri(), at, MaxGeneration)
	}
	if recoveryID == "" {
		return 0, fmt.Errorf("create %s: the recovery id is empty", o.uri())
	}
	_, err := o.Create(ctx, Body{Generation: at, RecoveryID: recoveryID, State: Moving})
	if err == nil {
		return at, nil
	}
	if !errors.Is(err, ErrPrecondition) {
		return 0, fmt.Errorf("create: %w", err)
	}
	existing, err := o.Read(ctx)
	if err != nil {
		return 0, fmt.Errorf("create %s, which exists already: %w", o.uri(), err)
	}
	return existing.Body.Generation, nil
}
