package ghrename_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/nats-io/nats.go"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

const bandSecret = "ghrename-band-secret"

func TestAFormerNameCopyInTheRelayBandIsRefusedAndItsOriginalStoredOnce(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatalf("connect the publisher's client: %v", err)
	}
	t.Cleanup(client.Close)
	renames, err := ghrename.Parse("acme/widgets-before-its-rename=acme/widgets")
	if err != nil {
		t.Fatalf("parse the rename: %v", err)
	}
	handler := webhook.GitHubHandler(bandSecret, "@legion", "", ghrename.Publishing(client, renames, logging.New("ghrename-band")), nil, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil))
	deliver := func(key, body string) *httptest.ResponseRecorder {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(bandSecret))
		mac.Write([]byte(body))
		request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
		request.Header.Set("X-GitHub-Delivery", key)
		request.Header.Set("X-GitHub-Event", "push")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	push := func(pad int) string {
		third := pad / 3
		pads := [3]string{strings.Repeat("m", third), strings.Repeat("m", third), strings.Repeat("m", pad-2*third)}
		return `{"ref":"refs/heads/main","after":"abcdef1234567890","before":"` + pads[0] +
			`","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},"head_commit":{"message":"band"},"pusher":{"name":"tester"},"sender":{"login":"` + pads[1] +
			`"},"compare":"https://example.com/` + pads[2] + `"}`
	}
	const current, former = "notifications.github.acme.widgets.>", "notifications.github.acme.widgets-before-its-rename.>"

	const calibrationPad = 3 * 64
	if answer := deliver("band-"+id.New(), push(calibrationPad)); answer.Code != http.StatusOK {
		t.Fatalf("the calibration delivery: status %d, body %.300s; want 200", answer.Code, answer.Body.String())
	}
	if originals, copies := storedOn(t, client, current), storedOn(t, client, former); originals != 1 || copies != 1 {
		t.Fatalf("UNKNOWN: the calibration stored %d messages under the current name and %d under the former, want one of each", originals, copies)
	}
	calibrated := lastStoredOn(t, client, current)
	room := limit - bus.RelayFrameHeaderBytes(calibrated.Subject)
	body := push(calibrationPad + room - len(calibrated.Data))
	key := "band-" + id.New()
	for _, attempt := range []string{"the band delivery", "its redelivery"} {
		answer := deliver(key, body)
		if answer.Code != http.StatusUnprocessableEntity || !strings.Contains(answer.Body.String(), "which reaches a session in a relay frame of") || !strings.Contains(answer.Body.String(), "max payload of 4096 bytes") {
			t.Errorf("%s: status %d, body %.300s; want 422 refusing the former name's copy for its relay frame against the max payload of %d", attempt, answer.Code, answer.Body.String(), limit)
		}
		if originals := storedOn(t, client, current); originals != 2 {
			t.Errorf("after %s the current name holds %d messages, want 2: the calibration's and one original of the band delivery", attempt, originals)
		}
		if copies := storedOn(t, client, former); copies != 1 {
			t.Errorf("after %s the former name holds %d messages, want 1: the calibration's copy, and none of the band delivery's", attempt, copies)
		}
	}
	if original := lastStoredOn(t, client, current); len(original.Data) != room {
		t.Errorf("the band delivery's original holds %d bytes, want the %d its relay frame leaves on %s: the calibration does not measure the normalizer", len(original.Data), room, original.Subject)
	}
}

func storedOn(t *testing.T, client *bus.Client, filter string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream's count on %s: %v", filter, err)
	}
	var count uint64
	for _, n := range info.State.Subjects {
		count += n
	}
	return count
}

func lastStoredOn(t *testing.T, client *bus.Client, filter string) *nats.RawStreamMsg {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, filter, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the newest message on %s: %v", filter, err)
	}
	return stored
}
