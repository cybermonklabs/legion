package fetch

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

// ImageConfig is what an image's configuration says a container of it runs with.
type ImageConfig struct {
	Env, Entrypoint, Cmd []string
	WorkingDir, User     string
}

// Image returns the filesystem of the image ref (<registry>/<repository>@sha256:<digest>, an
// index or a single manifest) for platform (os/arch[/variant], such as linux/amd64), extracted
// without Docker, and its configuration.
//
// The registry is read anonymously over HTTPS. The index or manifest must have the digest ref
// names, the platform's manifest the digest the index gives it, and the configuration and each
// layer the digest the manifest gives; each layer's uncompressed bytes must also be the diff ID
// the configuration lists. The layers are applied in order with their whiteouts (.wh.<name>
// hides <name> of the layers below, .wh..wh..opq every entry below in its directory), no entry
// or link may lead out of the rootfs, and device nodes are skipped and owners not set, so no
// root is needed. The cache keeps the rootfs under the platform manifest's digest.
func (c Cache) Image(ctx context.Context, ref, platform string) (string, ImageConfig, error) {
	digest, err := name.NewDigest(ref)
	if err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s: %w", ref, err)
	}
	repo := digest.Context()
	if scheme := repo.Registry.Scheme(); scheme != "https" {
		return "", ImageConfig{}, fmt.Errorf("image %s: its registry is read over %s, and fetch reads only HTTPS", ref, scheme)
	}
	want, err := v1.ParsePlatform(platform)
	if err != nil || want.OS == "" || want.Architecture == "" {
		return "", ImageConfig{}, fmt.Errorf("image %s: platform %q is not os/arch[/variant]", ref, platform)
	}

	manifestDigest := digest.DigestStr()
	raw, err := c.manifest(ctx, repo, manifestDigest)
	if err != nil {
		return "", ImageConfig{}, err
	}
	if isIndex(raw) {
		index, err := v1.ParseIndexManifest(bytes.NewReader(raw))
		if err != nil {
			return "", ImageConfig{}, fmt.Errorf("image %s: read its index: %w", ref, err)
		}
		chosen, err := choosePlatform(index, *want)
		if err != nil {
			return "", ImageConfig{}, fmt.Errorf("image %s: %w", ref, err)
		}
		manifestDigest = chosen.String()
		if raw, err = c.manifest(ctx, repo, manifestDigest); err != nil {
			return "", ImageConfig{}, err
		}
	}
	manifest, err := v1.ParseManifest(bytes.NewReader(raw))
	if err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s: read the manifest %s: %w", ref, manifestDigest, err)
	}
	key, err := digestHex(manifestDigest)
	if err != nil {
		return "", ImageConfig{}, err
	}
	dir, err := c.install(path.Join("image", key), func(tmp string) error {
		return pullImage(ctx, repo, manifest, *want, tmp)
	})
	if err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s for %s: %w", ref, platform, err)
	}
	configFile, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s: read its cached configuration: %w", ref, err)
	}
	if got := sha256Of(configFile); got != manifest.Config.Digest.Hex {
		return "", ImageConfig{}, fmt.Errorf("image %s: the cached configuration in %s has sha256 %s, and the manifest gives %s", ref, dir, got, manifest.Config.Digest.Hex)
	}
	config, err := v1.ParseConfigFile(bytes.NewReader(configFile))
	if err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s: read its configuration: %w", ref, err)
	}
	if err := checkPlatform(config, *want); err != nil {
		return "", ImageConfig{}, fmt.Errorf("image %s: %w", ref, err)
	}
	return filepath.Join(dir, "rootfs"), ImageConfig{
		Env: config.Config.Env, Entrypoint: config.Config.Entrypoint, Cmd: config.Config.Cmd,
		WorkingDir: config.Config.WorkingDir, User: config.Config.User,
	}, nil
}

// checkPlatform refuses a configuration that is not for want. The variant is compared only where
// both name one: an index entry names the variant of an arm64 image that its configuration often
// leaves out.
func checkPlatform(config *v1.ConfigFile, want v1.Platform) error {
	if config.OS != want.OS || config.Architecture != want.Architecture ||
		(want.Variant != "" && config.Variant != "" && config.Variant != want.Variant) {
		got := v1.Platform{OS: config.OS, Architecture: config.Architecture, Variant: config.Variant}
		return fmt.Errorf("its configuration is for %s, not %s", got.String(), want.String())
	}
	return nil
}

