package githubapp

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// RulesetRefNameCondition is the include/exclude part of a GitHub ruleset's ref_name condition.
type RulesetRefNameCondition struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

// MatchesBranch reports whether at least one include and no exclude matches branch.
// It refuses unsupported patterns in either list instead of treating them as non-matches.
// isDefault reports whether branch is the repository's default branch.
func (c RulesetRefNameCondition) MatchesBranch(branch string, isDefault bool) (bool, error) {
	ref := "refs/heads/" + branch
	included, err := anyRulesetRefPattern(c.Include, ref, isDefault)
	if err != nil {
		return false, err
	}
	excluded, err := anyRulesetRefPattern(c.Exclude, ref, isDefault)
	return included && !excluded && err == nil, err
}

func anyRulesetRefPattern(patterns []string, ref string, isDefault bool) (bool, error) {
	matched := false
	for _, pattern := range patterns {
		yes, known := matchRulesetRefPattern(pattern, ref, isDefault)
		if !known {
			return false, fmt.Errorf("unsupported ruleset ref pattern %q", pattern)
		}
		matched = matched || yes
	}
	return matched, nil
}

func matchRulesetRefPattern(pattern, ref string, isDefault bool) (matched, known bool) {
	switch pattern {
	case "~ALL":
		return true, true
	case "~DEFAULT_BRANCH":
		return isDefault, true
	}
	if !validRulesetRefPattern(pattern) {
		return false, false
	}
	fallbackPattern, fallbackRef := "", ""
	for {
		p, patternTail, patternSlash := cutRulesetPatternSegment(pattern)
		if p == "**" && patternSlash {
			pattern, fallbackPattern, fallbackRef = patternTail, patternTail, ref
			continue
		}
		part, refTail, refSlash := strings.Cut(ref, "/")
		if patternSlash == refSlash && matchRulesetSegment(p, part) {
			if !patternSlash {
				return true, true
			}
			pattern, ref = patternTail, refTail
			continue
		}
		_, tail, more := strings.Cut(fallbackRef, "/")
		if !more {
			return false, true
		}
		pattern, ref, fallbackRef = fallbackPattern, tail, tail
	}
}

func validRulesetRefPattern(pattern string) bool {
	if strings.HasPrefix(pattern, "~") || strings.ContainsRune(pattern, '\\') || !utf8.ValidString(pattern) {
		return false
	}
	for {
		_, after, hasSet := strings.Cut(pattern, "[")
		if !hasSet {
			return true
		}
		_, rest, _, valid := readRulesetSet(after)
		if !valid {
			return false
		}
		pattern = rest
	}
}

func readRulesetSet(pattern string) (members, rest string, negated, valid bool) {
	if strings.HasPrefix(pattern, "^") {
		return "", "", false, false
	}
	members, negated = strings.CutPrefix(pattern, "!")
	start := 0
	if strings.HasPrefix(members, "]") {
		start = 1
	}
	end := strings.IndexByte(members[start:], ']')
	if end < 0 {
		return "", "", false, false
	}
	end += start
	return members[:end], members[end+1:], negated, true
}

func cutRulesetPatternSegment(pattern string) (string, string, bool) {
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '[':
			_, rest, _, _ := readRulesetSet(pattern[i+1:])
			i = len(pattern) - len(rest) - 1
		case '/':
			return pattern[:i], pattern[i+1:], true
		}
	}
	return pattern, "", false
}

func matchRulesetSegment(pattern, name string) bool {
	var starPattern, starName string
	for {
		switch {
		case pattern == "" && name == "":
			return true
		case strings.HasPrefix(pattern, "*"):
			pattern = strings.TrimLeft(pattern, "*")
			if pattern == "" {
				return true
			}
			starPattern, starName = pattern, name
			continue
		case pattern != "" && name != "":
			r, n := utf8.DecodeRuneInString(name)
			var matched bool
			var rest string
			switch pattern[0] {
			case '?':
				matched, rest = true, pattern[1:]
			case '[':
				var set string
				var negated bool
				set, rest, negated, _ = readRulesetSet(pattern[1:])
				matched = matchRulesetSet(set, r, negated)
			default:
				want, size := utf8.DecodeRuneInString(pattern)
				matched, rest = r == want, pattern[size:]
			}
			if matched {
				pattern, name = rest, name[n:]
				continue
			}
		}
		if starName == "" {
			return false
		}
		_, n := utf8.DecodeRuneInString(starName)
		starName = starName[n:]
		pattern, name = starPattern, starName
	}
}

func matchRulesetSet(set string, r rune, negated bool) bool {
	if rest, leadingBracket := strings.CutPrefix(set, "]"); leadingBracket {
		if r == ']' {
			return !negated
		}
		set = rest
	}
	for set != "" {
		lo, n := utf8.DecodeRuneInString(set)
		set = set[n:]
		if len(set) > 1 && set[0] == '-' {
			hi, n := utf8.DecodeRuneInString(set[1:])
			set = set[1+n:]
			if r == lo || r == hi || lo < r && r < hi {
				return !negated
			}
		} else if r == lo {
			return !negated
		}
	}
	return negated
}
