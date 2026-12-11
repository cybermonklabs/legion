package refstest

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"strings"
	"testing"
)

func TestFrozenBacklinkCountSQL(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name, kind, digest string
		one                bool
		exclude            []string
	}{
		{"issue one", "issue", "508796c3f247acc1acd4b8d741418e526f7aef7c8cb432b08fd168494c8ce380", true, nil},
		{"issue many", "issue", "ccc7189f222ae6a4a3891acd2d2c0258a33acaa5f182af7fca217e0e6b212b43", false, nil},
		{"ask one", "ask", "f2682673af1697ce5dc42b456aaea206dd67d11f0a270ed782433d7a411b67f7", true, []string{"replies_to", "part_of"}},
		{"ask many", "ask", "4e09f4cb368be07629d94a83828d9107c6659ef10e64ec90df16d136e4265f59", false, []string{"replies_to", "part_of"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			statement, err := frozenBacklinkCountSQL(main1c54deaeBacklinkCount, "main-1c54deae-backlink-count", shape.kind, shape.exclude, shape.one)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256([]byte(statement))); got != shape.digest {
				t.Errorf("frozen statement digest = %s, want %s", got, shape.digest)
			}
			old, ok := Main16d6d3e2BacklinkCountSQL(shape.kind, shape.exclude, shape.one)
			if !ok || !strings.HasPrefix(old, countHead) || !strings.HasSuffix(old, countTail) {
				t.Errorf("older snapshot lacks a complete %s count", shape.name)
			}
		})
	}
	for _, invalid := range []struct {
		kind    string
		exclude []string
	}{
		{"comment", nil},
		{"issue", []string{"mentions"}},
		{"ask", nil},
		{"ask", []string{"part_of", "replies_to"}},
	} {
		if got, err := frozenBacklinkCountSQL(main1c54deaeBacklinkCount, "main-1c54deae-backlink-count", invalid.kind, invalid.exclude, true); err == nil || got != "" {
			t.Errorf("unsupported %s count excluding %v returned %q, %v", invalid.kind, invalid.exclude, got, err)
		}
		if _, ok := Main16d6d3e2BacklinkCountSQL(invalid.kind, invalid.exclude, true); ok {
			t.Errorf("older snapshot accepted unsupported %s count excluding %v", invalid.kind, invalid.exclude)
		}
	}
	if got, err := frozenBacklinkCountSQL(embed.FS{}, "missing", "issue", nil, true); err == nil || got != "" {
		t.Errorf("missing snapshot returned %q, %v", got, err)
	}
}
