//go:build smoke

package smoke

import (
	"context"
	"debug/elf"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// envoyInfraInImage is the path a deployment Job runs instead of the listener entrypoint.
const envoyInfraInImage = "/usr/local/bin/envoy-infra"

const buildCommitSymbol = "github.com/sjawhar/envoy/internal/buildversion.commit"

// TestEnvoyInfraInImage checks that the image ships envoy-infra at envoyInfraInImage as an
// executable, and that it runs there as the image's user: `envoy-infra buckets --help`, through
// PATH as a Job's `command: [envoy-infra, ...]` runs it, exits 0 and prints the buckets usage with
// create's flags. The control is the same exec of a path the image does not hold, which fails, so
// a pass is the binary's. It then checks the actual value of the linker symbol that adds the
// build commit to NATS connection names. Go build metadata is not a record of the arguments
// Bazel passes directly to the Go linker.
func TestEnvoyInfraInImage(t *testing.T) {
	image := os.Getenv("ENVOY_SMOKE_IMAGE")
	if image == "" {
		t.Fatal("ENVOY_SMOKE_IMAGE is unset, and this test never builds the image itself; see TestSmoke for the build command.")
	}
	ctx := context.Background()
	container, err := testcontainers.Run(ctx, image,
		testcontainers.WithEntrypoint("sleep", "300"),
		// The image only sleeps while the command prints its usage.
		capped(1, 256),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start the image: %v", err)
	}
	run := func(command ...string) (int, string) {
		t.Helper()
		code, output, err := container.Exec(ctx, command, tcexec.Multiplexed())
		if err != nil {
			t.Fatalf("exec %v in the image: %v", command, err)
		}
		printed, err := io.ReadAll(output)
		if err != nil {
			t.Fatalf("read the output of %v: %v", command, err)
		}
		return code, string(printed)
	}

	if code, printed := run("/usr/local/bin/envoy-infra-missing", "buckets", "--help"); code == 0 {
		t.Fatalf("control: exec of a path the image does not hold = 0, want it to fail: %s", printed)
	}
	if code, printed := run("test", "-x", envoyInfraInImage); code != 0 {
		t.Fatalf("%s is not an executable file in the image (test -x = %d): %s", envoyInfraInImage, code, printed)
	}
	code, printed := run("envoy-infra", "buckets", "--help")
	if code != 0 {
		t.Fatalf("envoy-infra buckets --help in the image = %d, want 0:\n%s", code, printed)
	}
	for _, want := range []string{"usage: envoy-infra buckets create|recreate|check --nats URL", "--inbox-prefix", "--replicas"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-infra buckets --help in the image does not print %q:\n%s", want, printed)
		}
	}
	t.Logf("envoy-infra buckets --help in the image = 0, %d bytes of usage", len(printed))

	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format",
		`{{index .Config.Labels "org.opencontainers.image.revision"}}`, image).CombinedOutput()
	if err != nil {
		t.Fatalf("inspect the image's revision label: %v: %s", err, out)
	}
	wantCommit := strings.TrimSpace(string(out))
	for _, binary := range []string{"/usr/local/bin/envoy-listener", envoyInfraInImage} {
		shipped, err := container.CopyFileFromContainer(ctx, binary)
		if err != nil {
			t.Fatalf("read %s from the image: %v", binary, err)
		}
		checkBinaryCommit(t, binary, shipped, wantCommit)
	}
}

func checkBinaryCommit(t *testing.T, binary string, shipped io.ReadCloser, want string) {
	t.Helper()
	defer shipped.Close()
	path := filepath.Join(t.TempDir(), filepath.Base(binary))
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := io.Copy(file, shipped); err != nil {
		t.Fatalf("copy %s: %v", binary, err)
	}
	executable, err := elf.NewFile(file)
	if err != nil {
		t.Fatalf("read ELF for %s: %v", binary, err)
	}
	if executable.Class != elf.ELFCLASS64 {
		t.Fatalf("%s: want a 64-bit executable, got %s", binary, executable.Class)
	}
	symbols, err := executable.Symbols()
	if err != nil {
		t.Fatalf("read symbols for %s: %v", binary, err)
	}
	for _, symbol := range symbols {
		if symbol.Name != buildCommitSymbol {
			continue
		}
		if int(symbol.Section) >= len(executable.Sections) || symbol.Size != 16 {
			t.Fatalf("%s: malformed Go string symbol %s", binary, symbol.Name)
		}
		section := executable.Sections[symbol.Section]
		var header [16]byte
		if _, err := section.ReadAt(header[:], int64(symbol.Value-section.Addr)); err != nil {
			t.Fatalf("%s: read commit string header: %v", binary, err)
		}
		addr, size := executable.ByteOrder.Uint64(header[:8]), executable.ByteOrder.Uint64(header[8:])
		if size != uint64(len(want)) || size > 40 {
			t.Fatalf("%s: commit length %d, want %d", binary, size, len(want))
		}
		if size == 0 {
			return
		}
		for _, segment := range executable.Progs {
			if segment.Type != elf.PT_LOAD || addr < segment.Vaddr {
				continue
			}
			offset := addr - segment.Vaddr
			if offset > segment.Filesz || size > segment.Filesz-offset {
				continue
			}
			var commit [40]byte
			if _, err := segment.ReadAt(commit[:size], int64(offset)); err != nil {
				t.Fatalf("%s: read commit string: %v", binary, err)
			}
			if got := string(commit[:size]); got != want {
				t.Fatalf("%s: NATS build commit %q, want image revision %q", binary, got, want)
			}
			return
		}
		t.Fatalf("%s: commit string points outside the image's loadable bytes", binary)
	}
	t.Fatalf("%s: missing build commit symbol %s", binary, buildCommitSymbol)
}
