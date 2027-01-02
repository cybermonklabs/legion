package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

const (
	webhookGitHubRoute = "github"
	webhookSlackEvent  = "slack"

	webhookSlackTeam    = "T0LOADGEN"
	webhookSlackChannel = "C0LOADGEN"
)

func (d webhookDraw) route() string {
	if d.event == webhookSlackEvent {
		return webhookSlackEvent
	}
	return webhookGitHubRoute
}

func (d webhookDraw) deliveryID() string {
	if d.event == webhookSlackEvent {
		return "Ev" + strings.ToUpper(d.sha("slack event")[:20])
	}
	return d.guid()
}

func webhookSlackBody(d webhookDraw) ([]byte, error) {
	stamp := fmt.Sprintf("%d.%06d", d.at.Unix(), d.seq%1_000_000)
	return json.Marshal(map[string]any{
		"type": "event_callback", "team_id": webhookSlackTeam, "api_app_id": "A0LOADGEN", "event_id": d.deliveryID(), "event_time": d.at.Unix(),
		"event": map[string]any{"type": "message", "user": "U0LOADGEN", "text": "loadgen message " + strconv.FormatInt(d.seq, 10),
			"ts": stamp, "event_ts": stamp, "channel": webhookSlackChannel, "channel_type": "channel", "team": webhookSlackTeam},
	})
}

func signSlack(req *http.Request, secret string, body []byte, now time.Time) {
	stamp := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Slackbot 1.0 (loadgen)")
	req.Header.Set("X-Slack-Request-Timestamp", stamp)
	req.Header.Set("X-Slack-Signature", verify.SlackSignature(secret, stamp, body))
}

func checkSlackRate(route, secretFile string, rate float64) error {
	switch {
	case route == "" && secretFile == "" && rate == 0:
		return nil
	case route == "" || secretFile == "":
		return errors.New("-slack-listener, -slack-secret-file and -slack-rate are given together: the Slack route, the secret that signs its events and how many a second")
	case math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0:
		return fmt.Errorf("-slack-rate must be a number above 0, not %g", rate)
	}
	return nil
}
