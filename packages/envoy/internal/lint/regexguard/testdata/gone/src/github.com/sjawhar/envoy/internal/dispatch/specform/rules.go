// Package specform has no guard at all.
package specform // want `^regexguard: wordRegexp builds no pattern through a function of package regexp, so the rule reads no guard`

// wordClass is a character of a word, of any script.
const wordClass = `\p{L}\p{M}\p{Nd}\p{Pc}`
