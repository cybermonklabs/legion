package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// The metadata names the native builder of the capture, the identity's two values, the inputs, and
// the archive the build wrote, which is --out byte for byte; its keys are sorted and it holds no
// path of the run. With the docker driver (the native capture changed to that driver, synthetic),
// it names no builder image.
func TestTheMetadataNamesTheBuilderTheValuesTheInputsAndTheArchive(t *testing.T) {
	for _, test := range []struct {
		name, image string
		edit        func(inspect string) string
	}{
		{"docker_container", nativeBuildkitImage, func(inspect string) string { return inspect }},
		{"docker_driver", "", func(inspect string) string {
			var lines []string
			for _, line := range strings.Split(inspect, "\n") {
				if !strings.HasPrefix(line, "Driver Options:") {
					lines = append(lines, strings.Replace(line, "Driver:        docker-container", "Driver:        docker", 1))
				}
			}
			return strings.Join(lines, "\n")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			r.inspect = test.edit(r.inspect)
			image := ocitest.NewImage("app", ocitest.LayerDigest("app"))
			r.built = ocitest.Entries(image)
			metadata := r.requireBuilt(r.run(r.args()))
			want := map[string]string{
				"builder_image":         test.image,
				"buildkit_version":      "v0.33.1",
				"buildx_version":        "v0.39.1",
				"docker_server_version": "28.0.4",
				"SOURCE_DATE_EPOCH":     r.identity["SOURCE_DATE_EPOCH"],
				"DISPATCH_BUILD":        r.identity["DISPATCH_BUILD"],
				"inputs_sha256":         wantInputsSHA256(t, r.checkout, r.inputs),
				"archive_sha256":        r.builtSHA256,
				"manifest_digest":       image.ManifestDigest,
				"config_digest":         image.ConfigDigest,
			}
			if !maps.Equal(metadata, want) {
				t.Fatalf("the metadata = %v; want %v", metadata, want)
			}
			archive, err := os.ReadFile(r.out)
			if err != nil {
				t.Fatal(err)
			}
			if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != r.builtSHA256 {
				t.Fatal("--out is not the archive the build wrote")
			}
			data, err := os.ReadFile(r.metadata)
			if err != nil {
				t.Fatal(err)
			}
			if keys := objectKeys(t, data); !slices.IsSorted(keys) {
				t.Fatalf("the metadata's keys %v are not sorted", keys)
			}
			if bytes.Contains(data, []byte(r.dir)) {
				t.Fatalf("the metadata names a path of the run: %s", data)
			}
			if entries, err := os.ReadDir(r.path("out")); err != nil || len(entries) != 2 {
				t.Fatalf("the output directory holds %v (%v); want the archive and the metadata alone", entries, err)
			}
		})
	}
}

// inputs_sha256 changes with one byte of one input and not with the order of the inputs list.
func TestInputsSHA256FollowsEachInputByteAndNotTheOrderOfTheList(t *testing.T) {
	r := newRig(t)
	first := r.requireBuilt(r.run(r.args()))["inputs_sha256"]
	slices.Reverse(r.inputs)
	if reordered := r.requireBuilt(r.run(r.args()))["inputs_sha256"]; reordered != first {
		t.Fatalf("inputs_sha256 changed with the order of the list: %s, then %s", first, reordered)
	}
	writeFile(t, filepath.Join(r.checkout, "packages/app/main.go"), "package mail\n", 0o644)
	changed := r.requireBuilt(r.run(r.args()))["inputs_sha256"]
	if changed == first {
		t.Fatalf("inputs_sha256 %s did not change with a byte of packages/app/main.go", first)
	}
	if want := wantInputsSHA256(t, r.checkout, r.inputs); changed != want {
		t.Fatalf("inputs_sha256 = %s; want %s, the SHA-256 of the sorted <path> <sha256> lines", changed, want)
	}
}

// An inputs list that names a path outside the checkout, a path twice or a directory is refused.
func TestAnInputsListThatNamesNoCheckoutFileOnceIsRefused(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		inputs        []string
	}{
		{"outside", "no clean path inside the checkout", []string{"packages/app/Dockerfile", "../outside"}},
		{"unclean", "no clean path inside the checkout", []string{"packages/app/./Dockerfile"}},
		{"twice", "name packages/app/main.go twice", []string{"packages/app/main.go", "packages/app/main.go"}},
		{"directory", "the input packages/app/data", []string{"packages/app/data"}},
		{"missing", "the input packages/app/gone.go", []string{"packages/app/gone.go"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			r.inputs = test.inputs
			r.requireRefused(r.run(r.args()), test.refusal)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused inputs list ran %q", calls)
			}
		})
	}
}

