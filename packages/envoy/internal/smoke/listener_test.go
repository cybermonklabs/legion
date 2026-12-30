//go:build smoke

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
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/internal/testimage"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

func capped(cpus, mib int64) testcontainers.CustomizeRequestOption {
	return testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
		hostConfig.NanoCPUs = cpus * 1_000_000_000
		hostConfig.Memory = mib << 20
	})
}

func bridgeNATS(name string) (string, bool) {
	if name == bus.AllowRemoteEnvVar {
		return "1", true
	}
	return "", false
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
	baseURL, readImageFile, labels := startSmoke(t)

	t.Run("login levels", func(t *testing.T) {
		const released = `{"levels":[{"level":0,"settings":{}},{"level":1,"settings":{}}]}`
		offered, err := natscallout.LoginLevelsLabel()
		if err != nil {
			t.Fatal(err)
		}
		if got := labels[natscallout.LoginLevelsLabelName]; got != released || got != offered {
			t.Errorf("the image's label %s is %q, want %q; its login service offers %q", natscallout.LoginLevelsLabelName, got, released, offered)
		}
	})

	t.Run("notices", func(t *testing.T) {
		assertImageNotices(t, readImageFile)
	})

	t.Run("healthz", func(t *testing.T) {
		resp, err := testbridge.Client.Get(baseURL + "/healthz")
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
		resp, err := testbridge.Client.Get(baseURL + "/metrics")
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
		resp, err := testbridge.Client.Get(baseURL + "/v1/sessions")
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

func assertImageNotices(t *testing.T, readImageFile func(*testing.T, string) []byte) {
	t.Helper()
	const combined = "/usr/share/doc/legion/THIRD_PARTY_NOTICES"
	const web = "/srv/dispatch-web/THIRD_PARTY_NOTICES.txt"

	licensePath := "../dispatch/writingcheck/plainwords/skill/LICENSE"
	if underBazel() {
		licensePath = testimage.Runfile(t, "ENVOY_SMOKE_EMBEDDED_LICENSE")
	}
	license, err := os.ReadFile(licensePath)
	if err != nil || len(bytes.TrimSpace(license)) == 0 {
		t.Fatalf("read nonempty embedded license %s: %v", licensePath, err)
	}
	for _, path := range []string{combined, web} {
		data := readImageFile(t, path)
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

func startSmoke(t *testing.T) (baseURL string, readImageFile func(*testing.T, string) []byte, labels map[string]string) {
	t.Helper()
	if underBazel() {
		image := openSmokeArchive(t)
		return startArchiveListener(t, image), func(t *testing.T, path string) []byte {
			t.Helper()
			return readArchiveFile(t, image, path)
		}, image.Config.Labels
	}

	image := smokeImage(t)
	net, natsAddress := startSmokeNATS(t)
	bustest.ProvisionURL(t, "nats://"+natsAddress+":4222", 1, bus.WithEnvironment(bridgeNATS))
	baseURL, listener := startSmokeListener(t, net, image)
	inspected, err := listener.Inspect(t.Context())
	if err != nil {
		t.Fatalf("read the image's labels from its container: %v", err)
	}
	return baseURL, func(t *testing.T, path string) []byte {
		t.Helper()
		return readContainerFile(t, listener, path)
	}, inspected.Config.Labels
}

func readContainerFile(t *testing.T, image testcontainers.Container, path string) []byte {
	t.Helper()
	reader, err := image.CopyFileFromContainer(t.Context(), path)
	if err != nil {
		failInContainer(t, t.Context(), image, "copy %s from the image: %v", path, err)
	}
	data, err := io.ReadAll(reader)
	if err := errors.Join(err, reader.Close()); err != nil {
		t.Fatalf("read %s from the image: %v", path, err)
	}
	return data
}

func smokeImage(t *testing.T) string {
	t.Helper()
	image := os.Getenv("ENVOY_SMOKE_IMAGE")
	if image == "" {
		t.Fatal("ENVOY_SMOKE_IMAGE is unset, and this test never builds the image itself.\n" +
			"From the repository root:\n" +
			"  img=$(docker buildx build --load -q " +
			"-f packages/envoy/docker/Dockerfile .)\n" +
			"then, in packages/envoy:\n" +
			"  TESTCONTAINERS_RYUK_DISABLED=true ENVOY_SMOKE_IMAGE=$img go test -tags smoke -v ./internal/smoke/\n" +
			"`-q` prints the image id, and go's test cache keys on the value of ENVOY_SMOKE_IMAGE, " +
			"so rebuilding re-runs the test. A fixed tag would replay a cached PASS against an " +
			"image that had since changed.")
	}
	testbridge.RequireReaperOff(t)
	return image
}

const smokeNATSURL = "nats://nats:4222"

// startSmokeNATS runs the nats-server that go.mod links, built here, in the stock image: the release
// job that runs this test can come before the first publication of testnats.HubImage.
func startSmokeNATS(t *testing.T, options ...testcontainers.ContainerCustomizer) (*testcontainers.DockerNetwork, string) {
	t.Helper()
	ctx := context.Background()

	net, err := network.New(ctx)
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	t.Cleanup(func() {
		if err := net.Remove(ctx); err != nil {
			t.Errorf("remove smoke network: %v", err)
		}
	})

	const server = "/linked-nats-server"
	linked := cmdtest.BuildCommand(t, cmdtest.Command{
		Name:   "nats-server",
		Target: "github.com/nats-io/nats-server/v2",
		Env:    append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH),
	})
	options = append(options, network.WithNetwork([]string{"nats"}, net), capped(1, 512),
		testbridge.NoPublish(),
		testcontainers.WithFiles(testcontainers.ContainerFile{HostFilePath: linked, ContainerFilePath: server, FileMode: 0o755}),
		testcontainers.WithEntrypoint(server),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	)
	natsC, err := tcnats.Run(ctx, testnats.Image, options...)
	testcontainers.CleanupContainer(t, natsC)
	if err != nil {
		t.Fatalf("start NATS: %v", err)
	}
	address, err := testbridge.Address(ctx, natsC, net.Name)
	if err != nil {
		t.Fatalf("read the NATS container's address: %v", err)
	}
	return net, address
}

func startSmokeListener(t *testing.T, net *testcontainers.DockerNetwork, image string) (string, testcontainers.Container) {
	t.Helper()
	ctx := context.Background()

	listenerC, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"listener"}, net),
		capped(1, 512),
		testbridge.NoPublish(),
		testcontainers.WithEnv(map[string]string{
			"NATS_URLS":               smokeNATSURL,
			"ENVOY_ALLOW_REMOTE_NATS": "1",
			"ENVOY_LISTEN_HOST":       "0.0.0.0",
			"ENVOY_MACHINE_ID":        "smoke-test",
			"PORT":                    "9020",
			"ENVOY_API_TOKEN":         smokeAPIToken,
		}),
	)
	testcontainers.CleanupContainer(t, listenerC)
	if err != nil {
		t.Fatalf("start listener: %v", err)
	}
	baseURL, err := awaitHealthy(ctx, testbridge.Client.Transport, func(ctx context.Context) (string, error) {
		return testbridge.Address(ctx, listenerC, net.Name)
	}, listenerC.State)
	if err != nil {
		failInContainer(t, ctx, listenerC, "start listener: %v", err)
	}
	return baseURL, listenerC
}

// awaitHealthy keeps the bounds of testcontainers' wait.ForHTTP, which cannot ask a container on a Docker
// network: it sends each request to the proxy that the environment names, and no proxy reaches that network.
func awaitHealthy(ctx context.Context, direct http.RoundTripper, address func(context.Context) (string, error), state func(context.Context) (*container.State, error)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	host, err := address(ctx)
	if err != nil {
		return "", fmt.Errorf("read the container's address: %w", err)
	}
	baseURL := "http://" + host + ":9020"
	client := &http.Client{Transport: direct, Timeout: time.Second}
	last := "none"
	for {
		listener, err := state(ctx)
		if err != nil {
			return "", fmt.Errorf("read the container's state: %w; the last answer to /healthz: %s", err, last)
		}
		if !listener.Running {
			return "", fmt.Errorf("the container is %s, exit code %d; the last answer to /healthz: %s", listener.Status, listener.ExitCode, last)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/healthz", nil)
		if err != nil {
			return "", err
		}
		if response, err := client.Do(request); err != nil {
			last = err.Error()
		} else {
			healthy := response.StatusCode == http.StatusOK && healthySmokeBody(response.Body)
			_ = response.Body.Close()
			if healthy {
				return baseURL, nil
			}
			last = response.Status + ", not healthy"
		}
		if _, over := testwait.Within(ctx.Done(), testwait.Poll); over {
			return "", fmt.Errorf("no healthy answer to /healthz within a minute, the last: %s", last)
		}
	}
}

type answers func(*http.Request) (*http.Response, error)

func (a answers) RoundTrip(request *http.Request) (*http.Response, error) { return a(request) }

func TestTheListenersReadinessWaitIsBounded(t *testing.T) {
	answer := func(code int, status string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(`{"status":"` + status + `"}`))}, nil
	}
	hang := func(request *http.Request) (*http.Response, error) {
		<-request.Context().Done()
		return nil, request.Context().Err()
	}
	listener := func(context.Context) (string, error) { return "listener", nil }
	for _, c := range []struct {
		name    string
		answer  func(asked int, request *http.Request) (*http.Response, error)
		exits   bool
		address func(context.Context) (string, error)
		want    string
		longest time.Duration
	}{
		{"a request that hangs ends after a second and the next is asked", func(asked int, request *http.Request) (*http.Response, error) {
			if asked == 1 {
				return hang(request)
			}
			return answer(http.StatusOK, "healthy")
		}, false, listener, "", 2 * time.Second},
		{"an exited container ends the wait", func(_ int, request *http.Request) (*http.Response, error) { return hang(request) }, true, listener, "exit code 3", 2 * time.Second},
		{"a listener that stays unhealthy ends it after a minute", func(int, *http.Request) (*http.Response, error) {
			return answer(http.StatusServiceUnavailable, "starting")
		}, false, listener, "within a minute", time.Minute},
		{"an address lookup that hangs ends after a minute", nil, false, func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}, "read the container's address", time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				asked, began := 0, time.Now()
				baseURL, err := awaitHealthy(t.Context(), answers(func(request *http.Request) (*http.Response, error) {
					asked++
					return c.answer(asked, request)
				}), c.address, func(context.Context) (*container.State, error) {
					if c.exits && asked > 0 {
						return &container.State{Status: "exited", ExitCode: 3}, nil
					}
					return &container.State{Status: "running", Running: true}, nil
				})
				if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
					t.Errorf("the wait ended with %v, want %q", err, c.want)
				}
				if err == nil && baseURL != "http://listener:9020" {
					t.Errorf("the wait answered %q, not the listener it asked", baseURL)
				}
				if took := time.Since(began); took > c.longest {
					t.Errorf("the wait took %s, want at most %s", took, c.longest)
				}
			})
		})
	}
}

func healthySmokeBody(body io.Reader) bool {
	var health struct {
		Status string `json:"status"`
	}
	return json.NewDecoder(body).Decode(&health) == nil && health.Status == "healthy"
}

const smokeAPIToken = "smoke-api-token"

func apiRequest(method, url, body string) (*http.Response, error) {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+smokeAPIToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return testbridge.Client.Do(req)
}
