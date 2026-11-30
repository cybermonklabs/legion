package fetch

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ulikunitz/xz"
)

// nodeDistBase is the address Node.js publishes its releases under; a test points it at its own
// server.
var nodeDistBase = "https://nodejs.org/dist/"

// The repository of the Node.js releasers' signing keys, and the commit of it whose keys/
// directory signs a release's manifest here. Git's object hashes tie every byte of those keys to
// the commit, so the commit is the trust root of the signature. It was that repository's newest
// commit when read on 2026-11-30 ("keyring: update expiry for RafaelGSS key", 2026-09-01); a
// release signed by a key added after it needs a newer commit here.
const (
	nodeReleaseKeysRepo   = "nodejs/release-keys"
	nodeReleaseKeysCommit = "481637f813e912c4aa3622d7964ab426c97b8e8d"
)

var (
	nodeVersionArg = regexp.MustCompile(`(?m)^ARG NODE_VERSION=(.*)$`)
	nodeSHA256Arg  = regexp.MustCompile(`(?m)^ARG NODE_SHA256=(.*)$`)
	// exactVersion is one release, major.minor.patch, and no range.
	exactVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// NodePin reads the Node.js version and the sha256 of its linux-x64 archive from the worker
// image's Dockerfile, packages/daemon/docker/worker.Dockerfile: the defaults of its ARG
// NODE_VERSION and ARG NODE_SHA256, which its toolchain stage checks
// node-v<NODE_VERSION>-linux-x64.tar.xz against. Each must be set once, to an exact version and
// a sha256.
func NodePin(workerDockerfile []byte) (version, sha256X64 string, err error) {
	if version, err = dockerfileArg(workerDockerfile, nodeVersionArg, "NODE_VERSION", exactVersion); err != nil {
		return "", "", err
	}
	if sha256X64, err = dockerfileArg(workerDockerfile, nodeSHA256Arg, "NODE_SHA256", hexSHA256); err != nil {
		return "", "", err
	}
	return version, sha256X64, nil
}

// dockerfileArg is the default of the ARG that re matches in file, which must be set once and
// match valid.
func dockerfileArg(file []byte, re *regexp.Regexp, arg string, valid *regexp.Regexp) (string, error) {
	matches := re.FindAllSubmatch(file, -1)
	if len(matches) != 1 {
		return "", fmt.Errorf("the worker image's Dockerfile sets a default for ARG %s %d times, and the Node pin is one", arg, len(matches))
	}
	value := strings.TrimSpace(string(matches[0][1]))
	if !valid.MatchString(value) {
		return "", fmt.Errorf("the worker image's Dockerfile sets ARG %s to %q, which is not %s", arg, value, valid)
	}
	return value, nil
}

// Node installs Node.js version for Linux on this machine's architecture and returns it.
//
// On x64 the archive is the one sha256X64, the pin, is the digest of. On arm64 the pin holds no
// digest, so the digest is read from the release's manifest, SHASUMS256.txt.asc: its OpenPGP
// signature must verify against a key of nodejs/release-keys at nodeReleaseKeysCommit, and its
// own x64 line must be the pin, which ties it to the release the worker image pins. Either way
// the archive is refused unless its sha256 is that digest, and `node --version` must print
// v<version>.
func (c Cache) Node(ctx context.Context, version, sha256X64 string) (Tool, error) {
	if runtime.GOOS != "linux" {
		return Tool{}, fmt.Errorf("fetch installs Node.js for linux, and this machine runs %s", runtime.GOOS)
	}
	arch, ok := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if !ok {
		return Tool{}, fmt.Errorf("fetch installs Node.js for x64 and arm64, and this machine is %s", runtime.GOARCH)
	}
	return c.nodeFor(ctx, version, sha256X64, arch, c.nodeReleaseKeys)
}

// nodeFor is Node for arch, as Node.js names an architecture (x64, arm64), reading the release
// keys with keys where arch is not x64. The cache keeps it under the version, the architecture
// and the pin, which decide its archive.
func (c Cache) nodeFor(ctx context.Context, version, sha256X64, arch string, keys func(context.Context) (openpgp.EntityList, error)) (Tool, error) {
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(sha256X64) {
		return Tool{}, fmt.Errorf("the Node.js pin %q at sha256 %q is not an exact version and digest", version, sha256X64)
	}
	archive := "node-v" + version + "-linux-" + arch + ".tar.xz"
	dir, err := c.install(path.Join("node", version+"-linux-"+arch+"-"+sha256X64), func(tmp string) error {
		digest, err := nodeArchiveDigest(ctx, version, sha256X64, arch, keys)
		if err != nil {
			return err
		}
		url := nodeDistBase + "v" + version + "/" + archive
		file, got, err := download(ctx, url, tmp, nodeMaxBytes)
		if err != nil {
			return err
		}
		if err := checkDigest(file, url, got, digest); err != nil {
			return err
		}
		err = extractNode(file, tmp)
		removeFile(file)
		if err != nil {
			return fmt.Errorf("extract %s: %w", url, err)
		}
		return checkNode(ctx, filepath.Join(tmp, "bin"), version)
	})
	if err != nil {
		return Tool{}, fmt.Errorf("install Node.js %s for linux-%s: %w", version, arch, err)
	}
	bin := filepath.Join(dir, "bin")
	if err := checkNode(ctx, bin, version); err != nil {
		return Tool{}, err
	}
	return Tool{Name: "node", Version: version, Bin: bin}, nil
}

// checkNode refuses a node in bin that does not print v<version> for --version.
func checkNode(ctx context.Context, bin, version string) error {
	got, err := toolVersion(ctx, nil, filepath.Join(bin, "node"), "--version")
	if err != nil {
		return err
	}
	if got != "v"+version {
		return fmt.Errorf("%s --version printed %q, not v%s: refused", filepath.Join(bin, "node"), got, version)
	}
	return nil
}

// extractNode extracts the Node.js archive file, a tar.xz with one top directory, into dir.
func extractNode(file, dir string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	xr, err := xz.NewReader(bufio.NewReader(f))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := applyLayer(root, xr, layerOptions{strip: 1}); err != nil {
		return err
	}
	return checkLinks(root)
}

// nodeArchiveDigest is the sha256 of node-v<version>-linux-<arch>.tar.xz: the pin for x64, and
// for another arch the digest the release's signed manifest gives, where the signature verifies
// against a key keys returns and the manifest's x64 line is the pin.
func nodeArchiveDigest(ctx context.Context, version, sha256X64, arch string, keys func(context.Context) (openpgp.EntityList, error)) (string, error) {
	if arch == "x64" {
		return sha256X64, nil
	}
	url := nodeDistBase + "v" + version + "/SHASUMS256.txt.asc"
	manifest, err := fetchSmall(ctx, url)
	if err != nil {
		return "", err
	}
	block, _ := clearsign.Decode(manifest)
	if block == nil {
		return "", fmt.Errorf("%s holds no clearsigned message", url)
	}
	ring, err := keys(ctx)
	if err != nil {
		return "", err
	}
	if err := verifyClearsigned(block, ring); err != nil {
		return "", fmt.Errorf("%s: its signature does not verify against the keys of %s at %s: %w", url, nodeReleaseKeysRepo, nodeReleaseKeysCommit, err)
	}
	sums, err := parseSums(block.Plaintext)
	if err != nil {
		return "", fmt.Errorf("%s: %w", url, err)
	}
	x64 := "node-v" + version + "-linux-x64.tar.xz"
	if got := sums[x64]; got != sha256X64 {
		return "", fmt.Errorf("%s gives sha256 %q for %s, and the pin is %s: refused", url, got, x64, sha256X64)
	}
	archive := "node-v" + version + "-linux-" + arch + ".tar.xz"
	digest, ok := sums[archive]
	if !ok {
		return "", fmt.Errorf("%s gives no sha256 for %s", url, archive)
	}
	return digest, nil
}

// verifyClearsigned checks block's signature against ring at the time the signature was made, so
// a key that expired after it signed still verifies it; a signature dated after now is refused.
func verifyClearsigned(block *clearsign.Block, ring openpgp.EntityList) error {
	signature, err := io.ReadAll(block.ArmoredSignature.Body)
	if err != nil {
		return err
	}
	p, err := packet.Read(bytes.NewReader(signature))
	if err != nil {
		return err
	}
	sig, ok := p.(*packet.Signature)
	if !ok {
		return errors.New("its signature block holds no signature")
	}
	if sig.CreationTime.After(time.Now().Add(time.Hour)) {
		return fmt.Errorf("it is dated %s, after now", sig.CreationTime.UTC().Format(time.RFC3339))
	}
	config := &packet.Config{Time: func() time.Time { return sig.CreationTime }}
	_, err = openpgp.CheckDetachedSignature(ring, bytes.NewReader(block.Bytes), bytes.NewReader(signature), config)
	return err
}

// parseSums reads a SHASUMS256.txt: one `<sha256>  <file>` line per file.
func parseSums(text []byte) (map[string]string, error) {
	sums := map[string]string{}
	for _, line := range strings.Split(string(text), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !hexSHA256.MatchString(fields[0]) {
			return nil, fmt.Errorf("the line %q is not `<sha256>  <file>`", line)
		}
		if prev, ok := sums[fields[1]]; ok && prev != fields[0] {
			return nil, fmt.Errorf("it gives %s two digests", fields[1])
		}
		sums[fields[1]] = fields[0]
	}
	return sums, nil
}

// fetchSmall returns what url serves, up to 1 MiB.
func fetchSmall(ctx context.Context, url string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "fetch-")
	if err != nil {
		return nil, err
	}
	defer removeAll(dir)
	file, _, err := download(ctx, url, dir, manifestMaxBytes)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if info.Size() > 1<<20 {
		return nil, fmt.Errorf("%s served %d bytes, more than a manifest holds", url, info.Size())
	}
	return os.ReadFile(file)
}

// nodeReleaseKeys reads the Node.js releasers' keys from nodejs/release-keys at
// nodeReleaseKeysCommit.
func (c Cache) nodeReleaseKeys(ctx context.Context) (openpgp.EntityList, error) {
	dir, err := c.repoAt(ctx, nodeReleaseKeysRepo, nodeReleaseKeysCommit, nil)
	if err != nil {
		return nil, err
	}
	return readReleaseKeys(dir)
}

// readReleaseKeys reads every armored key of dir/keys, the layout of nodejs/release-keys. A
// directory with no key is refused, so an empty export cannot pass for a keyring.
func readReleaseKeys(dir string) (openpgp.EntityList, error) {
	files, err := filepath.Glob(filepath.Join(dir, "keys", "*.asc"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var ring openpgp.EntityList
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("read the release key %s: %w", f, err)
		}
		ring = append(ring, keys...)
	}
	if len(ring) == 0 {
		return nil, fmt.Errorf("%s holds no release key", filepath.Join(dir, "keys"))
	}
	return ring, nil
}
