package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestADeliveryFailureDoesNotDiscloseItsCredentials(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	d := f.device(canonical, 0)
	f.pass()
	cfg := f.config()
	var output bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&output, nil))
	cfg.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("a transport reported %s with %s", r.URL, r.Header.Get("Authorization"))
	})}
	f.sender = NewSender(cfg)
	f.ask("Fail the push without logging the device credentials?")
	f.reconcile()
	_, err := f.sender.sendDue(f.ctx, f.waiting)
	lines := output.String()
	if err != nil {
		lines += err.Error()
	}
	digest := sha256.Sum256([]byte(d.Endpoint))
	if !strings.Contains(lines, base64.RawURLEncoding.EncodeToString(digest[:])) || !strings.Contains(lines, "host=127.0.0.1") {
		t.Fatal("failure did not record the subscription digest and push-service host")
	}
	for _, secret := range []string{d.Endpoint, d.P256dh, d.Auth, "vapid t="} {
		if strings.Contains(lines, secret) {
			t.Fatal("push delivery failure disclosed a credential")
		}
	}
	f.requests(0)
	f.sender = NewSender(f.config())
	f.clock.Advance(time.Second)
	f.send()
	f.requests(1)
}

func TestDeliveryWarningReportsTheDatabaseCodeWithoutCredentials(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	d := f.device(canonical, 0)
	f.pass()
	f.ask("Report a failed check before sending?")
	cfg := f.config()
	var output bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&output, nil))
	cfg.atWaitsRead(1, func(context.Context, store.Queryer, func() ([]WaitingPair, error)) ([]WaitingPair, error) {
		return nil, &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: "unexpected device " + d.Endpoint}
	})
	f.start(cfg)
	f.clock.AwaitArmedAt(t, "retry after a failed wait check", f.clock.Now().Add(2*time.Second))
	lines := output.String()
	if !strings.Contains(lines, "could not process the push sender's deliveries") ||
		!strings.Contains(lines, `error="PostgreSQL SQLSTATE `+pgerrcode.InsufficientPrivilege+`"`) || strings.Contains(lines, d.Endpoint) {
		t.Fatal("delivery warning should give the PostgreSQL code without a credential")
	}
	f.requests(0)
}
