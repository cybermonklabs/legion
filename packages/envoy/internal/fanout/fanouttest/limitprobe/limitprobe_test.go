// Package limitprobe checks, on the build service's isolated Docker daemon, that a container
// started with 2 CPUs and 8 GiB is held to them: the bound the pace run puts on its replica.
package limitprobe

import (
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/sjawhar/envoy/internal/testbridge"
)

const imageEnv = "LEGION_TEST_PROBE_IMAGE"

// burn reads the container's limits, then runs four busy threads for two seconds and gives the
// cgroup's CPU microseconds and the uptime around them.
const burn = `cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max
grep usage_usec /sys/fs/cgroup/cpu.stat; cut -d' ' -f1 /proc/uptime
end=$(($(cut -d. -f1 /proc/uptime) + 3))
for i in 1 2 3 4; do (while [ $(cut -d. -f1 /proc/uptime) -lt $end ]; do :; done) & done; wait
grep usage_usec /sys/fs/cgroup/cpu.stat; cut -d' ' -f1 /proc/uptime`

func TestAContainerOfTwoCPUsAndEightGiBIsHeldToThem(t *testing.T) {
	reference := os.Getenv(imageEnv)
	if reference == "" {
		t.Fatalf("%s names no image: the target declares it", imageEnv)
	}
	testbridge.RequireReaperOff(t)
	ctx := t.Context()
	started, err := testcontainers.Run(ctx, reference,
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			config.NanoCPUs = 2_000_000_000
			config.Memory = 8 << 30
		}),
		testcontainers.WithCmd("sleep", "600"),
		testbridge.NoPublish(),
	)
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(started) })
	if err != nil {
		t.Fatalf("start %s: %v", reference, err)
	}
	code, out, err := started.Exec(ctx, []string{"sh", "-c", burn}, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("run the burn: %v", err)
	}
	output, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("exit %d, output:\n%s", code, output)
	lines := strings.Fields(string(output))
	if code != 0 || len(lines) != 9 {
		t.Fatalf("the burn gave %d fields, want cpu.max (2), memory.max, then usage and uptime twice", len(lines))
	}
	usage := func(i int) float64 { v, _ := strconv.ParseFloat(lines[i], 64); return v }
	cores := (usage(7) - usage(4)) / 1e6 / (usage(8) - usage(5))
	t.Logf("cpu.max %s %s, memory.max %s, %.2f CPU seconds a wall second over %.1f s", lines[0], lines[1], lines[2], cores, usage(8)-usage(5))
	if lines[0] != "200000" || lines[1] != "100000" || lines[2] != strconv.Itoa(8<<30) || cores > 2.2 {
		t.Fatalf("the container is not held to 2 CPUs and 8 GiB")
	}
}
