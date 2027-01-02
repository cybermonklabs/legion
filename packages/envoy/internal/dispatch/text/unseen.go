package text

import "unicode"

// Unseen reports whether nobody can see r where it stands: white space, a control character, a character that Unicode
// lets a program leave out, and the blank Braille pattern.
func Unseen(r rune) bool {
	return unicode.Is(unicode.White_Space, r) || unicode.Is(unicode.Cc, r) || DefaultIgnorable(r) || r == 0x2800
}

// DefaultIgnorable reports whether r has Unicode's property Default_Ignorable_Code_Point, of which the unicode package
// holds only parts.
func DefaultIgnorable(r rune) bool {
	switch {
	case unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), unicode.Is(unicode.Variation_Selector, r):
		return true
	case !unicode.Is(unicode.Cf, r), unicode.Is(unicode.White_Space, r), unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		return false
	}
	return !(r >= 0xfff9 && r <= 0xfffb) && !(r >= 0x13430 && r <= 0x1343f)
}
