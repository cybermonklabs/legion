package mergebotbuild

import (
	"context"
	"errors"
	"io"

	"cloud.google.com/go/storage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

// Bucket reads a run's objects from one Cloud Storage bucket.
type Bucket struct {
	Handle *storage.BucketHandle
}

// Read reads object at generation, or its newest generation where generation is 0. A generation
// that the bucket no longer holds is not found. An object whose stored size passes limit is
// refused from its attributes, before its body is read.
func (b Bucket) Read(ctx context.Context, object string, generation, limit int64) (mergebot.BuildObject, bool, error) {
	h := b.Handle.Object(object)
	if generation > 0 {
		h = h.Generation(generation)
	}
	r, err := h.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return mergebot.BuildObject{}, false, nil
	}
	if err != nil {
		return mergebot.BuildObject{}, false, err
	}
	defer r.Close()
	if r.Attrs.Size > limit {
		return mergebot.BuildObject{}, false, mergebot.ErrBuildObjectTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return mergebot.BuildObject{}, false, err
	}
	if int64(len(data)) > limit {
		return mergebot.BuildObject{}, false, mergebot.ErrBuildObjectTooLarge
	}
	return mergebot.BuildObject{Data: data, Generation: r.Attrs.Generation}, true, nil
}
