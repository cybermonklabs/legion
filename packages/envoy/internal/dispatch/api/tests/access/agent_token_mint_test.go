//go:build testhooks

package access_test

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
)

func TestNewAgentTokenIsDspAndThirtyTwoBytesWithItsHash(t *testing.T) {
	t.Parallel()
	token, hash := access.NewAgentTokenForTest()
	body, ok := strings.CutPrefix(token, "dsp_")
	if !ok || len(body) != 43 {
		t.Fatalf("token %q, want dsp_ followed by 43 base64url characters", token)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || len(decoded) != 32 {
		t.Fatalf("token body decodes to %d bytes (err %v), want 32 bytes of base64url", len(decoded), err)
	}
	if want := sha256.Sum256([]byte(token)); hash != want {
		t.Errorf("token hash = %x, want %x (SHA-256 of the whole token)", hash, want)
	}
}
