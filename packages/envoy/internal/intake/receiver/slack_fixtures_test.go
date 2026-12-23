package receiver_test

//ci:reads packages/envoy/scripts/fixtures/slack/event_callback.json TestTheReceiverReadsSignedSlackFixtures os.ReadFile reads the shared published Slack body

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/stretchr/testify/require"
)

func TestTheReceiverReadsSignedSlackFixtures(t *testing.T) {
	t.Parallel()
	vector, err := os.ReadFile("testdata/slack/signing-vector.json")
	require.NoError(t, err)
	var signature struct {
		Secret    string `json:"signing_secret"`
		Timestamp string `json:"x_slack_request_timestamp"`
		Body      string `json:"body"`
		Signature string `json:"x_slack_signature"`
	}
	require.NoError(t, json.Unmarshal(vector, &signature))
	seconds, err := strconv.ParseInt(signature.Timestamp, 10, 64)
	require.NoError(t, err)
	require.True(t, verify.Slack(signature.Secret, []byte(signature.Body), signature.Timestamp, signature.Signature, time.Unix(seconds, 0)))
	rig, served := realReceiver(t, nil)
	_, here, _, _ := runtime.Caller(0)
	body, err := os.ReadFile(testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "slack", "event_callback.json")))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	d, err := delivery.Read(testnats.Context(t), intaketest.Take(t, rig.JS, delivery.Slack, 1)[0], nil)
	require.NoError(t, err)
	require.Equal(t, body, d.Body)
	challenge, err := os.ReadFile("testdata/slack/url_verification.json")
	require.NoError(t, err)
	var want struct {
		Challenge string `json:"challenge"`
	}
	require.NoError(t, json.Unmarshal(challenge, &want))
	answer := served.serve(intaketest.SlackRequest(t, "/webhook/slack", challenge, time.Now()))
	require.Equal(t, http.StatusOK, answer.Code)
	var got struct {
		Challenge string `json:"challenge"`
	}
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &got))
	require.Equal(t, want, got)
	require.EqualValues(t, 1, rig.Stored(t), "URL verification must not be stored")
}
