package api

import (
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// Drops stops whose signature carries no error out, each of which lets its error leave by one
// form: through a field, an element, a variable, a channel, a goroutine or a call the walk does
// not enter.

// treeStore keeps what the leaves' stops store.
type treeStore struct {
	lastErr  error
	errs     chan error
	byName   map[string]error
	seen     map[error]bool
	failures map[error]bool
}

var trees = &treeStore{errs: make(chan error, 8), byName: map[string]error{}, seen: map[error]bool{}}

var lastCountErr error

var lastTreeErr error

var countsByName = map[string]error{}

// failureSink is a sink of failures no type of the module implements.
type failureSink interface{ Report(err error) }

var failures failureSink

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

// corpus: drops/leave-receiver-field
func (t *treeStore) countField(text string) int {
	count, err := parseCount(text)
	if err != nil {
		t.lastErr = err
	}
	return count
}

// corpus: drops/ow10-leave-package-var
func countPackageVar(text string) int {
	count, err := parseCount(text)
	if err != nil {
		lastCountErr = err
	}
	return count
}

// corpus: drops/leave-pointer-param
func countPointer(text string, out *error) int {
	count, err := parseCount(text)
	if err != nil {
		*out = err
	}
	return count
}

// corpus: drops/leave-captured-var
func countCaptured(text string) int {
	var kept error
	record := func(err error) { kept = err }
	count, err := parseCount(text)
	if err != nil {
		record(err)
	}
	if kept != nil {
		return 0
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

// corpus: drops/leave-call-not-entered
func countReported(text string) int {
	count, err := parseCount(text)
	if err != nil {
		failures.Report(err)
	}
	return count
}

// corpus: drops/leave-concrete-through-pointer
func countConcrete(text string, out **plantstore.ForeignError) int {
	count, err := parseCount(text)
	if err != nil {
		*out = &plantstore.ForeignError{Project: text}
	}
	return count
}

// corpus: drops/leave-go-captured
func countGoCaptured(text string) int {
	var handed error
	done := make(chan struct{})
	go func() {
		_, handed = parseCount(text)
		close(done)
	}()
	<-done
	if handed != nil {
		return 0
	}
	return len(text)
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

// corpus: drops/leave-waitgroup-go
func countWaitGroup(text string) int {
	var handed error
	var wait sync.WaitGroup
	wait.Go(func() { _, handed = parseCount(text) })
	wait.Wait()
	if handed != nil {
		return 0
	}
	return len(text)
}

// corpus: drops/leave-target-swap
func (t *treeStore) countSwapped(text string) int {
	count, err := parseCount(text)
	if err != nil {
		t.byName["second"] = err
	}
	return count
}

// corpus: drops/leave-map-alias
func countMapAlias(text string) int {
	count, err := parseCount(text)
	if err != nil {
		byName := countsByName
		byName[text] = err
	}
	return count
}

// corpus: drops/leave-goroutine-store
func countGoroutineStore(text string) int {
	count, err := parseCount(text)
	if err != nil {
		go func() { lastTreeErr = err }()
	}
	return count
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

// corpus: drops/slice-param
func countIntoSlice(text string, errs []error) int {
	count, err := parseCount(text)
	if err != nil {
		copy(errs, []error{err})
	}
	return count
}

// corpus: drops/receiver-map-alias
func (t *treeStore) countReceiverMapAlias(text string) int {
	count, err := parseCount(text)
	if err != nil {
		byName := t.byName
		byName[text] = err
	}
	return count
}

// corpus: drops/map-key
func (t *treeStore) countMapKey(text string) int {
	count, err := parseCount(text)
	if err != nil {
		t.seen[err] = true
	}
	return count
}

// corpus: drops/map-literal-key-field
func (t *treeStore) countMapLiteralKey(text string) int {
	count, err := parseCount(text)
	if err != nil {
		t.failures = map[error]bool{err: true}
	}
	return count
}
