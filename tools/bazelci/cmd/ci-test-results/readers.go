package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// supportedProfiles are the profiles a manifest may name, as `profiles` prints them.
var supportedProfiles = []string{"kept-go-v9", "race-api-976", "same-suite-v1", "runs-recorded-v1", "ci-reading-v18", "ci-reading-v23", "kept-bun-v1"}

type readerPin struct {
	Profile  string `json:"profile"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Filename string `json:"filename"`
	Source   string `json:"source"`
}

var readerPins = map[string]readerPin{
	"kept-go-v9": {
		Profile: "kept-go-v9", Version: "9", Filename: "kept.py",
		SHA256: "8288496517dc353422c6d76309cd7c72ffb098e0c096dc76192c402c8dc1ed1c",
		Source: "kept.py@9",
	},
}

//go:embed pinned/kept-v9.py
var keptV9 []byte

//go:embed pinned/go_legs.py
var raceLegs []byte

//go:embed pinned/go_legs_groups.py
var raceGroups []byte

// The pinned copies leave out the citations of files this repository no longer holds:
// docs/testing/shared-actions-proof-reader.md gives each copy's hash beside its source's.
var racePins = []readerPin{
	{Profile: "race-api-976", Version: "976cd88e15921d426577d38402f347fe4b63d36b", Filename: "go_legs.py", SHA256: "3184428c8d43c18a002a678fbbe56df8cb2868de4faa2367a83d51fef03db5bd", Source: "https://github.com/cybermonklabs/legion/blob/976cd88e15921d426577d38402f347fe4b63d36b/.github/scripts/go_legs.py"},
	{Profile: "race-api-976", Version: "976cd88e15921d426577d38402f347fe4b63d36b", Filename: "go_legs_groups.py", SHA256: "1bd9c97afe9ef9447360f3af815eee7eae621009a2dc6ed6a4a286a1f6a5453d", Source: "https://github.com/cybermonklabs/legion/blob/976cd88e15921d426577d38402f347fe4b63d36b/.github/scripts/go_legs_groups.py"},
}

//go:embed pinned/bun_test_reports.py
var bunReports []byte

//go:embed pinned/bun_test_record.py
var bunRecord []byte

// bunPins are the Bun reader and the record module it imports, in the order writeBunReader writes
// bunReports and bunRecord. Each copy is the .github/scripts file of the same tree, not of a fixed
// commit, so a command built from a commit runs that commit's reader;
// TestBunReaderCopiesAreTheTreesScripts fails CI when a copy or its hash differs from its script.
var bunPins = []readerPin{
	{Profile: "kept-bun-v1", Version: "same-tree", Filename: "bun_test_reports.py", SHA256: "b193d678b4250d6c8e2d47b85e51671a696b539b6ecb9ce1387105ce13b5ae38", Source: ".github/scripts/bun_test_reports.py"},
	{Profile: "kept-bun-v1", Version: "same-tree", Filename: "bun_test_record.py", SHA256: "2e00ade4cf4c525e081d4e1baa9b29b5f21849c7c5c334420c6686c17f6b11bf", Source: ".github/scripts/bun_test_record.py"},
}

// readerOptions are the fixed typed options of the kept comparator. Base and Head are the
// provider's own derived report paths, never manifest input.
type readerOptions struct {
	Packages []string `json:"packages,omitempty"`
	Base     []string `json:"base,omitempty"`
	Head     []string `json:"head,omitempty"`
}

func readerArguments(profile string, o readerOptions) ([]string, error) {
	if profile != "kept-go-v9" {
		return nil, fmt.Errorf("unsupported reader profile %q", profile)
	}
	// The base side is empty only when the provider found every package absent at the base.
	if len(o.Packages) == 0 || len(o.Head) == 0 {
		return nil, fmt.Errorf("%s needs packages and nonempty head reports", profile)
	}
	seen := make(map[string]bool, len(o.Packages))
	for _, p := range o.Packages {
		if p == "" || strings.Contains(p, ",") || seen[p] || p == "--packages" || p == "--base" || p == "--head" {
			return nil, fmt.Errorf("%s: empty, repeated or ambiguous package %q", profile, p)
		}
		seen[p] = true
	}
	for _, paths := range [][]string{o.Base, o.Head} {
		for _, p := range paths {
			if p == "" || p == "--packages" || p == "--base" || p == "--head" {
				return nil, fmt.Errorf("%s: empty or ambiguous report path %q", profile, p)
			}
		}
	}
	args := []string{"--packages", strings.Join(o.Packages, ","), "--base"}
	args = append(args, o.Base...)
	args = append(args, "--head")
	return append(args, o.Head...), nil
}

func validateReader(pin readerPin, content []byte) error {
	actual := fmt.Sprintf("%x", sha256.Sum256(content))
	if actual != pin.SHA256 {
		return fmt.Errorf("reader %s: expected sha256 %s, actual %s", pin.Profile, pin.SHA256, actual)
	}
	return nil
}

func writePinnedReader(profile string, content []byte, directory string) (string, error) {
	pin, ok := readerPins[profile]
	if !ok {
		return "", fmt.Errorf("unsupported reader profile %q (expected sha256 unavailable, actual %x)", profile, sha256.Sum256(content))
	}
	if err := validateReader(pin, content); err != nil {
		return "", err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(directory, pin.Filename)
	return name, writePrivate(name, content)
}

func openPrivate(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func writePrivate(name string, content []byte) error {
	f, err := openPrivate(name)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Close())
}

// writeModel writes a native profile's model and its report lines, and answers the profile's exit
// status: 0 only when nothing failed.
func writeModel(output, kind, name string, model any, lines []string, failed int, record *invocation) (int, error) {
	content, err := json.MarshalIndent(model, "", "  ")
	if err != nil {
		return -1, err
	}
	path := filepath.Join(output, name)
	report := []byte(strings.Join(lines, "\n") + "\n")
	if err := errors.Join(writePrivate(path, append(content, '\n')), writePrivate(filepath.Join(output, "report.txt"), report)); err != nil {
		return -1, err
	}
	status := 0
	if failed > 0 {
		status = 1
	}
	return status, record.inventory(kind, "", name, path)
}

func childEnv(extra ...string) []string {
	base := os.Environ()
	env := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		if strings.HasPrefix(kv, "GITHUB_TOKEN=") || strings.HasPrefix(kv, "GH_TOKEN=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

// readerExit gives a reader's exit status and launch error from its run's error. A normal exit,
// zero or not, is data; any other end is an error of running the label.
func readerExit(ctx context.Context, err error, label string) (int, error) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), nil
	}
	return -1, fmt.Errorf("run %s: %w", label, errors.Join(err, ctx.Err()))
}

// A normal reader exit is data, not a launch error: the comparator's exit 1 stays intact.
func runPinnedReader(ctx context.Context, profile string, o readerOptions, scriptPath, outputDir string) (int, error) {
	pin, ok := readerPins[profile]
	if !ok {
		return -1, fmt.Errorf("unsupported reader profile %q", profile)
	}
	if filepath.Base(scriptPath) != pin.Filename {
		return -1, fmt.Errorf("%s: script basename must be %s", profile, pin.Filename)
	}
	scriptPath, err := filepath.Abs(scriptPath)
	if err != nil {
		return -1, err
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return -1, err
	}
	args, err := readerArguments(profile, o)
	if err != nil {
		return -1, err
	}
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		return -1, err
	}
	out, err := openPrivate(filepath.Join(outputDir, "report.txt"))
	if err != nil {
		return -1, err
	}
	stderr, err := openPrivate(filepath.Join(outputDir, "reader.stderr"))
	if err != nil {
		return -1, errors.Join(err, out.Close())
	}
	content, err := os.ReadFile(scriptPath)
	if err == nil {
		err = validateReader(pin, content)
	}
	status := -1
	if err == nil {
		cmd := exec.CommandContext(ctx, "python3", append([]string{"-I", scriptPath}, args...)...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = outputDir, out, stderr
		cmd.Env = childEnv()
		status, err = readerExit(ctx, cmd.Run(), profile)
	}
	return status, errors.Join(err, out.Close(), stderr.Close())
}
