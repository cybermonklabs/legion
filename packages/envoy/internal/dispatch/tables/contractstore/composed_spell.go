package contractstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

// unplacedError says that known text has no place in the grammar that this check reads. An unlexed one
// left the rest of the text without tokens.
type unplacedError struct {
	message string
	unlexed bool
	// partial marks text of which no form starts as a statement does, so its start is missing.
	partial bool
}

func (e unplacedError) Error() string { return e.message }

func unlexed(format string, arguments ...any) error {
	return unplacedError{message: fmt.Sprintf(format, arguments...), unlexed: true}
}

// hiddenNames are what lets PostgreSQL read a table that the text does not name: an escaped name, and
// what makes a table or a statement of a value.
var hiddenNames = []string{
	`u&"`, `u&\'`, `\x`, `\u`, "regclass", "execute", "call ", "call\n", "call\t", "_to_xml", "ts_stat", "ts_rewrite", "dblink", "nextval", "setval", "currval",
	"do '", "do $", "do\n'", "do\n$", "do language",
	contractsource.TextStatement,
}

// cannotSpell answers a composition that this check does not read as SQL. A statement uses a table
// only by its name, so one whose whole text is known and cannot hold the name does not use it. A name
// inside a longer one counts, as that of a partition does. A quoted value that is not known is data.
func cannotSpell(rules contractsource.Composition, table string, err error) bool {
	var unplaced unplacedError
	if !errors.As(err, &unplaced) || unplaced.partial || oneWord(rules) {
		return false
	}
	names := append([]string{strings.ToLower(strings.TrimPrefix(table, "public."))}, hiddenNames...)
	if unplaced.unlexed {
		names = append(names, contractsource.TextQuoted, contractsource.TextCatalogName)
	}
	return !slices.ContainsFunc(names, func(name string) bool { return newSpeller(rules, name).finds() })
}

// oneWord reports whether a text of the composition can be a single word. The driver takes one as the
// name of a statement that it prepared.
func oneWord(rules contractsource.Composition) bool {
	words := make([]bool, len(rules))
	for changed := true; changed; {
		changed = false
		for index, choices := range rules {
			if !words[index] && slices.ContainsFunc(choices, func(choice []contractsource.TextPart) bool {
				return !slices.ContainsFunc(choice, func(part contractsource.TextPart) bool {
					return part.Rule != 0 && !words[part.Rule-1] || strings.ContainsAny(part.Text, " \t\r\n")
				})
			}) {
				words[index], changed = true, true
			}
		}
	}
	return words[0]
}

// speller reads each rule once from each number of characters of the name that the text before it can
// end with, so a name that starts in one part and ends in another is found.
type speller struct {
	rules   contractsource.Composition
	name    string
	borders []int
	ends    map[spellerPass][]int
	passes  []spellerPass
}

type spellerPass struct{ rule, held int }

func newSpeller(rules contractsource.Composition, name string) *speller {
	borders := make([]int, len(name)+1)
	for end := 2; end <= len(name); end++ {
		held := borders[end-1]
		for held > 0 && name[held] != name[end-1] {
			held = borders[held]
		}
		if name[held] == name[end-1] {
			held++
		}
		borders[end] = held
	}
	start := spellerPass{1, 0}
	return &speller{rules, name, borders, map[spellerPass][]int{start: nil}, []spellerPass{start}}
}

func (s *speller) finds() bool {
	for changed := true; changed; {
		changed = false
		for index := 0; index < len(s.passes); index++ {
			pass := s.passes[index]
			for _, choice := range s.rules[pass.rule-1] {
				held := []int{pass.held}
				for _, part := range choice {
					var next []int
					for _, at := range held {
						if part.Rule == 0 {
							next = append(next, s.read(strings.ToLower(part.Text), at)...)
							continue
						}
						inner := spellerPass{part.Rule, at}
						if _, known := s.ends[inner]; !known {
							s.ends[inner] = nil
							s.passes, changed = append(s.passes, inner), true
						}
						next = append(next, s.ends[inner]...)
					}
					slices.Sort(next)
					if held = slices.Compact(next); slices.Contains(held, len(s.name)) {
						return true
					}
				}
				for _, at := range held {
					if !slices.Contains(s.ends[pass], at) {
						s.ends[pass], changed = append(s.ends[pass], at), true
					}
				}
			}
		}
	}
	return false
}

// read answers how much of the name each reading of the text can end with. A computed number is one
// or more digits.
func (s *speller) read(text string, at int) []int {
	held := []int{at}
	for index := range len(text) {
		var next []int
		if char := text[index]; char == contractsource.TextNumber[0] {
			for pending := slices.Clone(held); len(pending) != 0; {
				from := pending[0]
				pending = pending[1:]
				for digit := byte('0'); digit <= '9'; digit++ {
					if to := s.step(from, digit); !slices.Contains(next, to) {
						next, pending = append(next, to), append(pending, to)
					}
				}
			}
		} else {
			for _, from := range held {
				next = append(next, s.step(from, char))
			}
		}
		slices.Sort(next)
		held = slices.Compact(next)
	}
	return held
}

func (s *speller) step(held int, char byte) int {
	if held == len(s.name) {
		return held
	}
	for held > 0 && s.name[held] != char {
		held = s.borders[held]
	}
	if s.name[held] == char {
		held++
	}
	return held
}
