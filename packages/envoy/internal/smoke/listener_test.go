//go:build smoke

// Package smoke exercises the Envoy listener image against a disposable NATS server.
// Bazel loads both images from the test's inputs. Direct go test uses the image named by
// ENVOY_SMOKE_IMAGE and the digest-pinned NATS image used by the hub.
package smoke

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// capped limits a smoke container to cpus CPUs and mib MiB, as every container the repository's
// tests start is capped on a shared host. NATS holds the smoke's few messages; the listener serves
// one client.
func capped(cpus, mib int64) testcontainers.CustomizeRequestOption {
	return testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
		hostConfig.NanoCPUs = cpus * 1_000_000_000
		hostConfig.Memory = mib << 20
	})
}

// failInContainer ends the test with the container's state and output beside its message: an exec
// into a container that stopped answers only that it stopped, and those say why. It reads them past
// ctx's end, since the test's deadline can be what ended the exec.
func failInContainer(t *testing.T, ctx context.Context, c testcontainers.Container, format string, args ...any) {
	t.Helper()
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if state, err := c.State(read); err != nil {
		t.Logf("read the container's state: %v", err)
	} else {
		t.Logf("the container is %s, exit code %d, out of memory %t, error %q", state.Status, state.ExitCode, state.OOMKilled, state.Error)
	}
	if logs, err := c.Logs(read); err != nil {
		t.Logf("read the container's output: %v", err)
	} else {
		printed, err := io.ReadAll(logs)
		if closeErr := logs.Close(); closeErr != nil {
			t.Logf("close the container's output: %v", closeErr)
		}
		t.Logf("the container's output (read error %v):\n%s", err, printed)
	}
	t.Fatalf(format, args...)
}

func TestSmoke(t *testing.T) {
	t.Parallel()
	image := smokeImage(t)
	net, natsC := startSmokeNATS(t)
	natsURL, err := natsC.ConnectionString(t.Context())
	if err != nil {
		t.Fatalf("NATS connection string: %v", err)
	}
	// The listener copies buckets; it does not create them.
	bustest.ProvisionURL(t, natsURL, 1)
	baseURL, listener := startSmokeListener(t, net, image)

	t.Run("notices", func(t *testing.T) {
		assertImageNotices(t, listener)
	})

	t.Run("healthz", func(t *testing.T) {
		resp, err := http.Get(baseURL + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /healthz: got %d, want %d", resp.StatusCode, http.StatusOK)
		}

		var body map[string]interface{}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode /healthz: %v", err)
		}

		status, ok := body["status"].(string)
		if !ok {
			t.Fatal("/healthz missing 'status' field")
		}
		if status != "healthy" {
			t.Errorf("/healthz status=%q, want 'healthy'", status)
		}
	})

	t.Run("metrics", func(t *testing.T) {
		resp, err := http.Get(baseURL + "/metrics")
		if err != nil {
			t.Fatalf("GET /metrics: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /metrics: got %d, want %d", resp.StatusCode, http.StatusOK)
		}
		assertStartupMetrics(t, resp.Body)
	})

	t.Run("sessions_require_bearer", func(t *testing.T) {
		resp, err := http.Get(baseURL + "/v1/sessions")
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET /v1/sessions without a bearer: got %d, want %d", resp.StatusCode, http.StatusUnauthorized)
		}
	})

	t.Run("sessions", func(t *testing.T) {
		if sessions := listSmokeSessions(t, baseURL); len(sessions) != 0 {
			t.Errorf("GET /v1/sessions before registration: got %d sessions, want none", len(sessions))
		}
	})

	t.Run("subscribe_and_verify", func(t *testing.T) {
		// No port: this listener delivers nothing to a session's port and refuses a registration
		// that names one (subscribeHandler). A session is registered only with a consumer of its
		// own, which the delivery field asks for, and a notifications.team.<name> topic is one
		// the stream stores: the route leaves out of the row a notifications. topic that neither
		// this build nor the deployed stream captures, with a warning naming it, since nothing
		// would be delivered on it.
		subBody := `{"session_id":"ses_smoke_test","topics":["notifications.team.smoke"],"port":0,"self_subscribed":true,"delivery":{"consumer":true,"epoch":"smoke"}}`
		resp, err := apiRequest(http.MethodPost, baseURL+"/v1/interests/subscribe", subBody)
		if err != nil {
			t.Fatalf("POST /v1/interests/subscribe: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /v1/interests/subscribe: got %d, want %d", resp.StatusCode, http.StatusOK)
		}

		sessions := listSmokeSessions(t, baseURL)
		if len(sessions) != 1 || sessions[0].SessionID != "ses_smoke_test" {
			t.Errorf("GET /v1/sessions after registration: got %+v, want only ses_smoke_test", sessions)
		}
	})
}

