package cipher

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func TestBrokerRefusalLogsOnlyCodesWithAValidShape(t *testing.T) {
	t.Parallel()
	canary := strings.Join([]string{"ghp", "canary" + strings.Repeat("Q", 30)}, "_")
	for _, code := range []string{"", "invalid-code", canary, "1INVALID", "CODE WITH SPACE", strings.Repeat("A", 65), "VALID_CODE_2", strings.Repeat("Z", 64)} {
		upstream, _ := serveCapturing(t, http.StatusConflict, fmt.Sprintf(`{"code":%q,"error":"refused"}`, code))
		t.Cleanup(upstream.Close)
		_, err := New(upstream.URL, tokenFile(t, "account-token")).Pending(t.Context(), "alice")
		var refusal *Error
		if !errors.As(err, &refusal) || refusal.Code != code {
			t.Fatalf("client error = %#v, want the upstream code %q retained for conversion", err, code)
		}
		fields := refusal.RefusalLogFields()
		wantCode := code == "VALID_CODE_2" || code == strings.Repeat("Z", 64)
		if len(fields) < 2 || fields[0] != "upstream_status" || fields[1] != http.StatusConflict {
			t.Errorf("fields = %v, want upstream status 409", fields)
		}
		if wantCode {
			if len(fields) != 4 || fields[2] != "upstream_code" || fields[3] != code {
				t.Errorf("fields = %v, want the shaped upstream code", fields)
			}
		} else if len(fields) != 2 {
			t.Errorf("fields = %v, want no upstream_code for an invalid name", fields)
		}
		if strings.Contains(fmt.Sprint(fields), canary) {
			t.Error("the broker code canary reached the safe log fields")
		}
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMetadataReadWhoseRedirectFailsLogsItsFieldsAndNotTheBrokersAddress(t *testing.T) {
	const told = "told-by-the-broker-not-a-secret"
	for name, redirect := range map[string]struct{ address, failure string }{
		"a readable address":    {"http://" + testport.Refused(t) + "/?key=" + told, "*cipher.Error"},
		"an unreadable address": {"http://[" + told, "*url.Error"},
	} {
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", redirect.address)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}))
		t.Cleanup(broker.Close)
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
		if got := New(broker.URL, tokenFile(t, "account-token")).Capabilities(t.Context()); got != unreadCapabilities {
			t.Errorf("%s: capabilities = %+v, want those of an unread broker", name, got)
		}
		out := logs.String()
		if strings.Count(out, "authorization server metadata could not be read") != 1 || !strings.Contains(out, redirect.failure) {
			t.Errorf("%s: logged, want one line that names the failed call's error types:\n%s", name, out)
		}
		if strings.Contains(out, told) {
			t.Errorf("%s: the log holds the address that the broker's answer named:\n%s", name, out)
		}
	}
}
