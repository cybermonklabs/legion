// Package specform reads the forms of a name, each a whole word.
package specform

import (
	"regexp"
	"strings"
)

// wordClass is a character of a word, of any script.
const wordClass = `\p{L}\p{M}\p{Nd}\p{Pc}`

// wordRegexp is the guard: the one function that builds a pattern of the package.
func wordRegexp(expr string) *regexp.Regexp {
	if strings.Contains(expr, `\w`) {
		panic(expr)
	}
	return regexp.MustCompile(expr) // allowed: the guard builds the pattern
}

// nameWord is a word of a person's name, built through the guard.
var nameWord = wordRegexp(`[` + wordClass + `]+`) // allowed: a pattern built through the guard

// plantedWord is the plant: a pattern built beside the guard.
var plantedWord = regexp.MustCompile(`[` + wordClass + `]+`) // want `^regexguard: regexp\.MustCompile builds a pattern outside wordRegexp, which refuses a notion of a word other than wordClass: build each pattern through wordRegexp$`

// quoted is a name made literal, which builds no pattern of its own.
var quoted = regexp.QuoteMeta("x.y") // allowed: QuoteMeta takes text and makes no pattern

// matcher keeps a function that takes a pattern as a value.
var matcher = regexp.MatchReader // want `^regexguard: regexp\.MatchReader builds a pattern outside wordRegexp`

// rules holds a method of the guard's name.
type rules struct{}

// wordRegexp is a method, not the guard.
func (rules) wordRegexp(expr string) (*regexp.Regexp, error) {
	return regexp.Compile(expr) // want `^regexguard: regexp\.Compile builds a pattern outside wordRegexp`
}
