package processor

import (
	"os"
	"strings"
)

// Unknown is the name of a processor that nothing names, as the kernel itself writes it.
const Unknown = "unknown"

// Name is the model name of this machine's processor, as Linux gives it in /proc/cpuinfo, or
// Unknown.
func Name() string {
	return nameIn(os.ReadFile("/proc/cpuinfo"))
}

func nameIn(cpuinfo []byte, err error) string {
	if err != nil {
		return Unknown
	}
	for line := range strings.Lines(string(cpuinfo)) {
		key, value, found := strings.Cut(line, ":")
		if name := strings.TrimSpace(value); found && strings.TrimSpace(key) == "model name" && name != "" {
			return name
		}
	}
	return Unknown
}
