package release

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func (a *application) shipCommand() *cobra.Command {
	var targetFlag string
	cmd := a.command("ship-check ASSETS VERSION", "Run the release binaries from both archives on the target runner", "legion-cli-release ship-check: ", 2, func(ctx context.Context, args []string) error {
		if _, ok := parseTarget(targetFlag); !ok || args[1] == "" {
			return usage("usage: legion-cli-release ship-check --target GOOS/GOARCH ASSETS VERSION")
		}
		if err := checkPathElement("version", args[1]); err != nil {
			return err
		}
		return a.shipCheck(ctx, args[0], args[1], targetFlag)
	})
	cmd.Flags().StringVar(&targetFlag, "target", "", "Go target required of this runner")
	return cmd
}

func (a *application) shipCheck(ctx context.Context, assets, version, wantedTarget string) error {
	platform, err := a.runnerTarget(ctx)
	if err != nil {
		return err
	}
	if platform.String() != wantedTarget {
		return fmt.Errorf("runner is %s, expected %s", platform, wantedTarget)
	}
	list, err := a.loadList()
	if err != nil {
		return err
	}
	if _, err := list.configuredTarget(wantedTarget); err != nil {
		return err
	}
	names := list.names()
	if len(names) == 0 {
		return usage("%s lists no binaries", listFile)
	}
	github, npm := platform.archive(), platform.npmArchive(version)
	for _, file := range []string{github, npm, sha256sums} {
		path := filepath.Join(assets, file)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("missing %s", path)
		}
	}
	if err := verifyAssetDirectory(assets); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(a.stdout, "Verified SHA256SUMS in %s\n", assets); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "legion-cli-ship-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	githubDir, npmDir := filepath.Join(work, "github"), filepath.Join(work, "npm")
	if err := extractArchive(filepath.Join(assets, github), githubDir, "legion-cli"); err != nil {
		return err
	}
	if err := extractArchive(filepath.Join(assets, npm), npmDir, "package"); err != nil {
		return err
	}
	meta, err := readJSON[packageMetadata](filepath.Join(npmDir, "package/package.json"))
	if err != nil || meta.Name != "@sjawhar/"+platform.pkg() || meta.Version != version || !slices.Equal(meta.OS, []string{platform.OS}) || !slices.Equal(meta.CPU, []string{platform.cpu()}) {
		return fmt.Errorf("unexpected package.json in %s for %s %s", npm, platform, version)
	}
	for _, bin := range []struct{ dir, archive string }{{filepath.Join(githubDir, "legion-cli/bin"), github}, {filepath.Join(npmDir, "package/bin"), npm}} {
		if err := list.refuseUnlisted(bin.dir, bin.archive); err != nil {
			return err
		}
	}
	for _, name := range names {
		if err := a.checkBinaryCopies(ctx, work, name, version, platform); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(a.stdout, "Verified %s %s in both %s archives\n", name, version, platform); err != nil {
			return err
		}
	}
	if slices.Contains(names, "envoy") {
		if err := a.checkEnvoySessions(ctx, work); err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.stdout, "Verified that envoy finds a host process and is sessionless without one on %s\n", platform)
		return err
	}
	return nil
}

