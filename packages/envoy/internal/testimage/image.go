// Package testimage opens the single-image archive declared by a Bazel test.
package testimage

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

type Image struct {
	Config Config
	root   string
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
	if err := flatten.Start(); err != nil {
		t.Fatal(err)
	}
	extract := exec.CommandContext(t.Context(), "tar", "-xf", "-", "-C", image.root, "--no-same-owner", "--no-same-permissions")
	extract.Stdin, extract.Stderr = stream, &extractLog
	extractErr := extract.Run()
	if extractErr == nil {
		_, extractErr = io.Copy(io.Discard, stream)
	}
	_ = stream.Close()
	if err := errors.Join(extractErr, flatten.Wait()); err != nil {
		t.Fatalf("extract image archive %s: %v\n%s%s", archive, err, &flattenLog, &extractLog)
	}
	return image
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
