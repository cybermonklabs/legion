package cipher

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "madeUpAccountTokenPath0123456789")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

type refusingTransport struct{ t *testing.T }

func (refusing refusingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	refusing.t.Errorf("the broker received %s %s, want no request", r.Method, r.URL.Path)
	return nil, http.ErrAbortHandler
}

func TestATokenFileThatCannotBeUsedIsNamedByItsSettingAndSendsNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "madeUpAccountTokenPath0123456789")
	for path, want := range map[string]string{
		missing:              "its file cannot be read: it does not exist",
		tokenFile(t, "  \n"): "the file is empty",
	} {
		_, err := over("http://broker.example", path, refusingTransport{t}).Grants(t.Context(), "ada@example.com")
		if want = TokenFileSetting + " names: " + want; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "madeUpAccount") {
			t.Errorf("Grants = %v, want a refusal that says %q and not the path", err, want)
		}
	}
}
