package mergebotbuild

import (
	"context"
	"errors"
	"io"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// bucketReadLimit bounds one object read. The largest object a run may store by default, 256 MiB,
// needs less than 1 MB/s to arrive within it.
const bucketReadLimit = 5 * time.Minute

// Bucket reads a run's objects from one Cloud Storage bucket.
type Bucket struct {
	Handle *storage.BucketHandle
	// Limit bounds each read, from its request to its last byte; zero is bucketReadLimit.
	Limit time.Duration
}

// Read reads object at generation, or its newest generation where generation is 0. A generation
// that the bucket no longer holds is not found. An object whose stored size passes limit is
// refused from its attributes, before its body is read. A read that has not ended within the
// bucket's limit fails.
func (b Bucket) Read(ctx context.Context, object string, generation, limit int64) ([]byte, bool, error) {
	within := b.Limit
	if within <= 0 {
		within = bucketReadLimit
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	h := b.Handle.Object(object)
	if generation > 0 {
		h = h.Generation(generation)
	}
	r, err := h.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer r.Close()
	if r.Attrs.Size > limit {
		return nil, false, mergebot.ErrBuildObjectTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return nil, false, mergebot.ErrBuildObjectTooLarge
	}
	return data, true, nil
}
