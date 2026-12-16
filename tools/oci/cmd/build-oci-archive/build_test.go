package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// Under umask 077, a 0644 and a 0755 entry unpack as 0644 and 0755, and a directory as its header
// says: the umask changes no mode the tar gives.
func TestUnpackKeepsModes(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "context.tar")
	writeContextTar(t, tarPath, map[string]contextFile{
		"m/plain.txt": {"plain\n", 0o644},
		"m/run.sh":    {"#!/bin/sh\n", 0o755},
	})
	out := filepath.Join(dir, "out")
	if err := unpackContext(tarPath, out); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{"m": 0o755, "m/plain.txt": 0o644, "m/run.sh": 0o755} {
		info, err := os.Stat(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s has mode %o; want %o", name, got, want)
		}
	}
	if data, err := os.ReadFile(filepath.Join(out, "m/plain.txt")); err != nil || string(data) != "plain\n" {
		t.Fatalf("m/plain.txt = %q, %v; want its bytes", data, err)
	}
}

// A link, a device, an absolute path, a path with "..", and a path twice are refused, and nothing
// is written outside the directory.
func TestUnpackRefusesLinkAndDotDot(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		header        tar.Header
	}{
		{"symlink", "and a context holds only directories and regular files", tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}},
		{"hard_link", "and a context holds only directories and regular files", tar.Header{Name: "link", Typeflag: tar.TypeLink, Linkname: "a"}},
		{"device", "and a context holds only directories and regular files", tar.Header{Name: "null", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}},
		{"absolute", "no clean path inside the context", tar.Header{Name: "/escape", Typeflag: tar.TypeReg}},
		{"dot_dot", "no clean path inside the context", tar.Header{Name: "../escape", Typeflag: tar.TypeReg}},
		{"inner_dot_dot", "no clean path inside the context", tar.Header{Name: "a/../../escape", Typeflag: tar.TypeReg}},
		{"twice", "holds a twice", tar.Header{Name: "a", Typeflag: tar.TypeReg}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			var buffer bytes.Buffer
			writer := tar.NewWriter(&buffer)
			for _, header := range []tar.Header{{Name: "a", Typeflag: tar.TypeReg, Mode: 0o644}, test.header} {
				header.ModTime = time.Unix(0, 0)
				if err := writer.WriteHeader(&header); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			tarPath := filepath.Join(dir, "context.tar")
			writeFile(t, tarPath, buffer.String(), 0o644)
			err := unpackContext(tarPath, filepath.Join(dir, "sub", "out"))
			if err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("unpackContext = %v; want a refusal that says %q", err, test.refusal)
			}
			if _, err := os.Lstat(filepath.Join(dir, "sub", "escape")); !os.IsNotExist(err) {
				t.Fatalf("unpackContext wrote outside its directory: %v", err)
			}
		})
	}
}

// The build gets SOURCE_DATE_EPOCH first, then every build argument and build argument file's
// value, sorted by name, and the named contexts sorted; the file's value loses one trailing newline.
func TestBuildArgsAreSortedAndFixed(t *testing.T) {
	r := newRig(t)
	r.cfg.BuildArgs = map[string]string{"ZED": "z", "ALPHA": "a", "LEGION_REVISION": strings.Repeat("0", 40)}
	r.requireBuilt(r.build())
	build := r.call("docker buildx build ")
	want := " --build-arg SOURCE_DATE_EPOCH=0 --build-arg ALPHA=a --build-arg LEGION_CONTRACT_ORDER=v1:20261215000000_alpha" +
		" --build-arg LEGION_REVISION=" + strings.Repeat("0", 40) + " --build-arg ZED=z --build-context "
	if !strings.Contains(build, want) {
		t.Fatalf("the build = %q; want the build arguments in the order %q", build, want)
	}
	if strings.Count(build, "--build-arg") != 5 {
		t.Fatalf("the build = %q; want five build arguments", build)
	}
	for _, refused := range []struct{ name, why string }{
		{"SOURCE_DATE_EPOCH", "source_date_epoch gives it"},
		{"BUILDKIT_SYNTAX", "it names a frontend BuildKit would fetch"},
	} {
		r := newRig(t)
		r.cfg.BuildArgs[refused.name] = "x"
		r.requireRefused(r.build(), "the build argument "+refused.name+" is not the config's to give: "+refused.why)
		if calls := r.calls(); calls != nil {
			t.Fatalf("a refused build argument ran %q", calls)
		}
	}
	r = newRig(t)
	r.stamp = "v1:a\nv1:b\n"
	r.requireRefused(r.build(), "holds a newline before its end or a NUL")
}

