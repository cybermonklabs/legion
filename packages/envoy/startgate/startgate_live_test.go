//go:build natslive

package startgate

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func readImageJSON(t *testing.T, archive *os.File, name string, out any) {
	t.Helper()
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	entries := tar.NewReader(archive)
	for {
		entry, err := entries.Next()
		if err != nil {
			t.Fatalf("read %s from the image: %v", name, err)
		}
		if path.Clean(entry.Name) == name {
			if err := json.NewDecoder(entries).Decode(out); err != nil {
				t.Fatalf("decode %s from the image: %v", name, err)
			}
			return
		}
	}
}

func imagePath(t *testing.T, archive *os.File) []string {
	t.Helper()
	var manifest []struct{ Config string }
	readImageJSON(t, archive, "manifest.json", &manifest)
	if len(manifest) != 1 || manifest[0].Config == "" {
		t.Fatal("the archive must name one native NATS image and its config")
	}
	var config struct{ Config struct{ Env []string } }
	readImageJSON(t, archive, manifest[0].Config, &config)
	imagePath := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	for _, setting := range config.Config.Env {
		if value, ok := strings.CutPrefix(setting, "PATH="); ok {
			imagePath = value
		}
	}
	return strings.Split(imagePath, ":")
}

func imageShell(t *testing.T) (loader, busybox, applets string) {
	t.Helper()
	name := os.Getenv("STARTGATE_IMAGE_ARCHIVE")
	if name == "" {
		t.Fatal("STARTGATE_IMAGE_ARCHIVE must name the declared NATS image archive")
	}
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		name = filepath.Join(root, name)
	}
	archive, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	search := imagePath(t, archive)
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	arch, known := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if !known {
		t.Fatalf("no pinned NATS image loader for %s", runtime.GOARCH)
	}
	root := t.TempDir()
	loader, busybox, applets = filepath.Join(root, "musl"), filepath.Join(root, "busybox"), root
	binaries := map[string]string{"/lib/ld-musl-" + arch + ".so.1": loader, "/bin/busybox": busybox}
	commands := []string{"find", "head", "sed", "sleep", "tr"}
	paths := map[string]bool{"/bin/sh": true}
	for _, dir := range search {
		for _, command := range commands {
			paths[path.Join(dir, command)] = true
		}
	}
	seen := make(map[string]string, len(paths))
	flatten := exec.CommandContext(testwait.Context(t), "crane", "export", "-", "-")
	flatten.Stdin, flatten.Stderr = archive, os.Stderr
	stream, err := flatten.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := flatten.Start(); err != nil {
		t.Fatal(err)
	}
	read := func() error {
		entries := tar.NewReader(stream)
		for {
			entry, err := entries.Next()
			if errors.Is(err, io.EOF) {
				_, err = io.Copy(io.Discard, stream)
				return err
			}
			if err != nil {
				return err
			}
			name := path.Join("/", entry.Name)
			if dest, ok := binaries[name]; ok {
				if entry.Typeflag != tar.TypeReg || entry.Mode&0o111 == 0 {
					t.Errorf("image path %s must be an executable file", name)
					continue
				}
				file, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
				if err != nil {
					return err
				}
				_, err = io.Copy(file, entries)
				if err := errors.Join(err, file.Close()); err != nil {
					return err
				}
				delete(binaries, name)
			}
			if paths[name] {
				seen[name] = name
				switch entry.Typeflag {
				case tar.TypeSymlink:
					seen[name] = entry.Linkname
					if !path.IsAbs(entry.Linkname) {
						seen[name] = path.Join(path.Dir(name), entry.Linkname)
					}
				case tar.TypeLink:
					seen[name] = path.Join("/", entry.Linkname)
				}
			}
		}
	}()
	if read != nil {
		_ = stream.Close()
		_ = flatten.Process.Kill()
	}
	if err := errors.Join(read, flatten.Wait()); err != nil {
		t.Fatalf("extract the shell from the declared NATS image: %v", err)
	}
	if len(binaries) != 0 || seen["/bin/sh"] != "/bin/busybox" {
		t.Fatalf("the image must supply its musl loader and BusyBox shell, missing %v, shell %q", binaries, seen["/bin/sh"])
	}
	for _, command := range commands {
		target := ""
		for _, dir := range search {
			if resolved, found := seen[path.Join(dir, command)]; found {
				target = resolved
				break
			}
		}
		if target != "/bin/busybox" {
			t.Fatalf("the image's %s must resolve to /bin/busybox; found %q", command, target)
		}
		wrapper := "#!/bin/sh\nexec \"$STARTGATE_LOADER\" \"$STARTGATE_BUSYBOX\" " + command + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(applets, command), []byte(wrapper), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return loader, busybox, applets
}

func TestTheStartGateTakesTheHubsBootstrapRelease(t *testing.T) {
	t.Parallel()
	loader, busybox, applets := imageShell(t)
	f := newFixture(t)
	emptyStore.build(t, f.store)
	before := tree(t, f.store)
	cmd := gateCommand(t, []string{loader, busybox, "sh", "-c", Script, "start-gate"}, f.args()...)
	cmd.Env = []string{"PATH=" + applets, "STARTGATE_LOADER=" + loader, "STARTGATE_BUSYBOX=" + busybox}
	gate := runGate(t, cmd)
	want := waitsLine(f.store)
	testwait.Until(t, "the gate's line "+want, func() (string, bool) {
		log := gate.log.String()
		select {
		case <-gate.done:
			t.Fatalf("the gate exited before any release: %v\n%s", gate.err, log)
		default:
		}
		return log, slices.Contains(strings.Split(log, "\n"), want)
	})
	const id = "recovery-bootstrap-live-1"
	release(t, f.bootstrap, " "+id+"\t\r\n")
	log := gate.passed(t, "the gate to exit after the bootstrap release")
	requireWaitedThenReleased(t, log, f.store, releasedLine("bootstrap", f.bootstrap, id, f.store))
	if after := tree(t, f.store); !slices.Equal(after, before) {
		t.Fatalf("the gate changed its store:\n%s\nwant:\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
}

func legionPlanted900() {
	x := 900
	x = x // planted 900
	_ = x
}
