package held

import (
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/intake/delivery"
)

func TestCompactIdentityRecoversRouteAwareTokens(t *testing.T) {
	t.Parallel()
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	githubSupplied, err := delivery.NewIdentity(delivery.GitHub, "delivery-1", digest)
	if err != nil {
		t.Fatal(err)
	}
	slackSupplied, err := delivery.NewIdentity(delivery.Slack, "Ev123", digest)
	if err != nil {
		t.Fatal(err)
	}
	slackBody, err := delivery.NewIdentity(delivery.Slack, "", digest)
	if err != nil {
		t.Fatal(err)
	}
	valid := []string{
		Key(githubSupplied),
		Key(slackSupplied),
		Key(slackBody),
		"slack.a" + strings.Repeat("0", 31),
		"slack.b0" + strings.Repeat("f", 30),
		"slack.bf" + strings.Repeat("f", 30),
		"slack.body" + strings.Repeat("0", 28),
		"slack.body" + strings.Repeat("f", 28),
		"slack.c" + strings.Repeat("0", 31),
	}
	var ids []identity
	for _, key := range valid {
		id, ok := identify(key)
		if !ok {
			t.Fatalf("identify(%q) rejected valid held key", key)
		}
		if got := id.key(); got != key {
			t.Fatalf("identify(%q).key() = %q", key, got)
		}
		ids = append(ids, id)
	}
	// Verify zero-alloc ordering matches string key order across hex and body tokens.
	slices.SortFunc(ids, func(a, b identity) int {
		switch {
		case a == b:
			return 0
		case a.less(b):
			return -1
		default:
			return 1
		}
	})
	for i := 1; i < len(ids); i++ {
		if !(ids[i-1].key() < ids[i].key()) {
			t.Fatalf("identity order %q then %q does not match key order", ids[i-1].key(), ids[i].key())
		}
	}
	// Verify body-token flag occupies existing alignment padding without widening indexEntry.
	if got := unsafe.Sizeof(indexEntry{}); got != 72 {
		t.Fatalf("indexEntry size = %d bytes, want 72", got)
	}
	for _, bad := range []string{
		"fence",
		"other." + strings.Repeat("a", 32),
		"github.body" + strings.Repeat("a", 28),
		"slack.body" + strings.Repeat("a", 27),
		"slack.body" + strings.Repeat("a", 29),
		"slack.body" + "g" + strings.Repeat("a", 27),
		"slack.body" + "A" + strings.Repeat("a", 27),
		"slack.BODY" + strings.Repeat("a", 28),
		"github." + strings.Repeat("a", 31),
		"github." + strings.Repeat("a", 33),
		"slack." + strings.Repeat("a", 32) + ".extra",
	} {
		if _, ok := identify(bad); ok {
			t.Errorf("identify(%q) accepted invalid held key", bad)
		}
	}
}
