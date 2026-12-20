// Package api builds the lines of a pull-request body.
package api

// plainPunctuation is the punctuation a word of a pull-request body line may hold besides visible
// letters and digits (plainWord).
// Runes: . , ; : ! ? ' " - ( ) /
// The line drops whole every word that holds any other rune.
const plainPunctuation = `.,;:!?'"-()/_` // want `^punctdoc: plainPunctuation's doc comment lists "\.,;:!\?'\\"-\(\)/", and the set is "\.,;:!\?'\\"-\(\)/_": its .Runes: . line lists each rune of the constant and no other$`

// plainWord reports whether word holds only letters, digits and punctuation.
func plainWord(word, punctuation string) bool { return word != "" && punctuation != "" }
