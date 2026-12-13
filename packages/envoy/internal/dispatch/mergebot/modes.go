package mergebot

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Modes is each repository's mode of the merge bot (ModeOff or ModePrint), by the repository's
// name as the merge window's repository list names it, read from the setting that sets the modes
// (ParseModes) as the window's queue caps are read (mergewindow.ParseQueueCaps). A repository it
// does not name is off.
type Modes map[string]string

// ParseModes reads the modes' setting, raw: comma-separated `owner/name=<mode>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of repos
// and named once, and each mode off or print. A blank raw names no mode. Any other entry is
// refused, naming it.
func ParseModes(raw string, repos []string) (Modes, error) {
	return parseModes(raw, repos, true)
}

// CheckModes checks entry syntax, modes, GitHub owner/name shapes and duplicate names without
// requiring a valid repository list. It withholds only ParseModes' repository-membership check.
func CheckModes(raw string) error {
	_, err := parseModes(raw, nil, false)
	return err
}

// parseModes holds names to the configured list only when listed; otherwise it checks that
// each name could belong to a valid list, as mergewindow.CheckQueueCaps does.
func parseModes(raw string, repos []string, listed bool) (Modes, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	modes := Modes{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("entry %q: want owner/name=<mode>", entry)
		}
		repo, mode := strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		switch {
		case mode != ModeOff && mode != ModePrint:
			return nil, fmt.Errorf("entry %q: the mode must be %s or %s", entry, ModeOff, ModePrint)
		case !listed && conflicts.CheckRepo(repo) != nil:
			return nil, fmt.Errorf("entry %q: %s is not a GitHub owner/name", entry, repo)
		case listed && !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := modes[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		modes[repo] = mode
	}
	return modes, nil
}

// Of is repo's mode: ModePrint where the setting names it print, and ModeOff otherwise.
func (m Modes) Of(repo string) string {
	if m[repo] == ModePrint {
		return ModePrint
	}
	return ModeOff
}
