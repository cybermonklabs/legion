package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A delivery with both GitHub headers reaches the signature check, so a wrong signature is refused
// there and not by the header check before it. The wrong signature is the one a production probe
// sends, sha256= and 64 zeros. Each refused delivery must leave no trace past the refusal: no
// publish, no CI record and no `github delivery identity` line, which a reader of the listener's
// log takes as a delivery the listener accepted. The push row publishes once signed, so the
// publish count can fail; the ping row is the event the probe sends.
func TestAValidlyHeadedDeliveryWithAWrongSignatureIsRefused(t *testing.T) {
	const secret = "s"
	wrong := "sha256=" + strings.Repeat("0", 64)
	ping, err := json.Marshal(map[string]any{
		"zen":        "Keep it logically awesome.",
		"hook_id":    1,
		"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	push, err := json.Marshal(githubFixture(t, "push"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		event         string
		body          []byte
		signedPublish int
	}{
		{"ping", ping, 0},
		{"push", push, 1},
	} {
		t.Run(row.event, func(t *testing.T) {
			logged := captureLog(t)
			pub := &mockPublisher{}
			rec := &mockRecorder{}
			handler := GitHubHandler(secret, "@legion", "", pub, rec, NewBodyBudget(DefaultBodyBudget, nil))
			post := func(delivery, signature string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(row.body))
				req.Header.Set("X-GitHub-Delivery", delivery)
				req.Header.Set("X-GitHub-Event", row.event)
				req.Header.Set("X-Hub-Signature-256", signature)
				rr := httptest.NewRecorder()
				handler.ServeHTTP(rr, req)
				return rr
			}

			refused := post("probe-wrong-"+row.event, wrong)
			if refused.Code != http.StatusUnauthorized || strings.TrimSpace(refused.Body.String()) != "invalid signature" {
				t.Errorf("a wrongly signed %s answered %d %q, want 401 %q", row.event, refused.Code, refused.Body.String(), "invalid signature")
			}
			if len(pub.published) != 0 || len(rec.calls) != 0 || len(rec.suiteCalls) != 0 {
				t.Errorf("a wrongly signed %s made %d publishes, %d records and %d suite records, want none", row.event, len(pub.published), len(rec.calls), len(rec.suiteCalls))
			}
			if lines := linesStarting(logged.String(), "github delivery identity "); len(lines) != 0 {
				t.Errorf("a wrongly signed %s logged %q, want no github delivery identity line", row.event, lines)
			}

			signedDelivery := "probe-signed-" + row.event
			signed := post(signedDelivery, githubSign(secret, row.body))
			if signed.Code < 200 || signed.Code > 299 {
				t.Errorf("the same %s signed answered %d %q, want 2xx", row.event, signed.Code, signed.Body.String())
			}
			if len(pub.published) != row.signedPublish {
				t.Errorf("the same %s signed made %d publishes, want %d", row.event, len(pub.published), row.signedPublish)
			}
			want := fmt.Sprintf("github delivery identity delivery=%q event=%q ", signedDelivery, row.event)
			if lines := linesStarting(logged.String(), want); len(lines) != 1 {
				t.Errorf("the same %s signed logged %q, want one line starting %q", row.event, linesStarting(logged.String(), "github delivery identity "), want)
			}
		})
	}
}
