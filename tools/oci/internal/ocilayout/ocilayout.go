// Package ocilayout reads an OCI image layout tar that holds one image, as BuildKit's type=oci
// output writes it: the directories blobs/ and blobs/sha256/, a regular file blobs/sha256/<hex>
// for each blob, index.json and oci-layout, and no other entry. It reads the archive once, hashes
// every blob against the digest its name gives, and holds index.json to one manifest descriptor
// whose manifest, config and layers are blobs of the archive of the size each descriptor names.
package ocilayout

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The media types of the one manifest index.json names and of its config: OCI's, which type=oci
// writes by default, and Docker's schema 2, which it writes with oci-mediatypes=false.
var (
	manifestTypes = []string{"application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json"}
	configTypes   = []string{"application/vnd.oci.image.config.v1+json", "application/vnd.docker.container.image.v1+json"}
)

// Descriptor names a blob by its media type, digest and size, as index.json and a manifest do.
type Descriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// Image is the one image of an archive.
type Image struct {
	// ArchiveSHA256 is the lower-case hex SHA-256 of the archive file's bytes.
	ArchiveSHA256 string
	// Manifest is index.json's one descriptor; Config and Layers are its manifest's.
	Manifest Descriptor
	Config   Descriptor
	Layers   []Descriptor
	// DiffIDs is the config's rootfs.diff_ids: the digest of each layer uncompressed, in order.
	DiffIDs []string
}

// Read reads the archive at path, verifies it as the package doc says and returns its image.
func Read(path string) (Image, error) { return scan(path, "") }

// Extract is Read that also writes the archive's layout into dir, an existing empty directory, for a
// reader of an OCI layout directory such as buildx's oci-layout:// build context. On an error dir
// may hold part of the layout; the caller removes it.
func Extract(path, dir string) (Image, error) {
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		return Image{}, err
	}
	return scan(path, dir)
}

// maxDocument bounds the bytes kept of each entry to parse it: index.json, oci-layout and each blob
// that may be a manifest or a config, small JSON documents that a layer's bytes dwarf.
const maxDocument = 1 << 20

var (
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digestOf  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// blob is one blob of the archive: its size, and its bytes when they are no more than maxDocument.
type blob struct {
	size int64
	body []byte
}

func scan(path, dir string) (Image, error) {
	file, err := os.Open(path)
	if err != nil {
		return Image{}, err
	}
	defer file.Close()
	whole := sha256.New()
	// A TeeReader is no io.Seeker, so the tar reader reads every byte and the hash sees them all.
	stream := io.TeeReader(file, whole)
	reader := tar.NewReader(stream)
	blobs := map[string]blob{}
	documents := map[string][]byte{}
	seen := map[string]bool{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if errors.Is(err, tar.ErrInsecurePath) {
			// Under GODEBUG=tarinsecurepath=0 the reader refuses such a name itself.
			return Image{}, fmt.Errorf("%s holds %q, which is no entry of an OCI image layout", path, header.Name)
		}
		if err != nil {
			return Image{}, fmt.Errorf("%s is no tar archive: %w", path, err)
		}
		name := header.Name
		if header.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if seen[name] {
			return Image{}, fmt.Errorf("%s holds %s twice", path, name)
		}
		seen[name] = true
		encoded, isBlob := strings.CutPrefix(name, "blobs/sha256/")
		isBlob = isBlob && hexSHA256.MatchString(encoded)
		switch {
		case header.Typeflag == tar.TypeDir && (name == "blobs" || name == "blobs/sha256"):
			// Extract made both before the first entry.
		case header.Typeflag == tar.TypeReg && (isBlob || name == "index.json" || name == "oci-layout"):
			target := ""
			if dir != "" {
				target = filepath.Join(dir, filepath.FromSlash(name))
			}
			sum, body, err := copyEntry(reader, header.Size, target)
			if err != nil {
				return Image{}, fmt.Errorf("%s: %s: %w", path, name, err)
			}
			if !isBlob {
				if header.Size > maxDocument {
					return Image{}, fmt.Errorf("%s: %s is larger than %d bytes", path, name, maxDocument)
				}
				documents[name] = body
				continue
			}
			if sum != encoded {
				return Image{}, fmt.Errorf("%s: the bytes of blob %s do not match its digest", path, name)
			}
			blobs["sha256:"+encoded] = blob{size: header.Size, body: body}
		default:
			return Image{}, fmt.Errorf("%s holds %q (type %q), which is no entry of an OCI image layout", path, header.Name, header.Typeflag)
		}
	}
	// The end-of-archive blocks and any padding after them are bytes of the file too.
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return Image{}, fmt.Errorf("read %s: %w", path, err)
	}
	image, err := resolve(documents, blobs)
	if err != nil {
		return Image{}, fmt.Errorf("%s: %w", path, err)
	}
	image.ArchiveSHA256 = hex.EncodeToString(whole.Sum(nil))
	return image, nil
}

