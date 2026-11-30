package fetch

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// yqReleaseBase is the address mikefarah/yq publishes its releases under; a test points it at its
// own server.
var yqReleaseBase = "https://github.com/mikefarah/yq/releases/download/"

var (
	yqVersionArg = regexp.MustCompile(`(?m)^ARG YQ_VERSION=(.*)$`)
	yqSHA256Arg  = regexp.MustCompile(`(?m)^ARG YQ_SHA256=(.*)$`)
)

// YqPin is the yq the worker image installs: ARG YQ_VERSION and ARG YQ_SHA256 of
// packages/daemon/docker/worker.Dockerfile, the SHA-256 of yq_linux_amd64 as the release's
// signed checksums file gives it.
func YqPin(workerDockerfile []byte) (version, sha256Amd64 string, err error) {
	if version, err = dockerfileArg(workerDockerfile, yqVersionArg, "YQ_VERSION", exactVersion); err != nil {
		return "", "", err
	}
	if sha256Amd64, err = dockerfileArg(workerDockerfile, yqSHA256Arg, "YQ_SHA256", hexSHA256); err != nil {
		return "", "", err
	}
	return version, sha256Amd64, nil
}

// Yq installs yq version, the release's yq_linux_amd64 whose sha256 is the pin, and returns it;
// `yq --version` must print v<version>. The pin is amd64's alone, so another architecture is
// refused.
func (c Cache) Yq(ctx context.Context, version, sha256Amd64 string) (Tool, error) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return Tool{}, fmt.Errorf("the worker image pins yq for linux/amd64 alone, and this machine is %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(sha256Amd64) {
		return Tool{}, fmt.Errorf("the yq pin %q at sha256 %q is not an exact version and digest", version, sha256Amd64)
	}
	dir, err := c.install(path.Join("yq", version+"-linux-amd64-"+sha256Amd64), func(tmp string) error {
		url := yqReleaseBase + "v" + version + "/yq_linux_amd64"
		file, got, err := download(ctx, url, tmp, yqMaxBytes)
		if err != nil {
			return err
		}
		if err := checkDigest(file, url, got, sha256Amd64); err != nil {
			return err
		}
		bin := filepath.Join(tmp, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			return err
		}
		if err := os.Rename(file, filepath.Join(bin, "yq")); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(bin, "yq"), 0o755); err != nil {
			return err
		}
		return checkYq(ctx, bin, version)
	})
	if err != nil {
		return Tool{}, fmt.Errorf("install yq %s: %w", version, err)
	}
	bin := filepath.Join(dir, "bin")
	if err := checkYq(ctx, bin, version); err != nil {
		return Tool{}, err
	}
	return Tool{Name: "yq", Version: version, Bin: bin}, nil
}

// checkYq refuses a yq in bin whose --version names no v<version>.
func checkYq(ctx context.Context, bin, version string) error {
	got, err := toolVersion(ctx, nil, filepath.Join(bin, "yq"), "--version")
	if err != nil {
		return err
	}
	if !strings.HasSuffix(got, " v"+version) {
		return fmt.Errorf("%s --version printed %q, not version v%s", filepath.Join(bin, "yq"), got, version)
	}
	return nil
}