// The builder is made with no network, and the build is asked for none.
func TestNetworkNoneOnBuildAndBuilder(t *testing.T) {
	r := newRig(t)
	r.requireBuilt(r.build())
	create := r.call("docker buildx create ")
	if !strings.Contains(create, " --driver docker-container --driver-opt image="+nativeBuildkitImage+" --driver-opt network=none --bootstrap") {
		t.Fatalf("the builder was made with %q; want the pinned image and network=none", create)
	}
	name := strings.Fields(create)[4]
	if !strings.HasPrefix(name, "legion-oci-") || len(name) != len("legion-oci-")+16 {
		t.Fatalf("the builder's name %q is not legion-oci-<16 hex>", name)
	}
	if build := r.call("docker buildx build "); !strings.HasPrefix(build, "docker buildx build --builder "+name+" --network=none --file ") {
		t.Fatalf("the build = %q; want it on %s with --network=none", build, name)
	}
	if got := r.call("docker inspect --format "); got != "docker inspect --format {{.HostConfig.NetworkMode}} {{.Image}} buildx_buildkit_"+name+"0" {
		t.Fatalf("the container check = %q; want docker inspect of buildx_buildkit_%s0", got, name)
	}
	want := []string{"docker image inspect ", "docker buildx create ", "docker buildx inspect ", "docker inspect ", "docker buildx build ", "docker buildx rm " + name}
	calls := r.calls()
	if len(calls) != len(want) {
		t.Fatalf("the calls = %q; want %d calls in the order %q", calls, len(want), want)
	}
	for i := range want {
		if !strings.HasPrefix(calls[i], want[i]) {
			t.Fatalf("call %d = %q; want %q", i+1, calls[i], want[i])
		}
	}
}

// A BuildKit image the Docker lacks fails, naming the pull to run, and pulls nothing: the program
// runs no command but the inspect.
func TestBuilderImageAbsentFails(t *testing.T) {
	r := newRig(t)
	r.imageAbsent = true
	r.requireRefused(r.build(), "the BuildKit image "+nativeBuildkitImage+" is not in this Docker")
	got := r.build()
	if !strings.Contains(got.stderr, "run docker pull "+nativeBuildkitImage+" before Bazel") {
		t.Fatalf("stderr %q names no docker pull", got.stderr)
	}
	for _, call := range r.calls() {
		if !strings.HasPrefix(call, "docker image inspect ") {
			t.Fatalf("an absent image ran %q", call)
		}
	}
}

// A builder whose container Docker reports on a network, or on another image, fails before the
// build, and the builder is removed.
func TestBuilderNetworkModeMustBeNone(t *testing.T) {
	for _, network := range []string{"bridge " + syntheticImageID, "host " + syntheticImageID, "none sha256:" + strings.Repeat("f", 64)} {
		t.Run(strings.Fields(network)[0], func(t *testing.T) {
			r := newRig(t)
			r.network = network
			r.requireRefused(r.build(), "a container with no network on the pinned BuildKit image")
			if r.call("docker buildx build ") != "" {
				t.Fatal("a builder with a network built")
			}
			if r.call("docker buildx rm ") == "" {
				t.Fatal("the refused builder was not removed")
			}
		})
	}
}

// A syntax directive in the leading block is refused before any command runs, in any case and
// after an escape directive; one after the block is a comment and builds.
func TestRefusesSyntaxDirective(t *testing.T) {
	for _, head := range []string{
		"# syntax=docker/dockerfile:1\n",
		"#SYNTAX = docker/dockerfile:1.7\n",
		"# escape=`\n# syntax=docker/dockerfile:1\n",
		"\ufeff# syntax=docker/dockerfile:1\n",
	} {
		r := newRig(t)
		r.dockerfile = head + r.dockerfile
		r.requireRefused(r.build(), "in a syntax directive, which a builder with no network cannot fetch")
		if calls := r.calls(); calls != nil {
			t.Fatalf("a syntax directive ran %q", calls)
		}
	}
	r := newRig(t)
	r.dockerfile = "# A comment ends the directive block.\n# syntax=docker/dockerfile:1\n" + r.dockerfile
	r.requireBuilt(r.build())
}

