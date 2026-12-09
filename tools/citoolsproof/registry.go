// The native registry fixture provider declares Distribution's public release URLs
// and archive integrity in MODULE.bazel. It retains the verified archive and extracts
// registry through http_archive. tools/citoolsproof/BUILD.bazel selects the host's
// distribution_archive and distribution_binary and binds the executable's runfile
// path to CI_TOOLS_PROOF_REGISTRY_BINARY.
//
// TestRegistryMatrix runs through the external builds route. Its prerequisite
// check independently verifies the executable against regExecutablePin. Evidence
// records the release URL, archive SHA-256 and executable SHA-256 separately.
//
// The tests download no Distribution release and never skip an invalid prerequisite.
// The matrix's front supplies a dummy token and explicit transport faults only;
// Distribution owns all registry storage and protocol responses. The front proves
// no production authentication behavior. The CI writer and observer are separate.
package citoolsproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type regOptions struct {
	regBinary     string
	regBaseHelper string
	regBaseRef    string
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

func regExecutablePin() (string, error) {
	if runtime.GOOS == "linux" {
		switch runtime.GOARCH {
		case "amd64":
			return "7e293ee23c59f5f0e5ba162e483af1ce1bca074891d769302bd2cffefbe4363b", nil
		case "arm64":
			return "8d39d27666a181c4bd6078e0c2eb0d496af54186e72719dd10b622710f6c09ef", nil
		}
	}
	return "", fmt.Errorf("no pinned Distribution executable for %s/%s", runtime.GOOS, runtime.GOARCH)
}

func regRegistryPrerequisites(ctx context.Context, args []string, getenv func(string) string) (regOptions, error) {
	options, err := regParseArgs("registry", args)
	if err != nil {
		return options, err
	}
	if options.regBinary == "" {
		options.regBinary = getenv("CI_TOOLS_PROOF_REGISTRY_BINARY")
	}
	pin, err := regExecutablePin()
	if err != nil {
		return options, err
	}
	if err := regValidateBinary(ctx, options.regBinary, pin); err != nil {
		return options, err
	}
	options.regBinary, err = filepath.Abs(options.regBinary)
	return options, err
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
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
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
