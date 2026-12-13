package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// Tests in this package are serial: each sets PATH (t.Setenv), and the stand-ins they write have
// no concurrent fork in this process (docs/testing/a-file-a-test-runs.md).

const (
	tag = "legion-envoy-smoke:0123456789ab"
	// inspectCommand is the command of testdata/listener-runtime-image-inspect.txt, a native
	// capture of an image of the classic store.
	inspectCommand = "'docker' 'image' 'inspect' 'ghcr.io/cybermonklabs/legion/ci@sha256:a3bba7dc7dbcc1f37c2856c51fc9a7fac96608f50cb87b1b4e4d8b8c85ae988e'"
	// infoCommand is the command of testdata/docker-info-amd64.txt, a native capture of a daemon
	// of the classic store.
	infoCommand = "'docker' 'info' '--format' '{{json .}}'"
)

// rig is one test's world: an archive, stand-in skopeo and docker programs on PATH, and what docker
// answers. The archive is synthetic (ocitest); its config names the layers of the captured image.
type rig struct {
	t       *testing.T
	dir     string
	cat     string
	archive string
	image   ocitest.Image
	// inspect is what docker image inspect prints once skopeo copied, and info what docker info
	// prints. stale is what docker image inspect prints before the copy: an image an earlier load
	// left under the tag, "" for a tag that names no image yet.
	inspect, info, stale string
	// capturedID and capturedLayers are the captured image's .Id and .RootFS.Layers.
	capturedID     string
	capturedLayers []string
}

type outcome struct {
	code           int
	stdout, stderr string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{
		t: t, dir: t.TempDir(), cat: cat,
		inspect: capture(t, "listener-runtime-image-inspect.txt", inspectCommand),
		info:    capture(t, "docker-info-amd64.txt", infoCommand),
	}
	var images []struct {
		ID     string `json:"Id"`
		RootFS struct{ Layers []string }
	}
	if err := json.Unmarshal([]byte(r.inspect), &images); err != nil || len(images) != 1 || len(images[0].RootFS.Layers) == 0 {
		t.Fatalf("the native inspect capture holds no one image with layers: %v", err)
	}
	r.capturedID, r.capturedLayers = images[0].ID, images[0].RootFS.Layers
	r.archive = filepath.Join(r.dir, "listener.oci.tar")
	r.setImage(ocitest.NewImage("listener", r.capturedLayers...))
	return r
}

// setImage writes image as the rig's archive.
func (r *rig) setImage(image ocitest.Image) {
	r.image = image
	ocitest.Write(r.t, r.archive, ocitest.Entries(image))
}

// asLoaded is the captured inspect with its .Id changed to the archive's config digest
// (synthetic), as the classic store names the image the archive holds.
func (r *rig) asLoaded() string {
	r.t.Helper()
	if !strings.Contains(r.inspect, r.capturedID) {
		r.t.Fatalf("the native inspect capture does not hold its id %s", r.capturedID)
	}
	return strings.Replace(r.inspect, r.capturedID, r.image.ConfigDigest, 1)
}

