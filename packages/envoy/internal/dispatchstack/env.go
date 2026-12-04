package dispatchstack

import (
	"fmt"
	"os"
	"strings"
)

// withoutPrefixes is environ without every variable whose name begins with one of prefixes.
func withoutPrefixes(environ []string, prefixes ...string) []string {
	kept := make([]string, 0, len(environ))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		swept := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(name, prefix) {
				swept = true
				break
			}
		}
		if !swept {
			kept = append(kept, entry)
		}
	}
	return kept
}

// noHome is the home and XDG directories each fixture process runs with: none, so no process of a
// stack reads or writes the caller's own data, configuration or cache.
var noHome = []string{
	"HOME=/nonexistent",
	"XDG_CACHE_HOME=/nonexistent",
	"XDG_CONFIG_HOME=/nonexistent",
	"XDG_DATA_HOME=/nonexistent",
}

// writeSecretFile writes content to path, readable by its owner alone.
func writeSecretFile(path, content string) error {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
