// Package files stands in for the uploaded-file store, which main wires in and no package of
// api's closure implements.
package files

import "context"

// Object is one stored object.
type Object struct {
	Size int64
}

// Store holds uploaded files' bytes outside Postgres.
type Store interface {
	// Put stores body under sha with mime as its content type.
	Put(ctx context.Context, sha, mime string, body []byte) error
	// Get opens the object stored under sha.
	Get(ctx context.Context, sha string) (*Object, error)
}