func (a *application) checkEnvoySessions(ctx context.Context, work string) error {
	shell, err := exec.LookPath("bash")
	if err != nil {
		return err
	}
	host := filepath.Join(work, "omp")
	if err := copyFile(shell, host, 0o755); err != nil {
		return err
	}
	unset := []string{
		"ENVOY_AGENT_SOCKET", "OMP_SESSION_ID", "AGENT_SESSION_OMP_ID", "ENVOY_SESSION_ID",
		"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID",
	}
	for _, label := range binaryCopies("envoy") {
		binary := filepath.Join(work, label)
		for _, probe := range []struct {
			where, code, command string
			args                 []string
			host                 bool
		}{
			{"under a host", "UNKNOWN_IDENTITY", host, []string{"-c", `"$1" session view --self --json; exit $?`, "omp", binary}, true},
			{"from a plain process", "NO_SESSION", binary, []string{"session", "view", "--self", "--json"}, false},
		} {
			stdout, stderr, err := a.runner.RunCaptured(ctx, unset, probe.command, probe.args...)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(stderr, []byte(`"code":"`+probe.code+`"`)) {
				return fmt.Errorf("%s session view --self --json %s should exit 1 with %s: %v; stderr %q", label, probe.where, probe.code, err, stderr)
			}
			if probe.host && (len(stdout) != 0 || !bytes.Contains(stderr, []byte("ENVOY_AGENT_SOCKET"))) {
				return fmt.Errorf("%s under a host should leave stdout empty and name ENVOY_AGENT_SOCKET on stderr: stdout %q, stderr %q", label, stdout, stderr)
			}
		}
	}
	return nil
}

func (a *application) runnerTarget(ctx context.Context) (target, error) {
	system, err := a.runner.Run(ctx, "", nil, "uname", "-s")
	if err != nil {
		return target{}, err
	}
	osName := strings.TrimRight(string(system), "\n")
	switch osName {
	case "Darwin":
		translated, err := a.runner.Run(ctx, "", nil, "sysctl", "-in", "sysctl.proc_translated")
		if err != nil {
			return target{}, err
		}
		if strings.TrimSpace(string(translated)) == "1" {
			return target{}, fmt.Errorf("the runner runs under Rosetta translation, not natively")
		}
	case "Linux":
	default:
		return target{}, fmt.Errorf("unsupported operating system: %s", osName)
	}
	machine, err := a.runner.Run(ctx, "", nil, "uname", "-m")
	if err != nil {
		return target{}, err
	}
	cpu := strings.TrimRight(string(machine), "\n")
	var arch string
	switch cpu {
	case "x86_64":
		arch = "amd64"
	case "arm64", "aarch64":
		arch = "arm64"
	default:
		return target{}, fmt.Errorf("unsupported CPU: %s", cpu)
	}
	return target{strings.ToLower(osName), arch}, nil
}

func verifyAssetDirectory(dir string) error {
	file := filepath.Join(dir, sha256sums)
	sums, err := readSums(file)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == sha256sums {
			continue
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("expected an asset file, found %s", name)
		}
		actual, err := checksum(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if actual != sums[name] {
			return fmt.Errorf("%s does not match the asset files (%s)", file, name)
		}
		delete(sums, name)
	}
	if len(sums) != 0 {
		return fmt.Errorf("%s does not match the asset files", file)
	}
	return nil
}

func binaryCopies(name string) [2]string {
	return [2]string{"github/legion-cli/bin/" + name, "npm/package/bin/" + name}
}

func (a *application) checkBinaryCopies(ctx context.Context, work, name, version string, platform target) error {
	labels := binaryCopies(name)
	var contents [][]byte
	for _, label := range labels {
		binary := filepath.Join(work, label)
		if !executable(binary) {
			return fmt.Errorf("expected an executable file at %s", label)
		}
		data, err := os.ReadFile(binary)
		if err != nil {
			return err
		}
		contents = append(contents, data)
	}
	if !bytes.Equal(contents[0], contents[1]) {
		return fmt.Errorf("%s copies differ for %s", name, platform)
	}
	for _, label := range labels {
		binary := filepath.Join(work, label)
		out, err := a.runner.Run(ctx, "", nil, binary, "--version")
		if err != nil {
			return fmt.Errorf("%s --version failed: %w", label, err)
		}
		if string(out) != name+" "+version+"\n" {
			return fmt.Errorf("%s version output should be '%s %s'", label, name, version)
		}
		if _, err := a.runner.Run(ctx, "", nil, binary, "--help"); err != nil {
			return fmt.Errorf("%s --help failed: %w", label, err)
		}
	}
	return nil
}

func executable(file string) bool {
	info, err := os.Lstat(file)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}
