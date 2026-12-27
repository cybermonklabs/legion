package storeaudit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/storesites"
)

// BuildManifestVersion identifies the build manifest's format.
const BuildManifestVersion = "storeaudit-build-v1"

// Build is a build of the audited programs: the untagged one the audit judges, or the storeaudit
// one, whose generated sources record the site of each stream request.
type Build string

const (
	// Untagged is the pure build of the original sources.
	Untagged Build = "untagged"
	// Tagged is the storeaudit build of the generated sources.
	Tagged Build = "storeaudit"
)

// BuildInput binds one input's path to its bytes.
type BuildInput struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// BuildSDK binds the Go SDK that compiles both builds.
type BuildSDK struct {
	Version string       `json:"version"`
	Files   []BuildInput `json:"files"`
}

// LinkOptions are the options one binary is compiled and linked with, each list in the order the
// tools take it. The linked binary's build information does not hold a default set through x_defs or
// a link option, such as runtime.godebugDefault, so each list is declared here even where it is
// empty.
type LinkOptions struct {
	Pure                string            `json:"pure"`
	Race                bool              `json:"race"`
	GOOS                string            `json:"goos"`
	GOARCH              string            `json:"goarch"`
	GoTags              []string          `json:"gotags"`
	XDefs               map[string]string `json:"x_defs"`
	GCLinkopts          []string          `json:"gc_linkopts"`
	ToolchainGCLinkopts []string          `json:"toolchain_gc_linkopts"`
}

// BuildRootInput is what one root contributes to the pre-link identity. MapInputSHA256 is of the
// root's generated map before it names that identity, so the map can then name it. The importers
// are the canonical compile receipts of the pinned NATS package and of each external package that
// imports it, by import path: the archives each build must finish, and how it must compile them.
type BuildRootInput struct {
	Root              string      `json:"root"`
	MapInputSHA256    string      `json:"map_input_sha256"`
	Original          LinkOptions `json:"original"`
	Tagged            LinkOptions `json:"tagged"`
	OriginalImporters []string    `json:"original_importers"`
	TaggedImporters   []string    `json:"tagged_importers"`
}

// BuildInputs are the inputs of both builds, all known before either links.
type BuildInputs struct {
	Sources          []BuildInput     `json:"sources"`
	Inventory        []BuildInput     `json:"inventory"`
	Dependencies     []BuildInput     `json:"dependencies"`
	Workspace        []BuildInput     `json:"workspace"`
	Native           []BuildInput     `json:"native"`
	Tools            []BuildInput     `json:"tools"`
	SDK              BuildSDK         `json:"sdk"`
	IndexSHA256      string           `json:"index_sha256"`
	TransformOptions []string         `json:"transform_options"`
	Roots            []BuildRootInput `json:"roots"`
}

// RelayDecision is whether a callable origin has a recovery relay, and why.
type RelayDecision struct {
	Origin string `json:"origin"`
	Relay  bool   `json:"relay"`
	Reason string `json:"reason"`
}

// BuildRoot is one root's finished artifacts.
type BuildRoot struct {
	Root             string          `json:"root"`
	MapSHA256        string          `json:"map_sha256"`
	OriginalSHA256   string          `json:"original_sha256"`
	TaggedSHA256     string          `json:"tagged_sha256"`
	Origins          []RelayDecision `json:"origins"`
	OriginalArchives []BuildArchive  `json:"original_archives"`
	TaggedArchives   []BuildArchive  `json:"tagged_archives"`
	HasRelay         bool            `json:"has_relay"`
}

// BuildManifest binds the inputs of the audited builds to their finished binaries. It is written
// after both link, so no binary holds its digest: the storeaudit binaries hold Prelink alone.
type BuildManifest struct {
	Version string      `json:"version"`
	Prelink string      `json:"prelink"`
	Inputs  BuildInputs `json:"inputs"`
	Roots   []BuildRoot `json:"roots"`
}

