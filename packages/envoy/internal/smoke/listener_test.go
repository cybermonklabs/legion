//go:build smoke

// Package smoke contains container-level smoke tests for the Envoy listener.
// Verifies critical endpoints work end-to-end with a real NATS server via testcontainers.
//
// ENVOY_SMOKE_IMAGE_ARCHIVE names the listener image's OCI archive, which
// //packages/envoy:smoke_image_archive builds, and testimage.Load loads it. This test never builds
// an image: a build inside `go test` spends the test's deadline (LEGION-361). Unset, the test fails
// immediately and prints the build commands, so a lane that loses its archive — a rename, a typo,
// a new workflow — goes red instead of quietly building again.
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
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testimage"
	"github.com/sjawhar/envoy/internal/testnats"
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

func TestSmoke(t *testing.T) {
	_, baseURL := startSmokeStack(t)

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

// archiveEnv names the listener image's OCI archive.
const archiveEnv = "ENVOY_SMOKE_IMAGE_ARCHIVE"

// smokeImage returns the listener image the tests run, which testimage.Load loads from the archive
// archiveEnv names under a tag of its config digest. Unset, it fails the test with the build
// commands: this test never builds the image.
func smokeImage(t *testing.T) string {
	t.Helper()
	if os.Getenv(archiveEnv) == "" {
		t.Fatalf("%s", archiveEnv+" is unset, and this test never builds the image itself.\n"+
			"From the repository root, make the docker-container builder the image archives are built "+
			"with, measure it, and build the listener image's archive and the loader:\n"+
			"  docker buildx create --name legion-oci --driver docker-container --bootstrap\n"+
			"  export SOURCE_DATE_EPOCH=\"$(git log -1 --format=%ct HEAD)\" DISPATCH_BUILD=\"$(git rev-parse HEAD)\"\n"+
			"  export $(BUILDX_BUILDER=legion-oci bazel run //tools/runtimeids -- DOCKER_SERVER BUILDX BUILDKIT)\n"+
			"  bazel build --repo_env=SOURCE_DATE_EPOCH --repo_env=DISPATCH_BUILD --repo_env=LEGION_ID_DOCKER_SERVER "+
			"--repo_env=LEGION_ID_BUILDX --repo_env=LEGION_ID_BUILDKIT "+
			"//packages/envoy:smoke_image_archive //tools/oci/cmd/load-oci-archive\n"+
			"then, in packages/envoy:\n"+
			"  "+archiveEnv+"=\"$PWD/../../bazel-bin/packages/envoy/smoke-image.oci.tar\" "+
			testimage.LoaderEnv+"=\"$PWD/../../bazel-bin/tools/oci/cmd/load-oci-archive/load-oci-archive_/load-oci-archive\" "+
			"go test -tags smoke -v ./internal/smoke/\n"+
			"In CI the archive is built by the envoy-smoke job's steps; see "+
			".github/workflows/ci-job-envoy-smoke.yaml.")
	}
	return testimage.Load(t, archiveEnv, "legion-envoy-smoke")
}

// startSmokeStack starts a NATS container on the server the hub runs and the listener image
// smokeImage loads beside it, on a Docker network of their own, and returns the NATS container and
// the listener's base URL once its /healthz says healthy.
func startSmokeStack(t *testing.T) (*tcnats.NATSContainer, string) {
	t.Helper()
	image := smokeImage(t)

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
	)
	testcontainers.CleanupContainer(t, natsC)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	// The buckets the listener copies are there before it starts, as `envoy-infra buckets` leaves a
	// deployment's: no listener creates one, and one started without them waits at its start.
	natsURL, err := natsC.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("NATS connection string: %v", err)
	}
	bustest.ProvisionURL(t, natsURL, 1)

	listenerC, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"listener"}, net),
		capped(1, 512),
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
	return natsC, fmt.Sprintf("http://%s:%s", host, port.Port())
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
