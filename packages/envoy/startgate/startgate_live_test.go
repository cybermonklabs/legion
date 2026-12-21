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

// The tests in this file run Script as a hub pod runs it: on testnats.HubImage, the image of the
// clustered hub's servers, whose /bin/sh is BusyBox ash, as the entrypoint of a container of the
// test's own, on a store copied in before the container starts. A test hands the gate a release by
// copying the file into the running container, and reads what the gate logged, and the store, once
// the container has exited.

const (
	// liveStore is the store_dir each container's gate is given.
	liveStore = "/store"
	// livePodRelease and liveBootstrapRelease are its release files, in /tmp, which the image
	// holds, so a copy into the running container makes the file alone.
	livePodRelease       = "/tmp/envoy-start-gate-release"
	liveBootstrapRelease = "/tmp/bootstrap-release"
)

// startLiveGate starts the gate as the entrypoint of a container of testnats.HubImage, by the tag
// its target loads it under where it gives one (testnats.LoadedImage), on a store laid out as
// layout, built on this machine and copied in at liveStore before the gate starts. The container is
// removed when the test ends. It returns the container and the store as built here.
func startLiveGate(t *testing.T, layout storeLayout) (testcontainers.Container, string) {
	t.Helper()
	// A directory's copy lands as the directory of its own name in the parent of the path it is
	// copied to (testcontainers' CopyDirToContainer), so the store is built under liveStore's name.
	built := filepath.Join(t.TempDir(), path.Base(liveStore))
	layout.build(t, built)
	image := testnats.LoadedImage(t, testnats.HubImage)
	ctr, err := testcontainers.GenericContainer(context.Background(), testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:      image,
			Entrypoint: []string{"/bin/sh", "-c", Script, "start-gate", liveStore, testServer, livePodRelease, liveBootstrapRelease},
			Files:      []testcontainers.ContainerFile{{HostFilePath: built, ContainerFilePath: liveStore, FileMode: 0o755}},
			HostConfigModifier: func(hostConfig *container.HostConfig) {
				// One CPU and 512 MiB, as internal/testnats caps each NATS container it starts
				// (image.go): the gate is one sh that reads two small files a second.
				hostConfig.NanoCPUs = 1_000_000_000
				hostConfig.Memory = 512 << 20
			},
		},
		Started: true,
	})
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start the gate on %s: %v", image, err)
	}
	return ctr, built
}

// liveLog is what the container's gate has logged so far, to its stdout and its stderr both.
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

// liveState is the state of the gate's container: whether the gate has exited, and its status.
func liveState(t *testing.T, ctr testcontainers.Container) *container.State {
	t.Helper()
	state, err := ctr.State(context.Background())
	if err != nil {
		t.Fatalf("read the state of the gate's container: %v", err)
	}
	return state
}

// livePassed waits for the container's gate to exit and returns its log, failing the test unless
// it exited with status 0.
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

// liveAwaitWaiting waits for the container's gate to log that it waits on liveStore, and fails the
// test if the gate exits first: no test gives it a release before that line.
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

// liveRelease copies text into the running container as its gate's release file name.
func liveRelease(t *testing.T, ctr testcontainers.Container, name, text string) {
	t.Helper()
	if err := ctr.CopyToContainer(context.Background(), []byte(text), name, 0o644); err != nil {
		t.Fatalf("copy the release %s into the gate's container: %v", name, err)
	}
}

// requireLiveStoreAsBuilt fails the test unless the store in the container, read once its gate has
// exited, holds what the test built and copied in and nothing else: each directory, and each file
// with its text. So the gate wrote nothing to it.
func requireLiveStoreAsBuilt(t *testing.T, ctr testcontainers.Container, built string) {
	t.Helper()
	want, got := builtEntries(t, built), liveEntries(t, ctr)
	if !slices.Equal(got, want) {
		t.Fatalf("the store in the gate's container, which the gate only reads, holds:\n%s\nwant what was copied in:\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// builtEntries is each entry of the store built at root, sorted, by its path from root's parent,
// a file's with its text: as the copy at liveStore names its entries (liveEntries).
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

// liveEntries is each entry of the store in the container, sorted, read from Docker's archive of
// liveStore, which names each entry by its path from liveStore's parent, a directory's with a slash
// after it, which this drops.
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
