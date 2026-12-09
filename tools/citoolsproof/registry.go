// The native registry fixture provider declares Distribution's public release URLs
// and archive integrity in MODULE.bazel. It retains the verified archive and extracts
// registry through http_archive. tools/citoolsproof/BUILD.bazel selects the host's
// distribution_archive and distribution_binary. bazel/tools/defs.bzl's `distribution`
// tool binds the executable's runfile path to CI_TOOLS_PROOF_REGISTRY_BINARY, and its
// `distribution_archive` tool binds the archive's to CI_TOOLS_PROOF_REGISTRY_ARCHIVE.
//
// TestRegistryMatrix runs through the external builds route. Its prerequisite check holds
// the executable and the archive each to this machine's pin in regDistributionPin, the
// digests MODULE.bazel declares, and writes the release URL, the archive SHA-256 and the
// executable SHA-256 as separate fields of its evidence file distribution.json.
//
// The tests download no Distribution release and never skip an invalid prerequisite.
// The matrix's front supplies a dummy token and explicit transport faults only;
// Distribution owns all registry storage and protocol responses. The front proves
// no production authentication behavior. The CI writer and observer are separate.
//
// The copier harness, .github/scripts/mirror-ci-tools.test.sh, serves its package from the
// same Distribution through cmd/mirrororigin: CheckDistribution and StartDistribution below
// are the process lifecycle both share, and mirrororigin.go adds that harness's
// authentication, release host and request log in front of the same regFront.

package citoolsproof

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

type regOptions struct {
	regBinary     string
	regBaseHelper string
	regBaseRef    string
	// regDistribution is the release the registry prerequisites held the executable and its
	// archive to, which the matrix records as its evidence.
	regDistribution regDistribution
}

func regParseArgs(mode string, args []string) (regOptions, error) {
	var options regOptions
	seen := make(map[string]bool)
	for len(args) != 0 {
		name := args[0]
		if name != "--base-helper" && name != "--base-ref" && (name != "--registry-binary" || mode != "registry") {
			return options, fmt.Errorf("%s: unknown argument %s", mode, name)
		}
		if seen[name] {
			return options, fmt.Errorf("%s: duplicated argument %s", mode, name)
		}
		if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "--") {
			return options, fmt.Errorf("%s: %s needs a value", mode, name)
		}
		seen[name] = true
		switch name {
		case "--registry-binary":
			options.regBinary = args[1]
		case "--base-helper":
			options.regBaseHelper = args[1]
		case "--base-ref":
			options.regBaseRef = args[1]
		}
		args = args[2:]
	}
	if options.regBaseHelper != "" && options.regBaseRef != "" {
		return options, fmt.Errorf("choose --base-helper or --base-ref")
	}
	return options, nil
}

func regRoundtripPrerequisites(args []string, getenv func(string) string) (regOptions, error) {
	options, err := regParseArgs("registry-roundtrip", args)
	if err != nil {
		return options, err
	}
	for _, key := range []string{"GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"} {
		if !regDigits.MatchString(getenv(key)) {
			return options, fmt.Errorf("roundtrip requires numeric %s", key)
		}
	}
	return options, nil
}

var regDigits = regexp.MustCompile(`^[0-9]+$`)
var regVersion = regexp.MustCompile(`(?m)^(?:\S+[ \t]+)+v?3\.0\.0[ \t]*$`)
var regQuery = regexp.MustCompile(`(https?://[^\s?"']+)\?[^\s"']*`)

// regDistribution is one machine's Distribution v3.0.0 release as MODULE.bazel's http_archive
// declares it: the release archive's URL and SHA-256, and the SHA-256 of the registry
// executable the archive holds.
type regDistribution struct {
	ReleaseURL       string `json:"release_url"`
	ArchiveSHA256    string `json:"archive_sha256"`
	ExecutableSHA256 string `json:"executable_sha256"`
}

