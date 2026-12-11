package ocilayout

import (
	"archive/tar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// The archives below are synthetic (ocitest): an image of two layers, and faults made by changing
// one entry of its layout.

func TestReadReturnsTheOneImageAndTheHashOfTheArchiveBytes(t *testing.T) {
	image := ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app"))
	path := filepath.Join(t.TempDir(), "app.oci.tar")
	sum := ocitest.Write(t, path, ocitest.Entries(image))
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ArchiveSHA256 != sum || got.Manifest.Digest != image.ManifestDigest || got.Config.Digest != image.ConfigDigest {
		t.Fatalf("Read = %+v; want the archive %s, the manifest %s and the config %s", got, sum, image.ManifestDigest, image.ConfigDigest)
	}
	if !slices.Equal(got.DiffIDs, image.DiffIDs) || len(got.Layers) != 2 || got.Layers[1].Digest != ocitest.Digest(image.Layers[1]) {
		t.Fatalf("Read = %+v; want the diff_ids %v and the layers of %v", got, image.DiffIDs, image.Layers)
	}
}

func TestReadRefusesAnArchiveThatIsNoOneImageLayout(t *testing.T) {
	image := ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app"))
	other := ocitest.NewImage("other", ocitest.LayerDigest("other"))
	layer := ocitest.BlobName(ocitest.Digest(image.Layers[0]))
	config := ocitest.BlobName(image.ConfigDigest)
	for _, test := range []struct {
		name, refusal string
		entries       []Entry
	}{
		{"two_manifests", "names 2 manifests", ocitest.Entries(image, other)},
		{"layer_bytes_not_its_digest", "do not match its digest", replaced(ocitest.Entries(image), layer, []byte("other bytes"))},
		{"no_config_blob", "holds no blob of the config", without(ocitest.Entries(image), config)},
		{"no_layer_blob", "holds no blob of the layer 0", without(ocitest.Entries(image), layer)},
		{"no_index", "holds no index.json", without(ocitest.Entries(image), "index.json")},
		{"no_layout_version", "holds no oci-layout", without(ocitest.Entries(image), "oci-layout")},
		{"docker_manifest_json", `"manifest.json"`, append(ocitest.Entries(image), Entry{Name: "manifest.json", Type: tar.TypeReg, Body: []byte("[]")})},
		{"link", `"blobs/sha256/link"`, append(ocitest.Entries(image), Entry{Name: "blobs/sha256/link", Type: tar.TypeSymlink, Body: []byte("../../index.json")})},
		{"entry_outside_the_layout", `"../escape"`, append(ocitest.Entries(image), Entry{Name: "../escape", Type: tar.TypeReg, Body: []byte("x")})},
		{"one_entry_twice", "holds index.json twice", append(ocitest.Entries(image), Entry{Name: "index.json", Type: tar.TypeReg, Body: []byte("{}")})},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "app.oci.tar")
			ocitest.Write(t, path, test.entries)
			if _, err := Read(path); err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("Read = %v; want a refusal that says %s", err, test.refusal)
			}
			layout := filepath.Join(dir, "layout")
			if err := os.Mkdir(layout, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := Extract(path, layout); err == nil || !strings.Contains(err.Error(), test.refusal) {
				t.Fatalf("Extract = %v; want a refusal that says %s", err, test.refusal)
			}
			if _, err := os.Lstat(filepath.Join(dir, "escape")); !os.IsNotExist(err) {
				t.Fatalf("Extract wrote outside its directory: %v", err)
			}
		})
	}
	t.Run("not_a_tar", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "app.oci.tar")
		if err := os.WriteFile(path, []byte("synthetic bytes that are no tar archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path); err == nil {
			t.Fatal("Read took bytes that are no tar archive")
		}
	})
}

func TestExtractWritesTheLayoutThatReadReads(t *testing.T) {
	image := ocitest.NewImage("app", ocitest.LayerDigest("base"))
	dir := t.TempDir()
	path := filepath.Join(dir, "app.oci.tar")
	entries := ocitest.Entries(image)
	sum := ocitest.Write(t, path, entries)
	layout := filepath.Join(dir, "layout")
	if err := os.Mkdir(layout, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Extract(path, layout)
	if err != nil || got.ArchiveSHA256 != sum || got.Manifest.Digest != image.ManifestDigest {
		t.Fatalf("Extract = %+v, %v; want the archive %s of the manifest %s", got, err, sum, image.ManifestDigest)
	}
	for _, entry := range entries {
		if entry.Type != tar.TypeReg {
			continue
		}
		written, err := os.ReadFile(filepath.Join(layout, filepath.FromSlash(entry.Name)))
		if err != nil || string(written) != string(entry.Body) {
			t.Fatalf("the layout's %s = %q, %v; want %q", entry.Name, written, err, entry.Body)
		}
	}
}

// Entry is ocitest.Entry, named short for the tables above.
type Entry = ocitest.Entry

func replaced(entries []Entry, name string, body []byte) []Entry {
	out := slices.Clone(entries)
	for i := range out {
		if out[i].Name == name {
			out[i].Body = body
		}
	}
	return out
}

func without(entries []Entry, name string) []Entry {
	return slices.DeleteFunc(slices.Clone(entries), func(entry Entry) bool { return entry.Name == name })
}
