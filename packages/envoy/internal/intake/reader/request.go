package reader

import (
	"bytes"
	"context"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/verify"
)

func (r *Reader) dispatch(ctx context.Context, lane delivery.Lane, stored delivery.Stored, id string) (status int, skipAccounting bool) {
	path := "/webhook/github"
	if stored.Route == delivery.Slack {
		path = "/webhook/slack"
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(stored.Body))
	req.RequestURI = path
	if stored.Header != nil {
		req.Header = stored.Header.Clone()
	}
	if stored.Route == delivery.Slack {
		stamp := strconv.FormatInt(r.config.Clock.Now().Unix(), 10)
		req.Header.Set("X-Slack-Request-Timestamp", stamp)
		req.Header.Set("X-Slack-Signature", verify.SlackSignature(r.config.SlackSecret, stamp, stored.Body))
	} else {
		req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(r.config.GitHubSecret, stored.Body))
	}
	if ctx.Err() != nil {
		return http.StatusServiceUnavailable, false
	}
	w := &response{header: make(http.Header)}
	r.config.Logger.Info("intake handling started", "lane", lane, "id", id)
	defer func() {
		panicked := recover() != nil
		if panicked || status == 0 {
			status = http.StatusServiceUnavailable
			skipAccounting = false
		}
		r.config.Logger.Info("intake handling ended", "lane", lane, "id", id, "status", status, "panicked", panicked)
	}()
	r.config.Handler.ServeHTTP(w, req)
	return w.status, w.status == w.uncountedStatus
}

type response struct {
	header          http.Header
	status          int
	uncountedStatus int
}

func (w *response) Header() http.Header { return w.header }

func (w *response) MarkWebhookRepeatActive()  { w.uncountedStatus = http.StatusServiceUnavailable }
func (w *response) MarkWebhookRepeatHandled() { w.uncountedStatus = http.StatusOK }
func (w *response) MarkWebhookNoProgress()    { w.uncountedStatus = http.StatusOK }

func (w *response) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status < 100 || status > 999 {
		panic("invalid HTTP status")
	}
	if status < 200 && status != http.StatusSwitchingProtocols {
		return
	}
	w.status = status
}

func (w *response) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return len(p), nil
}
