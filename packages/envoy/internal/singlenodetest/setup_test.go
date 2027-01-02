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
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	listenerURL = "http://127.0.0.1:9020"
	hubURL      = "nats://127.0.0.1:4222"
	monitorURL  = "http://127.0.0.1:8222"

	sender   = "ses_sender"
	receiver = "ses_receiver"

	upBound    = 15 * time.Minute
	readyBound = 2 * time.Minute
)

type setup struct {
	imageTag string
	files    []string
}

// TestTheOneMachineSetup starts the setup with Docker Compose on a machine that holds none.
// scripts/e2e/one-machine-setup.sh runs it, keeps the containers' logs and removes the setup.
func TestTheOneMachineSetup(t *testing.T) {
	tag := os.Getenv("ONE_MACHINE_IMAGE_TAG")
	require.NotEmpty(t, tag, "ONE_MACHINE_IMAGE_TAG names the Envoy image of this checkout")
	current := setup{imageTag: tag, files: []string{"testdata/limits.compose.yml"}}
	earlier := setup{imageTag: tag, files: append([]string{"testdata/earlier.compose.yml"}, current.files...)}

	earlier.compose(t, "up", "-d", "--wait")
	require.False(t, syncsEachWrite(t), "the earlier setup already forces each message to disk, so the move shows nothing")
	register(t, sender)
	register(t, receiver)

	for _, c := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"move-in-place", func(t *testing.T) {
			send(t, "before the move")
			current.compose(t, "up", "-d", "--wait")
			require.True(t, syncsEachWrite(t), "NATS answers a write before it is on disk")
			attend(t).receive(t, "before the move")
		}},
		{"stores", func(t *testing.T) {
			current.compose(t, "run", "--rm", "--no-deps", "stores", "topology", "check", "--servers="+hubURL,
				"--seed-file=/run/envoy/stores-seed/stores.seed", "--set=one", "--copies=1", "--max-store-bytes=1073741824")
		}},
		{"message", func(t *testing.T) {
			session := attend(t)
			send(t, "to a running session")
			session.receive(t, "to a running session")
		}},
		{"second-up", func(t *testing.T) {
			send(t, "before the second up")
			started, before := hubStart(t), current.bucketLog(t)
			current.compose(t, "up", "-d", "--wait")
			require.Equal(t, started, hubStart(t), "the second up started NATS anew")
			after := current.bucketLog(t)
			for _, bucket := range []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions"} {
				kept := bucket + " present at 1 copies with its own configuration: left as it is"
				require.Equal(t, strings.Count(before, kept)+1, strings.Count(after, kept), "the second up says once of %s that it left it as it is:\n%s", bucket, after)
			}
			require.Contains(t, current.compose(t, "logs", "--no-log-prefix", "init"), "kept /run/envoy/stores-seed/stores.seed")
			attend(t).receive(t, "before the second up")
		}},
		{"docker-restart", func(t *testing.T) {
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
			session := attend(t)
			session.receive(t, "before Docker stopped")
			send(t, "after Docker's restart")
			session.receive(t, "after Docker's restart")
		}},
	} {
		if !t.Run(c.name, c.run) {
			return
		}
	}
}

func (s setup) compose(t *testing.T, args ...string) string {
	t.Helper()
	all := []string{"compose", "-f", filepath.Join(composeDir, "single-node.compose.yml")}
	for _, file := range s.files {
		all = append(all, "-f", file)
	}
	return command(t, upBound, "env", append([]string{"ENVOY_IMAGE_TAG=" + s.imageTag, "ENVOY_MACHINE_ID=one-machine", "docker"}, append(all, args...)...)...)
}

func (s setup) bucketLog(t *testing.T) string {
	t.Helper()
	return s.compose(t, "logs", "--no-log-prefix", "buckets")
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

func register(t *testing.T, session string) {
	t.Helper()
	body := listenerwire.SubscribeRequest{
		SessionID: session, Dir: "/work", Topics: []string{"notifications.agent." + session}, Title: session,
		Capabilities: []string{}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true},
	}
	eventually(t, "the registration of "+session, func(ctx context.Context) error {
		_, err := answer(ctx, http.MethodPost, listenerURL+"/v1/interests/subscribe", body)
		return err
	})
}

func send(t *testing.T, message string) {
	t.Helper()
	body := listenerwire.SendRequest{
		MessageBody:   listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: message},
		TargetSession: receiver,
	}
	_, err := answer(t.Context(), http.MethodPost, listenerURL+"/v1/messages/send", body)
	require.NoError(t, err)
}

type attending struct {
	frames chan string
}

func attend(t *testing.T) attending {
	t.Helper()
	conn, err := nats.Connect(hubURL)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	session := attending{frames: make(chan string, 64)}
	_, err = conn.Subscribe(bus.DeliverSubject(receiver), func(msg *nats.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "" {
			session.frames <- string(msg.Data)
		}
		_ = msg.Respond([]byte(bus.RelayReplyDone))
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	register(t, receiver)
	return session
}

func (a attending) receive(t *testing.T, message string) {
	t.Helper()
	late := time.After(readyBound)
	for {
		select {
		case frame := <-a.frames:
			if strings.Contains(frame, message) {
				return
			}
			t.Logf("%s got another message first: %s", receiver, frame)
		case <-late:
			t.Fatalf("the listener sent %s no message %q within %s", receiver, message, readyBound)
		}
	}
}
