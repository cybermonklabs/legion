package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// setupBunRelease substitutes only oven-sh/setup-bun v2.2.0's install path:
// read bun-version-file, publish ~/.bun/bin before fetching, link bunx, keep an
// existing pinned --revision, or really download/unpack/install the release ZIP.
// It writes that action's four outputs. No Actions cache is reachable in Bazel;
// no-cache is accepted but nothing is restored either way. The unused registries
// input and every other input are refused. Curl inherits the step's proxies and
// PATH, so the proofs' faults and retry controls apply to this real fetch too.
func setupBunRelease(arguments, env, files map[string]string, stdout, stderr io.Writer) (int, error) {
	for name := range arguments {
		if name != "bun-version-file" && name != "no-cache" {
			return 0, refuse("oven-sh/setup-bun's input %s is none this stand-in reads", name)
		}
	}
	versionFile := arguments["bun-version-file"]
	if versionFile == "" {
		return 0, refuse("oven-sh/setup-bun is called with no bun-version-file, the one version input this stand-in reads")
	}
	if !filepath.IsAbs(versionFile) {
		versionFile = filepath.Join(env["GITHUB_WORKSPACE"], versionFile)
	}
	body, err := os.ReadFile(versionFile)
	if err != nil {
		return 0, err
	}
	version := strings.TrimSpace(string(body))
	home, ok := env["HOME"]
	if !ok {
		return 0, fmt.Errorf("oven-sh/setup-bun requires HOME")
	}
	binDir := filepath.Join(home, ".bun", "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return 0, err
	}
	if err := appendFile(files["GITHUB_PATH"], binDir+"\n"); err != nil {
		return 0, err
	}
	bun, bunx := filepath.Join(binDir, "bun"), filepath.Join(binDir, "bunx")
	if _, err := os.Lstat(bunx); os.IsNotExist(err) {
		if err := os.Symlink(bun, bunx); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	revision := func() string {
		out, err := command(bun, []string{"--revision"}, env).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	found := revision()
	cacheHit := found != "" && strings.SplitN(found, "+", 2)[0] == version
	if cacheHit {
		fmt.Fprintln(stdout, "Using existing Bun installation")
	} else {
		asset, err := bunAsset()
		if err != nil {
			return 0, err
		}
		url := fmt.Sprintf("https://github.com/oven-sh/bun/releases/download/bun-v%s/%s.zip", version, asset)
		fmt.Fprintf(stdout, "Downloading a new version of Bun: %s\n", url)
		scratch, err := os.MkdirTemp(env["RUNNER_TEMP"], "setup-bun.")
		if err != nil {
			return 0, err
		}
		defer os.RemoveAll(scratch)
		archive := filepath.Join(scratch, asset+".zip")
		status, err := execute("curl", []string{"-fsSL", "--retry", "2", "--retry-delay", "5", "-o", archive, url}, env, stdout, stderr)
		if err != nil {
			return 0, err
		}
		if status != 0 {
			fmt.Fprintf(stdout, "::error::Failed to download Bun from %s: curl exited %d\n", url, status)
			return 1, nil
		}
		if err := installBun(archive, asset+"/bun", filepath.Join(scratch, "bun"), bun); err != nil {
			return 0, err
		}
		found = revision()
	}
	return 0, appendFile(files["GITHUB_OUTPUT"], fmt.Sprintf("bun-version=%s\nbun-revision=%s\nbun-path=%s\ncache-hit=%t\n", strings.SplitN(found, "+", 2)[0], found, bun, cacheHit))
}

func bunAsset() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		cpu, _ := os.ReadFile("/proc/cpuinfo")
		if strings.Contains(string(cpu), "avx2") {
			return "bun-linux-x64", nil
		}
		return "bun-linux-x64-baseline", nil
	case "arm64":
		return "bun-linux-aarch64", nil
	default:
		return "", refuse("oven-sh/setup-bun has no build for a %s machine", runtime.GOARCH)
	}
}

func installBun(archive, member, staged, destination string) error {
	held, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer held.Close()
	source, err := held.Open(member)
	if err != nil {
		return err
	}
	defer source.Close()
	file, err := os.OpenFile(staged, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	// Stream the large binary rather than holding a second copy in memory. This
	// command executes steps serially: no child is forked during this write.
	_, copyErr := io.Copy(file, source)
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Chmod(staged, 0755); err != nil {
		return err
	}
	return os.Rename(staged, destination)
}
