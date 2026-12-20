// Package specform has a guard that builds no pattern.
package specform

import "regexp"

// wordRegexp builds no pattern.
func wordRegexp(expr string) *regexp.Regexp { // want `^regexguard: wordRegexp builds no pattern through a function of package regexp, so the rule reads no guard: each regular expression of the package is built through wordRegexp, which calls regexp\.MustCompile$`
	return nil
}

// quoted makes a name literal.
var quoted = regexp.QuoteMeta("x.y") // allowed: QuoteMeta takes text and makes no pattern
