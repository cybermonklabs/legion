// Package ocitest writes the synthetic OCI image layout tars that the tests of tools/oci read:
// small archives of the shape BuildKit's type=oci output has (blobs/, blobs/sha256/, each blob,
// index.json and oci-layout, in name order), whose layers are a line of text each and whose config
// names the diff_ids a test gives, so that a test can make one image's layers begin with another's
// or match a captured `docker image inspect`. A test changes an archive's entries to make a fault.
package ocitest

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	indexType    = "application/vnd.oci.image.index.v1+json"
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	configType   = "application/vnd.oci.image.config.v1+json"
	layerType    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

type descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// Image is a synthetic image: the bytes of its config, manifest and layers, and their digests.
type Image struct {
	DiffIDs        []string
	Config         []byte
	Manifest       []byte
	Layers         [][]byte
	ConfigDigest   string
	ManifestDigest string
}

// NewImage is a synthetic image whose config names diffIDs, with one layer blob for each; label
// sets its config and layers apart from those of another image of the same diff_ids.
func NewImage(label string, diffIDs ...string) Image {
	image := Image{DiffIDs: diffIDs}
	layers := []descriptor{}
	for i := range diffIDs {
		body := []byte(fmt.Sprintf("synthetic layer %d of %s\n", i, label))
		image.Layers = append(image.Layers, body)
		layers = append(layers, descriptor{MediaType: layerType, Digest: Digest(body), Size: int64(len(body))})
	}
	image.Config = encode(map[string]any{
		"architecture": "amd64",
		"os":           "linux",
		"config":       map[string]any{"Labels": map[string]string{"synthetic": label}},
		"rootfs":       map[string]any{"type": "layers", "diff_ids": diffIDs},
	})
	image.ConfigDigest = Digest(image.Config)
	image.Manifest = encode(map[string]any{
		"schemaVersion": 2,
		"mediaType":     manifestType,
		"config":        descriptor{MediaType: configType, Digest: image.ConfigDigest, Size: int64(len(image.Config))},
		"layers":        layers,
	})
	image.ManifestDigest = Digest(image.Manifest)
	return image
}

// Entry is one member of an archive: a directory (tar.TypeDir), a regular file (tar.TypeReg)
// whose bytes are Body, or a symbolic link (tar.TypeSymlink) to Body.
type Entry struct {
	Name string
	Type byte
	Body []byte
}

// Entries are the members of an OCI image layout whose index.json names the manifest of each of
// images, in order, with every blob of each.
func Entries(images ...Image) []Entry {
	blobs := map[string][]byte{}
	manifests := []descriptor{}
	for _, image := range images {
		for _, body := range append([][]byte{image.Config, image.Manifest}, image.Layers...) {
			blobs[Digest(body)] = body
		}
		manifests = append(manifests, descriptor{MediaType: manifestType, Digest: image.ManifestDigest, Size: int64(len(image.Manifest))})
	}
	entries := []Entry{{Name: "blobs/", Type: tar.TypeDir}, {Name: "blobs/sha256/", Type: tar.TypeDir}}
	for _, digest := range slices.Sorted(maps.Keys(blobs)) {
		entries = append(entries, Entry{Name: BlobName(digest), Type: tar.TypeReg, Body: blobs[digest]})
	}
	return append(entries,
		Entry{Name: "index.json", Type: tar.TypeReg, Body: encode(map[string]any{"schemaVersion": 2, "mediaType": indexType, "manifests": manifests})},
		Entry{Name: "oci-layout", Type: tar.TypeReg, Body: []byte(`{"imageLayoutVersion":"1.0.0"}`)},
	)
}

// Write writes entries as a tar archive at path and returns the lower-case hex SHA-256 of its bytes.
func Write(t testing.TB, path string, entries []Entry) string {
	t.Helper()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.Name, Typeflag: entry.Type, Mode: 0o644, ModTime: time.Unix(0, 0)}
		switch entry.Type {
		case tar.TypeDir:
			header.Mode = 0o755
		case tar.TypeSymlink:
			header.Linkname = string(entry.Body)
		default:
			header.Size = int64(len(entry.Body))
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatalf("write the header of %s: %v", entry.Name, err)
		}
		if header.Size > 0 {
			if _, err := writer.Write(entry.Body); err != nil {
				t.Fatalf("write %s: %v", entry.Name, err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close the archive %s: %v", path, err)
	}
	if err := os.WriteFile(path, archive.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	return hex.EncodeToString(sum[:])
}

// Digest is the sha256 digest of body, as a descriptor names a blob.
func Digest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// BlobName is the archive member that holds the blob of digest.
func BlobName(digest string) string {
	return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:")
}

// LayerDigest is a diff_id of a synthetic layer that label names: the digest of an uncompressed
// layer no archive holds, which only a config names.
func LayerDigest(label string) string {
	return Digest([]byte("synthetic uncompressed layer " + label))
}

func encode(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}
