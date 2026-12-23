//go:build natslive

package startgate

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	liveStore            = "/store"
	livePodRelease       = "/tmp/envoy-start-gate-release"
	liveBootstrapRelease = "/tmp/bootstrap-release"
)

func startLiveGate(t *testing.T, layout storeLayout) (testcontainers.Container, string) {
	t.Helper()
	built := filepath.Join(t.TempDir(), path.Base(liveStore))
	layout.build(t, built)
	ctr, err := testcontainers.GenericContainer(context.Background(), testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:      testnats.HubImage,
			Entrypoint: []string{"/bin/sh", "-c", Script, "start-gate", liveStore, testServer, livePodRelease, liveBootstrapRelease},
			Files:      []testcontainers.ContainerFile{{HostFilePath: built, ContainerFilePath: liveStore, FileMode: 0o755}},
			HostConfigModifier: func(hostConfig *container.HostConfig) {
				hostConfig.NanoCPUs = 1_000_000_000
				hostConfig.Memory = 512 << 20
			},
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start the gate on %s: %v", testnats.HubImage, err)
	}
	return ctr, built
}

func liveLog(t *testing.T, ctr testcontainers.Container) string {
	t.Helper()
	logs, err := ctr.Logs(context.Background())
	if err != nil {
		t.Fatalf("read the gate's log: %v", err)
	}
	defer logs.Close()
	read, err := io.ReadAll(logs)
	if err != nil {
		t.Fatalf("read the gate's log: %v", err)
	}
	return string(read)
}

func liveState(t *testing.T, ctr testcontainers.Container) *container.State {
	t.Helper()
	state, err := ctr.State(context.Background())
	if err != nil {
		t.Fatalf("read the state of the gate's container: %v", err)
	}
	return state
}

func livePassed(t *testing.T, ctr testcontainers.Container, what string) string {
	t.Helper()
	state := testwait.Until(t, what, func() (*container.State, bool) {
		state := liveState(t, ctr)
		return state, state.Status == container.StateExited
	})
	log := liveLog(t, ctr)
	if state.ExitCode != 0 {
		t.Fatalf("the gate exited with status %d, want 0; it logged:\n%s", state.ExitCode, log)
	}
	return log
}

func liveAwaitWaiting(t *testing.T, ctr testcontainers.Container) {
	t.Helper()
	want := waitsLine(liveStore)
	testwait.Until(t, "the gate's line "+strconv.Quote(want), func() (string, bool) {
		log := liveLog(t, ctr)
		if slices.Contains(strings.Split(log, "\n"), want) {
			return log, true
		}
		if state := liveState(t, ctr); state.Status == container.StateExited {
			t.Fatalf("the gate exited with status %d before any release; it logged:\n%s", state.ExitCode, liveLog(t, ctr))
		}
		return log, false
	})
}

func liveRelease(t *testing.T, ctr testcontainers.Container, name, text string) {
	t.Helper()
	if err := ctr.CopyToContainer(context.Background(), []byte(text), name, 0o644); err != nil {
		t.Fatalf("copy the release %s into the gate's container: %v", name, err)
	}
}

func requireLiveStoreAsBuilt(t *testing.T, ctr testcontainers.Container, built string) {
	t.Helper()
	want, got := builtEntries(t, built), liveEntries(t, ctr)
	if !slices.Equal(got, want) {
		t.Fatalf("the store in the gate's container, which the gate only reads, holds:\n%s\nwant what was copied in:\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func builtEntries(t *testing.T, root string) []string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		line := path.Join(path.Base(liveStore), filepath.ToSlash(rel))
		if entry.Type().IsRegular() {
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			line += " " + strconv.Quote(string(text))
		}
		entries = append(entries, line)
		return nil
	})
	if err != nil {
		t.Fatalf("read the store built at %s: %v", root, err)
	}
	slices.Sort(entries)
	return entries
}

