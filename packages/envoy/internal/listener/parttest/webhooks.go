package parttest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
)

// CompletedJob is the body of a workflow_job delivery.
const CompletedJob = `{"action":"completed","repository":{"full_name":"acme/widgets"},` +
	`"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`

// WebhookSecret signs each GitHubDelivery.
const WebhookSecret = "frozen-bus-secret"

// StartDelivery serves req without holding the test, for a handler that waits.
func StartDelivery(handler http.Handler, req *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		answered <- recorder
	}()
	return answered
}

// GitHubDelivery is a delivery that GitHub signed with WebhookSecret.
func GitHubDelivery(event, delivery, body string) *http.Request {
	mac := hmac.New(sha256.New, []byte(WebhookSecret))
	mac.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return req
}