// containerdInfo is the captured docker info with a driver-type row of the containerd image store
// added to its DriverStatus (synthetic).
func (r *rig) containerdInfo() string {
	r.t.Helper()
	var info map[string]any
	if err := json.Unmarshal([]byte(r.info), &info); err != nil {
		r.t.Fatal(err)
	}
	status, _ := info["DriverStatus"].([]any)
	info["DriverStatus"] = append(status, []any{"driver-type", "io.containerd.snapshotter.v1"})
	data, err := json.Marshal(info)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

// run writes the stand-ins and runs the program with args. Each stand-in answers only the exact
// command line the program must run, records each call it takes, and fails any other call; docker
// answers an inspect with the loaded image only after skopeo copied the archive, and before it
// with the stale image, or not at all where none is.
func (r *rig) run(args ...string) outcome {
	r.t.Helper()
	path := func(name string) string { return filepath.Join(r.dir, name) }
	writeFile(r.t, path("inspect"), r.inspect, 0o644)
	writeFile(r.t, path("info"), r.info, 0o644)
	if r.stale != "" {
		writeFile(r.t, path("stale"), r.stale, 0o644)
	}
	calls, copied, cat := shellWord(path("calls")), shellWord(path("copied")), shellWord(r.cat)
	// The two progress lines skopeo prints are synthetic.
	writeFile(r.t, path("stubs/skopeo"), "#!/bin/sh\n"+
		"printf '%s\\n' \"skopeo $*\" >> "+calls+"\n"+
		argChecks("copy", "--insecure-policy", "oci-archive:"+r.archive, "docker-daemon:"+tag)+" || exit 89\n"+
		": > "+copied+"\n"+
		"printf '%s\\n' 'Getting image source signatures' 'Writing manifest to image destination'\n", 0o755)
	writeFile(r.t, path("stubs/docker"), "#!/bin/sh\n"+
		"printf '%s\\n' \"docker $*\" >> "+calls+"\n"+
		"if "+argChecks("image", "inspect", tag)+"; then\n"+
		"  [ -e "+copied+" ] && exec "+cat+" "+shellWord(path("inspect"))+"\n"+
		"  [ -e "+shellWord(path("stale"))+" ] && exec "+cat+" "+shellWord(path("stale"))+"\n"+
		"  exit 84\n"+
		"fi\n"+
		"if "+argChecks("info", "--format", "{{json .}}")+"; then exec "+cat+" "+shellWord(path("info"))+"; fi\n"+
		"exit 89\n", 0o755)
	r.t.Setenv("PATH", path("stubs"))
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), args, &stdout, &stderr)
	return outcome{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// calls are the command lines the stand-ins took, in order.
func (r *rig) calls() []string {
	data, err := os.ReadFile(filepath.Join(r.dir, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (r *rig) requireFailed(got outcome, code int, want string) {
	r.t.Helper()
	if got.code != code || got.stdout != "" || !strings.Contains(got.stderr, want) {
		r.t.Fatalf("run = %d, stdout %q, stderr %q; want %d, no stdout and an error that says %q", got.code, got.stdout, got.stderr, code, want)
	}
}

// On the classic store, a load whose image has the archive's layers and config prints the
// reference and nothing else: skopeo's progress stays off stdout. It copies before it inspects.
func TestTheLoaderPrintsTheReferenceItLoadedAndNothingElse(t *testing.T) {
	r := newRig(t)
	r.inspect = r.asLoaded()
	got := r.run(r.archive, tag)
	if got.code != 0 || got.stdout != tag+"\n" {
		t.Fatalf("run = %d, stdout %q, stderr %q; want 0 and the reference alone", got.code, got.stdout, got.stderr)
	}
	want := []string{
		"skopeo copy --insecure-policy oci-archive:" + r.archive + " docker-daemon:" + tag,
		"docker image inspect " + tag,
		"docker info --format {{json .}}",
	}
	if calls := r.calls(); !slices.Equal(calls, want) {
		t.Fatalf("the calls = %q; want %q", calls, want)
	}
}

// A missing archive, and an archive that holds two images, fail before anything is copied.
func TestAnArchiveThatIsMissingOrOfTwoImagesFailsBeforeTheCopy(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		r := newRig(t)
		if err := os.Remove(r.archive); err != nil {
			t.Fatal(err)
		}
		r.requireFailed(r.run(r.archive, tag), 1, "no such file")
		if calls := r.calls(); calls != nil {
			t.Fatalf("a missing archive ran %q", calls)
		}
	})
	t.Run("two_images", func(t *testing.T) {
		r := newRig(t)
		ocitest.Write(t, r.archive, ocitest.Entries(r.image, ocitest.NewImage("other", ocitest.LayerDigest("other"))))
		r.requireFailed(r.run(r.archive, tag), 1, "names 2 manifests")
		if calls := r.calls(); calls != nil {
			t.Fatalf("an archive of two images ran %q", calls)
		}
	})
}

// A tag that already names an image, an earlier build's under the same reference, is copied over:
// the loader copies the archive before it reads the tag, never takes the image the tag held, and
// the tag then names the archive's image. The stale image is the captured one, whose .Id is
// another config's.
func TestAStaleImageUnderTheTagIsReplacedByTheArchives(t *testing.T) {
	r := newRig(t)
	r.stale = r.inspect
	r.inspect = r.asLoaded()
	got := r.run(r.archive, tag)
	if got.code != 0 || got.stdout != tag+"\n" {
		t.Fatalf("run = %d, stdout %q, stderr %q; want 0 and the reference alone", got.code, got.stdout, got.stderr)
	}
	if calls := r.calls(); len(calls) == 0 || !strings.HasPrefix(calls[0], "skopeo copy ") {
		t.Fatalf("the calls = %q; want the copy first, before the tag is read", calls)
	}
}

// An image the daemon holds under the tag whose layers are not the archive config's diff_ids
// fails the load, on either image store.
func TestALoadedImageWhoseLayersAreNotTheArchiveDiffIDsFails(t *testing.T) {
	for _, store := range []string{"classic", "containerd"} {
		t.Run(store, func(t *testing.T) {
			r := newRig(t)
			if store == "containerd" {
				r.info = r.containerdInfo()
			}
			r.setImage(ocitest.NewImage("listener", append(slices.Clone(r.capturedLayers), ocitest.LayerDigest("app"))...))
			r.inspect = r.asLoaded()
			r.requireFailed(r.run(r.archive, tag), 1, "not the diff_ids")
		})
	}
}

// On the classic store an image whose .Id is not the archive's config digest fails the load, and
// on the containerd store, which names an image by its manifest, the same image loads: only the
// .Id check is skipped there. The captured image's .Id is another config's.
func TestOnlyTheClassicStoreHoldsTheIdToTheConfigDigest(t *testing.T) {
	t.Run("classic", func(t *testing.T) {
		r := newRig(t)
		r.requireFailed(r.run(r.archive, tag), 1, "not the archive's config "+r.image.ConfigDigest)
	})
	t.Run("containerd", func(t *testing.T) {
		r := newRig(t)
		r.info = r.containerdInfo()
		got := r.run(r.archive, tag)
		if got.code != 0 || got.stdout != tag+"\n" {
			t.Fatalf("run = %d, stdout %q, stderr %q; want 0 and the reference", got.code, got.stdout, got.stderr)
		}
	})
}

// A command line that is not an archive and a <repository:tag> exits 2 before anything runs.
func TestACommandLineThatIsNoArchiveAndTagIsAUsageError(t *testing.T) {
	for name, args := range map[string]func(r *rig) []string{
		"no_arguments":      func(r *rig) []string { return nil },
		"archive_alone":     func(r *rig) []string { return []string{r.archive} },
		"third_argument":    func(r *rig) []string { return []string{r.archive, tag, "extra"} },
		"untagged":          func(r *rig) []string { return []string{r.archive, "legion-envoy-smoke"} },
		"digest":            func(r *rig) []string { return []string{r.archive, "legion-envoy-smoke@" + r.image.ConfigDigest} },
		"upper_case":        func(r *rig) []string { return []string{r.archive, "Legion-Envoy-Smoke:latest"} },
		"colon_in_the_path": func(r *rig) []string { return []string{r.archive + ":latest", tag} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.requireFailed(r.run(args(r)...), 2, usage)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a usage error ran %q", calls)
			}
		})
	}
}

// capture is a native capture's output: the file's bytes after its first line, which names the
// command that printed them.
func capture(t *testing.T, name, command string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := strings.Cut(string(data), "\n")
	if !ok || header != "# command: "+command {
		t.Fatalf("%s has no first line naming %s: %q", name, command, header)
	}
	return payload
}

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// argChecks is shell that holds a stand-in's arguments to want, one for one.
func argChecks(want ...string) string {
	checks := []string{fmt.Sprintf(`[ "$#" = %d ]`, len(want))}
	for i, arg := range want {
		checks = append(checks, fmt.Sprintf(`[ "${%d}" = %s ]`, i+1, shellWord(arg)))
	}
	return strings.Join(checks, " && ")
}
