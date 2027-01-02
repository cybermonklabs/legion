package queue

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
)

func TestSQSPutStorageOutcome(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantCode      string
		wantNotStored bool
	}{
		{
			name:          "access_denied",
			status:        http.StatusForbidden,
			body:          `{"__type":"AccessDenied","message":"explicit deny in a resource-based policy"}`,
			wantCode:      "AccessDenied",
			wantNotStored: true,
		},
		{name: "bare_forbidden", status: http.StatusForbidden},
		{name: "service_unavailable", status: http.StatusServiceUnavailable},
		{
			name:     "denial_code_on_server_error",
			status:   http.StatusServiceUnavailable,
			body:     `{"__type":"AccessDenied","message":"unexpected code on a server failure"}`,
			wantCode: "AccessDenied",
		},
		{
			name:   "confirmed",
			status: http.StatusOK,
			body:   `{"MessageId":"fixture-message","MD5OfMessageBody":"0733351879b2fa9bd05c7ca3061529c0"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if target := r.Header.Get("X-Amz-Target"); r.Method != http.MethodPost || target != "AmazonSQS.SendMessage" {
					t.Errorf("got %s with X-Amz-Target %q, want POST AmazonSQS.SendMessage", r.Method, target)
				}
				if tc.body != "" {
					w.Header().Set("Content-Type", "application/x-amz-json-1.0")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)

			q := NewSQS(server.URL+"/000000000000/regression", aws.Config{
				Credentials:  aws.AnonymousCredentials{},
				Region:       "us-west-2",
				BaseEndpoint: aws.String(server.URL),
				HTTPClient:   server.Client(),
			})
			err := q.Put(t.Context(), delivery.Message{Data: []byte("hello")})
			if got := requests.Load(); got != 1 {
				t.Errorf("SendMessage made %d HTTP requests, want 1", got)
			}
			if tc.status == http.StatusOK {
				if err != nil {
					t.Fatalf("Put with confirmed SendMessage = %v, want nil", err)
				}
				return
			}

			var responseErr *smithyhttp.ResponseError
			if !errors.As(err, &responseErr) || responseErr.HTTPStatusCode() != tc.status {
				t.Fatalf("Put error = %v, want SDK HTTP response status %d", err, tc.status)
			}
			if tc.wantCode != "" {
				var apiErr smithy.APIError
				if !errors.As(err, &apiErr) || apiErr.ErrorCode() != tc.wantCode {
					t.Fatalf("Put error = %v, want SDK API error code %q", err, tc.wantCode)
				}
			}
			if got := DefinitelyNotStored(err); got != tc.wantNotStored {
				t.Errorf("DefinitelyNotStored(%v) = %t, want %t", err, got, tc.wantNotStored)
			}
		})
	}
}
