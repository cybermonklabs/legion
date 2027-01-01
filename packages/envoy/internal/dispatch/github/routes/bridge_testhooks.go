//go:build testhooks

package routes

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// SnippetFilesForTest is the store of hot copies that the snippet operations read.
type SnippetFilesForTest = snippetFiles

// SnippetFileForTest is one file of the store.
type SnippetFileForTest = snippetFile

// NewSnippetFilesForTest is a store of no server, whose fetches end with exit.
func NewSnippetFilesForTest(exit context.Context, shuttingDown error, onContextEnd func(ctx context.Context, callback func()) (stop func())) *SnippetFilesForTest {
	files := newSnippetFiles(shuttingDown, onContextEnd)
	files.exit = exit
	return files
}

func NewSnippetFileForTest(commit, path, content string) SnippetFileForTest {
	return snippetFile{commit: commit, path: path, content: content}
}

var CommitRefForTest = commitRef

func HandlersSnippetsForTest(h *Handlers) *SnippetFilesForTest { return h.snippets }

func HandlersSnippetEvictionsForTest(h *Handlers, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return h.snippetEvictions(h.deps.Pool, wake, c)
}

var HandlersRecheckSnippetAuthorityForTest = (*Handlers).recheckSnippetAuthority

var HandlersTimeSnippetWaitForTest = (*Handlers).timeSnippetWait

var SnippetFilesReadForTest = (*snippetFiles).read

var SnippetFilesSharedForTest = (*snippetFiles).shared

func SnippetFilesBranchesForTest(files *SnippetFilesForTest) map[string]snippetBranch {
	return files.branches
}

func SnippetFilesComparedForTest(files *SnippetFilesForTest) *func() { return &files.hooks.compared }

func SnippetFilesFilesForTest(files *SnippetFilesForTest) *bytelru.Cache[string, string] {
	return files.files
}

func SnippetFilesGenerationsForTest(files *SnippetFilesForTest) map[string]int64 {
	return files.generations
}

func SnippetFilesLostForTest(files *SnippetFilesForTest) *func(key string) { return &files.hooks.lost }

func SnippetFilesMuForTest(files *SnippetFilesForTest) *sync.Mutex { return &files.mu }

func SnippetFilesNowForTest(files *SnippetFilesForTest) *func() time.Time { return &files.now }

func SnippetFilesUndrawableForTest(files *SnippetFilesForTest) *bytelru.Cache[string, string] {
	return files.undrawable
}
