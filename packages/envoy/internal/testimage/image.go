// Package testimage opens the single-image archive declared by a Bazel test.
package testimage

import (
	"archive/tar"
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

type Image struct {
	Config            Config
	root              string
	entrypointHeaders map[string]*tar.Header
}

type Config struct {
	Architecture         string `json:"-"`
	User, WorkingDir     string
	Entrypoint, Env, Cmd []string
	Labels               map[string]string
}

func Runfile(t testing.TB, variable string) string {
	t.Helper()
	root, name := os.Getenv("TEST_SRCDIR"), os.Getenv(variable)
	if root == "" || name == "" {
		t.Fatalf("Bazel must provide TEST_SRCDIR and %s", variable)
	}
	return filepath.Join(root, filepath.FromSlash(name))
}

func Open(t testing.TB, archive string) *Image {
	t.Helper()
	member := func(name string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "tar", "-xOf", archive, "--", name).Output()
		if err != nil {
			t.Fatalf("read %s from image archive %s: %v", name, archive, err)
		}
		return out
	}
	var manifest []struct{ Config string }
	if err := json.Unmarshal(member("manifest.json"), &manifest); err != nil {
		t.Fatalf("decode image manifest: %v", err)
	}
	if len(manifest) != 1 || manifest[0].Config == "" {
		t.Fatalf("%s must declare one image with a configuration: %+v", archive, manifest)
	}
	var metadata struct {
		Architecture string `json:"architecture"`
		Config       Config `json:"config"`
	}
	if err := json.Unmarshal(member(manifest[0].Config), &metadata); err != nil {
		t.Fatalf("decode image configuration: %v", err)
	}
	metadata.Config.Architecture = metadata.Architecture
	image := &Image{Config: metadata.Config, root: t.TempDir()}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	var flattenLog, extractLog bytes.Buffer
	flatten := exec.CommandContext(t.Context(), "crane", "export", "-", "-")
	flatten.Stdin, flatten.Stderr = file, &flattenLog
	stream, err := flatten.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	extract := exec.CommandContext(t.Context(), "tar", "-xf", "-", "-C", image.root, "--no-same-owner", "--no-same-permissions")
	extract.Stderr = &extractLog
	input, err := extract.StdinPipe()
	if err != nil {
		_ = stream.Close()
		t.Fatal(err)
	}
	if err := extract.Start(); err != nil {
		_ = input.Close()
		_ = stream.Close()
		t.Fatal(err)
	}
	if err := flatten.Start(); err != nil {
		_ = input.Close()
		_ = stream.Close()
		t.Fatal(errors.Join(err, extract.Wait()))
	}

	var streamErr error
	if executable := image.entrypointPath(); executable != "" {
		streamErr = image.readEntrypointHeaders(io.TeeReader(stream, input), executable)
		if streamErr == nil {
			_, streamErr = io.Copy(io.Discard, stream)
		}
	} else {
		_, streamErr = io.Copy(input, stream)
	}
	_ = input.Close()
	_ = stream.Close()
	if err := errors.Join(streamErr, extract.Wait(), flatten.Wait()); err != nil {
		t.Fatalf("extract image archive %s: %v\n%s%s", archive, err, &flattenLog, &extractLog)
	}
	return image
}

func (image *Image) entrypointPath() string {
	if len(image.Config.Entrypoint) != 0 {
		executable := image.Config.Entrypoint[0]
		if path.IsAbs(executable) && path.Clean(executable) == executable && executable != "/" {
			return executable
		}
	}
	return ""
}

func (image *Image) readEntrypointHeaders(stream io.Reader, executable string) error {
	image.entrypointHeaders = make(map[string]*tar.Header)
	headers := tar.NewReader(stream)
	for {
		header, err := headers.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read image tar headers: %w", err)
		}
		name := path.Join("/", header.Name)
		if name == executable || name == "/" || strings.HasPrefix(executable, name+"/") {
			image.entrypointHeaders[name] = header
		}
	}
}

// AssertExecutableEntrypoint checks the archived mode of a literal absolute
// entrypoint and its directories for the configured non-root numeric UID:GID.
// A symlink or hard link on that path needs a check that resolves the link.
func (image *Image) AssertExecutableEntrypoint(t testing.TB) {
	t.Helper()
	executable := image.entrypointPath()
	if executable == "" {
		t.Fatalf("expected a literal absolute image entrypoint: %q", image.Config.Entrypoint)
	}
	user, group, _ := strings.Cut(image.Config.User, ":")
	uid, uidErr := strconv.ParseUint(user, 10, 32)
	gid, gidErr := strconv.ParseUint(group, 10, 32)
	if uidErr != nil || gidErr != nil || uid == 0 {
		t.Fatalf("image entrypoint check requires a non-root numeric UID:GID, got %q", image.Config.User)
	}

	for name := executable; ; name = path.Dir(name) {
		header := image.entrypointHeaders[name]
		if header == nil {
			t.Fatalf("missing image tar header for %q on entrypoint path %q", name, executable)
		}
		wantType, permission := byte(tar.TypeDir), "search"
		if name == executable {
			wantType, permission = tar.TypeReg, "execute"
		}
		if header.Typeflag != wantType {
			t.Fatalf("image tar header for %q has type %q, want %q for %s permission", name, header.Typeflag, wantType, permission)
		}

		class, bit := "other", int64(0o001)
		switch {
		case uint64(header.Uid) == uid:
			class, bit = "owner", 0o100
		case uint64(header.Gid) == gid:
			class, bit = "group", 0o010
		}
		if header.Mode&bit == 0 {
			t.Fatalf("image path %q (mode %04o, owner %d:%d) denies %s permission to configured user %s (%s bits)", name, header.Mode, header.Uid, header.Gid, permission, image.Config.User, class)
		}
		if name == "/" {
			return
		}
	}
}

func (image *Image) Path(t testing.TB, imagePath string) string {
	t.Helper()
	if !filepath.IsAbs(imagePath) {
		t.Fatalf("image path must be absolute: %q", imagePath)
	}
	return filepath.Join(image.root, filepath.Clean(imagePath))
}

func (image *Image) Command(t testing.TB, executable string, args ...string) *exec.Cmd {
	t.Helper()
	binary := image.Path(t, executable)
	AssertStatic(t, binary, runtime.GOARCH)
	cmd := exec.CommandContext(t.Context(), binary, args...)
	cmd.Dir = image.root
	if image.Config.WorkingDir != "" {
		cmd.Dir = image.Path(t, image.Config.WorkingDir)
	}
	cmd.Env = append([]string{}, image.Config.Env...)
	return cmd
}

func AssertStatic(t testing.TB, binary, architecture string) {
	t.Helper()
	image, err := elf.Open(binary)
	if err != nil {
		t.Fatalf("read executable %s: %v", binary, err)
	}
	defer image.Close()
	want := elf.EM_X86_64
	if architecture == "arm64" {
		want = elf.EM_AARCH64
	}
	if image.Machine != want || (image.Type != elf.ET_EXEC && image.Type != elf.ET_DYN) {
		t.Fatalf("%s has ELF machine %s and type %s; want an executable for %s", binary, image.Machine, image.Type, want)
	}
	for _, header := range image.Progs {
		if header.Type == elf.PT_INTERP {
			t.Fatalf("%s requires an ELF program interpreter", binary)
		}
	}
	if libraries, err := image.ImportedLibraries(); err != nil || len(libraries) != 0 {
		t.Fatalf("%s is not a static executable: shared libraries %v, error %v", binary, libraries, err)
	}
}
