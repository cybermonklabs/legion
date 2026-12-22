//go:build smoke

// Package smoke contains container-level smoke tests for the Envoy listener.
// Verifies critical endpoints work end-to-end with a real NATS server via testcontainers.
//
// ENVOY_SMOKE_IMAGE names the already-built listener image to run. This test never builds one:
// a build inside `go test` spends the test's deadline (LEGION-361). Unset,
// the test fails immediately and prints the build command, so a lane that loses its build step
// — a rename, a typo, a new workflow — goes red instead of quietly building again.
package smoke

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// capped limits a smoke container to cpus CPUs and mib MiB, as every container the repository's
// tests start is capped on a shared host. NATS holds the smoke's few messages; the listener serves
// one client. A smoke container also takes testbridge.NoPublish after it: it publishes no port,
// and the test dials it at its own address on its network.
func capped(cpus, mib int64) testcontainers.CustomizeRequestOption {
	return testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
		hostConfig.NanoCPUs = cpus * 1_000_000_000
		hostConfig.Memory = mib << 20
	})
}

// bridgeNATS is the environment of the test's own clients of the smoke's NATS: leave to reach a
// NATS off this machine's loopback, which the container's address on its Docker network is
// (internal/bus refuses it otherwise), and nothing else, so no credential or proxy of the process
// environment reaches a server that takes any client.
func bridgeNATS(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return "", false
}

func TestSmoke(t *testing.T) {
	t.Parallel()
	image := smokeImage(t)
	net, _ := startSmokeNATS(t)
	baseURL := startSmokeListener(t, net, image)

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
			t.Errorf("GET /metrics: got %d, want %d", resp.StatusCode, http.StatusOK)
		}

		bodyBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read /metrics: %v", err)
		}
		body := string(bodyBytes)

		for _, metric := range []string{
			"envoy_messages_received_total",
			"envoy_active_sessions",
			"envoy_active_interests",
		} {
			if !strings.Contains(body, metric) {
				t.Errorf("/metrics missing %q", metric)
			}
		}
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
		resp, err := apiRequest(http.MethodGet, baseURL+"/v1/sessions", "")
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /v1/sessions: got %d, want %d", resp.StatusCode, http.StatusOK)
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
			t.Errorf("POST /v1/interests/subscribe: got %d, want %d", resp.StatusCode, http.StatusOK)
		}

		sessResp, err := apiRequest(http.MethodGet, baseURL+"/v1/sessions", "")
		if err != nil {
			t.Fatalf("GET /v1/sessions: %v", err)
		}
		defer sessResp.Body.Close()

		bodyBytes, err := io.ReadAll(sessResp.Body)
		if err != nil {
			t.Fatalf("read /v1/sessions: %v", err)
		}

		if !strings.Contains(string(bodyBytes), "ses_smoke_test") {
			t.Error("registered session not visible in /v1/sessions")
		}
	})
}

// smokeImage returns the already-built listener image ENVOY_SMOKE_IMAGE names. Unset, it fails the
// test with the build command: this test never builds the image. A test calls it before it starts
// any container, so a run with no image fails before it needs Docker.
func smokeImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("ENVOY_SMOKE_IMAGE")
	if image == "" {
		t.Fatal("ENVOY_SMOKE_IMAGE is unset, and this test never builds the image itself.\n" +
			"From the repository root:\n" +
			"  img=$(docker buildx build --load -q " +
			"-f packages/envoy/docker/Dockerfile .)\n" +
			"then, in packages/envoy:\n" +
			"  ENVOY_SMOKE_IMAGE=$img go test -tags smoke -v ./internal/smoke/\n" +
			"`-q` prints the image id, and go's test cache keys on the value of this variable, " +
			"so rebuilding re-runs the test. A fixed tag would replay a cached PASS against an " +
			"image that had since changed. In CI the build is a step of its own: in ci.yaml's " +
			"test-x86_64 job, .github/scripts/ci-leg.sh builds //packages/envoy:smoke_image in " +
			"the image leg, before it runs //packages/envoy/internal/smoke:smoke_test.")
	}
	return image
}

// startSmokeNATS starts a NATS container on the server the hub runs, on a Docker network of its
// own, where it publishes no port, provisions the buckets the listener copies there, and returns
// the network and the server's client URL at the container's own address on it, where the test
// reaches it. The listener half (startSmokeListener) comes apart from it so that a test can prepare
// the stream before the listener's start reads it.
func startSmokeNATS(t *testing.T) (*testcontainers.DockerNetwork, string) {
	t.Helper()
	ctx := context.Background()

	// Shared Docker network for container-to-container communication.
	net, err := network.New(ctx)
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	t.Cleanup(func() { net.Remove(ctx) })

	// Start NATS using the same module the rest of the project uses, on the server the hub runs:
	// the listener refuses to start on nats:2.10 (natsversion.Refusal).
	natsC, err := tcnats.Run(ctx, testnats.HubImage,
		network.WithNetwork([]string{"nats"}, net),
		capped(1, 512),
		testbridge.NoPublish(),
		// The line nats-server logs once its listeners are up, in place of the NATS module's own
		// wait, a dial of a published client port.
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	)
	testcontainers.CleanupContainer(t, natsC)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	address, err := testbridge.Address(ctx, natsC, net.Name)
	if err != nil {
		t.Fatalf("read the NATS container's address: %v", err)
	}
	natsURL := "nats://" + address + ":4222"
	// The buckets the listener copies are there before it starts, as `envoy-infra buckets` leaves a
	// deployment's: no listener creates one, and one started without them waits at its start.
	bustest.ProvisionURL(t, natsURL, 1, bus.WithEnvironment(bridgeNATS))
	return net, natsURL
}

// startSmokeListener starts image, the listener image smokeImage returned, on net beside the NATS
// container startSmokeNATS started and provisioned there, and returns the listener's base URL at
// its own address on net once its /healthz says healthy.
func startSmokeListener(t *testing.T, net *testcontainers.DockerNetwork, image string) string {
	t.Helper()
	ctx := context.Background()

	listenerC, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"listener"}, net),
		capped(1, 512),
		testbridge.NoPublish(),
		testcontainers.WithEnv(map[string]string{
			"NATS_URLS": "nats://nats:4222",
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
	)
	testcontainers.CleanupContainer(t, listenerC)
	if err != nil {
		t.Fatalf("start listener: %v", err)
	}
	address, err := testbridge.Address(ctx, listenerC, net.Name)
	if err != nil {
		t.Fatalf("read the listener container's address: %v", err)
	}
	baseURL := "http://" + address + ":9020"

	// /healthz answers 200 from the moment the port binds: "starting" until the durable consumer
	// binds, then "healthy" (a liveness answer, docs/solutions/envoy/async-health-startup-pattern.md).
	// /v1 answers 503 "service starting" until NATS is connected and the interest and session
	// caches are warm, so the subtests below start once the body says "healthy"; a 200 alone
	// released them into that window.
	testwait.Until(t, "the listener at "+baseURL+" to answer /healthz 200 healthy", func() (string, bool) {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, baseURL+"/healthz", nil)
		if err != nil {
			return err.Error(), false
		}
		resp, err := http.DefaultClient.Do(request)
		if err != nil {
			return err.Error(), false
		}
		defer resp.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
			return fmt.Sprintf("%d, a body that is no health answer: %v", resp.StatusCode, err), false
		}
		return fmt.Sprintf("%d %q", resp.StatusCode, health.Status), resp.StatusCode == http.StatusOK && health.Status == "healthy"
	})
	return baseURL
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
