package webhook

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestGitHubDeliveryDigestDoesNotAllocateBodySizedMemory(t *testing.T) {
	raw := []byte(`{"ref":"refs/heads/main","after":"abc","installation":{"id":123},"padding":"` +
		strings.Repeat("x", 2<<20) + `"}`)
	body := map[string]any{"ref": "refs/heads/main", "after": "abc"}
	result := testing.Benchmark(func(b *testing.B) {
		for range b.N {
			_, _, digest := githubDeliveryIdentity("push", body, raw)
			if len(digest) != 64 {
				b.Fatal("missing digest")
			}
		}
	})
	bytes := result.AllocedBytesPerOp()
	t.Logf("digest allocated %d bytes per operation for a %d-byte body", bytes, len(raw))
	if bytes > 64<<10 {
		t.Fatalf("digest allocated more than 64 KiB per operation")
	}
}

func TestGitHubPayloadDigestRemovesOnlyTopLevelInstallation(t *testing.T) {
	for _, tc := range []struct {
		name, body, remaining string
	}{
		{"first", `{"installation":{"id":1},"a":1}`, `{"a":1}`},
		{"middle", `{"a":1,"installation":{"id":1},"b":2}`, `{"a":1,"b":2}`},
		{"last", `{"b":2,"a":1,"installation":{"id":1}}`, `{"b":2,"a":1}`},
		{"only", `{"installation":{"id":1}}`, `{}`},
		{"escaped key", `{"installa\u0074ion":{"id":1},"a":1}`, `{"a":1}`},
		{"nested kept", `{"nested":{"installation":{"id":1}}}`, `{"nested":{"installation":{"id":1}}}`},
		{"quoted separators", `{"a":"},\"","installation":[{"x":"]"}],"b":3}`, `{"a":"},\"","b":3}`},
		{"none", `{"b":2,"a":1}`, `{"b":2,"a":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := sha256.Sum256([]byte(tc.remaining))
			if got, want := githubPayloadDigest([]byte(tc.body)), fmt.Sprintf("%x", sum); got != want {
				t.Fatalf("digest = %q, want %q", got, want)
			}
		})
	}
	first := githubPayloadDigest([]byte(`{"id":9007199254740992,"installation":{"id":1}}`))
	second := githubPayloadDigest([]byte(`{"id":9007199254740993,"installation":{"id":1}}`))
	if first == second {
		t.Fatal("different numeric literals produced the same digest")
	}
	if got := githubPayloadDigest([]byte(`{"installation":{"id":1},"installation":{"id":2}}`)); got != "" {
		t.Fatalf("duplicate installation members produced digest %q", got)
	}
}