// BuildIdentity is the build that a run's evidence is of, with the digest of the binary file that
// the run executed or, for a skipped run, would have.
type BuildIdentity struct {
	ManifestSHA256 string `json:"manifest_sha256"`
	Prelink        string `json:"prelink"`
	Root           string `json:"root"`
	BinarySHA256   string `json:"binary_sha256"`
}

func sha256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validSHA256(value string) bool {
	return len(value) == 2*sha256.Size && strings.Trim(value, "0123456789abcdef") == ""
}

// SHA256File is the digest of the regular file at path, in lowercase hexadecimal.
func SHA256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is no regular file", path)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func checkInputs(name string, inputs []BuildInput) error {
	if len(inputs) == 0 {
		return fmt.Errorf("the build manifest lists no %s input", name)
	}
	previous := ""
	for _, input := range inputs {
		if input.Path <= previous {
			return fmt.Errorf("the build manifest's %s inputs are not sorted, or name %q twice", name, input.Path)
		}
		if !validSHA256(input.SHA256) {
			return fmt.Errorf("the build manifest's %s input %s has no digest: %q", name, input.Path, input.SHA256)
		}
		previous = input.Path
	}
	return nil
}

func (o LinkOptions) check(build Build) error {
	switch {
	case o.Pure == "" || o.GOOS == "" || o.GOARCH == "":
		return fmt.Errorf("the %s build names no pure mode or platform", build)
	case o.GoTags == nil || o.XDefs == nil || o.GCLinkopts == nil || o.ToolchainGCLinkopts == nil:
		return fmt.Errorf("the %s build leaves out a list of its options, which an empty list declares", build)
	case slices.Contains(o.GoTags, "storeaudit") != (build == Tagged):
		return fmt.Errorf("the %s build has the tags %q", build, o.GoTags)
	}
	return nil
}