// A build on a base hands the build the base's layout, extracted whole, under the build context the
// base is named by, and leaves the layout behind it in no directory.
func TestABuildOnABaseTakesItFromTheExtractedLayout(t *testing.T) {
	r := newRig(t)
	r.buildBase()
	image := ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app"))
	r.built = ocitest.Entries(image)
	metadata := r.requireBuilt(r.run(r.baseArgs()))
	if metadata["config_digest"] != image.ConfigDigest || metadata["archive_sha256"] != r.builtSHA256 {
		t.Fatalf("the metadata = %v; want the config %s of the archive %s", metadata, image.ConfigDigest, r.builtSHA256)
	}
	r.requireEmpty(r.path("tmp"))
}

// A base that fails a check is refused, and so is a built image whose layers do not begin with the
// base's: each leaves no archive, no metadata, no build directory and no extracted layout. The
// faults are synthetic changes of the base the program itself built; where one changes the base
// archive, its metadata is given the changed archive's SHA-256, so that the archive's own fault is
// the one refused.
func TestABaseThatFailsACheckIsRefusedAndLeavesNoOutput(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		fault         func(r *rig, base ocitest.Image)
	}{
		{"missing_base_archive", "the base archive: open", func(r *rig, base ocitest.Image) {
			if err := os.Remove(r.path("base", "base.oci.tar")); err != nil {
				r.t.Fatal(err)
			}
		}},
		{"two_manifests", "names 2 manifests", func(r *rig, base ocitest.Image) {
			r.rewriteBase(ocitest.Entries(base, ocitest.NewImage("other", ocitest.LayerDigest("other"))))
		}},
		{"blob_bytes_not_its_digest", "do not match its digest", func(r *rig, base ocitest.Image) {
			entries := ocitest.Entries(base)
			layer := ocitest.BlobName(ocitest.Digest(base.Layers[0]))
			for i := range entries {
				if entries[i].Name == layer {
					entries[i].Body = []byte("synthetic bytes of another layer\n")
				}
			}
			r.rewriteBase(entries)
		}},
		{"another_epoch", "another SOURCE_DATE_EPOCH", func(r *rig, base ocitest.Image) {
			r.editBaseMetadata("SOURCE_DATE_EPOCH", "1765450001")
		}},
		{"another_build_marker", "another DISPATCH_BUILD", func(r *rig, base ocitest.Image) {
			r.editBaseMetadata("DISPATCH_BUILD", syntheticCommit+".12345678901.1")
		}},
		{"another_archive", "another archive_sha256", func(r *rig, base ocitest.Image) {
			ocitest.Write(r.t, r.path("base", "base.oci.tar"), ocitest.Entries(ocitest.NewImage("base again", ocitest.LayerDigest("base"))))
		}},
		{"built_layers_not_on_the_base", "do not begin with the layers of the base", func(r *rig, base ocitest.Image) {
			r.built = ocitest.Entries(ocitest.NewImage("app", ocitest.LayerDigest("pulled from a registry"), ocitest.LayerDigest("app")))
		}},
		{"built_archive_of_two_manifests", "the built archive", func(r *rig, base ocitest.Image) {
			app := ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app"))
			r.built = ocitest.Entries(app, ocitest.NewImage("other", ocitest.LayerDigest("other")))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			base := r.buildBase()
			test.fault(r, base)
			r.requireRefused(r.run(r.baseArgs()), test.refusal)
		})
	}
}

// rewriteBase writes entries as the base archive and gives its metadata the new archive's SHA-256.
func (r *rig) rewriteBase(entries []ocitest.Entry) {
	r.t.Helper()
	r.editBaseMetadata("archive_sha256", ocitest.Write(r.t, r.path("base", "base.oci.tar"), entries))
}

// editBaseMetadata sets key of the base's metadata to value.
func (r *rig) editBaseMetadata(key, value string) {
	r.t.Helper()
	path := r.path("base", "base.metadata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	var metadata map[string]string
	if err := json.Unmarshal(data, &metadata); err != nil {
		r.t.Fatal(err)
	}
	if _, ok := metadata[key]; !ok {
		r.t.Fatalf("the base metadata has no %s", key)
	}
	metadata[key] = value
	if data, err = json.Marshal(metadata); err != nil {
		r.t.Fatal(err)
	}
	writeFile(r.t, path, string(data), 0o644)
}

// wantInputsSHA256 is the SHA-256 of the sorted lines "<path> <sha256>\n" of paths, each read
// from checkout.
func wantInputsSHA256(t *testing.T, checkout string, paths []string) string {
	t.Helper()
	var lines []string
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(checkout, path))
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf("%s %x\n", path, sha256.Sum256(data)))
	}
	slices.Sort(lines)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, ""))))
}

// objectKeys are the keys of the JSON object data, in the order data holds them.
func objectKeys(t *testing.T, data []byte) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("%q is no JSON object: %v", data, err)
	}
	var keys []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, token.(string))
		if err := decoder.Decode(new(json.RawMessage)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := decoder.Token(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return keys
}
