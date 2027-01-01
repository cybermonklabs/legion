package pmdoc

import "strings"

// WithOtherListMarker is the text of block, a list in markdown, with the other marker of its kind on each of its own
// items. ok is false for any other block. The renderer alternates the markers of lists that follow one another, so an
// edit above a list can change its markers and nothing else of it.
func WithOtherListMarker(markdown string, block BlockOffset) (text string, ok bool) {
	ordered := block.Type == "ordered_list"
	if !ordered && block.Type != "bullet_list" {
		return "", false
	}
	// Each of the list's own items starts in the column where the list starts, and all that an item holds starts
	// further right.
	column := block.From - (strings.LastIndexByte(markdown[:block.From], '\n') + 1)
	body := markdown[block.From:block.To]
	first := itemMarkerAt(body, ordered)
	if first < 0 {
		return "", false
	}
	own, other := body[first], otherItemMarker(body[first])
	swapped := []byte(body)
	for at := 0; at < len(body); {
		if marker := itemMarkerAt(body[at:], ordered); marker >= 0 && body[at+marker] == own {
			swapped[at+marker] = other
		}
		line := strings.IndexByte(body[at:], '\n')
		if line < 0 {
			break
		}
		at += line + 1
		for end := at + column; at < end && at < len(body) && body[at] != '\n'; {
			at++
		}
	}
	return string(swapped), true
}

// FirstListMarker says whether text, of a list, has the marker that the renderer gives a list that follows none of its
// kind.
func FirstListMarker(text string) bool {
	at := itemMarkerAt(text, text != "" && text[0] >= '0' && text[0] <= '9')
	return at >= 0 && (text[at] == '-' || text[at] == '.')
}

func otherItemMarker(marker byte) byte {
	switch marker {
	case '-':
		return '*'
	case '*':
		return '-'
	case '.':
		return ')'
	default:
		return '.'
	}
}

// itemMarkerAt is where line has the character that ends the marker of a list item, or -1.
func itemMarkerAt(line string, ordered bool) int {
	at := 0
	for ordered && at < len(line) && line[at] >= '0' && line[at] <= '9' {
		at++
	}
	if ordered && at == 0 || at == len(line) {
		return -1
	}
	if at+1 < len(line) && line[at+1] != ' ' && line[at+1] != '\n' {
		return -1
	}
	switch marker := line[at]; {
	case ordered && (marker == '.' || marker == ')'), !ordered && (marker == '-' || marker == '*'):
		return at
	}
	return -1
}
