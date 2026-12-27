package testpg

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const Image = "ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442"

const imageEnv = "LEGION_TEST_PG_IMAGE"

func ImageFor(loaded string) (string, error) {
	if loaded == "" {
		return Image, nil
	}
	if want := "-" + Image[strings.LastIndex(Image, ":")+1:][:8]; !strings.HasSuffix(loaded, want) {
		return "", fmt.Errorf("%s is %s, which does not end in %s, the start of Image's digest: the target loads another image than Image (%s)", imageEnv, loaded, want, Image)
	}
	return loaded, nil
}

func image(t testing.TB) string {
	t.Helper()
	ref, err := ImageFor(os.Getenv(imageEnv))
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

func URL(t testing.TB) string {
	t.Helper()
	if server := os.Getenv(databaseURLEnv); server != "" {
		return databaseOn(t, server)
	}
	return containerURL(t)
}

func databaseOn(t testing.TB, raw string) string {
	t.Helper()
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("%s does not parse", databaseURLEnv)
	}
	server.Path = "/postgres"
	return testdb.DatabaseOn(t, server.String(), "", "testpg")
}

type Server struct {
	ID     string
	URL    string
	Remove func() error
}

func StartContainer(ctx context.Context, image string, command ...string) (Server, error) {
	if len(command) == 0 {
		command = []string{"postgres", "-c", "pg_textsearch.compress_segments=off"}
	}
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        image,
			Cmd:          command,
			ExposedPorts: []string{"5432/tcp"},
			Env:          map[string]string{"POSTGRES_PASSWORD": "test"},
			Tmpfs:        map[string]string{"/var/lib/postgresql": "rw"},
			HostConfigModifier: func(hostConfig *container.HostConfig) {
				hostConfig.NanoCPUs = 2_000_000_000
				hostConfig.Memory = 2 << 30
				hostConfig.ShmSize = 1 << 30
			},
			WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
		},
		Started: true,
	})
	remove := func() error { return testcontainers.TerminateContainer(ctr) }
	if err != nil {
		return Server{}, errors.Join(fmt.Errorf("start Postgres from %s: %w", image, err), remove())
	}
	endpoint, err := ctr.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return Server{}, errors.Join(fmt.Errorf("read Postgres's address: %w", err), remove())
	}
	return Server{ID: ctr.GetContainerID(), URL: "postgres://postgres:test@" + endpoint + "/postgres?sslmode=disable", Remove: remove}, nil
}

func containerURL(t testing.TB) string {
	t.Helper()
	server, err := StartContainer(context.Background(), image(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Remove(); err != nil {
			t.Errorf("remove Postgres %s: %v", server.ID, err)
		}
	})
	return server.URL
}
