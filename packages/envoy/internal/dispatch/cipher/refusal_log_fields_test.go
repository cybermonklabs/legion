package cipher

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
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
