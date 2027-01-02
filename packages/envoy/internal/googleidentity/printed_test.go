package googleidentity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

func TestNoCallPrintsAPartOfAHostThatCarriesACredential(t *testing.T) {
	const secret = "hunter2pwMETA"
	closed := testport.Refused(t)
	calls := map[string]func() error{
		"Token": func() error { _, err := TokenWithEnv(context.Background(), "example-audience", os.Getenv); return err },
		"Probe": func() error { _, err := ProbeWithEnv(context.Background(), os.Getenv); return err },
		"AccessTokenSource": func() error {
			_, err := AccessTokenSourceWithEnv(os.Getenv).Token()
			return err
		},
	}
	for _, row := range []struct{ name, host string }{
		{"a user and password in the host", "tokuser9f3:" + secret + "@" + closed},
		{"a password alone in the host", secret + "@" + closed},
		{"a token in the host's query", closed + "/?token=" + secret},
		{"a secret in the host's path", closed + "/" + secret},
		{"an invalid escape in the host's path", closed + "/%zz" + secret},
		{"a host that is only a secret and an escape", secret + "%zz"},
	} {
		host := row.host
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(MetadataHostVar, host)
			for name, call := range calls {
				err := call()
				if err == nil {
					t.Fatalf("%s answered from a host that is not one", name)
				}
				if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "tokuser9f3") {
					t.Errorf("%s's error = %q, which carries the credential GCE_METADATA_HOST holds", name, err)
				}
				if !strings.Contains(err.Error(), MetadataHostVar) {
					t.Errorf("%s's error = %q, want one naming %s", name, err, MetadataHostVar)
				}
			}
		})
	}
	t.Run("a plain host", func(t *testing.T) {
		t.Setenv(MetadataHostVar, closed)
		for name, call := range calls {
			err := call()
			if err == nil || !strings.Contains(err.Error(), "http://"+closed) || !strings.Contains(err.Error(), "connection refused") {
				t.Errorf("%s's error = %v, want one naming http://%s and the refused connection", name, err, closed)
			}
		}
		if _, err := ProbeWithEnv(context.Background(), os.Getenv); !errors.Is(err, ErrNoMetadataServer) {
			t.Errorf("Probe's error = %v, want ErrNoMetadataServer where nothing answered", err)
		}
	})
}

func TestAServerThatIsNotGooglesPrintsNoPartOfTheHost(t *testing.T) {
	const secret = "hunter2pwFLAVOR"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"` + accessField + `":"not-from-google","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)
	plain := strings.TrimPrefix(server.URL, "http://")
	calls := map[string]func() error{
		"Probe": func() error { _, err := ProbeWithEnv(context.Background(), os.Getenv); return err },
		"AccessTokenSource": func() error {
			_, err := AccessTokenSourceWithEnv(os.Getenv).Token()
			return err
		},
	}
	for _, row := range []struct{ name, host string }{
		{"a user and password in the host", "tokuser9f3:" + secret + "@" + plain},
		{"a secret in the host's path", plain + "/" + secret},
	} {
		host := row.host
		t.Run(row.name, func(t *testing.T) {
			t.Setenv(MetadataHostVar, host)
			for name, call := range calls {
				err := call()
				switch {
				case !errors.Is(err, ErrNoMetadataServer):
					t.Errorf("%s's error = %v, want ErrNoMetadataServer", name, err)
				case strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "tokuser9f3"):
					t.Errorf("%s's error = %q, which carries the credential GCE_METADATA_HOST holds", name, err)
				case !strings.Contains(err.Error(), MetadataHostVar):
					t.Errorf("%s's error = %q, want one naming %s", name, err, MetadataHostVar)
				}
			}
		})
	}
	t.Run("a plain host", func(t *testing.T) {
		t.Setenv(MetadataHostVar, plain)
		for name, call := range calls {
			if err := call(); !errors.Is(err, ErrNoMetadataServer) || !strings.Contains(err.Error(), "http://"+plain) {
				t.Errorf("%s's error = %v, want ErrNoMetadataServer naming http://%s", name, err, plain)
			}
		}
	})
}

const accessField = "access" + "_token"
