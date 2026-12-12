package auth

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func TestRandomTokenIsLengthBytesOfBase64URLBehindItsPrefix(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		prefix string
		n      int
	}{{"", 24}, {"", 32}, {"dsp_", 32}, {"x_", 1}} {
		t.Run(fmt.Sprintf("%s%d", tt.prefix, tt.n), func(t *testing.T) {
			draw := func() string {
				t.Helper()
				token := RandomToken(tt.prefix, tt.n)
				body, ok := strings.CutPrefix(token, tt.prefix)
				if !ok {
					t.Fatalf("token %q lacks prefix %q", token, tt.prefix)
				}
				decoded, err := base64.RawURLEncoding.DecodeString(body)
				if err != nil || len(decoded) != tt.n {
					t.Fatalf("token body decodes to %d bytes (err %v), want %d bytes of base64url", len(decoded), err, tt.n)
				}
				return token
			}
			first := draw()
			if tt.n > 1 && first == draw() {
				t.Error("two draws produced the same token")
			}
		})
	}
}
