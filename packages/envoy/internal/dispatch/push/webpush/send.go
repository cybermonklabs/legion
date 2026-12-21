package webpush

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// Send posts to an endpoint that the caller has already checked against its allowlist.
func Send(ctx context.Context, client *http.Client, endpoint string, body []byte, auth, topic string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("invalid web push request")
	}
	request.Header.Set("Content-Encoding", "aes128gcm")
	request.Header.Set("Authorization", auth)
	request.Header.Set("TTL", "86400")
	request.Header.Set("Urgency", "high")
	request.Header.Set("Topic", topic)

	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := noRedirect.Do(request)
	if err != nil {
		// A push endpoint's path and query are credentials, not error details.
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = requestErr.Err
		}
		return 0, fmt.Errorf("send web push: %w", err)
	}
	_ = response.Body.Close()
	return response.StatusCode, nil
}