// copyEntry reads one entry of size bytes, writes it to target unless target is "", and returns
// its lower-case hex SHA-256 and, when it is no more than maxDocument, its bytes.
func copyEntry(reader io.Reader, size int64, target string) (string, []byte, error) {
	hash := sha256.New()
	writers := []io.Writer{hash}
	var kept bytes.Buffer
	if size <= maxDocument {
		writers = append(writers, &kept)
	}
	var out *os.File
	if target != "" {
		var err error
		out, err = os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return "", nil, err
		}
		writers = append(writers, out)
	}
	_, err := io.Copy(io.MultiWriter(writers...), reader)
	if out != nil {
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(hash.Sum(nil)), kept.Bytes(), nil
}

// resolve reads the image index.json names out of the documents and blobs of an archive.
func resolve(documents map[string][]byte, blobs map[string]blob) (Image, error) {
	layout, ok := documents["oci-layout"]
	if !ok {
		return Image{}, errors.New("holds no oci-layout")
	}
	var version struct {
		ImageLayoutVersion string `json:"imageLayoutVersion"`
	}
	if err := json.Unmarshal(layout, &version); err != nil || version.ImageLayoutVersion != "1.0.0" {
		return Image{}, errors.New(`oci-layout is not {"imageLayoutVersion":"1.0.0"}`)
	}
	indexJSON, ok := documents["index.json"]
	if !ok {
		return Image{}, errors.New("holds no index.json")
	}
	var index struct {
		SchemaVersion int          `json:"schemaVersion"`
		Manifests     []Descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(indexJSON, &index); err != nil || index.SchemaVersion != 2 {
		return Image{}, errors.New("index.json is no image index of schema version 2")
	}
	if len(index.Manifests) != 1 {
		return Image{}, fmt.Errorf("index.json names %d manifests, not one", len(index.Manifests))
	}
	image := Image{Manifest: index.Manifests[0]}
	if !slices.Contains(manifestTypes, image.Manifest.MediaType) {
		return Image{}, fmt.Errorf("index.json's descriptor is of media type %q, no image manifest", image.Manifest.MediaType)
	}
	manifestJSON, err := document(blobs, "manifest", image.Manifest)
	if err != nil {
		return Image{}, err
	}
	var manifest struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Config        Descriptor   `json:"config"`
		Layers        []Descriptor `json:"layers"`
	}
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil || manifest.SchemaVersion != 2 {
		return Image{}, errors.New("the manifest is no image manifest of schema version 2")
	}
	if manifest.MediaType != "" && manifest.MediaType != image.Manifest.MediaType {
		return Image{}, fmt.Errorf("the manifest is of media type %q, and index.json names it %q", manifest.MediaType, image.Manifest.MediaType)
	}
	image.Config, image.Layers = manifest.Config, manifest.Layers
	if !slices.Contains(configTypes, image.Config.MediaType) {
		return Image{}, fmt.Errorf("the manifest's config is of media type %q, no image config", image.Config.MediaType)
	}
	configJSON, err := document(blobs, "config", image.Config)
	if err != nil {
		return Image{}, err
	}
	for i, layer := range image.Layers {
		if _, err := find(blobs, fmt.Sprintf("layer %d", i), layer); err != nil {
			return Image{}, err
		}
	}
	var config struct {
		RootFS struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(configJSON, &config); err != nil || config.RootFS.Type != "layers" {
		return Image{}, errors.New("the config has no rootfs of type layers")
	}
	if len(config.RootFS.DiffIDs) != len(image.Layers) {
		return Image{}, fmt.Errorf("the config names %d diff_ids for the manifest's %d layers", len(config.RootFS.DiffIDs), len(image.Layers))
	}
	for _, diffID := range config.RootFS.DiffIDs {
		if !digestOf.MatchString(diffID) {
			return Image{}, fmt.Errorf("the config's diff_id %q is no sha256 digest", diffID)
		}
	}
	image.DiffIDs = config.RootFS.DiffIDs
	return image, nil
}

// find is the blob descriptor names, which what says the role of, held to the descriptor's size.
func find(blobs map[string]blob, what string, descriptor Descriptor) (blob, error) {
	if !digestOf.MatchString(descriptor.Digest) {
		return blob{}, fmt.Errorf("the %s's digest %q is no sha256 digest", what, descriptor.Digest)
	}
	found, ok := blobs[descriptor.Digest]
	if !ok {
		return blob{}, fmt.Errorf("holds no blob of the %s %s", what, descriptor.Digest)
	}
	if found.size != descriptor.Size {
		return blob{}, fmt.Errorf("the %s %s is %d bytes, and its descriptor says %d", what, descriptor.Digest, found.size, descriptor.Size)
	}
	return found, nil
}

// document is the bytes of the JSON blob descriptor names (find).
func document(blobs map[string]blob, what string, descriptor Descriptor) ([]byte, error) {
	found, err := find(blobs, what, descriptor)
	if err != nil {
		return nil, err
	}
	if found.size > maxDocument {
		return nil, fmt.Errorf("the %s %s is larger than %d bytes", what, descriptor.Digest, maxDocument)
	}
	return found.body, nil
}
