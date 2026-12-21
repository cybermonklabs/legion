package push_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush"
	"github.com/sjawhar/envoy/internal/dispatch/push/webpush/webpushtest"
)

// These public fixtures are from RFC 8291, Section 5 and Appendix A.
const (
	rfc8291SenderPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfc8291SenderPublic  = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfc8291DevicePublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfc8291Auth          = "BTBZMqHH6r4Tts7J_aSIgg"
)

func decodePushFixture(t *testing.T, encoded string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEncryptMatchesRFC8291Example(t *testing.T) {
	t.Parallel()
	const salt = "DGv6ra1nlYgDCS1FRnbzlw"
	const want = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml" +
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT" +
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	entropy := bytes.NewReader(append(decodePushFixture(t, salt), decodePushFixture(t, rfc8291SenderPrivate)...))
	got, err := webpush.Encrypt([]byte("When I grow up, I want to be a watermelon"), decodePushFixture(t, rfc8291DevicePublic), decodePushFixture(t, rfc8291Auth), entropy)
	if err != nil {
		t.Fatal(err)
	}
	if got := base64.RawURLEncoding.EncodeToString(got); got != want {
		t.Fatalf("encrypted body = %s, want RFC 8291 example %s", got, want)
	}
}

func TestFakePushServiceDecryptsEachPush(t *testing.T) {
	t.Parallel()
	service := webpushtest.New(t)
	encKey, signKey, err := webpush.ParsePrivateKey(rfc8291SenderPrivate)
	if err != nil {
		t.Fatal(err)
	}
	if got := webpush.PublicKey(encKey); got != rfc8291SenderPublic {
		t.Fatalf("subscription public key = %s, want %s", got, rfc8291SenderPublic)
	}

	now := time.Unix(1700000000, 0)
	const subject = "https://dispatch.example.com"
	const topic = "ask-42"
	messages := []struct {
		body       string
		wireSize   int
		statusCode int
	}{
		{"First device: an ask is waiting", 134, http.StatusCreated},
		{strings.Repeat("a", 3991) + "\x00\x00", 4096, http.StatusServiceUnavailable},
	}
	for i, message := range messages {
		sub := service.Subscribe(t)
		body, err := webpush.Encrypt([]byte(message.body), sub.P256dh, sub.Auth, rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if len(body) != message.wireSize {
			t.Fatalf("device %d: encrypted body has %d bytes, want %d", i, len(body), message.wireSize)
		}
		auth, err := webpush.Authorization(sub.Endpoint, signKey, subject, now)
		if err != nil {
			t.Fatal(err)
		}
		service.SetStatus(message.statusCode)
		status, err := webpush.Send(t.Context(), service.Client(), sub.Endpoint, body, auth, topic)
		requests := service.Requests()
		if len(requests) != i+1 {
			t.Fatalf("device %d: held %d requests; send returned %d, %v", i, len(requests), status, err)
		}
		request := requests[i]
		if request.Err != nil {
			t.Fatalf("device %d: decrypt push: %v", i, request.Err)
		}
		if err != nil || status != message.statusCode {
			t.Fatalf("device %d: send = %d, %v; want %d", i, status, err, message.statusCode)
		}
		if request.Endpoint != sub.Endpoint || string(request.Plaintext) != message.body {
			t.Fatalf("device %d: push did not reach its subscription with the original plaintext", i)
		}
		for name, want := range map[string]string{"Content-Encoding": "aes128gcm", "TTL": "86400", "Urgency": "high", "Topic": topic} {
			if got := request.Header.Get(name); got != want {
				t.Errorf("device %d: %s = %q, want %q", i, name, got, want)
			}
		}
		checkVAPID(t, request.Header.Get("Authorization"), &signKey.PublicKey, service.URL(), subject, 1700043200)
	}
}

func TestAuthorizationUsesTheEndpointOrigin(t *testing.T) {
	t.Parallel()
	_, key, err := webpush.ParsePrivateKey(rfc8291SenderPrivate)
	if err != nil {
		t.Fatal(err)
	}
	const subject = "mailto:push@example.com"
	auth, err := webpush.Authorization("https://PUSH.example.com:443/a/push?subscription=opaque", key, subject, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	checkVAPID(t, auth, &key.PublicKey, "https://push.example.com", subject, 1700043200)
}

func checkVAPID(t *testing.T, auth string, key *ecdsa.PublicKey, audience, subject string, expiry int64) {
	t.Helper()
	params, ok := strings.CutPrefix(auth, "vapid t=")
	if !ok {
		t.Fatal("missing VAPID token")
	}
	token, public, ok := strings.Cut(params, ", k=")
	if !ok || public != rfc8291SenderPublic {
		t.Fatal("missing or incorrect VAPID public key")
	}
	signed, err := jose.ParseSignedCompact(token, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := signed.Verify(key)
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Audience string `json:"aud"`
		Subject  string `json:"sub"`
		Expiry   int64  `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Audience != audience || claims.Subject != subject || claims.Expiry != expiry {
		t.Fatalf("claims = %+v; want audience %s, subject %s, expiry %d", claims, audience, subject, expiry)
	}
}

func TestEncryptRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	public := decodePushFixture(t, rfc8291DevicePublic)
	auth := decodePushFixture(t, rfc8291Auth)
	for _, row := range []struct {
		name      string
		plaintext []byte
		public    []byte
		auth      []byte
	}{
		{"oversized plaintext", make([]byte, 3994), public, auth},
		{"invalid device key", nil, make([]byte, 65), auth},
		{"short device secret", nil, public, auth[:15]},
		{"long device secret", nil, public, append(bytes.Clone(auth), 0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if body, err := webpush.Encrypt(row.plaintext, row.public, row.auth, rand.Reader); err == nil || body != nil {
				t.Fatal("invalid push input returned an encrypted body or no error")
			}
		})
	}
	if body, err := webpush.Encrypt(nil, public, auth, bytes.NewReader(nil)); err == nil || body != nil {
		t.Fatal("missing entropy returned an encrypted body or no error")
	}
}

func TestParsePrivateKeyRefusesInvalidScalars(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{
		"not-base64url": strings.Repeat("+", 43),
		"padded":        rfc8291SenderPrivate + "=",
		"short":         base64.RawURLEncoding.EncodeToString(make([]byte, 31)),
		"zero":          base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		"outside P-256": base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, 32)),
	} {
		t.Run(name, func(t *testing.T) {
			if enc, sign, err := webpush.ParsePrivateKey(key); err == nil || enc != nil || sign != nil {
				t.Fatal("invalid scalar returned a key or no error")
			}
		})
	}
}

func TestSendDoesNotFollowRedirect(t *testing.T) {
	t.Parallel()
	var redirected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			redirected.Add(1)
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.Redirect(w, r, "/redirected", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	status, err := webpush.Send(t.Context(), client, server.URL+"/push", []byte("encrypted payload"), "", "ask-42")
	if err != nil || status != http.StatusTemporaryRedirect || redirected.Load() != 0 {
		t.Fatalf("send = %d, %v; redirected = %d; want 307 and no redirect", status, err, redirected.Load())
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/push", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated || redirected.Load() != 1 {
		t.Fatalf("original client no longer follows redirects: %d, redirected = %d", response.StatusCode, redirected.Load())
	}
}

func TestFakePushServiceChecksDeliveryHeaders(t *testing.T) {
	t.Parallel()
	service := webpushtest.New(t)
	sub := service.Subscribe(t)
	body, err := webpush.Encrypt([]byte("An ask is waiting"), sub.P256dh, sub.Auth, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, topic string
		ttl         bool
		status      int
	}{
		{"valid", strings.Repeat("A", 30) + "_-", true, http.StatusCreated},
		{"33 characters", strings.Repeat("A", 33), true, http.StatusBadRequest},
		{"not base64url", "ask+42", true, http.StatusBadRequest},
		{"empty topic", "", true, http.StatusBadRequest},
		{"missing TTL", "ask-42", false, http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(service.Requests())
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, sub.Endpoint, bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Encoding", "aes128gcm")
			request.Header.Set("Topic", row.topic)
			if row.ttl {
				request.Header.Set("TTL", "86400")
			}
			response, err := service.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			requests := service.Requests()
			if len(requests) != before+1 {
				t.Fatalf("got %d recorded pushes; want one new request after %d", len(requests), before)
			}
			got := requests[len(requests)-1]
			if response.StatusCode != row.status || (got.Err != nil) != (row.status == http.StatusBadRequest) {
				t.Errorf("push service returned %d and recorded %v; want status %d and an error only for refusal", response.StatusCode, got.Err, row.status)
			}
		})
	}
}

func TestSendRefusesInvalidTopicBeforePosting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	for name, topic := range map[string]string{
		"empty": "", "33 characters": strings.Repeat("A", 33), "not base64url": "ask+42",
	} {
		t.Run(name, func(t *testing.T) {
			before := calls.Load()
			status, err := webpush.Send(t.Context(), server.Client(), server.URL, nil, "", topic)
			if status != 0 || err == nil || calls.Load() != before {
				t.Fatalf("send = %d, %v, with %d requests; want a local refusal without a request", status, err, calls.Load()-before)
			}
		})
	}
}

func TestSendOmitsEndpointCredentialsFromErrors(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	status, err := webpush.Send(ctx, server.Client(), server.URL+"/push/secret-token?x=y", nil, "", "ask-42")
	if status != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("send = %d, %v; want a cancelled request", status, err)
	}
	if text := err.Error(); strings.Contains(text, "secret-token") || strings.Contains(text, "x=y") {
		t.Fatal("send error contains endpoint credentials")
	}
}

type pushResponseBody struct {
	*strings.Reader
	closed bool
}

func (b *pushResponseBody) Close() error {
	b.closed = true
	return nil
}

type pushRoundTripper func(*http.Request) (*http.Response, error)

func (f pushRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSendOmitsCredentialsFromNestedTransportErrors(t *testing.T) {
	t.Parallel()
	const endpoint = "https://push.example.com/push/secret-token?x=y"
	const authorization = "vapid t=secret-authorization, k=test-public-key"
	client := &http.Client{Transport: pushRoundTripper(func(req *http.Request) (*http.Response, error) {
		return nil, &url.Error{
			Op:  "push",
			URL: req.URL.String(),
			Err: errors.New("rejected " + req.Header.Get("Authorization")),
		}
	})}
	status, err := webpush.Send(t.Context(), client, endpoint, nil, authorization, "ask-42")
	if status != 0 || err == nil {
		t.Fatal("send must return a transport error without an HTTP status")
	}
	text := err.Error()
	if strings.Contains(text, "secret-token") || strings.Contains(text, "x=y") {
		t.Error("send error contains endpoint credentials")
	}
	if strings.Contains(text, "secret-authorization") {
		t.Error("send error contains the authorization credential")
	}
}

func TestSendDrainsAtMost4KiBOfResponse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		size, remaining int
	}{
		{"small", 8, 0},
		{"large", 5000, 904},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := &pushResponseBody{Reader: strings.NewReader(strings.Repeat("x", row.size))}
			client := &http.Client{Transport: pushRoundTripper(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusCreated, Body: body, ContentLength: int64(row.size)}, nil
			})}
			status, err := webpush.Send(t.Context(), client, "https://push.example.com/push", nil, "", "ask-42")
			if status != http.StatusCreated || err != nil || !body.closed || body.Len() != row.remaining {
				t.Fatalf("send = %d, %v; closed = %t, bytes unread = %d; want 201, closed, %d unread", status, err, body.closed, body.Len(), row.remaining)
			}
		})
	}
}
