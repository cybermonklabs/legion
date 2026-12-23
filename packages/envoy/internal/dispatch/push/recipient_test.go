package push

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
)

func TestSenderSkipsADeviceThatChangedHands(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	device := f.device(canonical, 0)
	f.pass()
	f.ask("For this login only?")
	f.reconcile()
	const newLogin = "other@example.test"
	f.exec(`insert into people (email, last_request_at) values ($1, $2)`, newLogin, f.clock.Now())
	// Move the device without the store's normal delivery cleanup to test the sender's own fence.
	f.exec(`update push_subscriptions set login = $1 where endpoint = $2`, newLogin, device.Endpoint)
	f.send()
	f.requests(0)
}

func TestSenderRefusesAStoredEndpointAfterTheOriginIsRemoved(t *testing.T) {
	t.Parallel()
	f := newSenderTest(t)
	device := f.device(canonical, 0)
	f.pass()
	f.ask("The deployment no longer allows the local push service?")
	f.reconcile()
	cfg := f.config()
	cfg.EndpointOrigins = nil
	var output bytes.Buffer
	cfg.Logger = slog.New(slog.NewTextHandler(&output, nil))
	f.sender = NewSender(cfg)
	f.send()
	f.requests(0)
	lines := output.String()
	digest := sha256.Sum256([]byte(device.Endpoint))
	if !strings.Contains(lines, "status=400") || !strings.Contains(lines, "host=127.0.0.1") ||
		!strings.Contains(lines, base64.RawURLEncoding.EncodeToString(digest[:])) || strings.Contains(lines, device.Endpoint) {
		t.Fatal("endpoint refusal should report a 400 with its safe identifier and host")
	}
}
