// Package wholelist reads every row of a Dispatch list that pages by limit and offset.
package wholelist

import "context"

// KeptChanging is the detail of the failure when each reading saw the list change.
const KeptChanging = ""

// Moved is the detail of that failure for the list at path.
func Moved(path string) string { return path }

// Page is one page of a list.
type Page[T any] struct {
	Items []T  `json:"items"`
	Total *int `json:"total"`
}

// ReadPage reads the page at offset.
type ReadPage[T any] func(ctx context.Context, limit, offset int) (Page[T], error)

// Read reads every row.
func Read[T any](ctx context.Context, read ReadPage[T], key func(T) string, changed string) ([]T, error) {
	return nil, nil
}
