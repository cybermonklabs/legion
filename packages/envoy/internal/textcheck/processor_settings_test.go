package textcheck

import (
	"testing"

	"github.com/sjawhar/envoy/internal/intake/processor"
)

// The processor reads its own settings from os.Environ: its row of settingsTables is its settings
// table, which TestTheReceiverRefusesEveryOtherProgramsSetting reads beside every other program's.
func init() {
	settingsTables["cmd/intake-processor/main.go os.Environ"] = func(*testing.T) []string {
		var names []string
		for _, setting := range processor.Settings() {
			names = append(names, setting.Name)
		}
		return names
	}
	// cmd/intake-hooks/main.go reads the token named by -token-env, GITHUB_TOKEN by default.
	readByHand["cmd/intake-hooks/main.go os.Environ"] = []string{"GITHUB_TOKEN"}
}
