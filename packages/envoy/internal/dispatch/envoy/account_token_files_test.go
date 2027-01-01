package envoy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func identityTokenFile(t *testing.T) (path, token string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "listener-account-token")
	token = accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	writeAccountToken(t, path, token)
	return path, token
}

func accountToken(t *testing.T, subject string, exp time.Time) string {
	t.Helper()
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode a token part: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return encode(map[string]any{"alg": "RS256", "typ": "JWT"}) + "." +
		encode(map[string]any{"sub": subject, "exp": exp.Unix()}) + ".c2lnbmF0dXJl"
}

func writeAccountToken(t *testing.T, path, token string) {
	t.Helper()
	if err := replaceAccountToken(path, token); err != nil {
		t.Fatal(err)
	}
}

func replaceAccountToken(path, token string) error {
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("write the account token: %w", err)
	}
	if err := os.Rename(next, path); err != nil {
		return fmt.Errorf("replace the account token: %w", err)
	}
	return nil
}
