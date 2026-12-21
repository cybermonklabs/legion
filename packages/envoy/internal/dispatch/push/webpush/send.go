package webpush

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
)

var errTransportFailure = errors.New("web push transport failed")

// Send posts to an endpoint that the caller has already checked against its allowlist.
func Send(ctx context.Context, client *http.Client, endpoint string, body []byte, auth, topic string) (int, error) {
	if !validTopic(topic) {
		return 0, errors.New("web push topic must contain 1 to 32 base64url characters")
	}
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
		if cause := ctx.Err(); cause != nil {
			return 0, cause
		}
		// Even nested transport errors can contain subscription or authorization credentials.
		return 0, errTransportFailure
	}
	// Let the transport reuse the connection after a small response.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	return response.StatusCode, nil
}

func validTopic(topic string) bool {
	if len(topic) == 0 || len(topic) > 32 {
		return false
	}
	for i := range len(topic) {
		b := topic[i]
		switch {
		case 'A' <= b && b <= 'Z', 'a' <= b && b <= 'z', '0' <= b && b <= '9', b == '-', b == '_':
		default:
			return false
		}
	}
	return true
}
