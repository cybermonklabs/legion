//go:build unix

package proctest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/intake/hooks"
)

// The example values of the processor program's required settings: test values and no
// deployment's. exampleMachineToken stands in for the projected service-account token the
// kubernetes identity proves; no broker reads it at this head.
const (
	ExampleVerdictAppID  = "7100001"
	ExampleBrokerURL     = "https://broker.example.test"
	ExampleReadProfile   = "github-read-intake-example"
	ExampleDispatchURL   = "https://dispatch.example.test"
	exampleMachineToken  = "example-projected-token-not-a-credential"
	exampleMachineTarget = "envoy-intake-processor-example"
)

// HookListFile writes HookList as the hook list file ENVOY_INTAKE_HOOK_LIST names, in a directory
// of t's own, and answers its path.
func HookListFile(t testing.TB) string {
	t.Helper()
	data, err := json.Marshal(struct {
		Hooks hooks.List `json:"hooks"`
	}{HookList()})
	if err != nil {
		t.Fatalf("write the hook list: %v", err)
	}
	path := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write the hook list: %v", err)
	}
	return path
}

// ProgramSettings is a value for each required setting of the processor program
// (processor.Settings) beside the NATS servers url, its hook list HookListFile's and its Cipher
// enrolment a kubernetes identity whose token file is one of t's own: the environment a test
// starts the processor with, which a row changes one setting of.
func ProgramSettings(t testing.TB, url string) map[string]string {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(exampleMachineToken), 0o600); err != nil {
		t.Fatalf("write the machine token file: %v", err)
	}
	return map[string]string{
		hooks.ListSetting:                  HookListFile(t),
		"NATS_URLS":                        url,
		"ENVOY_VERDICT_APP_ID":             ExampleVerdictAppID,
		cipherclient.BrokerURLVar:          ExampleBrokerURL,
		cipherclient.IdentityVar:           cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar:   token,
		cipherclient.MachineAudienceVar:    exampleMachineTarget,
		"ENVOY_INTAKE_GITHUB_READ_PROFILE": ExampleReadProfile,
		"DISPATCH_URL":                     ExampleDispatchURL,
	}
}

// Environ is settings as os.Environ writes an environment.
func Environ(settings map[string]string) []string {
	environ := make([]string, 0, len(settings))
	for name, value := range settings {
		environ = append(environ, name+"="+value)
	}
	return environ
}
