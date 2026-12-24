package bytelru

import (
	"strings"
	"testing"
)

func TestGitHubAuthorityEventEvictionReturnsCacheBudget(t *testing.T) {
	t.Parallel()
	cache := New[string, string](100)
	cache.PutSize("acme/widgets@one", "one", 30)
	cache.PutSize("acme/widgets@two", "two", 30)
	cache.PutSize("acme/other@one", "keep", 30)
	if removed := cache.DeleteFunc(func(key string) bool { return strings.HasPrefix(key, "acme/widgets@") }); removed != 2 || cache.Held() != 30 {
		t.Fatalf("removed=%d held=%d", removed, cache.Held())
	}
	cache.PutSize("acme/new@one", "new", 60)
	if value, held := cache.Get("acme/other@one"); !held || value != "keep" {
		t.Fatal("deleted entries did not return their cache budget")
	}
	if removed := cache.DeleteFunc(func(string) bool { return true }); removed != 2 || cache.Held() != 0 {
		t.Fatalf("clear removed=%d held=%d", removed, cache.Held())
	}
}
