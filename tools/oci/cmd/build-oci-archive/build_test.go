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
				"inputs_sha256":         wantInputsSHA256(t, r.path("execroot"), r.inputs),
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
	if want := wantInputsSHA256(t, r.path("execroot"), r.inputs); changed != want {
		t.Fatalf("inputs_sha256 = %s; want %s, the SHA-256 of the sorted <name> <file-sha256> lines", changed, want)
	}
}

// Generated identity, external data and executable tool bytes all enter inputs_sha256.
func TestInputsSHA256FollowsGeneratedExternalAndExecutableInputBytes(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(r *rig)
	}{
		{"generated_identity", func(r *rig) { r.identity["SOURCE_DATE_EPOCH"] = "1765450001" }},
		{"external_file", func(r *rig) {
			writeFile(r.t, r.path("external", "library.txt"), "synthetic external Input\n", 0o644)
		}},
		{"executable_tool", func(r *rig) {
			writeFile(r.t, r.path("external", "compiler"), "#!/bin/sh\nexit 1\n", 0o755)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			first := r.requireBuilt(r.run(r.args()))["inputs_sha256"]
			test.mutate(r)
			changed := r.requireBuilt(r.run(r.args()))["inputs_sha256"]
			if changed == first {
				t.Fatalf("inputs_sha256 %s did not change with %s bytes outside the checkout", first, test.name)
			}
			if want := wantInputsSHA256(t, r.path("execroot"), r.inputs); changed != want {
				t.Fatalf("inputs_sha256 = %s; want %s", changed, want)
			}
		})
	}
}

// Relocating every input to another absolute prefix changes no logical name or file hash.
func TestInputsSHA256IgnoresActualInputPrefixes(t *testing.T) {
	r := newRig(t)
	first := r.requireBuilt(r.run(r.args()))["inputs_sha256"]
	for i, input := range r.inputs {
		path := input.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(r.path("execroot"), path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		relocated := r.path("relocated", input.Name)
		writeFile(t, relocated, string(data), 0o755)
		r.inputs[i].Path = relocated
	}
	if relocated := r.requireBuilt(r.run(r.args()))["inputs_sha256"]; relocated != first {
		t.Fatalf("inputs_sha256 changed with actual input prefixes: %s, then %s", first, relocated)
	}
}

// A relative actual path resolves from the action directory, not the list's directory or checkout.
func TestInputPathsResolveFromTheActionWorkingDirectory(t *testing.T) {
	r := newRig(t)
	data, err := json.Marshal(r.inputs)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, r.path("execroot", "manifests", "inputs.json"), string(data), 0o644)
	metadata := r.requireBuilt(r.run(withFlag(r.args(), "inputs", "manifests/inputs.json")))
	if want := wantInputsSHA256(t, r.path("execroot"), r.inputs); metadata["inputs_sha256"] != want {
		t.Fatalf("inputs_sha256 = %s; want %s", metadata["inputs_sha256"], want)
	}
}

// Invalid logical names and missing, empty or non-regular actual paths fail before any command.
func TestAnInputsListWithInvalidNamesOrFilesIsRefusedBeforeAnyCommandRuns(t *testing.T) {
	const source = "packages/app/main.go"
	for _, test := range []struct {
		name, refusal string
		inputs        []declaredInput
	}{
		{"empty_list", "name no file", []declaredInput{}},
		{"empty_name", "no clean relative logical name", []declaredInput{{"", source}}},
		{"absolute_name", "no clean relative logical name", []declaredInput{{"/absolute", source}}},
		{"outside", "no clean relative logical name", []declaredInput{{"../outside", source}}},
		{"unclean", "no clean relative logical name", []declaredInput{{"packages/app/./Dockerfile", source}}},
		{"dot", "no clean relative logical name", []declaredInput{{".", source}}},
		{"newline", "no clean relative logical name", []declaredInput{{"line\nbreak", source}}},
		{"tab", "no clean relative logical name", []declaredInput{{"tab\tname", source}}},
		{"nul", "no clean relative logical name", []declaredInput{{"nul\x00name", source}}},
		{"twice", "name packages/app/main.go twice", []declaredInput{{source, source}, {source, "packages/app/Dockerfile"}}},
		{"empty_path", "has an empty path", []declaredInput{{source, ""}}},
		{"directory", "the input packages/app/data is no regular file", []declaredInput{{"packages/app/data", "packages/app/data"}}},
		{"missing", "the input packages/app/gone.go", []declaredInput{{"packages/app/gone.go", "packages/app/gone.go"}}},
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

// Linux exposes this regular file, but reading from address zero fails even as root.
// This exercises a read failure rather than a missing file or a non-regular-file refusal.
func TestAnUnreadableRegularInputIsRefusedBeforeAnyCommandRuns(t *testing.T) {
	r := newRig(t)
	const path = "/proc/self/mem"
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the unreadable fixture %s is no regular file: %v", path, err)
	}
	r.inputs = []declaredInput{{"unreadable", path}}
	r.requireRefused(r.run(r.args()), "the input unreadable: read")
	if calls := r.calls(); calls != nil {
		t.Fatalf("an unreadable input ran %q", calls)
	}
}

// A build on a base hands the build the base's layout, extracted whole, under the build context the
// base is named by, and leaves the layout behind it in no directory.
func TestABuildOnABaseTakesItFromTheExtractedLayout(t *testing.T) {
	r := newRig(t)
	r.buildBase()
	r.inputs = append(r.inputs,
		declaredInput{"base/archive.oci.tar", r.path("base", "base.oci.tar")},
		declaredInput{"base/metadata.json", r.path("base", "base.metadata.json")},
	)
	image := ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app"))
	r.built = ocitest.Entries(image)
	metadata := r.requireBuilt(r.run(r.baseArgs()))
	if metadata["config_digest"] != image.ConfigDigest || metadata["archive_sha256"] != r.builtSHA256 {
		t.Fatalf("the metadata = %v; want the config %s of the archive %s", metadata, image.ConfigDigest, r.builtSHA256)
	}
	if want := wantInputsSHA256(t, r.path("execroot"), r.inputs); metadata["inputs_sha256"] != want {
		t.Fatalf("inputs_sha256 = %s; want %s, including the declared base archive and metadata", metadata["inputs_sha256"], want)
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

// wantInputsSHA256 independently hashes sorted "<name> <file-sha256>\n" lines.
func wantInputsSHA256(t *testing.T, actionDirectory string, inputs []declaredInput) string {
	t.Helper()
	var lines []string
	for _, input := range inputs {
		path := input.Path
		if !filepath.IsAbs(path) {
			path = filepath.Join(actionDirectory, path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, fmt.Sprintf("%s %x\n", input.Name, sha256.Sum256(data)))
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
