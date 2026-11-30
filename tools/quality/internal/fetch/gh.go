package fetch

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// ghReleaseBase is the address cli/cli publishes its releases under; a test points it at its own
// server.
var ghReleaseBase = "https://github.com/cli/cli/releases/download/"

var (
	ghToolArg   = regexp.MustCompile(`(?m)^ARG GH_TOOL=gh@(.*)$`)
	ghSHA256Arg = regexp.MustCompile(`(?m)^ARG GH_SHA256=(.*)$`)
)

// GhPin is the gh the worker image installs: ARG GH_TOOL (gh@<version>) and ARG GH_SHA256, the
// SHA-256 of the release's gh_<version>_linux_amd64.tar.gz, of packages/daemon/docker/worker.Dockerfile.
func GhPin(workerDockerfile []byte) (version, sha256Amd64 string, err error) {
	if version, err = dockerfileArg(workerDockerfile, ghToolArg, "GH_TOOL", exactVersion); err != nil {
		return "", "", err
	}
	if sha256Amd64, err = dockerfileArg(workerDockerfile, ghSHA256Arg, "GH_SHA256", hexSHA256); err != nil {
		return "", "", err
	}
	return version, sha256Amd64, nil
}

// Gh installs gh version from the release's linux_amd64 archive, whose sha256 is the pin, and
// returns it; `gh --version` must name the version. The pin is amd64's alone.
func (c Cache) Gh(ctx context.Context, version, sha256Amd64 string) (Tool, error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return Tool{}, fmt.Errorf("the worker image pins gh for linux/amd64 alone, and this machine is %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(sha256Amd64) {
		return Tool{}, fmt.Errorf("the gh pin %q at sha256 %q is not an exact version and digest", version, sha256Amd64)
	}
	base := "gh_" + version + "_linux_amd64"
	dir, err := c.install(path.Join("gh", version+"-linux-amd64-"+sha256Amd64), func(tmp string) error {
		url := ghReleaseBase + "v" + version + "/" + base + ".tar.gz"
		file, got, err := download(ctx, url, tmp, ghMaxBytes)
		if err != nil {
			return err
		}
		if err := checkDigest(file, url, got, sha256Amd64); err != nil {
			return err
		}
		err = extractMember(file, base+"/bin/gh", filepath.Join(tmp, "bin", "gh"))
		removeFile(file)
		if err != nil {
			return fmt.Errorf("extract %s: %w", url, err)
		}
		return checkGh(ctx, filepath.Join(tmp, "bin"), version)
	})
	if err != nil {
		return Tool{}, fmt.Errorf("install gh %s: %w", version, err)
	}
	bin := filepath.Join(dir, "bin")
	if err := checkGh(ctx, bin, version); err != nil {
		return Tool{}, err
	}
	return Tool{Name: "gh", Version: version, Bin: bin}, nil
}

// extractMember writes the regular file member of the tar.gz archive to dst, executable.
func extractMember(archive, member, dst string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("the archive holds no %s", member)
		}
		if err != nil {
			return err
		}
		if h.Name != member || h.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		_, cerr := io.Copy(out, tr)
		return errors.Join(cerr, out.Close())
	}
}

// checkGh refuses a gh in bin whose --version names another version.
func checkGh(ctx context.Context, bin, version string) error {
	got, err := toolVersion(ctx, nil, filepath.Join(bin, "gh"), "--version")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(got, "gh version "+version+" ") {
		return fmt.Errorf("%s --version printed %q, not gh version %s", filepath.Join(bin, "gh"), got, version)
	}
	return nil
}