// The context's copy of the Dockerfile must be the declared Dockerfile, byte for byte, and must be
// in the context at all.
func TestRefusesDockerfileNotInContext(t *testing.T) {
	r := newRig(t)
	r.contextFiles[r.cfg.Dockerfile] = contextFile{"FROM scratch\n", 0o644}
	r.requireRefused(r.build(), "the context's pkg/Dockerfile is not the declared Dockerfile pkg/Dockerfile: their SHA-256 differ")
	if calls := r.calls(); calls != nil {
		t.Fatalf("a mismatched Dockerfile ran %q", calls)
	}
	r = newRig(t)
	r.cfg.Dockerfile = "pkg/Missing.Dockerfile"
	config := r.write()
	// write put the Dockerfile at cfg.Dockerfile; write the tar again without it.
	writeContextTar(t, r.inExecroot(r.cfg.ContextTar), r.contextFiles)
	r.requireRefused(r.run("build", "--config", config, "--out", r.out, "--metadata", r.meta), "the context holds no regular file pkg/Missing.Dockerfile")
}

// A base whose index.json names two manifests, or none, or which holds no oci-layout, is refused,
// naming the base.
func TestOciLayoutContextNeedsOneManifest(t *testing.T) {
	two := `{"schemaVersion":2,"manifests":[{"digest":"` + syntheticDigest("a") + `"},{"digest":"` + syntheticDigest("b") + `"}]}`
	for _, test := range []struct{ name, index, refusal string }{
		{"two", two, "index.json names 2 manifests, and a base's layout names exactly one"},
		{"none", `{"schemaVersion":2,"manifests":[]}`, "index.json names 0 manifests"},
		{"not_a_digest", `{"schemaVersion":2,"manifests":[{"digest":"latest"}]}`, `names the manifest "latest", which is no sha256 digest`},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			r.baseIndex = test.index
			got := r.build()
			r.requireRefused(got, test.refusal)
			if !strings.Contains(got.stderr, "the base "+baseReference) {
				t.Fatalf("stderr %q does not name the base", got.stderr)
			}
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused base ran %q", calls)
			}
		})
	}
	r := newRig(t)
	config := r.write()
	if err := os.Remove(filepath.Join(r.inExecroot(r.cfg.Contexts[0].Path), "oci-layout")); err != nil {
		t.Fatal(err)
	}
	r.requireRefused(r.run("build", "--config", config, "--out", r.out, "--metadata", r.meta), "holds no oci-layout, so it is no OCI image layout")
}

// A base is passed as <FROM reference>=oci-layout://<absolute dir>@<the index's one digest>, and a
// directory context as <name>=<absolute dir>, sorted.
func TestBaseContextPassedAsOciLayout(t *testing.T) {
	r := newRig(t)
	r.requireBuilt(r.build())
	build := r.call("docker buildx build ")
	base := "--build-context " + baseReference + "=oci-layout://" + r.inExecroot(r.cfg.Contexts[0].Path) +
		"@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3"
	dir := "--build-context fetch-mise=" + r.inExecroot(r.cfg.Contexts[1].Path)
	if !strings.Contains(build, " "+dir+" "+base+" ") {
		t.Fatalf("the build = %q; want %q then %q", build, dir, base)
	}
	if !strings.Contains(build, " --file "+r.path("out")+"/.build-oci-archive-") || !strings.Contains(build, "/context/pkg/Dockerfile ") {
		t.Fatalf("the build = %q; want the Dockerfile of the unpacked context", build)
	}
}

// A base's key is a full FROM reference and a context's a context name: base-tools is neither.
func TestBasesKeyMustBeFromReference(t *testing.T) {
	for _, test := range []struct {
		kind, refusal string
	}{
		{kindOCILayout, `the base "base-tools" is no FROM reference`},
		{kindDir, `the context "base-tools" is no context name`},
	} {
		t.Run(test.kind, func(t *testing.T) {
			r := newRig(t)
			r.cfg.Contexts[0] = namedContext{Name: "base-tools", Path: "bazel-out/k8-fastbuild/bin/pkg/app.contexts/base-tools", Kind: test.kind}
			r.requireRefused(r.build(), test.refusal)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused key ran %q", calls)
			}
		})
	}
}

