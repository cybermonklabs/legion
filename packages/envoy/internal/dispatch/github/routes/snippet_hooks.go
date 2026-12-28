package routes

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/github"
)

// SnippetHooks lets a test of the whole server watch the snippet cache and put single entries in it.
// The cache reads the fields at each use, so a test sets them before the request they watch.
type SnippetHooks struct {
	Now          func() time.Time
	Joined, Lost func(key string)
	Compared     func()

	cache *snippetFiles
}

func (h *SnippetHooks) PutFile(key, content string) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	h.cache.files.PutSize(key, content, int64(len(content)+len(key))+github.SnippetEntryBytes)
}

func (h *SnippetHooks) PutUndrawable(key string) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	h.cache.undrawable.PutSize(key, "", int64(len(key))+github.SnippetEntryBytes)
}

func (h *SnippetHooks) PutGeneration(repository string, generation int64) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	h.cache.generations[repository] = generation
}

func (h *SnippetHooks) File(key string) (content string, held bool) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	return h.cache.files.Get(key)
}

func (h *SnippetHooks) Undrawable(key string) bool {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	_, held := h.cache.undrawable.Get(key)
	return held
}

func (h *SnippetHooks) Branch(key string) (commit, path string, held bool) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	branch, held := h.cache.branches[key]
	return branch.commit, branch.path, held
}

func (h *SnippetHooks) Generation(repository string) (generation int64, held bool) {
	h.cache.mu.Lock()
	defer h.cache.mu.Unlock()
	generation, held = h.cache.generations[repository]
	return generation, held
}
