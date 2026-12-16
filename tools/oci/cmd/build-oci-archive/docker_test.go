//go:build docker

package main

// The real-docker test of the builder's network, run by hand on a host whose Docker holds the
// pinned BuildKit image and alpine:3, which neither a Bazel action nor CI runs:
//
//	cd tools && TMPDIR=$(mktemp -d) go test -tags docker -run TestBuilderHasNoNetwork ./oci/cmd/build-oci-archive/
//
// It is the control of the builder's network: a build on this program's builder can reach no
// network, whatever its Dockerfile asks for. No CI configuration sets the docker tag, so this run
// by hand is the one that executes it.

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// realBaseImage is the local image the test's base layout is saved from: it holds busybox's wget.
const realBaseImage = "alpine:3"

// Each case builds a three-line Dockerfile on a base handed in as an oci-layout context. RUN true
// is the control, and must build: it shows the builder, the base and the context work, so that a
// failure of the other cases is the network's. RUN --network=default wget and ADD of a URL must
// fail inside the build, never fetch.
func TestBuilderHasNoNetwork(t *testing.T) {
	layout, digest := saveBase(t)
	reference := "ghcr.io/cybermonklabs/legion/ci@" + digest
	before := builderContainers(t)
	for _, test := range []struct {
		name, line string
		builds     bool
	}{
		{"control_run_true", "RUN true", true},
		{"run_network_default_wget", "RUN --network=default wget -q -O- https://example.com", false},
		{"add_url", "ADD https://example.com/ /example.html", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			execroot := t.TempDir()
			dockerfile := "FROM " + reference + "\n" + test.line + "\nCOPY m.txt /m.txt\n"
			writeFile(t, filepath.Join(execroot, "Dockerfile"), dockerfile, 0o644)
			writeContextTar(t, filepath.Join(execroot, "context.tar"), map[string]contextFile{
				"Dockerfile": {dockerfile, 0o644},
				"m.txt":      {"m\n", 0o644},
			})
			c := config{
				ContextTar: "context.tar", Dockerfile: "Dockerfile", DockerfileInput: "Dockerfile",
				Contexts:        []namedContext{{Name: reference, Path: layout, Kind: kindOCILayout}},
				Platform:        "linux/amd64",
				SourceDateEpoch: "0",
				BuilderImage:    nativeBuildkitImage,
				DeadlineSeconds: 300,
			}
			writeFile(t, filepath.Join(execroot, "buildx.json"), string(mustJSON(t, c)), 0o644)
			out, meta := filepath.Join(execroot, "out", "image.oci.tar"), filepath.Join(execroot, "out", "image.oci.json")
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Chdir(execroot)
			var stdout, stderr bytes.Buffer
			code := execute(context.Background(), []string{"build", "--config", "buildx.json", "--out", out, "--metadata", meta}, &stdout, &stderr)
			t.Logf("build-oci-archive exited %d:\n%s", code, stderr.String())
			if test.builds {
				if code != 0 {
					t.Fatalf("the control build failed: %s", stderr.String())
				}
				if _, err := os.Stat(out); err != nil {
					t.Fatalf("the control build wrote no archive: %v", err)
				}
				return
			}
			if code != 1 || !strings.Contains(stderr.String(), "docker buildx build: docker failed") {
				t.Fatalf("build-oci-archive = %d; want 1, failing inside docker buildx build: %s", code, stderr.String())
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed build left %s: %v", out, err)
			}
		})
	}
	if after := builderContainers(t); after != before {
		t.Fatalf("the builder containers were %q before the test and %q after: a builder was left behind", before, after)
	}
}

// saveBase writes realBaseImage as an OCI layout, by docker save, into a directory of the test, and
// returns the directory and the digest of its index.json's one manifest.
func saveBase(t *testing.T) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	saved, err := exec.CommandContext(ctx, "/usr/bin/docker", "save", realBaseImage).Output()
	if err != nil {
		t.Fatalf("docker save %s: %v; run docker pull %s first", realBaseImage, err, realBaseImage)
	}
	dir := filepath.Join(t.TempDir(), "base")
	reader := tar.NewReader(bytes.NewReader(saved))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, filepath.FromSlash(header.Name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
		case tar.TypeReg:
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, target, string(body), 0o644)
		}
	}
	digest, err := layoutDigest(dir)
	if err != nil {
		t.Fatalf("docker save of %s wrote no OCI layout of one manifest: %v", realBaseImage, err)
	}
	return dir, digest
}

// builderContainers are the names of this host's containers of builders this program makes.
func builderContainers(t *testing.T) string {
	t.Helper()
	output, err := exec.Command("/usr/bin/docker", "ps", "-a", "--filter", "name=buildx_buildkit_legion-oci-", "--format", "{{.Names}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
