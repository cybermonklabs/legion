package store

import (
	"fmt"
	"strings"
)

// Fragment supplies a declared predicate, projection or ordering, never a write target.
// Static analysis checks its placement in the statement that composes it.
type Fragment struct {
	name string
	sql  string
}

// NewFragment declares a statically checked expression; it does not parse or classify SQL.
func NewFragment(name, sql string) Fragment { return Fragment{name: name, sql: sql} }

// Name matches the exact {{name}} slot that Compose replaces.
func (f Fragment) Name() string { return f.name }

// SQL is the fragment text; static analysis, not this accessor, checks its permitted placement.
func (f Fragment) SQL() string { return f.sql }

// Compose replaces {{name}} slots without changing the statement's identity or declared class.
// Missing, duplicate and unfilled slots are reported when the composed value executes.
func (s Statement) Compose(fragments ...Fragment) Statement {
	if s.err != nil {
		return s
	}
	replacements := make([]string, 0, len(fragments)*2)
	for i, fragment := range fragments {
		slot := "{{" + fragment.name + "}}"
		if fragment.name == "" || !strings.Contains(s.sql, slot) {
			s.err = fmt.Errorf("store: statement %q has no slot for fragment %q", s.name, fragment.name)
			return s
		}
		for _, previous := range fragments[:i] {
			if previous.name == fragment.name {
				s.err = fmt.Errorf("store: statement %q repeats fragment %q", s.name, fragment.name)
				return s
			}
		}
		replacements = append(replacements, slot, fragment.sql)
	}
	s.sql = strings.NewReplacer(replacements...).Replace(s.sql)
	if strings.Contains(s.sql, "{{") {
		s.err = fmt.Errorf("store: statement %q has an unfilled fragment slot", s.name)
	}
	return s
}
