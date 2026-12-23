package githubapp

import (
	"fmt"
	"path"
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

// matchRulesetRefPattern follows GitHub's File.fnmatch pathname syntax for Git refs.
// Only **/ at a segment boundary is recursive. Matching sets segment by segment
// also keeps a character set from consuming a path separator.
func matchRulesetRefPattern(pattern, ref string, isDefault bool) (matched, known bool) {
	switch pattern {
	case "~ALL":
		return true, true
	case "~DEFAULT_BRANCH":
		return isDefault, true
	}
	if strings.HasPrefix(pattern, "~") || strings.ContainsRune(pattern, '\\') || strings.Contains(pattern, "[^") {
		return false, false
	}
	hasSets := strings.Contains(pattern, "[")
	if hasSets {
		var valid bool
		if pattern, valid = rulesetRefSetsForPath(pattern); !valid {
			return false, false
		}
	}
	if !hasSets && !strings.HasPrefix(pattern, "**/") && !strings.Contains(pattern, "/**/") {
		hit, err := path.Match(pattern, ref)
		return hit, err == nil
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return false, false
	}
	// Start each recursive segment at zero directories. On failure, advance the
	// latest recursive segment by one directory and retry its fixed suffix.
	fallbackPattern, fallbackRef := "", ""
	for {
		p, patternTail, patternSlash := cutRulesetPatternSegment(pattern)
		if p == "**" && patternSlash {
			pattern, fallbackPattern, fallbackRef = patternTail, patternTail, ref
			continue
		}
		part, refTail, refSlash := strings.Cut(ref, "/")
		if hit, _ := path.Match(p, part); hit && patternSlash == refSlash {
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

// cutRulesetPatternSegment splits a validated pattern at its first separator
// outside a set. A literal slash can be a set member, but cannot match a ref segment.
func cutRulesetPatternSegment(pattern string) (string, string, bool) {
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '[':
			i += strings.IndexByte(pattern[i+1:], ']') + 1
		case '/':
			return pattern[:i], pattern[i+1:], true
		}
	}
	return pattern, "", false
}

// rulesetRefSetsForPath translates GitHub's ! negation and literal hyphens to
// Go's syntax. A backwards range matches its two endpoints in File.fnmatch.
func rulesetRefSetsForPath(pattern string) (string, bool) {
	var normalized strings.Builder
	normalized.Grow(len(pattern))
	writeMember := func(r rune) {
		if r == '-' {
			normalized.WriteByte('\\')
		}
		normalized.WriteRune(r)
	}
	for {
		prefix, after, hasSet := strings.Cut(pattern, "[")
		normalized.WriteString(prefix)
		if !hasSet {
			return normalized.String(), true
		}
		set, rest, closed := strings.Cut(after, "]")
		if !closed {
			return "", false
		}
		normalized.WriteByte('[')
		if positive, negated := strings.CutPrefix(set, "!"); negated {
			normalized.WriteByte('^')
			set = positive
		}
		for set != "" {
			lo, n := utf8.DecodeRuneInString(set)
			writeMember(lo)
			set = set[n:]
			if len(set) > 1 && set[0] == '-' {
				hi, n := utf8.DecodeRuneInString(set[1:])
				if lo <= hi {
					normalized.WriteByte('-')
				}
				writeMember(hi)
				set = set[1+n:]
			}
		}
		normalized.WriteByte(']')
		pattern = rest
	}
}
