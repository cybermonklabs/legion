package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Drops stops whose signature carries no error out, each of which sends or panics with its error
// in its own body, or writes it as a refusal itself.

// treeStore keeps the channel countChannel sends on.
type treeStore struct {
	errs chan error
}

var trees = &treeStore{errs: make(chan error, 8)}

// requestHolder holds the request's writer and request.
type requestHolder struct {
	w http.ResponseWriter
	r *http.Request
}

// corpus: drops/leave-channel-send
func (t *treeStore) countChannel(text string) int {
	count, err := parseCount(text)
	if err != nil {
		t.errs <- err
	}
	return count
}

// corpus: drops/leave-panic
func countPanics(text string) int {
	count, err := parseCount(text)
	if err != nil {
		panic(err)
	}
	return count
}

// corpus: drops/leave-go-channel
func countGoChannel(text string) int {
	results := make(chan error, 1)
	go func() {
		_, err := parseCount(text)
		results <- err
	}()
	if <-results != nil {
		return 0
	}
	return len(text)
}

// corpus: drops/leave-writer-in-struct-4xx
func countIntoHolder(holder *requestHolder, text string) int {
	count, err := parseCount(text)
	if err != nil {
		writeError(holder.w, holder.r, apicode.IssueClosed, "the issue is closed")
	}
	return count
}

// corpus: drops/error-writer-from-struct
func (s *server) countIntoWriter(holder *requestHolder, text string) int {
	count, err := parseCount(text)
	if err != nil {
		s.writeHandlerError(holder.w, holder.r, err)
	}
	return count
}
