package cipher

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "madeUpAccountTokenPath0123456789")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

type refusingTransport struct{ t *testing.T }

func (refusing refusingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	refusing.t.Errorf("the broker received %s %s, want no request", r.Method, r.URL.Path)
	return nil, http.ErrAbortHandler
}

func TestATokenFileThatCannotBeUsedIsNamedByItsSettingAndSendsNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "madeUpAccountTokenPath0123456789")
	for path, want := range map[string]string{
		missing:              "its file cannot be read: it does not exist",
		tokenFile(t, "  \n"): "the file is empty",
	} {
		_, err := over("http://broker.example", path, refusingTransport{t}).Grants(t.Context(), "ada@example.com")
		if want = TokenFileSetting + " names: " + want; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "madeUpAccount") {
			t.Errorf("Grants = %v, want a refusal that says %q and not the path", err, want)
		}
	}
}

type answeringTransport struct{ status int }

func (answering answeringTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if answering.status == 0 {
		return nil, context.DeadlineExceeded
	}
	return &http.Response{StatusCode: answering.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

func TestOnlyAWriteThatTheBrokerDidEndsTheBoundOfItsRequest(t *testing.T) {
	decision := cipherwire.DecideRequest{Approver: "sjawhar"}
	type answered = func(context.Context, *ciphercontrol.Approver) error
	for name, call := range map[string]struct {
		writes bool
		send   answered
	}{
		"Approve": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.Approve(ctx, "rec-1", decision, true)
			return err
		}},
		"Deny": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.Deny(ctx, "rec-1", decision, true)
			return err
		}},
		"Dismiss": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.Dismiss(ctx, "rec-1", "sjawhar")
			return err
		}},
		"RevokeByApprover": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.RevokeByApprover(ctx, "grant-1", "sjawhar")
			return err
		}},
		"RevokeMachineLogin": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.RevokeMachineLogin(ctx, "login-1", "sjawhar")
			return err
		}},
		"RevokeSignIn": {true, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.RevokeSignIn(ctx, "signin-1", "sjawhar")
			return err
		}},
		"MachineLookup": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.MachineLookup(ctx, cipherwire.MachineLookupRequest{}, true)
			return err
		}},
		"Pending": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.Pending(ctx, "sjawhar")
			return err
		}},
		"PendingPage": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.PendingPage(ctx, "sjawhar", ciphercontrol.PendingPage{Limit: 1})
			return err
		}},
		"PendingCount": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.PendingCount(ctx, "sjawhar", "")
			return err
		}},
		"Grants": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.Grants(ctx, "sjawhar")
			return err
		}},
		"MachineLogins": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.MachineLogins(ctx, "sjawhar")
			return err
		}},
		"SignIns": {false, func(ctx context.Context, c *ciphercontrol.Approver) error {
			_, err := c.SignIns(ctx, "sjawhar")
			return err
		}},
	} {
		for answer, status := range map[string]int{"done": http.StatusOK, "refused": http.StatusConflict, "no answer": 0} {
			t.Run(name+" "+answer, func(t *testing.T) {
				client := over("http://broker.example", tokenFile(t, "account-token"), answeringTransport{status})
				done := status == http.StatusOK
				accesslog.HandlerFunc("/broker", func(_ http.ResponseWriter, r *http.Request) {
					if err := call.send(r.Context(), client); (err == nil) != done {
						t.Errorf("the broker answered %d: %v", status, err)
					}
					if got, want := accesslog.TimingOf(r.Context()).Unbounded(), done && call.writes; got != want {
						t.Errorf("the later waits of the request have no bound: %t, want %t", got, want)
					}
					if !accesslog.TimingOf(r.Context()).CalledOutside() {
						t.Error("the call to the broker is not noted")
					}
				}, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/broker", nil))
			})
		}
	}
}
