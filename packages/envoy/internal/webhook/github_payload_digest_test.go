package webhook

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// memberDigests reads a member_digests value as the identity line quotes it: each top-level
// member's name, query-escaped, and the digest of its value, joined by a colon and then by commas.
func memberDigests(t *testing.T, quoted string) map[string]string {
	t.Helper()
	value, err := strconv.Unquote(quoted)
	if err != nil {
		t.Fatalf("member_digests %s is not quoted: %v", quoted, err)
	}
	members := map[string]string{}
	if value == "" {
		return members
	}
	for entry := range strings.SplitSeq(value, ",") {
		escaped, digest, ok := strings.Cut(entry, ":")
		name, err := url.QueryUnescape(escaped)
		if !ok || err != nil || len(digest) != 16 || strings.Trim(digest, "0123456789abcdef") != "" {
			t.Fatalf("member_digests entry %q is not name:digest", entry)
		}
		if _, seen := members[name]; seen {
			t.Fatalf("member_digests %q repeats %q", value, name)
		}
		members[name] = digest
	}
	return members
}

func TestGitHubPayloadMemberDigestsNameEachTopLevelMember(t *testing.T) {
	short := func(value string) string {
		sum := sha256.Sum256([]byte(value))
		return fmt.Sprintf("%x", sum[:8])
	}
	for _, tc := range []struct {
		name, body string
		want       map[string]string
	}{
		{"each member but installation", `{"a":1, "installation":{"id":1},"b" : {"c":[2,"]"]}}`,
			map[string]string{"a": short("1"), "b": short(`{"c":[2,"]"]}`)}},
		{"an escaped name", `{"installa\u0074ion":{"id":1},"\u0061":"x"}`, map[string]string{"a": short(`"x"`)}},
		{"a name holding a separator", `{"a,b:c":true}`, map[string]string{"a,b:c": short("true")}},
		{"no member", `{}`, map[string]string{}},
		{"a repeated name", `{"a":1,"a":2}`, map[string]string{}},
		{"not an object", `[1]`, map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, members := githubPayloadDigest([]byte(tc.body))
			if got := memberDigests(t, strconv.Quote(members)); !maps.Equal(got, tc.want) {
				t.Fatalf("member digests of %s = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
	_, spaced := githubPayloadDigest([]byte(`{"a" : 1 ,"b":2}`))
	_, reordered := githubPayloadDigest([]byte(`{"b":2,"a":1}`))
	if memberDigests(t, strconv.Quote(spaced))["a"] != memberDigests(t, strconv.Quote(reordered))["a"] {
		t.Fatal("the spacing or order of members changed a member's digest")
	}
}

func TestGitHubDeliveryDigestDoesNotAllocateBodySizedMemory(t *testing.T) {
	raw := []byte(`{"ref":"refs/heads/main","after":"abc","installation":{"id":123},"padding":"` +
		strings.Repeat("x", 2<<20) + `"}`)
	body := map[string]any{"ref": "refs/heads/main", "after": "abc"}
	result := testing.Benchmark(func(b *testing.B) {
		for range b.N {
			_, _, digest, _ := githubDeliveryIdentity("push", body, raw)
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
			if got, _ := githubPayloadDigest([]byte(tc.body)); got != fmt.Sprintf("%x", sum) {
				t.Fatalf("digest = %q, want %x", got, sum)
			}
		})
	}
	first, _ := githubPayloadDigest([]byte(`{"id":9007199254740992,"installation":{"id":1}}`))
	second, _ := githubPayloadDigest([]byte(`{"id":9007199254740993,"installation":{"id":1}}`))
	if first == second {
		t.Fatal("different numeric literals produced the same digest")
	}
	if got, _ := githubPayloadDigest([]byte(`{"installation":{"id":1},"installation":{"id":2}}`)); got != "" {
		t.Fatalf("duplicate installation members produced digest %q", got)
	}
}
