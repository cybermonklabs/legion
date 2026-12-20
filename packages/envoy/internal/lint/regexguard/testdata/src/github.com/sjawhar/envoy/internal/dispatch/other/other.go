// Package other is another package, which builds its patterns as it likes.
package other

import "regexp"

// Pattern is built with no guard.
var Pattern = regexp.MustCompile(`\bx`) // allowed: a package other than specform is not read
