package mergebot

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

// Modes is each repository's mode of the merge bot, by the repository's
// name as the merge window's repository list names it, read from the setting that sets the modes
// (ParseModes) as the window's queue caps are read (mergewindow.ParseQueueCaps). A repository it
// does not name is off.
type Modes map[string]string

// ParseModes reads the modes' setting, raw: comma-separated `owner/name=<mode>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of repos
// and named once, and each mode off, print, stage, land or drain:<id>, a drain with its own drain
// id (Drain). A blank raw names no mode. Any other entry is refused, naming it.
func ParseModes(raw string, repos []string) (Modes, error) {
	return parseModes(raw, repos, true)
}

// CheckModes checks entry syntax, modes, GitHub owner/name shapes and duplicate names without
// requiring a valid repository list. It withholds only ParseModes' repository-membership check.
func CheckModes(raw string) error {
	_, err := parseModes(raw, nil, false)
	return err
}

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
		_, drain := drainID(mode)
		switch {
		case mode == ModeDrain || strings.HasPrefix(mode, ModeDrain+":") && !drain:
			return nil, fmt.Errorf("entry %q: a drain names its own drain id, drain:<id>, of 1 to %d letters, digits, '.', '_' or '-'", entry, maxDrainID)
		case mode != ModeOff && mode != ModePrint && mode != ModeStage && mode != ModeLand && !drain:
			return nil, fmt.Errorf("entry %q: the mode must be off, print, stage, land or drain:<id>", entry)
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

// Of is repo's configured mode, or ModeOff for a missing or unrecognized mode. A drain with its id
// (Drain) is ModeDrain.
func (m Modes) Of(repo string) string {
	switch mode := m[repo]; mode {
	case ModePrint, ModeStage, ModeDrain, ModeLand:
		return mode
	}
	if _, drain := drainID(m[repo]); drain {
		return ModeDrain
	}
	return ModeOff
}

// DrainID is the id of repo's drain, or "" where repo is not in drain mode or its drain names no
// id. The journal's drained row carries it, so a rollback reads the row of its own drain alone.
func (m Modes) DrainID(repo string) string {
	id, _ := drainID(m[repo])
	return id
}

// Drain is the mode of a drain whose id is id, `drain:<id>`. Each drain names an id of its own.
func Drain(id string) string {
	return ModeDrain + ":" + id
}

const maxDrainID = 64

func drainID(mode string) (string, bool) {
	id, drain := strings.CutPrefix(mode, ModeDrain+":")
	if !drain || id == "" || len(id) > maxDrainID {
		return "", false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return "", false
		}
	}
	return id, true
}

// HeadChecksEnabled applies the shared window policy only while staging, landing or draining: a
// drain finishes land's landings under land's rules.
func (m Modes) HeadChecksEnabled(repo string) bool {
	mode := m.Of(repo)
	return mode == ModeStage || mode == ModeDrain || mode == ModeLand
}

func finishesLanding(mode string) bool {
	return mode == ModeLand || mode == ModeDrain
}