// remoteOptions reads a registry anonymously, within ctx, through the package's HTTPS transport.
func remoteOptions(ctx context.Context) []remote.Option {
	return []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous), remote.WithTransport(transport())}
}

// digestHex is the hex part of a sha256 digest written sha256:<hex>.
func digestHex(digest string) (string, error) {
	h, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || !hexSHA256.MatchString(h) {
		return "", fmt.Errorf("digest %q is not sha256:<64 hex digits>", digest)
	}
	return h, nil
}

// manifest returns the bytes of the manifest or index of repo whose digest is digest: from the
// cache where it holds them, else from the registry, and either way only where their sha256 is
// digest.
func (c Cache) manifest(ctx context.Context, repo name.Repository, digest string) ([]byte, error) {
	want, err := digestHex(digest)
	if err != nil {
		return nil, err
	}
	cached := filepath.Join(c.Dir, "image", "manifest", want)
	if b, err := os.ReadFile(cached); err == nil && sha256Of(b) == want {
		return b, nil
	}
	desc, err := remote.Get(repo.Digest(digest), remoteOptions(ctx)...)
	if err != nil {
		return nil, fmt.Errorf("fetch the manifest %s@%s: %w", repo, digest, err)
	}
	if got := sha256Of(desc.Manifest); got != want {
		return nil, fmt.Errorf("the registry served %s@%s as bytes of sha256 %s: refused", repo, digest, got)
	}
	if err := writeFileAtomic(cached, desc.Manifest); err != nil {
		return nil, fmt.Errorf("cache the manifest %s@%s: %w", repo, digest, err)
	}
	return desc.Manifest, nil
}