func liveEntries(t *testing.T, ctr testcontainers.Container) []string {
	t.Helper()
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		t.Fatalf("reach Docker to read the gate's store: %v", err)
	}
	defer provider.Close()
	archive, _, err := provider.Client().CopyFromContainer(context.Background(), ctr.GetContainerID(), liveStore)
	if err != nil {
		t.Fatalf("copy the store %s out of the gate's container: %v", liveStore, err)
	}
	defer archive.Close()
	var entries []string
	read := tar.NewReader(archive)
	for {
		header, err := read.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the archive of the store %s: %v", liveStore, err)
		}
		line := strings.TrimSuffix(header.Name, "/")
		if header.Typeflag == tar.TypeReg {
			text, err := io.ReadAll(read)
			if err != nil {
				t.Fatalf("read %s from the archive of the store %s: %v", header.Name, liveStore, err)
			}
			line += " " + strconv.Quote(string(text))
		}
		entries = append(entries, line)
	}
	slices.Sort(entries)
	return entries
}

// On the hub image a store that holds JetStream data passes the gate at once, with no release
// file: the gate names the file it found and leaves the store as it was copied in.
func TestTheStartGatePassesAStoreThatHoldsData(t *testing.T) {
	t.Parallel()
	ctr, built := startLiveGate(t, dataStore)
	log := livePassed(t, ctr, "the exit of the gate's container on a store that holds data")
	if want := passLine(liveStore, path.Join(liveStore, metaInf)) + "\n"; log != want {
		t.Fatalf("the gate logged %q, want %q", log, want)
	}
	requireLiveStoreAsBuilt(t, ctr, built)
}

// On the hub image an empty store waits at the gate, which says so at once, until the pod's
// release file holds a recovery id, copied in only once the gate waits; the gate then exits 0,
// naming the id and the pod's file, and leaves the store as it was copied in.
func TestTheStartGateWaitsOnAnEmptyStoreUntilThePodsRelease(t *testing.T) {
	t.Parallel()
	ctr, built := startLiveGate(t, emptyStore)
	liveAwaitWaiting(t, ctr)
	const id = "recovery-pod-live-1"
	liveRelease(t, ctr, livePodRelease, id+"\n")
	log := livePassed(t, ctr, "the exit of the gate's container once the pod's release holds "+id)
	requireWaitedThenReleased(t, log, liveStore, releasedLine("pod", livePodRelease, id, liveStore))
	requireLiveStoreAsBuilt(t, ctr, built)
}

// On the hub image an empty store takes the hub's bootstrap release where the pod has none: the
// gate exits 0, and its log names the bootstrap file and the id. The release carries blanks and a
// CRLF around the id, which BusyBox's tr and sed strip.
func TestTheStartGateTakesTheHubsBootstrapRelease(t *testing.T) {
	t.Parallel()
	ctr, built := startLiveGate(t, emptyStore)
	liveAwaitWaiting(t, ctr)
	const id = "recovery-bootstrap-live-1"
	liveRelease(t, ctr, liveBootstrapRelease, " "+id+"\t\r\n")
	log := livePassed(t, ctr, "the exit of the gate's container once the bootstrap release holds "+id)
	requireWaitedThenReleased(t, log, liveStore, releasedLine("bootstrap", liveBootstrapRelease, id, liveStore))
	requireLiveStoreAsBuilt(t, ctr, built)
}

// On the hub image a store whose jetstream directory holds only empty directories holds no data:
// the gate waits until the pod's release, as on an empty store, and leaves those directories as
// they were copied in.
func TestTheStartGateTreatsAnEmptyJetStreamDirectoryAsEmpty(t *testing.T) {
	t.Parallel()
	ctr, built := startLiveGate(t, emptyJetStreamStore)
	liveAwaitWaiting(t, ctr)
	const id = "recovery-pod-live-2"
	liveRelease(t, ctr, livePodRelease, id+"\n")
	log := livePassed(t, ctr, "the exit of the gate's container once the pod's release holds "+id)
	requireWaitedThenReleased(t, log, liveStore, releasedLine("pod", livePodRelease, id, liveStore))
	requireLiveStoreAsBuilt(t, ctr, built)
}
