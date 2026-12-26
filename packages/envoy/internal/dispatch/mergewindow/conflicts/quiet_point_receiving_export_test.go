package conflicts

import (
	"context"
	"net/http"
	"testing"
)

// ReceivingDerivedCacheSizes counts the entries of each of the seven caches clearKept empties, by field name.
func ReceivingDerivedCacheSizes(t testing.TB, h http.Handler, repo string) map[string]int {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]int{
		"landings":       receivingMemoSize(r.landings),
		"landingCommits": receivingMemoSize(r.landingCommits),
		"commitTrees":    receivingMemoSize(r.commitTrees),
		"befores":        receivingMemoSize(r.befores),
		"renames":        receivingMemoSize(r.renames),
		"changeDiffs":    receivingMemoSize(r.changeDiffs),
		"protMeta":       receivingMemoSize(r.protMeta),
	}
}

func receivingMemoSize[K comparable, V any](c *memoCache[K, V]) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// ReadReceivingLandingRenames reads, through the renames cache, the rename diff of a landing the handler keeps.
func ReadReceivingLandingRenames(ctx context.Context, t testing.TB, h http.Handler, repo, base, head string) {
	t.Helper()
	r, err := heldRepository(h, repo)
	if err != nil {
		t.Fatal(err)
	}
	r.objects.RLock()
	defer r.objects.RUnlock()
	key := landingKey{base: base, head: head}
	kept, _ := r.landings.lookupBatch([]landingKey{key})
	l, ok := kept[key]
	if !ok || l.tree == "" {
		t.Fatal("the rename read needs a kept successful landing")
	}
	g := &gitRunner{repo: r, dir: r.dir, shared: true}
	if _, err := r.readRenames(ctx, g, l.parent, l.tree); err != nil {
		t.Fatal(err)
	}
}
