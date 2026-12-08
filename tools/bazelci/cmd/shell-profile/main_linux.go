// Command shell-profile prepares and records a scratch-only native ShellCheck run.
// It does not select work: check-shellcheck.sh remains the only execution queue.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/pins"
	"github.com/spf13/cobra"
)

const checker = ".github/scripts/check-shellcheck.sh"

func main() {
	if filepath.Base(os.Args[0]) == "shellcheck" {
		os.Exit(wrap(os.Args[1:], os.Stdout, os.Stderr))
	}
	status := 0
	root := &cobra.Command{Use: "shell-profile", SilenceUsage: true, SilenceErrors: true}
	var nativeDir, base, out, native, which string
	installCmd := &cobra.Command{
		Use: "install", Args: cobra.NoArgs,
		Short: "Fetch and verify this architecture's native ShellCheck from ci-tools.yaml",
		RunE:  func(_ *cobra.Command, _ []string) error { return install(nativeDir) },
	}
	installCmd.Flags().StringVar(&nativeDir, "out", "", "new private runtime directory (required)")
	_ = installCmd.MarkFlagRequired("out")
	runCmd := &cobra.Command{
		Use: "run", Args: cobra.NoArgs,
		Short: "Record the real full-trigger checker on a guarded manual scratch runner",
		RunE: func(_ *cobra.Command, _ []string) error {
			var err error
			status, err = profile(base, out, native, which)
			return err
		},
	}
	runCmd.Flags().StringVar(&base, "base", "", "immutable Git baseline (required)")
	runCmd.Flags().StringVar(&out, "out", "", "new evidence directory (required)")
	runCmd.Flags().StringVar(&native, "native", "", "verified install directory (required)")
	runCmd.Flags().StringVar(&which, "case", "", "full or planted (required)")
	for _, name := range []string{"base", "out", "native", "case"} {
		_ = runCmd.MarkFlagRequired(name)
	}
	var reportDir string
	reportCmd := &cobra.Command{
		Use: "summarize", Args: cobra.NoArgs,
		Short: "Reconcile frozen files and durable subprocess rows, including censored starts",
		RunE:  func(_ *cobra.Command, _ []string) error { return summarize(reportDir) },
	}
	reportCmd.Flags().StringVar(&reportDir, "out", "", "existing evidence directory (required)")
	_ = reportCmd.MarkFlagRequired("out")
	root.AddCommand(installCmd, runCmd, reportCmd)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "shell-profile:", err)
		if status == 0 {
			status = 125
		}
	}
	os.Exit(status)
}

type nativePin struct {
	Row           string `json:"row"`
	Version       string `json:"version"`
	URL           string `json:"url"`
	ArchiveSHA256 string `json:"archive_sha256"`
	BinarySHA256  string `json:"binary_sha256"`
	VersionOutput string `json:"version_output"`
}

func shellPin() (nativePin, error) {
	data, err := os.ReadFile(pins.CIToolsPath)
	if err != nil {
		return nativePin{}, err
	}
	name := "shellcheck"
	switch runtime.GOARCH {
	case "amd64":
	case "arm64":
		name += "-aarch64"
	default:
		return nativePin{}, fmt.Errorf("no native ShellCheck row for %s", runtime.GOARCH)
	}
	for _, row := range pins.ParseRows(string(data)) {
		if row.Name == name {
			p := nativePin{Row: name, Version: row.Fields["version"], URL: row.Fields["url"], ArchiveSHA256: row.Fields["digest"]}
			if p.Version == "" || !strings.HasPrefix(p.URL, "https://github.com/koalaman/shellcheck/releases/download/") || len(p.ArchiveSHA256) != 64 {
				return p, fmt.Errorf("incomplete native ShellCheck pin: %s", name)
			}
			return p, nil
		}
	}
	return nativePin{}, fmt.Errorf("no native ShellCheck pin: %s", name)
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func install(dir string) error {
	p, err := shellPin()
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	archive := filepath.Join(dir, "shellcheck.tar.xz")
	cmd := []string{"curl", "--fail", "--location", "--silent", "--show-error", "--max-time", "120", "--output", archive, p.URL}
	if _, err := output(cmd...); err != nil {
		return err
	}
	sum, err := digest(archive)
	if err != nil {
		return err
	}
	if sum != p.ArchiveSHA256 {
		return fmt.Errorf("native archive digest %s differs from pin %s", sum, p.ArchiveSHA256)
	}
	if _, err := output("tar", "-xJf", archive, "-C", dir, "--strip-components=1", "shellcheck-v"+p.Version+"/shellcheck"); err != nil {
		return err
	}
	binary := filepath.Join(dir, "shellcheck")
	p.BinarySHA256, err = digest(binary)
	if err != nil {
		return err
	}
	version, err := output(binary, "--version")
	if err != nil {
		return err
	}
	p.VersionOutput = string(version)
	if !strings.Contains(p.VersionOutput, "\nversion: "+p.Version+"\n") {
		return fmt.Errorf("native version differs from %s: %s", p.Version, version)
	}
	if err := writeJSON(filepath.Join(dir, "native.json"), p); err != nil {
		return err
	}
	fmt.Printf("verified native %s %s archive_sha256=%s binary_sha256=%s\n", p.Row, p.Version, p.ArchiveSHA256, p.BinarySHA256)
	return nil
}