func assertImageNotices(t *testing.T, listener testcontainers.Container) {
	t.Helper()
	const combined = "/usr/share/doc/legion/THIRD_PARTY_NOTICES"
	const web = "/srv/dispatch-web/THIRD_PARTY_NOTICES.txt"

	licensePath := "../dispatch/writingcheck/plainwords/skill/LICENSE"
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		path := os.Getenv("ENVOY_SMOKE_EMBEDDED_LICENSE")
		if path == "" {
			t.Fatal("Bazel did not set ENVOY_SMOKE_EMBEDDED_LICENSE to the license runfile")
		}
		licensePath = filepath.Join(root, path)
	}
	license, err := os.ReadFile(licensePath)
	if err != nil || len(bytes.TrimSpace(license)) == 0 {
		t.Fatalf("read nonempty embedded license %s: %v", licensePath, err)
	}
	for _, path := range []string{combined, web} {
		reader, err := listener.CopyFileFromContainer(t.Context(), path)
		if err != nil {
			failInContainer(t, t.Context(), listener, "copy image notices %s: %v", path, err)
		}
		data, err := io.ReadAll(reader)
		if err := errors.Join(err, reader.Close()); err != nil {
			t.Fatalf("read image notices %s: %v", path, err)
		}
		found := false
		for line := range bytes.Lines(data) {
			if text, ok := bytes.CutPrefix(line, []byte("License: ")); ok && len(bytes.TrimSpace(text)) != 0 {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("image notices %s have no License section", path)
		}
		if path == combined && !bytes.Contains(data, license) {
			t.Errorf("image notices %s omit the embedded license text", path)
		}
	}
}

// assertStartupMetrics reads the Prometheus type declarations and the two unlabelled gauge
// samples we expect on an empty listener. The counter has no series until a message arrives.
func assertStartupMetrics(t *testing.T, body io.Reader) {
	t.Helper()
	types := map[string]string{
		"envoy_messages_received_total": "counter",
		"envoy_active_sessions":         "gauge",
		"envoy_active_interests":        "gauge",
	}
	zeroGauges := map[string]bool{
		"envoy_active_sessions":  false,
		"envoy_active_interests": false,
	}
	seenTypes := make(map[string]bool, len(types))
	scan := bufio.NewScanner(body)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
			if want, ok := types[fields[2]]; ok {
				if seenTypes[fields[2]] {
					t.Errorf("/metrics repeats TYPE for %s", fields[2])
				}
				seenTypes[fields[2]] = true
				if fields[3] != want {
					t.Errorf("/metrics type of %s = %s, want %s", fields[2], fields[3], want)
				}
			}
		}
		if len(fields) == 0 {
			continue
		}
		seen, gauge := zeroGauges[fields[0]]
		if !gauge {
			continue
		}
		if seen {
			t.Errorf("/metrics repeats sample for %s", fields[0])
		}
		if len(fields) != 2 {
			t.Fatalf("/metrics malformed sample: %q", scan.Text())
		}
		if value, err := strconv.ParseFloat(fields[1], 64); err != nil || value != 0 {
			t.Errorf("/metrics sample %s = %q, want 0", fields[0], fields[1])
		}
		zeroGauges[fields[0]] = true
	}
	if err := scan.Err(); err != nil {
		t.Fatalf("read /metrics: %v", err)
	}
	for name := range types {
		if !seenTypes[name] {
			t.Errorf("/metrics missing TYPE for %s", name)
		}
	}
	for name, seen := range zeroGauges {
		if !seen {
			t.Errorf("/metrics missing sample for %s", name)
		}
	}
}

func listSmokeSessions(t *testing.T, baseURL string) []listenerwire.SessionInfo {
	t.Helper()
	resp, err := apiRequest(http.MethodGet, baseURL+"/v1/sessions", "")
	if err != nil {
		t.Fatalf("GET /v1/sessions: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/sessions: got %d, want %d", resp.StatusCode, http.StatusOK)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /v1/sessions: %v", err)
	}
	var sessions []listenerwire.SessionInfo
	if err := json.Unmarshal(body, &sessions); err != nil {
		t.Fatalf("decode /v1/sessions: %v", err)
	}
	if sessions == nil {
		t.Fatal("GET /v1/sessions: want a JSON array, not null")
	}
	return sessions
}

