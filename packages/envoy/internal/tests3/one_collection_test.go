package tests3

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The browser runs several stores on one host. Both the HTTP requests and weed shell must reach
// this store's master and filer, including their non-default gRPC ports, not another store.
func TestOneCollectionWithCustomPorts(t *testing.T) {
	if os.Getenv("DISPATCH_TEST_NO_CONTAINERS") == "1" {
		t.Skip("DISPATCH_TEST_NO_CONTAINERS=1: this box runs no test containers")
	}
	ctx := context.Background()
	server, err := testcontainers.Run(ctx, Image,
		testcontainers.WithEntrypoint("sh", "-c", `exec /entrypoint.sh "$@" > `+serverLog+` 2>&1`, "sh"),
		testcontainers.WithCmd("server", "-s3", "-dir=/data", "-ip=0.0.0.0", "-s3.port=8333",
			"-master.port=12001", "-master.port.grpc=12002",
			"-filer.port=12003", "-filer.port.grpc=12004",
			"-volume.port=12005", "-volume.port.grpc=12006",
			"-master.raftHashicorp", "-master.raftBootstrap"),
		testcontainers.WithEnv(map[string]string{
			"SEAWEED_MASTER_PORT": "12001", "SEAWEED_MASTER_GRPC_PORT": "12002",
			"SEAWEED_FILER_PORT": "12003", "SEAWEED_FILER_GRPC_PORT": "12004",
		}),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader: strings.NewReader(oneCollection), ContainerFilePath: scriptPath, FileMode: 0o755,
		}),
		testcontainers.WithExposedPorts("8333/tcp"),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/").WithPort("8333/tcp").WithStartupTimeout(portDeadline)),
	)
	testcontainers.CleanupContainer(t, server, testcontainers.StopTimeout(0))
	if err != nil {
		t.Fatalf("start custom-port SeaweedFS: %v", err)
	}
	if code, output := runScript(ctx, t, server, "prepare"); code != 0 {
		t.Fatalf("prepare against custom ports: exit %d:\n%s", code, output)
	}
	endpoint, err := server.PortEndpoint(ctx, "8333/tcp", "http")
	if err != nil {
		t.Fatalf("custom-port S3 endpoint: %v", err)
	}
	if status, body := call(ctx, t, http.MethodPut, endpoint+"/custom-ports", ""); status != http.StatusOK {
		t.Fatalf("create bucket: %d %s", status, body)
	}
	object := endpoint + "/custom-ports/object"
	if status, body := call(ctx, t, http.MethodPut, object, "bytes"); status != http.StatusOK {
		t.Fatalf("write object: %d %s", status, body)
	}
	if status, body := call(ctx, t, http.MethodGet, object, ""); status != http.StatusOK || body != "bytes" {
		t.Fatalf("read object: %d %q", status, body)
	}
	if code, output := runScript(ctx, t, server, "check"); code != 0 {
		t.Fatalf("check against custom ports: exit %d:\n%s", code, output)
	}
	// Explicit addresses must win even when a caller inherited port variables for another store.
	const positional = "/positional-check.sh"
	wrapper := `#!/bin/sh
export SEAWEED_MASTER_PORT=1 SEAWEED_MASTER_GRPC_PORT=2 SEAWEED_FILER_PORT=3 SEAWEED_FILER_GRPC_PORT=4
exec /one-collection.sh "$@" 127.0.0.1:12001.12002 127.0.0.1:12003.12004
`
	if err := server.CopyToContainer(ctx, []byte(wrapper), positional, 0o755); err != nil {
		t.Fatalf("copy positional-address check: %v", err)
	}
	code, output, err := runScriptWithin(ctx, server, positional, "check", scriptDeadline)
	if err != nil || code != 0 {
		t.Fatalf("check with explicit addresses: exit %d, error %v:\n%s", code, err, output)
	}
}