// A failed build leaves no output and removes its builder.
func TestBuilderRemovedOnFailure(t *testing.T) {
	r := newRig(t)
	r.buildFails = true
	r.requireRefused(r.build(), "docker buildx build: docker failed")
	name := strings.Fields(r.call("docker buildx create "))[4]
	if r.call("docker buildx rm "+name) == "" {
		t.Fatalf("the builder %s was not removed: %q", name, r.calls())
	}
}

// A build that runs past deadline_seconds is killed, fails naming the deadline, and still removes
// its builder.
func TestDeadlineKillsBuild(t *testing.T) {
	r := newRig(t)
	r.cfg.DeadlineSeconds = 1
	r.buildSleeps = true
	got := r.build()
	r.requireRefused(got, "the build passed its deadline of 1 seconds (deadline_seconds), and was stopped")
	if got.elapsed > 10*time.Second {
		t.Fatalf("the build took %v; want it killed at its 1-second deadline", got.elapsed)
	}
	if r.call("docker buildx rm ") == "" {
		t.Fatal("a build stopped at its deadline left its builder")
	}
}

// The metadata holds exactly the five keys, sorted, and no path of the run; --out is the archive
// the build wrote, byte for byte.
func TestMetadataHoldsNoHostValue(t *testing.T) {
	r := newRig(t)
	image := ocitest.NewImage("app", ocitest.LayerDigest("app"))
	r.built = ocitest.Entries(image)
	metadata := r.requireBuilt(r.build())
	want := map[string]string{
		"archive_sha256":  r.builtSHA256,
		"buildkit_image":  nativeBuildkitImage,
		"config_digest":   image.ConfigDigest,
		"manifest_digest": image.ManifestDigest,
		"platform":        "linux/amd64",
	}
	if !maps.Equal(metadata, want) {
		t.Fatalf("the metadata = %v; want %v", metadata, want)
	}
	data, err := os.ReadFile(r.meta)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, line := range strings.Split(string(data), "\n") {
		if key, _, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			keys = append(keys, strings.Trim(key, `"`))
		}
	}
	if !slices.IsSorted(keys) || len(keys) != 5 {
		t.Fatalf("the metadata's keys %v are not the five, sorted", keys)
	}
	if bytes.Contains(data, []byte(r.dir)) {
		t.Fatalf("the metadata names a path of the run: %s", data)
	}
	archive, err := os.ReadFile(r.out)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != r.builtSHA256 {
		t.Fatal("--out is not the archive the build wrote")
	}
	if entries, err := os.ReadDir(r.path("out")); err != nil || len(entries) != 2 {
		t.Fatalf("the output directory holds %v (%v); want the archive and the metadata alone", entries, err)
	}
}

// An archive for another platform than the one asked for is refused.
func TestBuiltPlatformMustBeAsked(t *testing.T) {
	r := newRig(t)
	r.cfg.Platform = "linux/arm64"
	r.requireRefused(r.build(), "the built image is for linux/amd64, and the config asks for linux/arm64")
}

// contexts unpacks the tar into --unpack-to with its modes and prints the lines buildx takes,
// without running docker.
func TestContextsPrintsBuildxLines(t *testing.T) {
	r := newRig(t)
	config := r.write()
	unpack := r.path("unpacked")
	got := r.run("contexts", "--config", config, "--execroot", r.execroot, "--unpack-to", unpack)
	if got.code != 0 {
		t.Fatalf("contexts = %d, %s; want 0", got.code, got.stderr)
	}
	want := "context=" + unpack + "\n" +
		"file=" + filepath.Join(unpack, "pkg/Dockerfile") + "\n" +
		"build-context=fetch-mise=" + r.inExecroot(r.cfg.Contexts[1].Path) + "\n" +
		"build-context=" + baseReference + "=oci-layout://" + r.inExecroot(r.cfg.Contexts[0].Path) + "@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3\n"
	if got.stdout != want {
		t.Fatalf("contexts printed\n%s\nwant\n%s", got.stdout, want)
	}
	if info, err := os.Stat(filepath.Join(unpack, "pkg/run.sh")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("pkg/run.sh unpacked as %v, %v; want 0755", info, err)
	}
	if calls := r.calls(); calls != nil {
		t.Fatalf("contexts ran %q", calls)
	}
	again := r.run("contexts", "--config", config, "--execroot", r.execroot, "--unpack-to", unpack)
	if again.code != 1 || !strings.Contains(again.stderr, "is not empty") {
		t.Fatalf("contexts into a full directory = %d, %s; want 1", again.code, again.stderr)
	}
}
