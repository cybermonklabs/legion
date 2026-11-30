package fetch

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"

	"github.com/klauspost/compress/gzip"
	"gopkg.in/yaml.v3"
)

// The two sources of a Bun release; a test points both at its own server. The first is the
// address oven-sh/setup-bun downloads from (src/download-url.ts at the commit
// .github/actions/setup-bun pins, 0c5077e51419868618aeaa5fe8019c62421857d6), the second the npm
// registry .github/scripts/ci-tools.sh reads a bun row's second source from.
var (
	bunReleaseBase = "https://github.com/oven-sh/bun/releases/download/"
	bunNpmBase     = "https://registry.npmjs.org"
)

// ciTools is the part of .github/ci-tools.yaml a Bun install reads.
type ciTools struct {
	Tools []ciTool `yaml:"tools"`
}

// ciTool is one row of .github/ci-tools.yaml: the tool, the version its pin holds, the sha256
// of the installed binary, and the npm package and member a bun row's second source reads.
type ciTool struct {
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
	Digest     string `yaml:"digest"`
	NpmPackage string `yaml:"npm_package"`
	NpmMember  string `yaml:"npm_member"`
}

// Bun installs Bun version, the .bun-version pin, as CI's .github/actions/setup-bun installs it,
// and returns it. The row of ciToolsYAML (.github/ci-tools.yaml) for this machine is chosen as
// that action's step 3 chooses it, and its version must be version. The binary comes from the
// release zip bun-v<version>/<row>.zip that oven-sh/setup-bun downloads, or, where that cannot
// be fetched, from the npm tarball the row names, as step 3 falls back; either way the installed
// binary's sha256 must be the row's digest, and `bun --version` must print version. bunx is a
// link to it beside it, as setup-bun makes one.
func (c Cache) Bun(ctx context.Context, version string, ciToolsYAML []byte) (Tool, error) {
	if runtime.GOOS != "linux" {
		return Tool{}, fmt.Errorf("fetch installs Bun for linux, and this machine runs %s", runtime.GOOS)
	}
	// The machine as `uname -m` names it, which is what setup-bun's step 3 reads.
	machine, ok := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if !ok {
		machine = runtime.GOARCH
	}
	cpuinfo, readErr := os.ReadFile("/proc/cpuinfo")
	rowName, err := bunRowName(machine, cpuinfo, readErr)
	if err != nil {
		return Tool{}, err
	}
	row, err := ciToolRow(ciToolsYAML, rowName)
	if err != nil {
		return Tool{}, err
	}
	if row.Version != version {
		return Tool{}, fmt.Errorf("the .bun-version pin is %q, and .github/ci-tools.yaml's %s row is %q: refused", version, rowName, row.Version)
	}
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(row.Digest) {
		return Tool{}, fmt.Errorf(".github/ci-tools.yaml's %s row holds version %q and digest %q, not an exact version and a sha256", rowName, version, row.Digest)
	}
	dir, err := c.install(path.Join("bun", version+"-"+rowName+"-"+row.Digest), func(tmp string) error {
		bin := filepath.Join(tmp, "bin")
		if err := os.Mkdir(bin, 0o755); err != nil {
			return err
		}
		if err := fetchBun(ctx, row, tmp, filepath.Join(bin, "bun")); err != nil {
			return err
		}
		if err := os.Symlink("bun", filepath.Join(bin, "bunx")); err != nil {
			return err
		}
		return checkBun(ctx, bin, version)
	})
	if err != nil {
		return Tool{}, fmt.Errorf("install Bun %s (%s): %w", version, rowName, err)
	}
	bin := filepath.Join(dir, "bin")
	if err := checkBun(ctx, bin, version); err != nil {
		return Tool{}, err
	}
	return Tool{Name: "bun", Version: version, Bin: bin}, nil
}

