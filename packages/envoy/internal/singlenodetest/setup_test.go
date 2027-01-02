//go:build onemachine

package singlenodetest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	listenerURL = "http://127.0.0.1:9020"
	hubURL      = "nats://127.0.0.1:4222"
	monitorURL  = "http://127.0.0.1:8222"

	upBound    = 15 * time.Minute
	readyBound = 2 * time.Minute
)

type setup struct {
	imageTag string
	files    []string
}

// TestTheOneMachineSetup starts the setup with Docker Compose on a machine that holds none.
func TestTheOneMachineSetup(t *testing.T) {
	tag := os.Getenv("ONE_MACHINE_IMAGE_TAG")
	require.NotEmpty(t, tag, "ONE_MACHINE_IMAGE_TAG names the Envoy image of this checkout")
	earlier := setup{imageTag: tag, files: []string{"testdata/earlier.compose.yml"}}
	current := setup{imageTag: tag}
	t.Cleanup(func() {
		current.keepLogs(t)
		current.compose(t, "down", "--volumes")
	})

	earlier.compose(t, "up", "-d", "--wait")
	require.False(t, syncsEachWrite(t), "the earlier setup already writes each message to disk, so the move shows nothing")
	register(t, "ses_sender", "ses_receiver")

	t.Run("move-in-place", func(t *testing.T) {
		send(t, "before the move")
		current.compose(t, "up", "-d", "--wait")
		require.True(t, syncsEachWrite(t), "NATS answers a write before it is on disk")
		receive(t, "before the move")
	})
	t.Run("message", func(t *testing.T) {
		send(t, "to a running session")
		receive(t, "to a running session")
	})
	t.Run("second-up", func(t *testing.T) {
		send(t, "before the second up")
		current.compose(t, "up", "-d", "--wait")
		logs := current.compose(t, "logs", "--no-log-prefix", "buckets")
		for _, bucket := range []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions"} {
			require.Contains(t, logs, bucket+" present at 1 copies with its own configuration: left as it is")
		}
		receive(t, "before the second up")
	})
	t.Run("docker-restart", func(t *testing.T) {
		send(t, "before Docker stopped")
		started := hubStart(t)
		command(t, upBound, "sudo", "-n", "systemctl", "restart", "docker")
		eventually(t, "the setup runs again after Docker's restart", func(ctx context.Context) error {
			if now, err := readHubStart(ctx); err != nil || now == started {
				return fmt.Errorf("NATS still runs from %s, or does not answer: %w", started, err)
			}
			_, err := get(ctx, listenerURL+"/readyz")
			return err
		})
		require.True(t, syncsEachWrite(t), "NATS lost its settings file with Docker's restart")
		receive(t, "before Docker stopped")
		send(t, "after Docker's restart")
		receive(t, "after Docker's restart")
	})
}

func (s setup) compose(t *testing.T, args ...string) string {
	t.Helper()
	all := []string{"compose", "-f", filepath.Join(composeDir, "single-node.compose.yml")}
	for _, file := range s.files {
		all = append(all, "-f", file)
	}
	return command(t, upBound, "env", append([]string{"ENVOY_IMAGE_TAG=" + s.imageTag, "ENVOY_MACHINE_ID=one-machine", "docker"}, append(all, args...)...)...)
}

func (s setup) keepLogs(t *testing.T) {
	t.Helper()
	dir := os.Getenv("ONE_MACHINE_EVIDENCE_DIR")
	if dir == "" {
		return
	}
	for name, args := range map[string][]string{"compose.log": {"logs", "--timestamps"}, "compose-config.json": {"config", "--format", "json"}} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(s.compose(t, args...)), 0o600))
	}
}

func command(t *testing.T, bound time.Duration, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), bound)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	require.NoError(t, err, "%s %s:\n%s", name, strings.Join(args, " "), out)
	return string(out)
}

func eventually(t *testing.T, what string, try func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), readyBound)
	defer cancel()
	for {
		err := try(ctx)
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: not within %s: %v", what, readyBound, err)
		case <-time.After(time.Second):
		}
	}
}

func answer(ctx context.Context, method, url string, body any) ([]byte, error) {
	var sent io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		sent = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, sent)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s %s answered %d: %s", method, url, resp.StatusCode, got)
	}
	return got, nil
}

func get(ctx context.Context, url string) ([]byte, error) {
	return answer(ctx, http.MethodGet, url, nil)
}

func syncsEachWrite(t *testing.T) bool {
	t.Helper()
	data, err := get(t.Context(), monitorURL+"/varz")
	require.NoError(t, err)
	var varz struct {
		JetStream struct {
			Config struct {
				SyncAlways bool `json:"sync_always"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	require.NoError(t, json.Unmarshal(data, &varz))
	return varz.JetStream.Config.SyncAlways
}

func readHubStart(ctx context.Context) (string, error) {
	data, err := get(ctx, monitorURL+"/varz")
	if err != nil {
		return "", err
	}
	var varz struct {
		Start string `json:"start"`
	}
	return varz.Start, json.Unmarshal(data, &varz)
}

func hubStart(t *testing.T) string {
	t.Helper()
	start, err := readHubStart(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, start)
	return start
}

func register(t *testing.T, sessions ...string) {
	t.Helper()
	for _, session := range sessions {
		body := listenerwire.SubscribeRequest{
			SessionID: session, Dir: "/work", Topics: []string{"notifications.agent." + session}, Title: session,
			Capabilities: []string{}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true},
		}
		eventually(t, "the registration of "+session, func(ctx context.Context) error {
			_, err := answer(ctx, http.MethodPost, listenerURL+"/v1/interests/subscribe", body)
			return err
		})
	}
}

func send(t *testing.T, message string) {
	t.Helper()
	body := listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Source: "agent", SourceSession: "ses_sender", Message: message},
		TargetSession: "ses_receiver",
	}
	_, err := answer(t.Context(), http.MethodPost, listenerURL+"/v1/messages/send", body)
	require.NoError(t, err)
}

func receive(t *testing.T, message string) {
	t.Helper()
	conn, err := nats.Connect(hubURL)
	require.NoError(t, err)
	defer conn.Close()
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	name, ok := bus.SessionConsumerName("ses_receiver")
	require.True(t, ok)
	consumer, err := js.Consumer(t.Context(), bus.Stream, name)
	require.NoError(t, err, "the consumer of ses_receiver")
	msg, err := consumer.Next(jetstream.FetchMaxWait(readyBound))
	require.NoError(t, err, "ses_receiver got no message")
	require.Contains(t, string(msg.Data()), message)
	require.NoError(t, msg.DoubleAck(t.Context()))
}
