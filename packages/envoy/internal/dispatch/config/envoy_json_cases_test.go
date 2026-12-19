package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// envoyJSONSet is the fixture set of envoy.json cases, from the repository root.
const envoyJSONSet = "packages/contracts/fixtures/envoy-json"

// envoyJSONCase is one case of the fixture set: an envoy.json, and the NATS URLs and refusals Load
// gives for it as the user file.
type envoyJSONCase struct {
	name     string
	file     []byte
	NatsURLs []string `json:"natsUrls"`
	Issues   []string `json:"issues"`
}

// envoyJSONCases reads every case of the fixture set. The set is found from the repository root:
// under Bazel the root of the test's runfiles (testcheckout.Runfile), which holds the files the
// target declares and no other; under go test the checkout's root, the directory above the
// package that holds .git or .jj.
func envoyJSONCases(t *testing.T) []envoyJSONCase {
	t.Helper()
	root := testcheckout.Runfile("")
	if root == "" {
		root = checkoutRoot(t)
	}
	set := filepath.Join(root, envoyJSONSet)
	entries, err := os.ReadDir(set)
	if err != nil {
		t.Fatalf("read the envoy.json fixture set: %v", err)
	}
	var cases []envoyJSONCase
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		c := envoyJSONCase{name: entry.Name()}
		if c.file, err = os.ReadFile(filepath.Join(set, c.name, "envoy.json")); err != nil {
			t.Fatalf("case %s: %v", c.name, err)
		}
		want, err := os.ReadFile(filepath.Join(set, c.name, "want.json"))
		if err != nil {
			t.Fatalf("case %s: %v", c.name, err)
		}
		if err := json.Unmarshal(want, &c); err != nil {
			t.Fatalf("case %s: want.json: %v", c.name, err)
		}
		cases = append(cases, c)
	}
	if len(cases) == 0 {
		t.Fatalf("the envoy.json fixture set %s holds no case", set)
	}
	return cases
}

// checkoutRoot is the directory above the test's package that holds .git or .jj.
func checkoutRoot(t *testing.T) string {
	t.Helper()
	here := testcheckout.Dir(t)
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}

// Load reads each case of the fixture set as the user file: the NATS URLs it gives, or the file
// refused with exactly its issues. cmd/natstail reads envoy.json's envoy key with a reader of its
// own, and its TestNATSServersReadEachEnvoyJSONCaseAsDispatchsLoaderDoes holds that reader to the
// same cases, so the two readers cannot drift apart.
func TestLoadReadsEachEnvoyJSONCase(t *testing.T) {
	for _, c := range envoyJSONCases(t) {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			path := userFile(home)
			mustWrite(t, path, string(c.file))
			cfg, err := Load(environment(nil), LoadOptions{CWD: t.TempDir(), HomeDir: home})
			if len(c.Issues) == 0 {
				if err != nil {
					t.Fatalf("load: %v, want %q", err, c.NatsURLs)
				}
				if !slices.Equal(cfg.Envoy.NatsURLs, c.NatsURLs) {
					t.Fatalf("envoy.natsUrls = %q, want %q", cfg.Envoy.NatsURLs, c.NatsURLs)
				}
				return
			}
			var invalid *InvalidConfigError
			if !errors.As(err, &invalid) {
				t.Fatalf("load = %+v, %v; want %s refused with %q", cfg, err, path, c.Issues)
			}
			if invalid.Path != path || !slices.Equal(invalid.Issues, c.Issues) {
				t.Fatalf("err = %+v, want %s refused with %q", invalid, path, c.Issues)
			}
		})
	}
}
