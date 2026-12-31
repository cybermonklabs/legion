//go:build smoke

package smoke

import "testing"

const makersDigest = "sha256:911169ddaaf146aff539f58c26c489af3b892dff0fe283c1c264c65ae5aa59a2\n"

func TestAuditReaderInImage(t *testing.T) {
	if printed := runPackaged(t, "envoy-audit-reader", "--digest", "--maker", "b", "--maker", "a"); printed != makersDigest {
		t.Fatalf("envoy-audit-reader --digest printed %q, want %q", printed, makersDigest)
	}
}