// smokeImage returns the already-built image. In Bazel it names the loader's tag; direct
// go test must be given the image explicitly.
func smokeImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("ENVOY_SMOKE_IMAGE")
	if image == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel did not set ENVOY_SMOKE_IMAGE to the declared image tag")
		}
		t.Fatal("ENVOY_SMOKE_IMAGE is unset, and this test never builds the image itself.\n" +
			"From the repository root:\n" +
			"  img=$(docker buildx build --load -q " +
			"-f packages/envoy/docker/Dockerfile .)\n" +
			"then, in packages/envoy:\n" +
			"  ENVOY_SMOKE_IMAGE=$img go test -tags smoke -v ./internal/smoke/\n" +
			"`-q` prints the image id, and go's test cache keys on the value of this variable, " +
			"so rebuilding re-runs the test. A fixed tag would replay a cached PASS against an " +
			"image that had since changed.")
	}
	return image
}

const smokeNATSURL = "nats://nats:4222"

// startSmokeNATS gives each test a fresh JetStream server and a private container network.
func startSmokeNATS(t *testing.T, options ...testcontainers.ContainerCustomizer) (*testcontainers.DockerNetwork, *tcnats.NATSContainer) {
	t.Helper()
	ctx := context.Background()

	image := testnats.HubImage
	if os.Getenv("TEST_SRCDIR") != "" {
		image = os.Getenv("ENVOY_SMOKE_NATS_IMAGE")
		if image == "" {
			t.Fatal("Bazel did not set ENVOY_SMOKE_NATS_IMAGE to the declared image tag")
		}
	}
	// Shared Docker network for container-to-container communication.
	net, err := network.New(ctx)
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	t.Cleanup(func() {
		if err := net.Remove(ctx); err != nil {
			t.Errorf("remove smoke network: %v", err)
		}
	})

	options = append(options, network.WithNetwork([]string{"nats"}, net), capped(1, 512))
	natsC, err := tcnats.Run(ctx, image, options...)
	testcontainers.CleanupContainer(t, natsC)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	return net, natsC
}

func startSmokeListener(t *testing.T, net *testcontainers.DockerNetwork, image string) (string, testcontainers.Container) {
	t.Helper()
	ctx := context.Background()

	listenerC, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"listener"}, net),
		capped(1, 512),
		testcontainers.WithEnv(map[string]string{
			"NATS_URLS": smokeNATSURL,
			// The listener owns ENVOY_NOTIFICATIONS on a NATS that is not its own container, as
			// every deployed listener does; without this the connect refuses it
			// (internal/bus/reach.go).
			"ENVOY_ALLOW_REMOTE_NATS": "1",
			"ENVOY_LISTEN_HOST":       "0.0.0.0",
			"ENVOY_MACHINE_ID":        "smoke-test",
			"PORT":                    "9020",
			// A non-loopback bind refuses to start without a token; the smoke
			// exercises the same bearer path a deployed listener requires.
			"ENVOY_API_TOKEN": smokeAPIToken,
		}),
		testcontainers.WithExposedPorts("9020/tcp"),
		// /healthz answers 200 from the moment the port binds: "starting" until the durable consumer
		// binds, then "healthy" (a liveness answer, docs/solutions/envoy/async-health-startup-pattern.md).
		// /v1 answers 503 "service starting" until NATS is connected and the interest and session
		// caches are warm, so the subtests below start once the body says "healthy"; a 200 alone
		// released them into that window.
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/healthz").
				WithPort("9020/tcp").
				WithStatusCodeMatcher(func(status int) bool {
					return status == http.StatusOK
				}).
				WithResponseMatcher(func(body io.Reader) bool {
					var health struct {
						Status string `json:"status"`
					}
					return json.NewDecoder(body).Decode(&health) == nil && health.Status == "healthy"
				}).
				WithStartupTimeout(60*time.Second),
		),
	)
	testcontainers.CleanupContainer(t, listenerC)
	if err != nil {
		t.Fatalf("start listener: %v", err)
	}

	host, err := listenerC.Host(ctx)
	if err != nil {
		t.Fatalf("get host: %v", err)
	}
	port, err := listenerC.MappedPort(ctx, "9020")
	if err != nil {
		t.Fatalf("get mapped port: %v", err)
	}
	return fmt.Sprintf("http://%s:%s", host, port.Port()), listenerC
}

const smokeAPIToken = "smoke-api-token"

// apiRequest calls a /v1 route with the listener's bearer; body is JSON when non-empty.
func apiRequest(method, url, body string) (*http.Response, error) {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+smokeAPIToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return http.DefaultClient.Do(req)
}