// isIndex reports whether raw, a manifest the registry served, is an index (or a Docker manifest
// list) rather than one image's manifest.
func isIndex(raw []byte) bool {
	var probe struct {
		MediaType types.MediaType `json:"mediaType"`
		Manifests json.RawMessage `json:"manifests"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return false
	}
	return probe.MediaType.IsIndex() || (probe.MediaType == "" && probe.Manifests != nil)
}

// choosePlatform is the digest of the one image manifest of index for want. A want without a
// variant takes any variant, but only where one manifest matches.
func choosePlatform(index *v1.IndexManifest, want v1.Platform) (v1.Hash, error) {
	var matches []v1.Descriptor
	var offered []string
	for _, m := range index.Manifests {
		if m.Platform == nil {
			continue
		}
		offered = append(offered, m.Platform.String())
		if m.Platform.OS != want.OS || m.Platform.Architecture != want.Architecture ||
			(want.Variant != "" && m.Platform.Variant != want.Variant) {
			continue
		}
		matches = append(matches, m)
	}
	switch {
	case len(matches) == 0:
		return v1.Hash{}, fmt.Errorf("its index has no manifest for %s; it has %s", want.String(), strings.Join(offered, ", "))
	case len(matches) > 1:
		return v1.Hash{}, fmt.Errorf("its index has %d manifests for %s: name the variant", len(matches), want.String())
	case !matches[0].MediaType.IsImage():
		return v1.Hash{}, fmt.Errorf("its manifest for %s is a %s, not an image manifest", want.String(), matches[0].MediaType)
	}
	return matches[0].Digest, nil
}

// pullImage fills dir with config.json, the image's verified configuration, and rootfs, its
// layers applied in order.
func pullImage(ctx context.Context, repo name.Repository, manifest *v1.Manifest, want v1.Platform, dir string) error {
	if mt := manifest.Config.MediaType; mt != types.OCIConfigJSON && mt != types.DockerConfigJSON {
		return fmt.Errorf("its configuration is a %s, not an image configuration", mt)
	}
	configPath, err := fetchBlob(ctx, repo, manifest.Config, dir)
	if err != nil {
		return err
	}
	if err := os.Rename(configPath, filepath.Join(dir, "config.json")); err != nil {
		return err
	}
	configFile, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return err
	}
	config, err := v1.ParseConfigFile(bytes.NewReader(configFile))
	if err != nil {
		return fmt.Errorf("read its configuration: %w", err)
	}
	if err := checkPlatform(config, want); err != nil {
		return err
	}
	if len(config.RootFS.DiffIDs) != len(manifest.Layers) {
		return fmt.Errorf("its manifest has %d layers and its configuration %d diff IDs", len(manifest.Layers), len(config.RootFS.DiffIDs))
	}

	rootfs := filepath.Join(dir, "rootfs")
	if err := os.Mkdir(rootfs, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for i, layer := range manifest.Layers {
		blob, err := fetchBlob(ctx, repo, layer, dir)
		if err != nil {
			return err
		}
		err = applyBlob(root, blob, layer.MediaType, config.RootFS.DiffIDs[i])
		removeFile(blob)
		if err != nil {
			return fmt.Errorf("layer %d (%s): %w", i+1, layer.Digest, err)
		}
	}
	return checkLinks(root)
}

// fetchBlob writes the blob desc names into a new temporary file in dir and returns its path,
// refused unless its size and sha256 are the ones desc gives.
func fetchBlob(ctx context.Context, repo name.Repository, desc v1.Descriptor, dir string) (string, error) {
	if desc.Digest.Algorithm != "sha256" || !hexSHA256.MatchString(desc.Digest.Hex) {
		return "", fmt.Errorf("blob %s is not named by a sha256", desc.Digest)
	}
	ref := repo.Digest(desc.Digest.String())
	layer, err := remote.Layer(ref, remoteOptions(ctx)...)
	if err != nil {
		return "", fmt.Errorf("fetch the blob %s: %w", ref, err)
	}
	body, err := layer.Compressed()
	if err != nil {
		return "", fmt.Errorf("fetch the blob %s: %w", ref, err)
	}
	f, err := os.CreateTemp(dir, ".blob-*")
	if err != nil {
		_ = body.Close()
		return "", err
	}
	h := sha256.New()
	n, copyErr := copyAtMost(io.MultiWriter(f, h), body, desc.Size)
	if err := errors.Join(copyErr, body.Close(), f.Close()); err != nil {
		removeFile(f.Name())
		return "", fmt.Errorf("fetch the blob %s: %w", ref, err)
	}
	if err := checkDigest(f.Name(), "the blob "+ref.String(), hex.EncodeToString(h.Sum(nil)), desc.Digest.Hex); err != nil {
		return "", err
	}
	if n != desc.Size {
		removeFile(f.Name())
		return "", fmt.Errorf("the blob %s is %d bytes, and the manifest gives %d: refused", ref, n, desc.Size)
	}
	return f.Name(), nil
}

// applyBlob applies the layer in the file blob, of media type mediaType, to root, refused unless
// its uncompressed bytes have the sha256 diffID.
func applyBlob(root *os.Root, blob string, mediaType types.MediaType, diffID v1.Hash) error {
	f, err := os.Open(blob)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var layer io.Reader
	switch mediaType {
	case types.OCIUncompressedLayer, types.DockerUncompressedLayer:
		layer = f
	case types.OCILayer, types.DockerLayer:
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer func() { _ = gz.Close() }()
		layer = gz
	case types.OCILayerZStd:
		zr, err := zstd.NewReader(f)
		if err != nil {
			return err
		}
		defer zr.Close()
		layer = zr
	default:
		return fmt.Errorf("its media type %s is not a layer fetch extracts", mediaType)
	}
	h := sha256.New()
	tee := io.TeeReader(layer, h)
	if err := applyLayer(root, tee, layerOptions{whiteouts: true}); err != nil {
		return err
	}
	// The diff ID covers every byte, the padding past the tar's end too.
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); diffID.Algorithm != "sha256" || got != diffID.Hex {
		return fmt.Errorf("its uncompressed bytes have sha256 %s, and the configuration's diff ID is %s: refused", got, diffID)
	}
	return nil
}

// layerOptions says how applyLayer reads a tar: whiteouts reads the OCI whiteout entries, and
// strip drops that many leading components of each name, as tar's --strip-components does.
type layerOptions struct {
	whiteouts bool
	strip     int
}

// The names an OCI layer marks deletions with.
const (
	whiteoutPrefix = ".wh."
	opaqueWhiteout = ".wh..wh..opq"
)

// errLinkLoop is a chain of links longer than the kernel follows: it resolves to nothing, so it
// leads nowhere either.
var errLinkLoop = errors.New("its links nest past the kernel's limit")

// maxLinks is how many links the kernel follows in one path (Linux's MAXSYMLINKS).
const maxLinks = 40

// applyLayer applies the tar r to root, entry by entry, in order. An entry replaces what is at
// its path, but a directory merges with one. No entry is written outside root: a name with a
// `..` is refused, os.Root refuses a write through a link that leaves it, and a link whose
// target leads out of root is refused when it is made. An absolute link target is made relative
// to the link's directory, so the link names the same file inside root wherever root is. Device
// nodes and FIFOs are skipped, owners are not set, and modes keep their permission bits, the
// owner's read and write always set.
func applyLayer(root *os.Root, r io.Reader, opts layerOptions) error {
	tr := tar.NewReader(r)
	// written holds every path this layer wrote and each directory above one: an opaque
	// whiteout hides what the layers below put in its directory, not what this layer did.
	written := map[string]bool{}
	var opaque []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the layer: %w", err)
		}
		entry, err := entryPath(h.Name, opts.strip)
		if err != nil {
			return err
		}
		if entry == "" {
			continue
		}
		if opts.whiteouts {
			dir, base := path.Dir(entry), path.Base(entry)
			if base == opaqueWhiteout {
				if err := root.MkdirAll(dir, 0o755); err != nil {
					return fmt.Errorf("entry %s: %w", h.Name, err)
				}
				markWritten(written, dir)
				opaque = append(opaque, dir)
				continue
			}
			if hidden, ok := strings.CutPrefix(base, whiteoutPrefix); ok {
				if hidden == "" || hidden == "." || hidden == ".." {
					return fmt.Errorf("entry %s is a whiteout of no name", h.Name)
				}
				if target := path.Join(dir, hidden); !written[target] {
					if err := root.RemoveAll(target); err != nil {
						return fmt.Errorf("entry %s: %w", h.Name, err)
					}
				}
				continue
			}
		}
		if err := applyEntry(root, tr, h, entry, opts); err != nil {
			return fmt.Errorf("entry %s: %w", h.Name, err)
		}
		markWritten(written, entry)
	}
	for _, dir := range opaque {
		if err := prune(root, dir, written); err != nil {
			return fmt.Errorf("opaque directory %s: %w", dir, err)
		}
	}
	return nil
}

// entryPath is the slash path a tar entry's name writes under the root, with strip leading
// components dropped, or "" for an entry that writes nothing (the root, or a stripped part). A
// leading slash and `.` components are dropped; a `..` component is refused, since it can only
// climb.
func entryPath(name string, strip int) (string, error) {
	var parts []string
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf("entry %s climbs with ..: refused", name)
		}
		parts = append(parts, part)
	}
	if len(parts) <= strip {
		return "", nil
	}
	return strings.Join(parts[strip:], "/"), nil
}

// markWritten records entry and every directory above it as written by the layer.
func markWritten(written map[string]bool, entry string) {
	for p := entry; p != "." && p != "/" && p != ""; p = path.Dir(p) {
		written[p] = true
	}
}

// applyEntry writes the tar entry h, whose body tr reads, at entry.
func applyEntry(root *os.Root, tr *tar.Reader, h *tar.Header, entry string, opts layerOptions) error {
	switch h.Typeflag {
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo, tar.TypeXGlobalHeader:
		// No device node or FIFO is made without root, and no tool here runs one.
		return nil
	case tar.TypeDir, tar.TypeReg, tar.TypeSymlink, tar.TypeLink, tar.TypeGNUSparse:
	default:
		return fmt.Errorf("its type %q is not one fetch extracts", h.Typeflag)
	}
	if dir := path.Dir(entry); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	existing, err := root.Lstat(entry)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	perm := fs.FileMode(h.Mode).Perm()

	if h.Typeflag == tar.TypeDir {
		perm |= 0o700
		if exists && existing.IsDir() {
			return root.Chmod(entry, perm)
		}
		if exists {
			if err := root.RemoveAll(entry); err != nil {
				return err
			}
		}
		if err := root.Mkdir(entry, perm); err != nil {
			return err
		}
		return root.Chmod(entry, perm)
	}

	var target string
	switch h.Typeflag {
	case tar.TypeSymlink:
		if target, err = linkTarget(root, entry, h.Linkname); err != nil {
			return err
		}
	case tar.TypeLink:
		if target, err = entryPath(h.Linkname, opts.strip); err != nil {
			return err
		}
		if target == "" || target == entry {
			return fmt.Errorf("it is a hard link to %q", h.Linkname)
		}
	}
	if exists {
		if err := root.RemoveAll(entry); err != nil {
			return err
		}
	}
	switch h.Typeflag {
	case tar.TypeSymlink:
		return root.Symlink(target, entry)
	case tar.TypeLink:
		return root.Link(target, entry)
	}
	f, err := root.OpenFile(entry, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, tr)
	return errors.Join(copyErr, f.Chmod(perm|0o600), f.Close())
}

// linkTarget is the target a symbolic link at entry to linkname is made with: linkname itself
// where it is relative, and the path from the link's directory to linkname inside root where it
// is absolute. It is refused where following it from the link's directory leads out of root.
func linkTarget(root *os.Root, entry, linkname string) (string, error) {
	if linkname == "" {
		return "", errors.New("it is a symbolic link to nothing")
	}
	dir, err := resolve(root, "", path.Dir(entry))
	if err != nil {
		return "", fmt.Errorf("its directory: %w", err)
	}
	target := linkname
	if path.IsAbs(linkname) {
		rel, err := filepath.Rel("/"+dir, path.Clean(linkname))
		if err != nil {
			return "", err
		}
		target = filepath.ToSlash(rel)
	}
	if _, err := resolve(root, dir, target); err != nil && !errors.Is(err, errLinkLoop) {
		return "", fmt.Errorf("its target %s: %w", linkname, err)
	}
	return target, nil
}

// resolve follows rel from base, a directory under root written as a slash path with no link in
// it ("" for root's top), as the kernel would from there: each link it meets is read and
// followed, an absolute target from root's top, and each `..` steps up from the directory it
// is really in. It returns the path rel leads to, or an error where a `..` would step above root.
// A component that does not exist ends the links, and what follows it is read as written: the
// kernel would find nothing there.
func resolve(root *os.Root, base, rel string) (string, error) {
	var real []string
	if base != "" {
		real = strings.Split(base, "/")
	}
	if path.IsAbs(rel) {
		real = nil
	}
	todo := strings.Split(rel, "/")
	links := 0
	for len(todo) > 0 {
		part := todo[0]
		todo = todo[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(real) == 0 {
				return "", errors.New("it leads out of the rootfs")
			}
			real = real[:len(real)-1]
			continue
		}
		next := strings.Join(append(real[:len(real):len(real)], part), "/")
		info, err := root.Lstat(next)
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", err
		}
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			real = append(real, part)
			continue
		}
		if links++; links > maxLinks {
			return "", errLinkLoop
		}
		target, err := root.Readlink(next)
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			real = nil
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	return strings.Join(real, "/"), nil
}

// prune removes from dir, and from each directory under it the layer wrote into, every entry the
// layer did not write: what an opaque whiteout hides.
func prune(root *os.Root, dir string, written map[string]bool) error {
	info, err := root.Lstat(dir)
	if err != nil || !info.IsDir() {
		return err
	}
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	entries, err := f.ReadDir(-1)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if !written[p] {
			if err := root.RemoveAll(p); err != nil {
				return err
			}
			continue
		}
		if e.IsDir() {
			if err := prune(root, p, written); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkLinks follows every symbolic link under root as the kernel would, and refuses root where
// one leads out of it: a later layer can change what an earlier link resolves through.
func checkLinks(root *os.Root) error {
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := root.Readlink(p)
		if err != nil {
			return err
		}
		dir := path.Dir(p)
		if dir == "." {
			dir = ""
		}
		if _, err := resolve(root, dir, target); err != nil && !errors.Is(err, errLinkLoop) {
			return fmt.Errorf("the link %s to %s: %w", p, target, err)
		}
		return nil
	})
}