func regDistributionPin() (regDistribution, error) {
	if runtime.GOOS == "linux" {
		switch runtime.GOARCH {
		case "amd64":
			return regDistribution{
				ReleaseURL:       "https://github.com/distribution/distribution/releases/download/v3.0.0/registry_3.0.0_linux_amd64.tar.gz",
				ArchiveSHA256:    "61c9a2c0d5981a78482025b6b69728521fbc78506d68b223d4a2eb825de5ca3d",
				ExecutableSHA256: "7e293ee23c59f5f0e5ba162e483af1ce1bca074891d769302bd2cffefbe4363b",
			}, nil
		case "arm64":
			return regDistribution{
				ReleaseURL:       "https://github.com/distribution/distribution/releases/download/v3.0.0/registry_3.0.0_linux_arm64.tar.gz",
				ArchiveSHA256:    "6c2ee1d135626fa42e0d6fb66a0e0f42e22439e5050087d04f4c5ff53655892e",
				ExecutableSHA256: "8d39d27666a181c4bd6078e0c2eb0d496af54186e72719dd10b622710f6c09ef",
			}, nil
		}
	}
	return regDistribution{}, fmt.Errorf("no pinned Distribution executable for %s/%s", runtime.GOOS, runtime.GOARCH)
}

func regRegistryPrerequisites(ctx context.Context, args []string, getenv func(string) string) (regOptions, error) {
	options, err := regParseArgs("registry", args)
	if err != nil {
		return options, err
	}
	if options.regBinary == "" {
		options.regBinary = getenv("CI_TOOLS_PROOF_REGISTRY_BINARY")
	}
	if err := CheckDistribution(ctx, options.regBinary); err != nil {
		return options, err
	}
	if options.regDistribution, err = regDistributionPin(); err != nil {
		return options, err
	}
	if err := regCheckArchive(getenv("CI_TOOLS_PROOF_REGISTRY_ARCHIVE"), options.regDistribution.ArchiveSHA256); err != nil {
		return options, err
	}
	options.regBinary, err = filepath.Abs(options.regBinary)
	return options, err
}

// regCheckArchive holds archive, the verified release archive the executable was extracted
// from, to this machine's pinned archive SHA-256. The executable cannot be checked against the
// archive, so each is held to its own pin.
func regCheckArchive(archive, expected string) error {
	if archive == "" {
		return fmt.Errorf("name the verified Distribution v3.0.0 release archive with CI_TOOLS_PROOF_REGISTRY_ARCHIVE")
	}
	file, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("verified Distribution release archive is unavailable: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("verified Distribution release archive must be a regular file")
	}
	digest, _, err := regSHAReader(file)
	if err != nil {
		return err
	}
	if digest != expected {
		return fmt.Errorf("Distribution release archive SHA-256 %s is not the pinned %s", digest, expected)
	}
	return nil
}

// CheckDistribution holds binary to this machine's pinned Distribution v3.0.0 executable and
// runs its version: the check before any process of it serves a test.
func CheckDistribution(ctx context.Context, binary string) error {
	pin, err := regDistributionPin()
	if err != nil {
		return err
	}
	return regValidateBinary(ctx, binary, pin.ExecutableSHA256)
}

// regListening is the line Distribution v3.0.0 logs once its listener is bound.
var regListening = regexp.MustCompile(`listening on 127\.0\.0\.1:(\d+)`)

