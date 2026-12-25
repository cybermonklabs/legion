package mergebotbuild

import (
	"context"
	"errors"
	"io"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// maxObject bounds one read of a run's object.
const maxObject = 256 << 20

// Bucket reads a run's objects from one Cloud Storage bucket.
type Bucket struct {
	Handle *storage.BucketHandle
}

// Read reads object at generation, or its newest generation where generation is 0. A generation
// that the bucket no longer holds is not found.
func (b Bucket) Read(ctx context.Context, object string, generation int64) (mergebot.BuildObject, bool, error) {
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
	data, err := io.ReadAll(io.LimitReader(r, maxObject+1))
	if err != nil {
		return mergebot.BuildObject{}, false, err
	}
	if len(data) > maxObject {
		return mergebot.BuildObject{}, false, errors.New("mergebotbuild: object " + object + " is larger than its bound")
	}
	return mergebot.BuildObject{Data: data, Generation: r.Attrs.Generation}, true, nil
}
