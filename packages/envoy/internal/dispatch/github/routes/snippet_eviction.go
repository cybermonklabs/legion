package routes

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const snippetEvictionRetry = time.Second

// RunSnippetEvictions drops the hot copies of each repository whose authority a GitHub event ended,
// at each wake, until ctx ends.
func (h *Handlers) RunSnippetEvictions(ctx context.Context, wake <-chan struct{}) {
	pool, err := h.pool()
	if err != nil {
		slog.Warn("dispatch: the GitHub snippet eviction loop has no database and does not run", "error", err)
		return
	}
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-retry:
		}
		retry = nil
		removed, err := h.snippets.evictInvalidated(ctx, pool)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("dispatch: read the GitHub repository generations to remove hot snippet copies; reading again", "error", err,
				"retry_after", snippetEvictionRetry)
			retry = time.After(snippetEvictionRetry)
			continue
		}
		if len(removed) > 0 {
			slog.Info("dispatch: removed the hot snippet copies of repositories whose authority a GitHub event ended", "repositories", removed)
		}
	}
}

func (c *snippetFiles) evictInvalidated(ctx context.Context, pool *store.Pool) ([]string, error) {
	if c.hooks.Compared != nil {
		defer c.hooks.Compared()
	}
	c.mu.Lock()
	recorded := maps.Clone(c.generations)
	c.mu.Unlock()
	if len(recorded) == 0 {
		return nil, nil
	}
	durable, err := github.GenerationsForNobody(ctx, pool, slices.Collect(maps.Keys(recorded)))
	if err != nil {
		return nil, err
	}
	var removed []string
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := make(map[string]bool)
	for repository, generation := range recorded {
		if durable[repository] != generation {
			changed[repository] = true
			delete(c.generations, repository)
			removed = append(removed, repository)
		}
	}
	if len(changed) > 0 {
		ofChangedRepository := func(key string) bool {
			repository, _, _ := strings.Cut(key, "@")
			return changed[repository]
		}
		c.files.DeleteFunc(ofChangedRepository)
		c.undrawable.DeleteFunc(ofChangedRepository)
		for key := range c.branches {
			if ofChangedRepository(key) {
				delete(c.branches, key)
			}
		}
	}
	slices.Sort(removed)
	return removed, nil
}

func (c *snippetFiles) evictLocked(repository string) {
	prefix := repository + "@"
	ofRepository := func(key string) bool { return strings.HasPrefix(key, prefix) }
	c.files.DeleteFunc(ofRepository)
	c.undrawable.DeleteFunc(ofRepository)
	for key := range c.branches {
		if ofRepository(key) {
			delete(c.branches, key)
		}
	}
	delete(c.generations, repository)
}
