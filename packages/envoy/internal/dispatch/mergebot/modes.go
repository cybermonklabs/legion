package mergebot

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type Modes map[string]string

func ParseModes(raw string, repos []string) (Modes, error) {
	return parseModes(raw, repos, true)
}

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
		switch {
		case mode != ModeOff && mode != ModePrint && mode != ModeStage && mode != ModeDrain && mode != ModeLand:
			return nil, fmt.Errorf("entry %q: the mode must be off, print, stage, drain or land", entry)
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

func (m Modes) Of(repo string) string {
	switch mode := m[repo]; mode {
	case ModePrint, ModeStage, ModeDrain, ModeLand:
		return mode
	}
	return ModeOff
}

func (m Modes) HeadChecksEnabled(repo string) bool {
	mode := m.Of(repo)
	return mode == ModeStage || mode == ModeDrain || mode == ModeLand
}

func finishesLanding(mode string) bool {
	return mode == ModeLand || mode == ModeDrain
}
