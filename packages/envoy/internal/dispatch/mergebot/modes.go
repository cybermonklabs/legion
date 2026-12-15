package mergebot

import (
	"fmt"
	"slices"
	"strings"
)

// Modes is each repository's mode of the merge bot, by the repository's
// name as the merge window's repository list names it, read from the setting that sets the modes
// (ParseModes) as the window's queue caps are read (mergewindow.ParseQueueCaps). A repository it
// does not name is off.
type Modes map[string]string

// ParseModes reads the modes' setting, raw: comma-separated `owner/name=<mode>` entries, each
// owner/name trimmed and lowercased as repos, the window's repository list, names it, one of repos
// and named once, and each mode off, print, stage, drain or land. A blank raw names no mode. Any
// other entry is refused, naming it.
func ParseModes(raw string, repos []string) (Modes, error) {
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
		case mode != ModeOff && mode != ModePrint && mode != ModeStage && mode != ModeDrain && mode != ModeLand:
			return nil, fmt.Errorf("entry %q: the mode must be off, print, stage, drain or land", entry)
		case !slices.Contains(repos, repo):
			return nil, fmt.Errorf("entry %q: %s is not one of the merge window's repositories", entry, repo)
		}
		if _, named := modes[repo]; named {
			return nil, fmt.Errorf("entry %q: %s is named twice", entry, repo)
		}
		modes[repo] = mode
	}
	return modes, nil
}

// Of is repo's configured mode, or ModeOff for a missing or unrecognized mode.
func (m Modes) Of(repo string) string {
	switch mode := m[repo]; mode {
	case ModePrint, ModeStage, ModeDrain, ModeLand:
		return mode
	}
	return ModeOff
}

// HeadChecksEnabled applies the shared window policy only while staging, landing or draining: a
// drain finishes land's landings under land's rules.
func (m Modes) HeadChecksEnabled(repo string) bool {
	mode := m.Of(repo)
	return mode == ModeStage || mode == ModeDrain || mode == ModeLand
}

// finishesLanding is whether the bot in mode carries a landing through: land, and drain, which
// finishes what land started.
func finishesLanding(mode string) bool {
	return mode == ModeLand || mode == ModeDrain
}