// bunRowName is the .github/ci-tools.yaml row .github/actions/setup-bun's step 3 chooses for
// machine, as `uname -m` names it, and cpuinfo, /proc/cpuinfo's text, which readErr says could
// not be read: an x86_64 CPU with avx2 takes bun-linux-x64, one without it, or whose cpuinfo
// cannot be read, bun-linux-x64-baseline, and aarch64 bun-linux-aarch64.
func bunRowName(machine string, cpuinfo []byte, readErr error) (string, error) {
	switch machine {
	case "x86_64":
		if readErr == nil && bytes.Contains(cpuinfo, []byte("avx2")) {
			return "bun-linux-x64", nil
		}
		return "bun-linux-x64-baseline", nil
	case "aarch64", "arm64":
		return "bun-linux-aarch64", nil
	}
	return "", fmt.Errorf(".github/ci-tools.yaml holds no Bun row for a %q machine", machine)
}

// ciToolRow is the row of ciToolsYAML named name, which must be there once.
func ciToolRow(ciToolsYAML []byte, name string) (ciTool, error) {
	var manifest ciTools
	if err := yaml.Unmarshal(ciToolsYAML, &manifest); err != nil {
		return ciTool{}, fmt.Errorf("read .github/ci-tools.yaml: %w", err)
	}
	var rows []ciTool
	for _, row := range manifest.Tools {
		if row.Name == name {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		return ciTool{}, fmt.Errorf(".github/ci-tools.yaml holds %d rows named %s, and a Bun install reads one", len(rows), name)
	}
	return rows[0], nil
}

// fetchBun writes row's binary at dst, from the release zip or else the npm tarball, each
// downloaded into dir, and refuses it unless its sha256 is the row's digest.
func fetchBun(ctx context.Context, row ciTool, dir, dst string) error {
	url := bunReleaseBase + "bun-v" + row.Version + "/" + row.Name + ".zip"
	member := row.Name + "/bun"
	archive, _, primaryErr := download(ctx, url, dir, bunMaxBytes)
	extract := zipMember
	if primaryErr != nil {
		if row.NpmPackage == "" || row.NpmMember == "" {
			return fmt.Errorf("%w; and .github/ci-tools.yaml's %s row names no npm package to read instead", primaryErr, row.Name)
		}
		url = bunNpmBase + "/" + row.NpmPackage + "/-/" + path.Base(row.NpmPackage) + "-" + row.Version + ".tgz"
		member = row.NpmMember
		var err error
		if archive, _, err = download(ctx, url, dir, bunMaxBytes); err != nil {
			return errors.Join(primaryErr, err)
		}
		extract = tgzMember
	}
	defer removeFile(archive)
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".bun-*")
	if err != nil {
		return err
	}
	h := sha256.New()
	copyErr := extract(archive, member, io.MultiWriter(tmp, h))
	if err := errors.Join(copyErr, tmp.Close()); err != nil {
		removeFile(tmp.Name())
		return fmt.Errorf("take %s out of %s: %w", member, url, err)
	}
	if err := checkDigest(tmp.Name(), member+" of "+url, hex.EncodeToString(h.Sum(nil)), row.Digest); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		removeFile(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// zipMember copies the file member of the zip archive to w.
func zipMember(archive, member string, w io.Writer) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer func() { _ = z.Close() }()
	for _, f := range z.File {
		if f.Name != member {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, r)
		return errors.Join(copyErr, r.Close())
	}
	return errors.New("the archive holds no such member")
}

// tgzMember copies the regular file member of the gzipped tar archive to w.
func tgzMember(archive, member string, w io.Writer) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the archive holds no such member")
		}
		if err != nil {
			return err
		}
		if h.Name == member && h.Typeflag == tar.TypeReg {
			_, err := io.Copy(w, tr)
			return err
		}
	}
}

// checkBun refuses a bun in bin that does not print version for --version.
func checkBun(ctx context.Context, bin, version string) error {
	got, err := toolVersion(ctx, nil, filepath.Join(bin, "bun"), "--version")
	if err != nil {
		return err
	}
	if got != version {
		return fmt.Errorf("%s --version printed %q, not %s: refused", filepath.Join(bin, "bun"), got, version)
	}
	return nil
}
