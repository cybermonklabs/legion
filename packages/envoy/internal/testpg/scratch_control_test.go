package testpg

import (
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/testcontainers/testcontainers-go"
)

// A negative control of INFRA-8065, on a scratch commit that never merges: a start whose command
// exits at once fails, and the container it made is removed with it (start's
// testcontainers.TerminateContainer on its error path). With that removal taken out of start, the
// container outlives the failed start and this test fails.
func TestScratchControlAFailedStartRemovesItsContainer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	session := container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "org.testcontainers.sessionId="+testcontainers.SessionID()))}
	before, err := cli.ContainerList(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	server, err := start(ctx, []string{"false"})
	if err == nil {
		_ = server.Stop()
		t.Fatal("start of a container whose command exits at once succeeded")
	}
	t.Logf("start failed as it must: %v", err)
	after, err := cli.ContainerList(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > len(before) {
		for _, c := range after {
			t.Logf("left: %s %s %s", c.ID[:12], c.Image, c.State)
		}
		t.Fatalf("%d containers of this session after the failed start, %d before: start left its container", len(after), len(before))
	}
}