// PrelinkIdentity is the digest of inputs, which names both builds before either links. Each list of
// paths and the roots must be sorted, so equal inputs give one identity.
func PrelinkIdentity(inputs BuildInputs) (string, error) {
	for _, group := range []struct {
		name   string
		inputs []BuildInput
	}{
		{"source", inputs.Sources},
		{"inventory", inputs.Inventory},
		{"dependency", inputs.Dependencies},
		{"native observation", inputs.Native},
		{"workspace", inputs.Workspace},
		{"tool", inputs.Tools},
		{"SDK", inputs.SDK.Files},
	} {
		if err := checkInputs(group.name, group.inputs); err != nil {
			return "", err
		}
	}
	switch {
	case inputs.SDK.Version == "":
		return "", fmt.Errorf("the build manifest names no SDK version")
	case !validSHA256(inputs.IndexSHA256):
		return "", fmt.Errorf("the build manifest holds no digest of the index: %q", inputs.IndexSHA256)
	case inputs.TransformOptions == nil:
		return "", fmt.Errorf("the build manifest leaves out the transform's options, which an empty list declares")
	case len(inputs.Roots) == 0:
		return "", fmt.Errorf("the build manifest lists no root")
	}
	previous := ""
	for _, root := range inputs.Roots {
		if root.Root <= previous {
			return "", fmt.Errorf("the build manifest's roots are not sorted, or name %q twice", root.Root)
		}
		previous = root.Root
		if !validSHA256(root.MapInputSHA256) {
			return "", fmt.Errorf("the build manifest's root %s has no digest of its unbound map: %q", root.Root, root.MapInputSHA256)
		}
		if err := root.Original.check(Untagged); err != nil {
			return "", fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
		if err := root.Tagged.check(Tagged); err != nil {
			return "", fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
		if _, err := nativeCompiles(Untagged, root.Original, root.OriginalImporters); err != nil {
			return "", fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
		if _, err := nativeCompiles(Tagged, root.Tagged, root.TaggedImporters); err != nil {
			return "", fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
	}
	data, err := json.Marshal(inputs)
	if err != nil {
		return "", err
	}
	return sha256Bytes(data), nil
}

// Validate refuses a manifest whose pre-link identity is not its inputs', and one that lacks a
// finished artifact or a relay decision of a root.
func (m *BuildManifest) Validate() error {
	if m == nil || m.Version != BuildManifestVersion {
		return fmt.Errorf("no build manifest of the version %s", BuildManifestVersion)
	}
	prelink, err := PrelinkIdentity(m.Inputs)
	if err != nil {
		return err
	}
	if m.Prelink != prelink {
		return fmt.Errorf("the build manifest's pre-link identity is %q, and its inputs give %s", m.Prelink, prelink)
	}
	if len(m.Roots) != len(m.Inputs.Roots) {
		return fmt.Errorf("the build manifest finishes %d roots of its %d", len(m.Roots), len(m.Inputs.Roots))
	}
	for i, root := range m.Roots {
		if root.Root != m.Inputs.Roots[i].Root {
			return fmt.Errorf("the build manifest finishes the root %q where its inputs name %s", root.Root, m.Inputs.Roots[i].Root)
		}
		if !validSHA256(root.MapSHA256) || !validSHA256(root.OriginalSHA256) || !validSHA256(root.TaggedSHA256) {
			return fmt.Errorf("the build manifest's root %s lacks the digest of a finished artifact", root.Root)
		}
		if err := checkNativeArchives(m.Inputs, m.Inputs.Roots[i], Untagged, root.OriginalArchives); err != nil {
			return fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
		if err := checkNativeArchives(m.Inputs, m.Inputs.Roots[i], Tagged, root.TaggedArchives); err != nil {
			return fmt.Errorf("the build manifest's root %s: %w", root.Root, err)
		}
		relay, previous := false, ""
		for _, origin := range root.Origins {
			if origin.Origin <= previous || origin.Reason == "" {
				return fmt.Errorf("the build manifest's root %s has a relay decision out of order, twice or with no reason: %q", root.Root, origin.Origin)
			}
			previous = origin.Origin
			relay = relay || origin.Relay
		}
		if relay != root.HasRelay {
			return fmt.Errorf("the build manifest's root %s has a relay: %t, and its origins say %t", root.Root, root.HasRelay, relay)
		}
	}
	return nil
}

// Digest is the digest of the whole manifest, which each run's evidence names.
func (m *BuildManifest) Digest() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return sha256Bytes(data), nil
}

func decodeJSON(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("data follows the JSON value")
	}
	return nil
}

func writeJSONExclusive(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// ReadBuildManifest reads the manifest at path and validates it.
func ReadBuildManifest(path string) (*BuildManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the build manifest: %w", err)
	}
	var m BuildManifest
	if err := decodeJSON(data, &m); err != nil {
		return nil, fmt.Errorf("decode the build manifest %s: %w", path, err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// WriteBuildManifest validates m and writes it to path, which must not exist.
func WriteBuildManifest(path string, m *BuildManifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	return writeJSONExclusive(path, m)
}

// Root is the finished artifacts of root.
func (m *BuildManifest) Root(root string) (BuildRoot, error) {
	for _, entry := range m.Roots {
		if entry.Root == root {
			return entry, nil
		}
	}
	return BuildRoot{}, fmt.Errorf("the build manifest has no root %q", root)
}

func (m *BuildManifest) holds(identity BuildIdentity, build Build, digest string) error {
	if identity.ManifestSHA256 != digest {
		return fmt.Errorf("the manifest is %q, want %s", identity.ManifestSHA256, digest)
	}
	if identity.Prelink != m.Prelink {
		return fmt.Errorf("the pre-link identity is %q, want %s", identity.Prelink, m.Prelink)
	}
	root, err := m.Root(identity.Root)
	if err != nil {
		return err
	}
	want := ""
	switch build {
	case Untagged:
		want = root.OriginalSHA256
	case Tagged:
		want = root.TaggedSHA256
	}
	if want == "" || identity.BinarySHA256 != want {
		return fmt.Errorf("the %s binary of %s is %q, and the manifest records %q", build, identity.Root, identity.BinarySHA256, want)
	}
	return nil
}

// VerifyIdentity refuses an identity that is not of this manifest's build of its root.
func (m *BuildManifest) VerifyIdentity(identity BuildIdentity, build Build) error {
	digest, err := m.Digest()
	if err != nil {
		return err
	}
	return m.holds(identity, build, digest)
}

// Identity is the identity of the binary file at binaryPath, whose bytes must be those the manifest
// records for the build of root.
func (m *BuildManifest) Identity(root string, build Build, binaryPath string) (BuildIdentity, error) {
	digest, err := m.Digest()
	if err != nil {
		return BuildIdentity{}, err
	}
	binary, err := SHA256File(binaryPath)
	if err != nil {
		return BuildIdentity{}, err
	}
	identity := BuildIdentity{ManifestSHA256: digest, Prelink: m.Prelink, Root: root, BinarySHA256: binary}
	if err := m.holds(identity, build, digest); err != nil {
		return BuildIdentity{}, fmt.Errorf("%s: %w", binaryPath, err)
	}
	return identity, nil
}

func (m *BuildManifest) verifyMap(generated storesites.GeneratedMap) error {
	binding, err := m.Root(generated.Root)
	if err != nil {
		return err
	}
	if generated.Version != storesites.GeneratedMapVersion || generated.Prelink != m.Prelink {
		return fmt.Errorf("the generated map of %s has the version %q and the pre-link identity %q, want %s and %s",
			generated.Root, generated.Version, generated.Prelink, storesites.GeneratedMapVersion, m.Prelink)
	}
	generated.Prelink = ""
	unbound, err := json.Marshal(generated)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(m.Inputs.Roots, func(input BuildRootInput) bool {
		return input.Root == generated.Root && input.MapInputSHA256 == sha256Bytes(unbound)
	}) {
		return fmt.Errorf("the generated map of %s is not the one the build's inputs name", generated.Root)
	}
	decisions := make([]RelayDecision, len(generated.Origins))
	for i, origin := range generated.Origins {
		decisions[i] = RelayDecision{Origin: origin.ID, Relay: origin.Relay, Reason: origin.Reason}
	}
	slices.SortFunc(decisions, func(a, b RelayDecision) int { return strings.Compare(a.Origin, b.Origin) })
	if !slices.Equal(decisions, binding.Origins) {
		return fmt.Errorf("the generated map of %s has other relay decisions than the build manifest", generated.Root)
	}
	return nil
}

// VerifyArtifacts refuses files whose bytes are not the index, and root's generated map and two
// binaries, that the manifest records.
func (m *BuildManifest) VerifyArtifacts(root, indexPath, mapPath, originalPath, taggedPath string) error {
	if err := m.Validate(); err != nil {
		return err
	}
	binding, err := m.Root(root)
	if err != nil {
		return err
	}
	for _, artifact := range []struct{ path, want string }{
		{indexPath, m.Inputs.IndexSHA256},
		{mapPath, binding.MapSHA256},
		{originalPath, binding.OriginalSHA256},
		{taggedPath, binding.TaggedSHA256},
	} {
		got, err := SHA256File(artifact.path)
		if err != nil {
			return err
		}
		if got != artifact.want {
			return fmt.Errorf("%s of the root %s has the digest %s, and the build manifest records %s", filepath.Base(artifact.path), root, got, artifact.want)
		}
	}
	data, err := os.ReadFile(mapPath)
	if err != nil {
		return err
	}
	var generated storesites.GeneratedMap
	if err := decodeJSON(data, &generated); err != nil {
		return fmt.Errorf("decode the generated map %s: %w", mapPath, err)
	}
	if generated.Root != root {
		return fmt.Errorf("%s is the generated map of %q, not of %s", mapPath, generated.Root, root)
	}
	return m.verifyMap(generated)
}