// StartDistribution runs binary, which CheckDistribution has held to its pin, as `registry
// serve` of a configuration it writes at work/registry.yaml: a filesystem store at work/store
// with deletes enabled, a loopback listener the kernel picks, and root-relative upload
// Locations where relative is set. The process gets env alone and runs in work, and its output
// is copied to output. It answers the registry's address once the process logs its listener,
// within 10 seconds; stop sends SIGTERM and kills the process if it has not exited 5 seconds
// later.
func StartDistribution(ctx context.Context, binary, work string, env []string, relative bool, output io.Writer) (string, func(), error) {
	binary, err := filepath.Abs(binary)
	if err != nil {
		return "", nil, err
	}
	config := fmt.Sprintf("version: 0.1\nlog:\n  level: info\n  accesslog:\n    disabled: true\nstorage:\n  filesystem:\n    rootdirectory: %q\n  delete:\n    enabled: true\nhttp:\n  addr: 127.0.0.1:0\n  relativeurls: %t\n", filepath.Join(work, "store"), relative)
	file := filepath.Join(work, "registry.yaml")
	if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
		return "", nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "serve", file)
	cmd.Dir, cmd.Env = work, env
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "", nil, err
	}
	ready := make(chan string, 1)
	logsEnded := make(chan struct{})
	go func() {
		defer close(logsEnded)
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			_, _ = fmt.Fprintln(output, scanner.Text())
			if match := regListening.FindStringSubmatch(scanner.Text()); len(match) == 2 {
				select {
				case ready <- "http://127.0.0.1:" + match[1]:
				default:
				}
			}
		}
		// A line too long to scan must not leave the process blocked on a full pipe.
		_, _ = io.Copy(output, pipe)
	}()
	ended := make(chan error, 1)
	go func() { <-logsEnded; ended <- cmd.Wait() }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-ended
			}
		})
	}
	select {
	case address := <-ready:
		return address, stop, nil
	case <-logsEnded:
		err = errors.New("Distribution exited before announcing its loopback listener")
	case <-time.After(10 * time.Second):
		err = errors.New("Distribution did not announce its loopback listener within 10 seconds")
	case <-ctx.Done():
		err = errors.New("deadline before Distribution announced its loopback listener")
	}
	stop()
	return "", nil, err
}

func regValidateBinary(ctx context.Context, path, expected string) error {
	if path == "" {
		return fmt.Errorf("name the prepared Distribution v3.0.0 executable with CI_TOOLS_PROOF_REGISTRY_BINARY")
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("prepared Distribution executable is unavailable: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("prepared Distribution executable must be a nonempty executable regular file")
	}
	digest, _, err := regSHAReader(file)
	if err != nil {
		return err
	}
	if digest != expected {
		return fmt.Errorf("Distribution executable SHA-256 mismatch; nothing executed")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, "--version")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Distribution version process failed: %w", err)
	}
	if !regVersion.Match(stdout.Bytes()) && !regVersion.Match(stderr.Bytes()) {
		return fmt.Errorf("prepared executable is not Distribution v3.0.0")
	}
	return nil
}

func regSHA(data []byte) string { hash := sha256.Sum256(data); return hex.EncodeToString(hash[:]) }

// regSHAReader is the hex SHA-256 of everything r yields, and how many bytes that was.
func regSHAReader(r io.Reader) (string, int64, error) {
	hash := sha256.New()
	size, err := io.Copy(hash, r)
	if err != nil {
		return "", size, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func regCanaryCheck(data []byte, canaries []string) error {
	for _, canary := range canaries {
		if canary != "" && bytes.Contains(data, []byte(canary)) {
			return fmt.Errorf("credential canary reached a captured surface")
		}
	}
	return nil
}

func regSanitize(text string, canaries []string) string {
	for _, canary := range canaries {
		if canary != "" {
			text = strings.ReplaceAll(text, canary, "<credential-omitted>")
		}
	}
	return regQuery.ReplaceAllString(text, "$1?<query-omitted>")
}

func regScanArtifacts(root string, canaries []string) error {
	// Reuse one bounded buffer while walking potentially large stored layers.
	longest := 0
	for _, value := range canaries {
		longest = max(longest, len(value))
	}
	buffer := make([]byte, 64*1024+longest)
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unreadable scan surface: %s", path)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		retained := 0
		for {
			n, readErr := file.Read(buffer[retained:])
			data := buffer[:retained+n]
			if err := regCanaryCheck(data, canaries); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if readErr == io.EOF {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			retained = min(len(data), longest)
			copy(buffer, data[len(data)-retained:])
		}
	})
}
