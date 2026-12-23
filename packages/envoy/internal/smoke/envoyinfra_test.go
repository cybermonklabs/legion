//go:build smoke

package smoke

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/network"
)

// TestEnvoyInfraInImage runs the image's operator command through PATH, as a
// deployment job does, and checks that it creates the requested JetStream bucket.
func TestEnvoyInfraInImage(t *testing.T) {
	image := smokeImage(t)
	ctx := testwait.Context(t)
	var releaseCommit string
	if os.Getenv("TEST_SRCDIR") == "" {
		// The release workflow builds ENVOY_SMOKE_IMAGE with this commit.
		releaseCommit = os.Getenv("GITHUB_SHA")
	}
	var options []testcontainers.ContainerCustomizer
	if releaseCommit != "" {
		options = append(options, testcontainers.WithCmdArgs("-m", "8222"))
	}
	net, natsC := startSmokeNATS(t, options...)
	natsURL, err := natsC.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("NATS connection string: %v", err)
	}
	nc := testnats.Connect(t, natsURL)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	const stream = "KV_envoy_sessions"
	if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("before buckets create, reading %s returned %v, want stream not found", stream, err)
	}
	container, err := testcontainers.Run(ctx, image,
		network.WithNetwork([]string{"infra"}, net),
		testcontainers.WithEntrypoint("sleep", "300"),
		// The container only runs the buckets command.
		capped(1, 256),
	)
	testcontainers.CleanupContainer(t, container, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}
	code, output, err := container.Exec(ctx, []string{
		"envoy-infra", "buckets", "create", "--nats", smokeNATSURL, "--replicas", "1", "--bucket", "envoy_sessions",
	}, tcexec.Multiplexed())
	if err != nil {
		failInContainer(t, ctx, container, "run envoy-infra buckets create in the image: %v", err)
	}
	printed, err := io.ReadAll(output)
	if err != nil {
		t.Fatalf("read envoy-infra output: %v", err)
	}
	if code != 0 {
		t.Fatalf("envoy-infra buckets create exited %d:\n%s", code, printed)
	}
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s after buckets create: %v\n%s", stream, err, printed)
	}
	if got := info.Config.Replicas; got != 1 {
		t.Errorf("%s has %d replicas after buckets create, want 1", stream, got)
	}
	if releaseCommit != "" {
		monitorURL, err := natsC.PortEndpoint(ctx, "8222/tcp", "http")
		if err != nil {
			t.Fatalf("NATS monitoring endpoint: %v", err)
		}
		assertReleaseConnectionName(t, monitorURL, releaseCommit)
	}
}

func assertReleaseConnectionName(t *testing.T, monitorURL, commit string) {
	t.Helper()
	const baseName = "envoy-infra-buckets"
	ctx := testwait.Context(t)
	// A closed connection can move between the server's open and closed lists during a read.
	// Wait for the server to list the command's connection before judging its name.
	name := testwait.Until(t, "NATS to list the buckets command's connection", func() (string, bool) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, monitorURL+"/connz?state=all", nil)
		if err != nil {
			t.Fatalf("make the NATS monitoring request: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("read NATS /connz: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("NATS /connz: got %d, want %d", resp.StatusCode, http.StatusOK)
		}
		var census struct {
			Connections []struct {
				Name string `json:"name"`
			} `json:"connections"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&census); err != nil {
			t.Fatalf("decode NATS /connz: %v", err)
		}
		for _, c := range census.Connections {
			if c.Name == baseName || strings.HasPrefix(c.Name, baseName+" ") {
				return c.Name, true
			}
		}
		return "", false
	})
	if want := baseName + " legion@" + commit; name != want {
		t.Errorf("the release image connected to NATS as %q, want %q", name, want)
	}
}
