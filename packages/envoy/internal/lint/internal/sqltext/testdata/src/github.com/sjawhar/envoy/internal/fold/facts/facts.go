// Package facts declares the constants and variables whose text another package's statements
// fold in.
package facts

import "strings"

// Table is a constant, which another package reads through go/types.
const Table = "issues"

// Chained is written from two variables declared after it, so its text settles in a later round
// of the fixpoint.
var Chained = "select " + Columns + From // want Chained:`^"select key, title from issues"$`

var Columns = "key, " + "title" // want Columns:`^"key, title"$`

var From = " from " + Table // want From:`^" from issues"$`

// Gap is built around a call, whose literals fill the gap, padded with a space on each side.
var Gap = "where key = " + strings.TrimSpace(" $1") // want Gap:`^"where key =   \$1 "$`

var PairA, PairB = "a", "b" // want PairA:`^"a"$` PairB:`^"b"$`

var ResultA, ResultB = pair() // allowed: no fact, one call's two results have no text

var Repeated = strings.Repeat("x", 2) // allowed: no fact, a call alone has no text

var Count = 5 // allowed: no fact, a number has no text

var Typed string // allowed: no fact, a variable declared with no value has no text

var hidden = "x" // allowed: no fact, a variable no other package can name has no reader of one

func pair() (string, string) { return "a", "b" }
