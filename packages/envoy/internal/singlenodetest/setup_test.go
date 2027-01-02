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

// setup is the override files with which Compose starts single-node.compose.yml.
type setup []string

// TestTheOneMachineSetup starts the setup with Docker Compose on a machine that holds none.
// scripts/e2e/one-machine-setup.sh runs it, keeps the containers' logs and removes the setup.
func TestTheOneMachineSetup(t *testing.T) {
	require.NotEmpty(t, os.Getenv("ENVOY_IMAGE_TAG"), "ENVOY_IMAGE_TAG names the Envoy image of this checkout")
	current := setup{"testdata/limits.compose.yml"}
	earlier := setup{"testdata/limits.compose.yml", "testdata/earlier.compose.yml"}

	earlier.compose(t, "up", "-d", "--wait")
	require.False(t, readHub(t).syncsEachWrite, "the earlier setup already forces each message to disk, so the move shows nothing")
	register(t, sender)
	register(t, receiver)

	for _, c := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"move-in-place", func(t *testing.T) {
			send(t, "before the move")
			current.compose(t, "up", "-d", "--wait")
			require.True(t, readHub(t).syncsEachWrite, "NATS answers a write before it is on disk")
			attend(t).receive(t, "before the move")
		}},
		{"stores", func(t *testing.T) {
			current.compose(t, "run", "--rm", "--no-deps", "stores", "topology", "check", "--servers="+hubURL,
				"--seed-file=/run/envoy/stores-seed/stores.seed", "--set=one", "--copies=1", "--max-store-bytes=1073741824")
		}},
		{"second-up", func(t *testing.T) {
			send(t, "before the second up")
			before, second := readHub(t), time.Now().UTC().Format(time.RFC3339Nano)
			current.compose(t, "up", "-d", "--wait")
			require.Equal(t, before, readHub(t), "the second up started NATS anew")
			log := current.compose(t, "logs", "--no-log-prefix", "--since", second, "buckets")
			for _, bucket := range []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions"} {
				require.Equal(t, 1, strings.Count(log, bucket+" present at 1 copies with its own configuration: left as it is"), "the second up says once of %s that it left it as it is:\n%s", bucket, log)
			}
			require.Contains(t, current.compose(t, "logs", "--no-log-prefix", "init"), "kept /run/envoy/stores-seed/stores.seed")
			attend(t).receive(t, "before the second up")
		}},
		{"docker-restart", func(t *testing.T) {
			send(t, "before Docker stopped")
			before := readHub(t)
			command(t, upBound, "sudo", "-n", "systemctl", "restart", "docker")
			eventually(t, "the setup runs again after Docker's restart", func(ctx context.Context) error {
				if now, err := askHub(ctx); err != nil || now.start == before.start {
					return fmt.Errorf("NATS still runs from %s, or does not answer: %w", before.start, err)
				}
				_, err := answer(ctx, http.MethodGet, listenerURL+"/readyz", nil)
				return err
			})
			require.True(t, readHub(t).syncsEachWrite, "NATS lost its settings file with Docker's restart")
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
	for _, file := range s {
		all = append(all, "-f", file)
	}
	return command(t, upBound, "docker", append(all, args...)...)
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

type runningHub struct {
	start          string
	syncsEachWrite bool
}

func askHub(ctx context.Context) (runningHub, error) {
	data, err := answer(ctx, http.MethodGet, monitorURL+"/varz", nil)
	if err != nil {
		return runningHub{}, err
	}
	var varz struct {
		Start     string `json:"start"`
		JetStream struct {
			Config struct {
				SyncAlways bool `json:"sync_always"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	err = json.Unmarshal(data, &varz)
	return runningHub{start: varz.Start, syncsEachWrite: varz.JetStream.Config.SyncAlways}, err
}

func readHub(t *testing.T) runningHub {
	t.Helper()
	hub, err := askHub(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, hub.start)
	return hub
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
			defer func() { session.frames <- string(msg.Data) }()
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
