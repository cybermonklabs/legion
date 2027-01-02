package migrationcmd

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

var issueKeyShape = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

type oldArgs struct {
	values map[string]string
	bare   string
}

func parseOldArgs(args []string, placeholders map[string]string) oldArgs {
	parsed := oldArgs{values: map[string]string{}}
	for i := 0; i < len(args); i++ {
		token := args[i]
		if token == "--" {
			break
		}
		if !strings.HasPrefix(token, "--") {
			if i == 0 {
				parsed.bare = token
			}
			continue
		}
		name, value, inline := strings.Cut(strings.TrimPrefix(token, "--"), "=")
		if base, twin := strings.CutSuffix(name, "-file"); twin {
			if placeholder, known := placeholders[base]; known {
				parsed.values[base] = placeholder
				if !inline {
					i++
				}
				continue
			}
		}
		if _, known := placeholders[name]; !known {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				continue
			}
			i++
			value = args[i]
		}
		parsed.values[name] = value
	}
	return parsed
}

func issueOf(x dispatchcli.Exec, given string) string {
	if given == "" {
		given = x.Getenv("LEGION_ISSUE")
	}
	if issueKeyShape.MatchString(given) {
		return given
	}
	return "KEY"
}

func withVersion(target, version string) string {
	if version == "" {
		return target
	}
	return target + "@v" + version
}

func oldRefusal(name, target string) error {
	return clikit.Usage("dispatch " + name + " is retired. Use dispatch read " + shellQuote(target) + ".")
}
