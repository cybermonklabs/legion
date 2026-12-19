package specform

import "regexp"

// matches matches a text against patterns the guard never reads.
func matches(text string) bool {
	plain, _ := regexp.MatchString(`\bx`, text)   // want `^regexguard: regexp\.MatchString builds a pattern outside wordRegexp`
	bytes, _ := regexp.Match(`\bx`, []byte(text)) // want `^regexguard: regexp\.Match builds a pattern outside wordRegexp`
	posix, _ := regexp.CompilePOSIX(`x+`)         // want `^regexguard: regexp\.CompilePOSIX builds a pattern outside wordRegexp`
	return plain || bytes || posix != nil
}
