package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

func TestSlack(t *testing.T) {
	body := []byte(`{"type":"event_callback"}`)
	now := time.Unix(1_700_000_000, 0)
	timestamp := func(offset time.Duration) string { return fmt.Sprintf("%d", now.Add(offset).Unix()) }
	current, old := timestamp(0), timestamp(-10*time.Minute)
	oldEdge, newEdge := timestamp(-300*time.Second), timestamp(300*time.Second)
	tooOld, tooNew := timestamp(-301*time.Second), timestamp(301*time.Second)
	sign := func(secret, ts string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(fmt.Sprintf("v0:%s:%s", ts, string(body))))
		return "v0=" + hex.EncodeToString(mac.Sum(nil))
	}
	for _, tc := range []struct {
		name, secret, timestamp, signature string
		want                               bool
	}{
		{name: "no secret, a signature made with the empty key", timestamp: current, signature: sign("", current)},
		{name: "control: a secret and its signature", secret: "secret", timestamp: current, signature: sign("secret", current), want: true},
		{name: "control: another secret's signature", secret: "wrong", timestamp: current, signature: sign("secret", current)},
		{name: "control: a secret and a bad digest", secret: "secret", timestamp: current, signature: "v0=deadbeef"},
		{name: "control: a secret and no signature", secret: "secret", timestamp: current},
		{name: "control: a stale timestamp, signed over that timestamp", secret: "secret", timestamp: old, signature: sign("secret", old)},
		{name: "signed 300 seconds ago", secret: "secret", timestamp: oldEdge, signature: sign("secret", oldEdge), want: true},
		{name: "signed 300 seconds ahead", secret: "secret", timestamp: newEdge, signature: sign("secret", newEdge), want: true},
		{name: "signed 301 seconds ago", secret: "secret", timestamp: tooOld, signature: sign("secret", tooOld)},
		{name: "signed 301 seconds ahead", secret: "secret", timestamp: tooNew, signature: sign("secret", tooNew)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Slack(tc.secret, body, tc.timestamp, tc.signature, now)
			t.Logf("Slack(secret set %v, timestamp %s, signature %q) = %v", tc.secret != "", tc.timestamp, tc.signature, got)
			if got != tc.want {
				t.Fatalf("Slack(secret=%q, timestamp=%s, signature=%q) = %v, want %v", tc.secret, tc.timestamp, tc.signature, got, tc.want)
			}
		})
	}
}

func TestSlackAcceptsThePublishedSigningExample(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/signing-vector.json")
	if err != nil {
		t.Fatal(err)
	}
	var vector struct {
		Secret    string `json:"signing_secret"`
		Timestamp string `json:"x_slack_request_timestamp"`
		Body      string `json:"body"`
		Signature string `json:"x_slack_signature"`
	}
	if err := json.Unmarshal(data, &vector); err != nil {
		t.Fatal(err)
	}
	ts, err := strconv.ParseInt(vector.Timestamp, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(ts, 0)
	if !Slack(vector.Secret, []byte(vector.Body), vector.Timestamp, vector.Signature, now) {
		t.Fatal("Slack's published signature was refused")
	}
	if Slack(vector.Secret, []byte(vector.Body+"x"), vector.Timestamp, vector.Signature, now) {
		t.Fatal("Slack's signature accepted a changed body")
	}
}
